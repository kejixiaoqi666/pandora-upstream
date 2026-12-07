//! 经典 Shadowsocks AEAD TCP：`salt | 长度块 | 首块(地址 + 数据)`，之后按块转发。
//! 认证失败、salt 重放、首块解不开、读头超时：排空到对端关（上限 120 秒），不给探测者特征。

use std::io;
use std::net::SocketAddr;
use std::sync::Arc;
use std::sync::atomic::Ordering;
use std::time::Duration;

use rand::RngCore;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::net::TcpListener;

use super::crypto::{StreamCipher, TAG_LEN};
use super::{Shared, UserEntry};
use crate::Current;
use crate::connerr::{self, Category, Stage};
use crate::idle::Activity;
use crate::limit::Bucket;
use crate::replay::shared_ss_tcp_salts;
use crate::singmux;
use crate::stats::{Counter, Stats};
use crate::target::Target;
use crate::uot;
use crate::wait_true;

/// 读请求头的截止（同 Go `requestHeaderTimeout`）。
const HEADER_TIMEOUT: Duration = Duration::from_secs(10);
const DRAIN_TIMEOUT: Duration = Duration::from_secs(120);
/// 分块负载上限 0x3FFF（SIP004），读写共用。
pub(crate) const CHUNK: usize = 0x3FFF;

