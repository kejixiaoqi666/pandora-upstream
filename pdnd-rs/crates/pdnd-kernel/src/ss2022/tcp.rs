//! SS2022 TCP：`salt | EIH | 固定头 | 变长头` 定长读，之后按块转发；响应头懒发。

use std::io;
use std::net::SocketAddr;
use std::sync::Arc;
use std::sync::atomic::Ordering;
use std::time::Duration;

use rand::RngCore;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::net::{TcpListener, TcpStream};

use super::crypto::{self, Block, StreamCipher, TAG_LEN};
use super::{Shared, Target, UserEntry, fresh, now_unix};
use crate::Current;
use crate::connerr::{self, Category, Stage};
use crate::idle::Activity;
use crate::limit::Bucket;
use crate::replay::shared_ss2022_salts;
use crate::singmux;
use crate::stats::Counter;
use crate::uot;
use crate::wait_true;

const HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(60);
const DRAIN_TIMEOUT: Duration = Duration::from_secs(120);
/// 写块上限（SIP004 / SIP022 互通口径）。
const WRITE_CHUNK: usize = 0x3FFF;

/// 握手失败（错误文案同 Go，经连接失败观测链上报）。
enum HsErr {
    /// 认证不过、重放、请求头不合法：上报后排空到对端关闭，不给探测者特征。
    Drain(io::Error),
    /// 读本身出错：上报后直接收尾。
    Io(io::Error),
}

impl From<io::Error> for HsErr {
    fn from(e: io::Error) -> Self {
        Self::Io(e)
    }
}

fn auth(msg: &'static str) -> HsErr {
    HsErr::Drain(connerr::mark(Category::Auth, msg))
}

/// 找到用户但固定头 / 变长头解不开或不合法（用户密钥或服务端主密钥不一致，或被篡改）。
const HEADER_FAILED: &str = "shadowsocks 2022 request header authentication failed";

struct Handshake {
    user: Arc<UserEntry>,
    target: Target,
    initial: Vec<u8>,
    reader: StreamCipher,
    req_salt: Vec<u8>,
}

/// accept 循环：每个连接按当时的那一代状态处理。
pub(crate) async fn serve(listener: TcpListener, current: Current<Shared>) {
    loop {
        match listener.accept().await {
            Ok((c, peer)) => {
                let sh = current.read().unwrap_or_else(|e| e.into_inner()).clone();
                if crate::defense::deny_by_rules(&sh.stats, peer) {
                    continue;
                }
                tokio::spawn(async move {
                    // 可信前置先读 PROXY 头换成真实来源（D6），换了来源再按封禁规则判一次（同 Go acceptProxyProtocol）
                    if let Some((c, real)) = crate::proxyproto::resolve(c, peer, &sh.stats).await {
                        if real.ip() != peer.ip() && crate::defense::deny_by_rules(&sh.stats, real)
                        {
                            return;
                        }
                        handle(c, real, sh).await;
                    }
                });
            }
            Err(e) => {
                tracing::debug!(err = %e, "ss2022 accept 失败");
                tokio::time::sleep(Duration::from_millis(50)).await;
            }
        }
    }
}

async fn handshake<R: AsyncRead + Unpin>(c: &mut R, sh: &Shared) -> Result<Handshake, HsErr> {
    let kl = sh.spec.key_len;
    let mut head = vec![0u8; kl + 16 + 11 + TAG_LEN];
    connerr::read_full(c, &mut head).await?;
    let (salt, rest) = head.split_at_mut(kl);
    let (eih_ct, fixed) = rest.split_at_mut(16);
    let mut eih = [0u8; 16];
    eih.copy_from_slice(eih_ct);
    Block::new(&crypto::identity_key(&sh.spec.ipsk, salt)).decrypt(&mut eih);
    let user = sh
        .lookup(&eih)
        .ok_or_else(|| auth("shadowsocks 2022 user authentication failed"))?;
    let mut reader = StreamCipher::new(&crypto::session_key(&user.upsk, salt));
    if !reader.open(fixed) || fixed[0] != 0 {
        return Err(auth(HEADER_FAILED));
    }
    let ts = u64::from_be_bytes(fixed[1..9].try_into().expect("8 字节"));
    let var_len = usize::from(u16::from_be_bytes([fixed[9], fixed[10]]));
    if !fresh(ts) {
        return Err(auth("shadowsocks 2022 timestamp outside 30 seconds"));
    }
    if !shared_ss2022_salts().check_and_add(salt) {
        // 重放信号（Go MarkReplay）D5 再分出来，现在按认证失败报
        return Err(HsErr::Drain(crate::defense::replayed(
            "shadowsocks 2022 salt replayed",
        )));
    }
    if var_len < 9 {
        return Err(auth(HEADER_FAILED));
    }
    let mut var = vec![0u8; var_len + TAG_LEN];
    connerr::read_full(c, &mut var).await?;
    if !reader.open(&mut var) {
        return Err(auth(HEADER_FAILED));
    }
    let var = &var[..var_len];
    let dest_err = || HsErr::Drain(crate::ssaead::dest_error(var));
    let (target, n) = Target::parse(var).ok_or_else(dest_err)?;
    // 端口 0 只放行 UoT 魔术地址（同 Go `parseSSDestination`）
    if target.port() == 0 && uot::magic(&target).is_none() {
        return Err(dest_err());
    }
    let pad = var
        .get(n..n + 2)
        .map(|b| usize::from(u16::from_be_bytes([b[0], b[1]])))
        .ok_or_else(|| HsErr::Drain(connerr::unexpected_eof()))?;
    let initial = var
        .get(n + 2 + pad..)
        .ok_or_else(|| auth(HEADER_FAILED))?
        .to_vec();
    if pad == 0 && initial.is_empty() {
        return Err(auth(
            "shadowsocks 2022 request has neither padding nor payload",
        ));
    }
    Ok(Handshake {
        user,
        target,
        initial,
        reader,
        req_salt: salt.to_vec(),
    })
}

async fn handle(mut c: TcpStream, peer: SocketAddr, sh: Arc<Shared>) {
    let _ = c.set_nodelay(true);
    let closed = sh.closed.subscribe();
    if *closed.borrow() {
        return;
    }
    let hs = match tokio::time::timeout(HANDSHAKE_TIMEOUT, handshake(&mut c, &sh)).await {
        Ok(Ok(h)) => h,
        Ok(Err(HsErr::Drain(e))) => {
            tracing::debug!(%peer, err = %e, users = sh.user_count(), "ss2022 认证失败，排空连接");
            sh.stats.report(Stage::Session, peer, &e);
            let mut sink = tokio::io::sink();
            let _ = tokio::time::timeout(DRAIN_TIMEOUT, tokio::io::copy(&mut c, &mut sink)).await;
            return;
        }
        Ok(Err(HsErr::Io(e))) => return sh.stats.report(Stage::Session, peer, &e),
        Err(_) => {
            let e = connerr::timed_out("ss2022 读请求头超时");
            return sh.stats.report(Stage::Session, peer, &e);
        }
    };
    let kick = hs.user.kick.subscribe();
    let Some(_online) = sh
        .stats
        .enter(hs.user.id, peer.ip(), hs.user.caps.device_limit())
    else {
        let e = connerr::device_limit("shadowsocks 2022");
        return sh.stats.report(Stage::Session, peer, &e);
    };
    if singmux::is_dest(&hs.target) {
        // 复用会话本身不占连接数名额、不按空闲断，里面每条子流各算各的
        let ctx = singmux::Ctx {
            user: hs.user.clone(),
            limiter: sh.limiter(&hs.user),
            kick,
            closed,
            peer,
            proto: "shadowsocks-2022",
            stats: sh.stats.clone(),
        };
        return serve_mux(c, hs, ctx).await;
    }
    let Some(_conn) = hs.user.caps.conn_permit(hs.user.id) else {
        return sh
            .stats
            .report(Stage::Session, peer, &connerr::conn_limit());
    };
    if let Some(v2) = uot::magic(&hs.target) {
        // UoT（sing 魔术地址）：不拨上游，经内存管道交给明文 UoT 服务端（同经典 AEAD 与 Go）
        let limiter = sh.limiter(&hs.user);
        tokio::select! {
            () = serve_uot(c, hs, peer, &sh, v2, limiter.as_deref()) => {}
            () = wait_true(kick) => {}
            () = wait_true(closed) => {}
        }
        return;
    }
    let up = tokio::select! {
        r = hs.user.caps.dial_tcp(hs.user.id, peer, &hs.target) => r,
        () = wait_true(kick.clone()) => return,
        () = wait_true(closed.clone()) => return,
    };
    let up = match up {
        Ok(s) => s,
        Err(e) => {
            tracing::debug!(%peer, target = ?hs.target, err = %e, "ss2022 连不上目标");
            return sh.stats.report(Stage::Session, peer, &e);
        }
    };
    let writer = ResponseWriter::new(&hs.user.upsk, hs.req_salt.clone());
    let limiter = sh.limiter(&hs.user);
    relay(c, up, hs, writer, limiter, kick, closed).await;
}