/// 握手失败（错误文案同 Go，经连接失败观测链上报）。
enum HsErr {
    /// 认证不过、重放、首块解不开、地址不合法：上报后排空到对端关，不给探测者特征。
    Drain(io::Error),
    /// 读写本身出错：上报后直接收尾（排空也读不到东西）。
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

struct Handshake {
    user: Arc<UserEntry>,
    target: Target,
    initial: Vec<u8>,
    reader: StreamCipher,
}

pub(crate) async fn serve(listener: TcpListener, current: Current<Shared>) {
    loop {
        match listener.accept().await {
            Ok((c, peer)) => {
                let sh = current.read().unwrap_or_else(|e| e.into_inner()).clone();
                if crate::defense::deny_by_rules(&sh.stats, peer) {
                    continue;
                }
                let _ = c.set_nodelay(true);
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
                tracing::debug!(err = %e, "shadowsocks accept 失败");
                tokio::time::sleep(Duration::from_millis(50)).await;
            }
        }
    }
}

async fn handshake<R: AsyncRead + Unpin>(
    c: &mut R,
    sh: &Shared,
    peer: SocketAddr,
) -> Result<Handshake, HsErr> {
    let m = sh.spec.method;
    let sl = m.salt_len();
    let mut head = vec![0u8; sl + 2 + TAG_LEN];
    connerr::read_full(c, &mut head).await?;
    let (salt, enc_len) = head.split_at(sl);
    let mut len = 0usize;
    let (user, aead) = sh
        .find_user(salt, peer.ip(), &[], |a| {
            let mut b = [0u8; 2 + TAG_LEN];
            b.copy_from_slice(enc_len);
            if !a.open(0, &mut b) {
                return false;
            }
            len = usize::from(u16::from_be_bytes([b[0], b[1]]));
            len > 0 && len <= CHUNK
        })
        .ok_or_else(|| auth("shadowsocks user authentication failed"))?;
    // 抓到的合法首包原样重发，salt 必然相同；只记认证通过的，乱发的字节填不满表
    if !shared_ss_tcp_salts().check(salt) {
        // 重放信号（Go MarkReplay）D5 再分出来，现在按认证失败报
        return Err(HsErr::Drain(crate::defense::replayed(
            "shadowsocks salt replayed",
        )));
    }
    let mut first = vec![0u8; len + TAG_LEN];
    connerr::read_full(c, &mut first).await?;
    if !aead.open(1, &mut first) {
        return Err(HsErr::Drain(io::Error::other(m.open_error())));
    }
    let dest_err = || HsErr::Drain(super::dest_error(&first[..len]));
    let (target, n) = Target::parse(&first[..len]).ok_or_else(dest_err)?;
    // 端口 0 只放行 UoT 魔术地址（sing / mihomo 的 UoT 客户端写 0）
    if target.port() == 0 && uot::magic(&target).is_none() {
        return Err(dest_err());
    }
    Ok(Handshake {
        user,
        target,
        initial: first[n..len].to_vec(),
        reader: StreamCipher::new(aead, 2),
    })
}

async fn drain<S: AsyncRead + Unpin>(c: &mut S) {
    let mut sink = tokio::io::sink();
    let _ = tokio::time::timeout(DRAIN_TIMEOUT, tokio::io::copy(c, &mut sink)).await;
}

/// 处理一条已接上的流（裸 TCP，或 shadowtls 剥掉外层后的内层流）。
pub(crate) async fn handle<S>(mut c: S, peer: SocketAddr, sh: Arc<Shared>)
where
    S: AsyncRead + AsyncWrite + Unpin + Send,
{
    let closed = sh.closed.subscribe();
    if *closed.borrow() {
        return;
    }
    let hs = match tokio::time::timeout(HEADER_TIMEOUT, handshake(&mut c, &sh, peer)).await {
        Ok(Ok(h)) => h,
        Ok(Err(HsErr::Io(e))) => return sh.stats.report(Stage::Session, peer, &e),
        Ok(Err(HsErr::Drain(e))) => {
            tracing::debug!(%peer, err = %e, users = sh.user_count(), "shadowsocks 认证失败，排空连接");
            sh.stats.report(Stage::Session, peer, &e);
            return drain(&mut c).await;
        }
        Err(_) => {
            let e = connerr::timed_out("shadowsocks 读请求头超时");
            sh.stats.report(Stage::Session, peer, &e);
            return drain(&mut c).await;
        }
    };
    let m = sh.spec.method;
    let mut resp_salt = vec![0u8; m.salt_len()];
    rand::rng().fill_bytes(&mut resp_salt);
    let writer = StreamCipher::new(m.aead(&m.subkey(&hs.user.master, &resp_salt)), 0);
    if let Err(e) = c.write_all(&resp_salt).await {
        return sh.stats.report(Stage::Session, peer, &e);
    }
    let kick = hs.user.kick.subscribe();
    let Some(_online) = sh
        .stats
        .enter(hs.user.id, peer.ip(), hs.user.caps.device_limit())
    else {
        let e = connerr::device_limit("shadowsocks");
        return sh.stats.report(Stage::Session, peer, &e);
    };
    let limiter = sh.limiter(&hs.user);
    if singmux::is_dest(&hs.target) {
        // 复用会话本身不占连接数名额、不按空闲断，里面每条子流各算各的
        let ctx = singmux::Ctx {
            user: hs.user.clone(),
            limiter,
            kick,
            closed,
            peer,
            proto: "shadowsocks",
            stats: sh.stats.clone(),
        };
        return serve_mux(c, hs, writer, ctx).await;
    }
    let Some(_conn) = hs.user.caps.conn_permit(hs.user.id) else {
        return sh
            .stats
            .report(Stage::Session, peer, &connerr::conn_limit());
    };
    let act = Activity::new();
    let user = hs.user.clone();
    let fut = async {
        if let Some(v2) = uot::magic(&hs.target) {
            serve_uot(
                c,
                (hs, peer, &sh.stats),
                writer,
                v2,
                limiter.as_deref(),
                &act,
            )
            .await;
        } else {
            relay(c, (hs, peer, &sh.stats), writer, limiter.as_deref(), &act).await;
        }
    };
    tokio::select! {
        () = fut => {}
        () = wait_true(kick) => {}
        () = wait_true(closed) => {}
        () = act.idle() => {}
    }
    drop(user);
}

/// 客户端 → 目标：逐块解密写出（长度 0 的空块验过标签跳过）；客户端关时半关对端。
/// `counter` 为 None 时不计（UoT 只计 UDP 负载）。
async fn uplink<R, W>(
    mut c: R,
    mut out: W,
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
        if let (Some(l), Some(_)) = (lim, counter) {
            l.wait(initial.len()).await;
        }
        out.write_all(&initial).await?;
        count(initial.len());
    }
    let bad = || io::Error::new(io::ErrorKind::InvalidData, "shadowsocks 数据块认证失败");
    let mut len_buf = [0u8; 2 + TAG_LEN];
    let mut buf = vec![0u8; CHUNK + TAG_LEN];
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
        if len > CHUNK {
            return Err(bad());
        }
        let chunk = &mut buf[..len + TAG_LEN];
        c.read_exact(chunk).await?;
        if !rc.open(chunk) {
            return Err(bad());
        }
        act.touch();
        if len == 0 {
            continue;
        }
        if let (Some(l), Some(_)) = (lim, counter) {
            l.wait(len).await;
        }
        out.write_all(&chunk[..len]).await?;
        count(len);
    }
    out.shutdown().await
}