/// 响应方向的编码：第一次写把 salt、固定头（长度 = 首块长度）与首块一起发出。
struct ResponseWriter {
    cipher: StreamCipher,
    pending_salt: Option<Vec<u8>>,
    req_salt: Vec<u8>,
}

impl ResponseWriter {
    fn new(upsk: &[u8], req_salt: Vec<u8>) -> Self {
        let mut salt = vec![0u8; upsk.len()];
        rand::rng().fill_bytes(&mut salt);
        Self {
            cipher: StreamCipher::new(&crypto::session_key(upsk, &salt)),
            pending_salt: Some(salt),
            req_salt,
        }
    }

    fn encode(&mut self, data: &[u8], out: &mut Vec<u8>) {
        let mut rest = data;
        if let Some(salt) = self.pending_salt.take() {
            out.extend_from_slice(&salt);
            let first = &data[..data.len().min(WRITE_CHUNK)];
            let mut fixed = Vec::with_capacity(1 + 8 + salt.len() + 2);
            fixed.push(1);
            fixed.extend_from_slice(&u64::try_from(now_unix()).unwrap_or(0).to_be_bytes());
            fixed.extend_from_slice(&self.req_salt);
            fixed.extend_from_slice(&u16::try_from(first.len()).expect("≤0x3FFF").to_be_bytes());
            self.cipher.seal_into(&fixed, out);
            self.cipher.seal_into(first, out);
            rest = &data[first.len()..];
        }
        for chunk in rest.chunks(WRITE_CHUNK) {
            let len = u16::try_from(chunk.len()).expect("≤0x3FFF").to_be_bytes();
            self.cipher.seal_into(&len, out);
            self.cipher.seal_into(chunk, out);
        }
    }

    fn header_sent(&self) -> bool {
        self.pending_salt.is_none()
    }
}

/// 客户端 → 目标：先写首包，再逐块解密转发；客户端半关时半关上游。
async fn uplink<R, W>(
    mut c: R,
    mut up: W,
    mut rc: StreamCipher,
    initial: Vec<u8>,
    counter: Option<&Counter>,
    act: &Activity,
    lim: Option<&Bucket>,
) -> io::Result<()>
where
    R: AsyncRead + Unpin,
    W: AsyncWrite + Unpin,
{
    let count = |n: usize| {
        if let Some(c) = counter {
            c.up.fetch_add(n as u64, Ordering::Relaxed);
        }
    };
    if !initial.is_empty() {
        if let Some(l) = lim {
            l.wait(initial.len()).await;
        }
        up.write_all(&initial).await?;
        count(initial.len());
    }
    let bad = || io::Error::new(io::ErrorKind::InvalidData, "ss2022 数据块认证失败");
    let mut len_buf = [0u8; 2 + TAG_LEN];
    let mut buf = Vec::new();
    loop {
        match c.read_exact(&mut len_buf).await {
            Ok(_) => {}
            Err(e) if e.kind() == io::ErrorKind::UnexpectedEof => break,
            Err(e) => return Err(e),
        }
        if !rc.open(&mut len_buf) {
            return Err(bad());
        }
        let len = usize::from(u16::from_be_bytes([len_buf[0], len_buf[1]]));
        buf.resize(len + TAG_LEN, 0);
        c.read_exact(&mut buf).await?;
        if !rc.open(&mut buf) {
            return Err(bad());
        }
        act.touch();
        if len == 0 {
            continue;
        }
        // 先收下再等：数据已在本机缓冲，拖着不读只会让对端重传
        if let Some(l) = lim {
            l.wait(len).await;
        }
        up.write_all(&buf[..len]).await?;
        count(len);
    }
    up.shutdown().await
}

/// 目标 → 客户端：读到的数据加密发回；目标半关时补发头（若还没发）并半关客户端。
async fn downlink<R, W>(
    mut up: R,
    mut c: W,
    mut w: ResponseWriter,
    counter: Option<&Counter>,
    act: &Activity,
    lim: Option<&Bucket>,
) -> io::Result<()>
where
    R: AsyncRead + Unpin,
    W: AsyncWrite + Unpin,
{
    let mut buf = vec![0u8; WRITE_CHUNK];
    let mut out = Vec::with_capacity(WRITE_CHUNK + 64 + 2 * TAG_LEN);
    loop {
        let n = up.read(&mut buf).await?;
        out.clear();
        if n == 0 {
            if !w.header_sent() {
                w.encode(&[], &mut out);
                c.write_all(&out).await?;
            }
            return c.shutdown().await;
        }
        act.touch();
        if let Some(l) = lim {
            l.wait(n).await;
        }
        w.encode(&buf[..n], &mut out);
        c.write_all(&out).await?;
        if let Some(cn) = counter {
            cn.down.fetch_add(n as u64, Ordering::Relaxed);
        }
    }
}

/// UoT：加解密泵经内存管道接到明文的 UoT 服务端；客户端关流或空闲超时即结束整个 UDP 会话。
async fn serve_uot(
    c: TcpStream,
    hs: Handshake,
    peer: SocketAddr,
    sh: &Shared,
    v2: bool,
    lim: Option<&Bucket>,
) {
    let act = Activity::new();
    let writer = ResponseWriter::new(&hs.user.upsk, hs.req_salt.clone());
    let (cr, cw) = c.into_split();
    let (plain_in, pump_in) = tokio::io::duplex(64 * 1024);
    let (plain_out, pump_out) = tokio::io::duplex(64 * 1024);
    let (pr, _) = tokio::io::split(plain_in);
    let (_, pw) = tokio::io::split(plain_out);
    let (_, pump_in_w) = tokio::io::split(pump_in);
    let (pump_out_r, _) = tokio::io::split(pump_out);
    // 流量与限速在 UoT 里按 UDP 载荷算，加解密泵不重复计
    let dec = uplink(cr, pump_in_w, hs.reader, hs.initial, None, &act, None);
    let enc = downlink(pump_out_r, cw, writer, None, &act, None);
    let env = uot::Env {
        counter: &hs.user.counter,
        limiter: lim,
        act: &act,
        gate: hs.user.caps.udp_gate(hs.user.id, peer),
    };
    let inner = uot::serve(pr, pw, v2, env);
    tokio::select! {
        r = dec => { let _ = r; }
        r = enc => { let _ = r; }
        r = inner => {
            if let Err(e) = r {
                sh.stats.report(Stage::Session, peer, &e);
            }
        }
        () = act.idle() => {}
    }
}

/// sing-mux：加解密泵经内存管道接到明文的复用会话；流量与限速在子流里算。
async fn serve_mux(c: TcpStream, hs: Handshake, ctx: singmux::Ctx) {
    let act = Activity::new();
    let writer = ResponseWriter::new(&hs.user.upsk, hs.req_salt.clone());
    let (cr, cw) = c.into_split();
    let (plain_in, pump_in) = tokio::io::duplex(64 * 1024);
    let (plain_out, pump_out) = tokio::io::duplex(64 * 1024);
    let (pr, _) = tokio::io::split(plain_in);
    let (_, pw) = tokio::io::split(plain_out);
    let (_, pump_in_w) = tokio::io::split(pump_in);
    let (pump_out_r, _) = tokio::io::split(pump_out);
    let dec = uplink(cr, pump_in_w, hs.reader, hs.initial, None, &act, None);
    let enc = downlink(pump_out_r, cw, writer, None, &act, None);
    let inner = singmux::serve(tokio::io::join(pr, pw), Vec::new(), ctx);
    tokio::select! {
        r = dec => { let _ = r; }
        r = enc => { let _ = r; }
        () = inner => {}
    }
}