/// 目标 → 客户端：读到的数据按 ≤0x3FFF 分块加密发回；目标半关时半关客户端。
async fn downlink<R, W>(
    mut up: R,
    mut c: W,
    mut wc: StreamCipher,
    counter: Option<&Counter>,
    act: &Activity,
    lim: Option<&Bucket>,
) -> io::Result<()>
where
    R: AsyncRead + Unpin,
    W: AsyncWrite + Unpin,
{
    let mut buf = vec![0u8; CHUNK];
    let mut out = Vec::with_capacity(CHUNK + 2 + 2 * TAG_LEN);
    loop {
        let n = up.read(&mut buf).await?;
        if n == 0 {
            return c.shutdown().await;
        }
        act.touch();
        if let (Some(l), Some(_)) = (lim, counter) {
            l.wait(n).await;
        }
        out.clear();
        wc.seal_into(&u16::try_from(n).expect("≤0x3FFF").to_be_bytes(), &mut out);
        wc.seal_into(&buf[..n], &mut out);
        c.write_all(&out).await?;
        if let Some(cn) = counter {
            cn.down.fetch_add(n as u64, Ordering::Relaxed);
        }
    }
}

async fn relay<S: AsyncRead + AsyncWrite + Unpin>(
    c: S,
    (hs, peer, stats): (Handshake, SocketAddr, &Stats),
    writer: StreamCipher,
    lim: Option<&Bucket>,
    act: &Activity,
) {
    let up = match hs.user.caps.dial_tcp(hs.user.id, peer, &hs.target).await {
        Ok(s) => s,
        Err(e) => {
            tracing::debug!(target = ?hs.target, err = %e, "shadowsocks 连不上目标");
            return stats.report(Stage::Session, peer, &e);
        }
    };
    let (cr, cw) = tokio::io::split(c);
    let (ur, uw) = up.into_split();
    let counter = &hs.user.counter;
    let up_fut = uplink(cr, uw, hs.reader, hs.initial, Some(counter), act, lim);
    let down_fut = downlink(ur, cw, writer, Some(counter), act, lim);
    two_way(up_fut, down_fut).await;
}

/// 两个方向都正常结束才算完；任一出错立即结束。
async fn two_way(
    up: impl std::future::Future<Output = io::Result<()>>,
    down: impl std::future::Future<Output = io::Result<()>>,
) {
    tokio::pin!(up, down);
    let (mut up_done, mut down_done) = (false, false);
    while !(up_done && down_done) {
        tokio::select! {
            r = &mut up, if !up_done => {
                up_done = true;
                if r.is_err() { break; }
            }
            r = &mut down, if !down_done => {
                down_done = true;
                if r.is_err() { break; }
            }
        }
    }
}