async fn relay(
    c: TcpStream,
    up: crate::plane::Upstream,
    hs: Handshake,
    writer: ResponseWriter,
    limiter: Option<Arc<Bucket>>,
    kick: tokio::sync::watch::Receiver<bool>,
    closed: tokio::sync::watch::Receiver<bool>,
) {
    let act = Activity::new();
    let (cr, cw) = c.into_split();
    let (ur, uw) = up.into_split();
    let user = hs.user.clone();
    let lim = limiter.as_deref();
    let counter = Some(&*user.counter);
    let up_fut = uplink(cr, uw, hs.reader, hs.initial, counter, &act, lim);
    let down_fut = downlink(ur, cw, writer, counter, &act, lim);
    tokio::pin!(up_fut, down_fut);
    let (mut up_done, mut down_done) = (false, false);
    while !(up_done && down_done) {
        tokio::select! {
            r = &mut up_fut, if !up_done => {
                up_done = true;
                if r.is_err() { break; }
            }
            r = &mut down_fut, if !down_done => {
                down_done = true;
                if r.is_err() { break; }
            }
            () = wait_true(kick.clone()) => break,
            () = wait_true(closed.clone()) => break,
            () = act.idle() => break,
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::ss2022::parse_spec;
    use pdnd_node::User;
    use serde_json::json;

    const U1: &str = "11111111-1111-4111-8111-111111111111";
    const U2: &str = "22222222-2222-4222-8222-222222222222";

    fn shared() -> Shared {
        let raw = json!({"method":"2022-blake3-aes-128-gcm","password":"AAAAAAAAAAAAAAAAAAAAAA=="});
        let spec = parse_spec(raw.as_object().expect("对象")).expect("配置");
        let sh = Shared::new(spec, Arc::default(), Arc::default(), 0);
        sh.add_users(&[User {
            id: 1,
            uuid: U1.into(),
            ..User::default()
        }]);
        sh
    }

    /// 按客户端口径拼请求头：身份头用 eih_uuid，加密用 key_uuid 的用户密钥。
    fn request(sh: &Shared, eih_uuid: &str, key_uuid: &str, ts: i64) -> Vec<u8> {
        let kl = sh.spec.key_len;
        let mut salt = vec![0u8; kl];
        rand::rng().fill_bytes(&mut salt);
        let mut eih = crypto::user_hash(&crypto::user_psk(eih_uuid, kl));
        Block::new(&crypto::identity_key(&sh.spec.ipsk, &salt)).encrypt(&mut eih);
        let var = [1u8, 127, 0, 0, 1, 0, 80, 0, 1, 0];
        let mut fixed = vec![0u8];
        fixed.extend_from_slice(&u64::try_from(ts).expect("时间").to_be_bytes());
        fixed.extend_from_slice(&u16::try_from(var.len()).expect("长度").to_be_bytes());
        let mut out = salt;
        out.extend_from_slice(&eih);
        let mut w = StreamCipher::new(&crypto::session_key(
            &crypto::user_psk(key_uuid, kl),
            &out[..kl],
        ));
        w.seal_into(&fixed, &mut out);
        w.seal_into(&var, &mut out);
        out
    }

    /// 握手失败的文案；认证类失败都要走排空并归 auth。
    async fn reason(sh: &Shared, req: &[u8]) -> Option<String> {
        match handshake(&mut &req[..], sh).await {
            Ok(_) => None,
            Err(HsErr::Drain(e)) => {
                assert_eq!(connerr::classify(Stage::Session, &e), Category::Auth, "{e}");
                Some(e.to_string())
            }
            Err(HsErr::Io(e)) => panic!("不该是读错误：{e}"),
        }
    }

    #[tokio::test]
    async fn auth_fail_reasons() {
        let sh = shared();
        let now = now_unix();
        let ok = request(&sh, U1, U1, now);
        assert!(reason(&sh, &ok).await.is_none());
        assert_eq!(
            reason(&sh, &ok).await.as_deref(),
            Some("shadowsocks 2022 salt replayed")
        );
        assert_eq!(
            reason(&sh, &request(&sh, U2, U2, now)).await.as_deref(),
            Some("shadowsocks 2022 user authentication failed")
        );
        assert_eq!(
            reason(&sh, &request(&sh, U1, U2, now)).await.as_deref(),
            Some(HEADER_FAILED)
        );
        assert_eq!(
            reason(&sh, &request(&sh, U1, U1, now - 100))
                .await
                .as_deref(),
            Some("shadowsocks 2022 timestamp outside 30 seconds")
        );
        assert_eq!(sh.user_count(), 1);
    }

    /// 地址不合法给 Go `parseSSAddrOpt` 同款文案。
    #[test]
    fn dest_error_texts() {
        let text = |b: &[u8]| crate::ssaead::dest_error(b).to_string();
        assert_eq!(text(&[]), "unexpected EOF");
        assert_eq!(text(&[9, 0, 0]), "shadowsocks address type unsupported");
        assert_eq!(text(&[3, 0, 0, 80]), "shadowsocks domain length invalid");
        assert_eq!(text(&[3, 5, b'a']), "shadowsocks domain length invalid");
        assert_eq!(text(&[1, 127, 0, 0, 1]), "unexpected EOF");
        assert_eq!(
            text(&[1, 127, 0, 0, 1, 0, 0]),
            "shadowsocks destination port invalid"
        );
        assert_eq!(
            text(&[3, 2, 0xff, 0xfe, 0, 80]),
            "shadowsocks domain invalid"
        );
    }
}