/// UoT：加解密泵经内存管道接到明文的 UoT 服务端；客户端关流即结束整个 UDP 会话。
async fn serve_uot<S: AsyncRead + AsyncWrite + Unpin>(
    c: S,
    (hs, peer, stats): (Handshake, SocketAddr, &Stats),
    writer: StreamCipher,
    v2: bool,
    lim: Option<&Bucket>,
    act: &Activity,
) {
    let (cr, cw) = tokio::io::split(c);
    let (plain_in, pump_in) = tokio::io::duplex(64 * 1024);
    let (plain_out, pump_out) = tokio::io::duplex(64 * 1024);
    let (pr, _) = tokio::io::split(plain_in);
    let (_, pw) = tokio::io::split(plain_out);
    let (_, pump_in_w) = tokio::io::split(pump_in);
    let (pump_out_r, _) = tokio::io::split(pump_out);
    let dec = uplink(cr, pump_in_w, hs.reader, hs.initial, None, act, None);
    let enc = downlink(pump_out_r, cw, writer, None, act, None);
    let env = uot::Env {
        counter: &hs.user.counter,
        limiter: lim,
        act,
        gate: hs.user.caps.udp_gate(hs.user.id, peer),
    };
    let inner = uot::serve(pr, pw, v2, env);
    tokio::select! {
        r = dec => { let _ = r; }
        r = enc => { let _ = r; }
        r = inner => {
            if let Err(e) = r {
                stats.report(Stage::Session, peer, &e);
            }
        }
    }
}

/// sing-mux：加解密泵经内存管道接到明文的复用会话；流量与限速在子流里算。
async fn serve_mux<S: AsyncRead + AsyncWrite + Unpin>(
    c: S,
    hs: Handshake,
    writer: StreamCipher,
    ctx: singmux::Ctx,
) {
    let act = Activity::new();
    let (cr, cw) = tokio::io::split(c);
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

#[cfg(test)]
pub(crate) mod client {
    //! 测试用客户端编码。
    use super::*;
    use crate::ssaead::Method;

    /// 请求：`salt | 长度块 | 首块`，返回密文与之后续写用的加密器、主密钥。
    pub(crate) fn request(m: Method, pw: &str, first: &[u8]) -> (Vec<u8>, StreamCipher) {
        let mut salt = vec![0u8; m.salt_len()];
        rand::rng().fill_bytes(&mut salt);
        let mut w = StreamCipher::new(m.aead(&m.subkey(&m.master_key(pw), &salt)), 0);
        let mut out = salt;
        w.seal_into(&u16::try_from(first.len()).unwrap().to_be_bytes(), &mut out);
        w.seal_into(first, &mut out);
        (out, w)
    }

    /// 响应解码器：先吃 salt，再逐块解。
    pub(crate) struct Reader {
        m: Method,
        master: Vec<u8>,
        rc: Option<StreamCipher>,
        buf: Vec<u8>,
    }

    impl Reader {
        pub(crate) fn new(m: Method, pw: &str) -> Self {
            Self {
                m,
                master: m.master_key(pw),
                rc: None,
                buf: Vec::new(),
            }
        }

        pub(crate) fn feed(&mut self, data: &[u8]) -> Vec<u8> {
            self.buf.extend_from_slice(data);
            let mut out = Vec::new();
            if self.rc.is_none() {
                let sl = self.m.salt_len();
                if self.buf.len() < sl {
                    return out;
                }
                let salt: Vec<u8> = self.buf.drain(..sl).collect();
                self.rc = Some(StreamCipher::new(
                    self.m.aead(&self.m.subkey(&self.master, &salt)),
                    0,
                ));
            }
            let rc = self.rc.as_mut().unwrap();
            loop {
                if self.buf.len() < 2 + TAG_LEN {
                    return out;
                }
                // 测试里总是读够整块再喂，长度块解开即推进计数
                let mut lb = [0u8; 2 + TAG_LEN];
                lb.copy_from_slice(&self.buf[..2 + TAG_LEN]);
                assert!(rc.open(&mut lb), "长度块解不开");
                let len = usize::from(u16::from_be_bytes([lb[0], lb[1]]));
                assert!(
                    self.buf.len() >= 2 + TAG_LEN + len + TAG_LEN,
                    "测试要一次喂完整块"
                );
                self.buf.drain(..2 + TAG_LEN);
                let mut body: Vec<u8> = self.buf.drain(..len + TAG_LEN).collect();
                assert!(rc.open(&mut body), "数据块解不开");
                out.extend_from_slice(&body[..len]);
            }
        }
    }
}
