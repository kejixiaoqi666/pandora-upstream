//! fless 出站（Go 版 `outbound/fless*.go` 与 `flesswire/client.go`）：经 fless 节点转发 TCP 与 UDP。
//!
//! 每条底层连接：TCP 443 →（可选：ClientHello 分两次写，前 64 字节单独一次）→ REALITY（TLS 1.3 / X25519）
//! → 承载外壳（direct / ftps / webdav，缺省 ftps）→ AnyTLS 会话（见 [`super::anytlsc`]）。每条子流先发目标
//! SOCKS 地址，等服务端 `[1, 0]` 确认（15 秒内，含建连），之后数据按 `crate::streamframe` 分帧、两个方向各自 FIN。
//! UDP 走 UoT v2（一条子流多目标），单个数据报不超过 4096 字节。
//!
//! 配置键同 Go，严格校验（任意层的 null、多余的键、类型不对整表拒绝，错误文案照抄 Go）：`server`、
//! `server_port`（必须 443）、`password`、`server_name`、`public_key`（32 字节 base64url）、`short_id`、
//! `carrier`、`fragment`、`wire_version`（必须 1）、`topology`、`scope`、`user_id`、`downlink`。
//! 报错只给类别，不带节点地址与凭据。
//!
//! 非对称拓扑（上行、下行分走两条路径）配置照 Go 校验，但拨号还没接（Go 端 3000 行的方向票据与续传），
//! 这种出站建得起来、拨号一律失败，组里会换下一个成员，不影响同一份分流里的其他出站。

use std::io;
use std::net::{IpAddr, SocketAddr};
use std::pin::Pin;
use std::sync::Arc;
use std::task::{Context, Poll};
use std::time::Duration;

use base64::Engine;
use serde_json::Value;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt, DuplexStream, ReadBuf};
use tokio::net::TcpStream;
use tokio::sync::mpsc;

use super::anytlsc::{Dial, Ev, Pool, Session};
use super::{Raw, Upstream};
use crate::fless::carrier::{self, Carrier};
use crate::outbound::Direct;
use crate::streamframe::{self, ACCEPTED, Decoder};
use crate::target::Target;
use crate::uot;

/// 建连 + 开子流 + 等目标确认的总时限（同 Go `openStream` 的 15 秒）。
const OPEN_TIMEOUT: Duration = Duration::from_secs(15);
/// 本进程内管道的缓冲。
const PIPE: usize = 64 * 1024;
/// UoT 单个数据报上限（同 Go `streamframe.MaxDatagram`）。
const MAX_DATAGRAM: usize = 4096;
/// UDP 收发队列。
const UDP_QUEUE: usize = 256;

const ERR_CONNECT: &str = "fless 上游连接或认证失败";
const ERR_ASYM: &str = "fless 非对称拓扑出站暂未支持";

const KEYS: &[&str] = &[
    "server",
    "server_port",
    "password",
    "server_name",
    "public_key",
    "short_id",
    "carrier",
    "fragment",
    "wire_version",
    "topology",
    "scope",
    "user_id",
    "downlink",
];
const ENDPOINT_KEYS: &[&str] = &[
    "server",
    "server_port",
    "server_name",
    "public_key",
    "short_id",
    "carrier",
    "fragment",
];

fn bad() -> String {
    "fless 配置字段或类型不合法".into()
}

/// 任意层有 null 就拒绝（同 Go `jsoncheck.ObjectNoNull`）。
fn has_null(v: &Value) -> bool {
    match v {
        Value::Null => true,
        Value::Array(a) => a.iter().any(has_null),
        Value::Object(o) => o.values().any(has_null),
        _ => false,
    }
}

// 按 Go encoding/json 解到具体类型的口径：类型不对报错，整数字段不收小数。
fn string(m: &Raw, k: &str) -> Result<String, String> {
    match m.get(k) {
        None => Ok(String::new()),
        Some(Value::String(s)) => Ok(s.clone()),
        Some(_) => Err(bad()),
    }
}

fn integer(m: &Raw, k: &str) -> Result<i64, String> {
    match m.get(k) {
        None => Ok(0),
        Some(Value::Number(n)) => n.as_i64().ok_or_else(bad),
        Some(_) => Err(bad()),
    }
}

/// 一条路径的全部安全参数。
#[derive(Debug, Clone)]
struct Endpoint {
    server: Target,
    server_name: String,
    public_key: [u8; 32],
    short_id: Vec<u8>,
    carrier: Carrier,
    fragment: bool,
    /// 上游拨号（配了 send_through 时绑源 IP，同 Go `upstreamDialer`）
    via: Direct,
    /// 测试专用：不过 REALITY（对面是 fless 入站的明文测试入口）
    #[cfg(test)]
    plain: bool,
}

/// 一层配置里的字段（键与类型已按 Go 严格解码的口径查过）。
#[derive(Default)]
struct Fields {
    server: String,
    port: u16,
    password: String,
    server_name: String,
    public_key: String,
    short_id: String,
    carrier: String,
    fragment: bool,
    version: i64,
}

/// 严格解码一层：多余的键、类型不对都是「字段或类型不合法」。
fn fields(m: &Raw, keys: &[&str]) -> Result<Fields, String> {
    if m.keys().any(|k| !keys.contains(&k.as_str())) {
        return Err(bad());
    }
    let fragment = match m.get("fragment") {
        None => false,
        Some(Value::Bool(b)) => *b,
        Some(_) => return Err(bad()),
    };
    Ok(Fields {
        server: string(m, "server")?,
        port: u16::try_from(integer(m, "server_port")?).map_err(|_| bad())?,
        password: string(m, "password")?,
        server_name: string(m, "server_name")?,
        public_key: string(m, "public_key")?,
        short_id: string(m, "short_id")?,
        carrier: string(m, "carrier")?,
        fragment,
        version: integer(m, "wire_version")?,
    })
}

/// 取值校验（同 Go `parseFlessConfig` 里解码之后、拓扑之前的那几条）。
fn check(f: &Fields, plain: bool) -> Result<Endpoint, String> {
    let bad_chars = [' ', '/', '\\', '\t', '\r', '\n'];
    if f.server.is_empty()
        || f.server.contains(bad_chars)
        || (f.port != 443 && !plain)
        || f.password.is_empty()
        || f.version != 1
    {
        return Err("fless 需要有效服务器、443 端口、凭据与 wire_version=1".into());
    }
    if f.server_name.is_empty() || f.server_name.contains(bad_chars) {
        return Err("fless 需要有效 server_name".into());
    }
    let carrier = Carrier::parse(&f.carrier).ok_or("fless 承载不支持")?;
    let public_key = base64::engine::general_purpose::URL_SAFE_NO_PAD
        .decode(&f.public_key)
        .ok()
        .and_then(|k| <[u8; 32]>::try_from(k).ok())
        .filter(|k| k != &[0u8; 32])
        .ok_or("fless public_key 需要 32 字节 base64url 公钥")?;
    let short_id = hex(&f.short_id)
        .filter(|b| b.len() <= 8)
        .ok_or("fless short_id 需要不超过 16 位的偶数位十六进制")?;
    let host = f.server.trim_start_matches('[').trim_end_matches(']');
    let server = match host.parse::<IpAddr>() {
        Ok(ip) => Target::Ip(SocketAddr::new(ip, f.port)),
        Err(_) => Target::Domain(host.to_owned(), f.port),
    };
    Ok(Endpoint {
        server,
        server_name: f.server_name.clone(),
        public_key,
        short_id,
        carrier,
        fragment: f.fragment,
        via: Direct::default(),
        #[cfg(test)]
        plain,
    })
}

/// 偶数位十六进制（大小写都收）→ 字节。
fn hex(s: &str) -> Option<Vec<u8>> {
    if s.len() % 2 != 0 {
        return None;
    }
    (0..s.len())
        .step_by(2)
        .map(|i| u8::from_str_radix(s.get(i..i + 2)?, 16).ok())
        .collect()
}

/// 解析好的配置：主路径、口令，非对称时还有下行路径。
struct Parsed {
    up: Endpoint,
    password: String,
    down: Option<Endpoint>,
}

/// 同 Go `parseFlessConfig`：空值 → fragment 类型 → 严格解码（含下行对象）→ 取值 → 拓扑。
fn parse_config(m: &Raw, plain: bool) -> Result<Parsed, String> {
    if has_null(&Value::Object(m.clone())) {
        return Err("配置不接受空值".into());
    }
    if m.get("fragment").is_some_and(|v| !v.is_boolean()) {
        return Err("fless fragment必须为布尔值".into());
    }
    let down = match m.get("downlink") {
        None => None,
        Some(Value::Object(o)) => {
            if o.get("fragment").is_some_and(|v| !v.is_boolean()) {
                return Err("fless下行fragment必须为布尔值".into());
            }
            Some(o)
        }
        Some(_) => return Err(bad()),
    };
    let top = fields(m, KEYS)?;
    let down = down.map(|d| fields(d, ENDPOINT_KEYS)).transpose()?;
    let topo = string(m, "topology")?;
    let scope = string(m, "scope")?;
    let user = integer(m, "user_id")?;
    let up = check(&top, plain)?;
    if topo.is_empty() || topo == "standard" {
        if !scope.is_empty() || user != 0 || down.is_some() {
            return Err("fless standard 不接受非对称参数".into());
        }
        return Ok(Parsed {
            up,
            password: top.password,
            down: None,
        });
    }
    let Some(mut down) = down.filter(|_| topo == "asymmetric" && user > 0) else {
        return Err("fless 非对称配置不完整".into());
    };
    let s = hex(&scope)
        .filter(|b| b.len() == 16)
        .ok_or("fless scope需要32位十六进制")?;
    if s.iter().all(|b| *b == 0) {
        return Err("fless scope不能全零".into());
    }
    // 下行沿用口令与 wire_version，其余安全参数必须自己写全
    down.password.clone_from(&top.password);
    down.version = 1;
    let down = check(&down, plain)?;
    Ok(Parsed {
        up,
        password: top.password,
        down: Some(down),
    })
}

/// 首个 TLS 记录（ClientHello）拆成两次写：前 64 字节单独一次（同 Go `flessFragmentConn`）。
struct Frag<S> {
    s: S,
    first: bool,
}

impl<S: AsyncRead + Unpin> AsyncRead for Frag<S> {
    fn poll_read(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        Pin::new(&mut self.s).poll_read(cx, buf)
    }
}

/// 首写必须正好是一个完整的 ClientHello 记录。
fn client_hello(b: &[u8]) -> bool {
    b.len() > 64
        && b[0] == 22
        && b[1] == 3
        && (b[2] == 1 || b[2] == 3)
        && b[5] == 1
        && usize::from(u16::from_be_bytes([b[3], b[4]])) + 5 == b.len()
}

impl<S: AsyncWrite + Unpin> AsyncWrite for Frag<S> {
    fn poll_write(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        b: &[u8],
    ) -> Poll<io::Result<usize>> {
        if !self.first {
            return Pin::new(&mut self.s).poll_write(cx, b);
        }
        if !client_hello(b) {
            return Poll::Ready(Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "fless 分片：首写不是完整的 ClientHello",
            )));
        }
        // 只交出前 64 字节；调用方的写循环随后单独写剩下的
        let r = Pin::new(&mut self.s).poll_write(cx, &b[..64]);
        if matches!(r, Poll::Ready(Ok(_))) {
            self.first = false;
        }
        r
    }

    fn poll_flush(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        Pin::new(&mut self.s).poll_flush(cx)
    }

    fn poll_shutdown(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        Pin::new(&mut self.s).poll_shutdown(cx)
    }
}

impl<S: Unpin> pdnd_reality::AsyncPing for Frag<S> {
    fn supports_ping(&self) -> bool {
        false
    }

    fn poll_write_ping(self: Pin<&mut Self>, _: &mut Context<'_>) -> Poll<io::Result<bool>> {
        Poll::Ready(Ok(false))
    }
}

impl<S: AsyncRead + AsyncWrite + Unpin + Send + Sync> pdnd_reality::AsyncStream for Frag<S> {}

impl Endpoint {
    /// 拨一条底层连接：TCP → REALITY → 外壳。
    async fn connect(&self) -> io::Result<super::anytlsc::Dialed> {
        let tcp: TcpStream = self.via.dial(&self.server, false).await?;
        let local = tcp.local_addr()?;
        let io = Frag {
            s: tcp,
            first: self.fragment,
        };
        #[cfg(test)]
        if self.plain {
            let mut io = io;
            let pending = carrier::connect(&mut io, self.carrier).await?;
            return Ok((Box::new(io), pending, local));
        }
        let mut tls =
            pdnd_reality::reality_connect(io, self.public_key, &self.short_id, &self.server_name)
                .await?;
        let pending = carrier::connect(&mut tls, self.carrier).await?;
        Ok((Box::new(tls), pending, local))
    }
}

pub(super) struct FlessOut {
    /// 非对称拓扑还没接：None
    pool: Option<Arc<Pool>>,
}

impl FlessOut {
    pub(super) fn parse(m: &Raw, via: Direct) -> Result<Arc<Self>, String> {
        #[cfg(test)]
        let (m, plain) = {
            let mut m = m.clone();
            let plain = m.remove("test_plain") == Some(Value::Bool(true));
            (m, plain)
        };
        #[cfg(test)]
        let m = &m;
        #[cfg(not(test))]
        let plain = false;
        let Parsed {
            mut up,
            password,
            down,
        } = parse_config(m, plain)?;
        if down.is_some() {
            return Ok(Arc::new(Self { pool: None }));
        }
        up.via = via;
        let ep = Arc::new(up);
        let dial: Dial = Box::new(move || {
            let ep = ep.clone();
            Box::pin(async move { ep.connect().await })
        });
        Ok(Arc::new(Self {
            pool: Some(Pool::new(&password, dial)),
        }))
    }

    #[cfg(test)]
    pub(super) fn pool(&self) -> &Arc<Pool> {
        self.pool.as_ref().unwrap()
    }

    /// 打开一条确认过的子流，返回会话、子流号、收包队列与确认后多收到的字节。
    async fn open(&self, dest: &Target) -> io::Result<Stream> {
        let pool = self
            .pool
            .as_ref()
            .ok_or_else(|| io::Error::new(io::ErrorKind::Unsupported, ERR_ASYM))?;
        if dest.port() == 0 && uot::magic(dest).is_none() {
            return Err(refused());
        }
        let mut addr = Vec::new();
        write_target(dest, &mut addr)?;
        let s = pool.session().await?;
        let (sid, mut rx) = s.open(&addr).await?;
        let mut got = Vec::new();
        while got.len() < 2 {
            match rx.recv().await {
                Some(Ev::Data(d)) => got.extend_from_slice(&d),
                Some(Ev::Refused) | None => break,
            }
        }
        if got.get(..2) != Some(&ACCEPTED[..]) {
            s.close_stream(sid).await;
            pool.put_back(s);
            return Err(refused());
        }
        Ok(Stream {
            pool: pool.clone(),
            s,
            sid,
            rx,
            rest: got.split_off(2),
        })
    }

    async fn open_within(&self, dest: &Target) -> io::Result<Stream> {
        let r = tokio::time::timeout(OPEN_TIMEOUT, self.open(dest))
            .await
            .unwrap_or_else(|_| Err(io::Error::new(io::ErrorKind::TimedOut, "超时")));
        r.map_err(|e| {
            if e.to_string() == ERR_ASYM {
                return e;
            }
            tracing::debug!(err = %e, "fless 出站开子流失败");
            io::Error::new(e.kind(), ERR_CONNECT)
        })
    }

    pub(super) async fn dial_tcp(&self, dest: &Target) -> io::Result<Upstream> {
        let st = self.open_within(dest).await?;
        let local = st.s.local;
        let (up_w, up_r) = tokio::io::duplex(PIPE);
        let (down_w, down_r) = tokio::io::duplex(PIPE);
        tokio::spawn(st.bridge(up_r, down_w));
        Ok(Upstream::Pipe {
            rd: down_r,
            wr: up_w,
            local,
        })
    }

    /// UDP：一条 UoT v2 子流，多目标（请求头里的目标是 0.0.0.0:0）。
    pub(super) async fn listen_udp(&self) -> io::Result<FlessUdp> {
        let Upstream::Pipe { rd, mut wr, .. } = self
            .dial_tcp(&Target::Domain(uot::MAGIC_V2.into(), 0))
            .await?
        else {
            unreachable!("fless 子流总是管道")
        };
        // isConnect=0 + SOCKS 地址 0.0.0.0:0
        wr.write_all(&[0, 1, 0, 0, 0, 0, 0, 0]).await?;
        let (tx, mut out_rx) = mpsc::channel::<Vec<u8>>(UDP_QUEUE);
        let (in_tx, rx) = mpsc::channel(UDP_QUEUE);
        let w = tokio::spawn(async move {
            while let Some(p) = out_rx.recv().await {
                if wr.write_all(&p).await.is_err() {
                    return;
                }
            }
        });
        let r = tokio::spawn(udp_reader(rd, in_tx));
        Ok(FlessUdp {
            tx,
            rx: tokio::sync::Mutex::new(rx),
            tasks: [w.abort_handle(), r.abort_handle()],
        })
    }
}

fn refused() -> io::Error {
    io::Error::new(io::ErrorKind::ConnectionRefused, "目标连接未确认")
}

/// 目标写成 SOCKS 地址。
fn write_target(t: &Target, out: &mut Vec<u8>) -> io::Result<()> {
    match t {
        Target::Ip(a) => Target::write_addr(*a, out),
        Target::Domain(h, p) => {
            let len = u8::try_from(h.len())
                .map_err(|_| io::Error::new(io::ErrorKind::InvalidInput, "目标域名太长"))?;
            out.push(3);
            out.push(len);
            out.extend_from_slice(h.as_bytes());
            out.extend_from_slice(&p.to_be_bytes());
        }
    }
    Ok(())
}

/// 一条确认过的子流。
struct Stream {
    pool: Arc<Pool>,
    s: Arc<Session>,
    sid: u32,
    rx: mpsc::Receiver<Ev>,
    rest: Vec<u8>,
}

fn invalid() -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, "fless 子流帧不合法")
}

impl Stream {
    /// 管道两头与子流之间搬数据：上行分帧、读完发 FIN；下行解帧，对方 FIN 后关下行管道。
    /// 两个方向都结束（或任一出错）后发 AnyTLS FIN，会话还好就回池。
    async fn bridge(mut self, mut up_r: DuplexStream, mut down_w: DuplexStream) {
        let (s, sid) = (self.s.clone(), self.sid);
        let up = async {
            let mut buf = vec![0u8; streamframe::MAX_PAYLOAD];
            let mut out = Vec::with_capacity(streamframe::MAX_PAYLOAD + 3);
            loop {
                let n = up_r.read(&mut buf).await?;
                if n == 0 {
                    return s.send(sid, &streamframe::FIN).await;
                }
                out.clear();
                streamframe::encode(&buf[..n], &mut out);
                s.send(sid, &out).await?;
            }
        };
        let rx = &mut self.rx;
        let rest = std::mem::take(&mut self.rest);
        let down = async {
            let mut dec = Decoder::default();
            let mut out = Vec::new();
            dec.feed(&rest, &mut out).map_err(|_| invalid())?;
            down_w.write_all(&out).await?;
            while !dec.finished() {
                let Some(Ev::Data(d)) = rx.recv().await else {
                    return Err(io::Error::new(
                        io::ErrorKind::UnexpectedEof,
                        "fless 子流在 FIN 之前结束",
                    ));
                };
                out.clear();
                dec.feed(&d, &mut out).map_err(|_| invalid())?;
                down_w.write_all(&out).await?;
            }
            down_w.shutdown().await
        };
        if let Err(e) = tokio::try_join!(up, down) {
            tracing::debug!(err = %e, "fless 子流结束");
        }
        drop(down_w);
        self.s.close_stream(sid).await;
        self.pool.put_back(self.s);
    }
}

/// UoT 回包：`地址（ATYP 0/1/2）| u16 长度 | 数据`。来源不是 IP 的、超过 4096 字节的丢。
async fn udp_reader(mut rd: DuplexStream, tx: mpsc::Sender<(SocketAddr, Vec<u8>)>) {
    loop {
        let Ok(from) = uot::read_addr(&mut rd, uot::Fmt::Uot).await else {
            return;
        };
        let Ok(len) = rd.read_u16().await else { return };
        let mut data = vec![0u8; usize::from(len)];
        if rd.read_exact(&mut data).await.is_err() {
            return;
        }
        if let Target::Ip(src) = from
            && data.len() <= MAX_DATAGRAM
            && tx.send((src, data)).await.is_err()
        {
            return;
        }
    }
}

/// fless 上的一个 UDP 关联。丢掉时两个搬运任务停，子流随之结束。
pub(super) struct FlessUdp {
    tx: mpsc::Sender<Vec<u8>>,
    rx: tokio::sync::Mutex<mpsc::Receiver<(SocketAddr, Vec<u8>)>>,
    tasks: [tokio::task::AbortHandle; 2],
}

impl Drop for FlessUdp {
    fn drop(&mut self) {
        for t in &self.tasks {
            t.abort();
        }
    }
}

impl FlessUdp {
    fn packet(data: &[u8], to: SocketAddr) -> io::Result<Vec<u8>> {
        if data.len() > MAX_DATAGRAM {
            return Err(io::Error::new(
                io::ErrorKind::InvalidInput,
                "数据报超过 4096 字节",
            ));
        }
        let mut p = Vec::with_capacity(data.len() + 21);
        match SocketAddr::new(to.ip().to_canonical(), to.port()) {
            SocketAddr::V4(a) => {
                p.push(0);
                p.extend_from_slice(&a.ip().octets());
            }
            SocketAddr::V6(a) => {
                p.push(1);
                p.extend_from_slice(&a.ip().octets());
            }
        }
        p.extend_from_slice(&to.port().to_be_bytes());
        p.extend_from_slice(&u16::try_from(data.len()).unwrap_or(0).to_be_bytes());
        p.extend_from_slice(data);
        Ok(p)
    }

    fn closed() -> io::Error {
        io::Error::new(io::ErrorKind::BrokenPipe, "fless UDP 子流已结束")
    }

    pub(super) fn try_send(&self, data: &[u8], to: SocketAddr) -> io::Result<usize> {
        match self.tx.try_send(Self::packet(data, to)?) {
            Ok(()) => Ok(data.len()),
            Err(mpsc::error::TrySendError::Full(_)) => Err(io::ErrorKind::WouldBlock.into()),
            Err(mpsc::error::TrySendError::Closed(_)) => Err(Self::closed()),
        }
    }

    pub(super) async fn send(&self, data: &[u8], to: SocketAddr) -> io::Result<usize> {
        self.tx
            .send(Self::packet(data, to)?)
            .await
            .map_err(|_| Self::closed())?;
        Ok(data.len())
    }

    pub(super) async fn recv(&self) -> io::Result<(SocketAddr, Vec<u8>)> {
        self.rx.lock().await.recv().await.ok_or_else(Self::closed)
    }
}

#[cfg(test)]
mod unit {
    use std::collections::HashSet;

    use aws_lc_rs::agreement::{PrivateKey, X25519};
    use tokio::net::TcpListener;
    use tokio_rustls::rustls::{self, pki_types::PrivateKeyDer};

    use super::*;

    /// 首写不是 ClientHello 记录就拒；是的话先只写 64 字节，剩下的照常写。
    #[tokio::test]
    async fn fragment_first_client_hello() {
        let (a, mut b) = tokio::io::duplex(4096);
        let mut f = Frag { s: a, first: true };
        assert!(f.write_all(b"hello").await.is_err());
        let mut rec = vec![22, 3, 1, 0, 95, 1];
        rec.resize(100, 7);
        let (a, _b2) = tokio::io::duplex(4096);
        let mut g = Frag { s: a, first: true };
        assert_eq!(g.write(&rec).await.unwrap(), 64);
        assert_eq!(g.write(&rec[64..]).await.unwrap(), 36);
        // 之后原样写
        f.first = false;
        f.write_all(b"xyz").await.unwrap();
        let mut got = [0u8; 3];
        b.read_exact(&mut got).await.unwrap();
        assert_eq!(&got, b"xyz");
    }

    /// 本仓库的 REALITY 服务端（pdnd-reality）对本客户端：握手、分片首包、外壳（ftps）、双向数据。
    #[tokio::test(flavor = "multi_thread")]
    async fn reality_interop_with_own_server() {
        // 伪装目标：本机 TLS 1.3 服务
        let c = rcgen::generate_simple_self_signed(vec!["example.test".into()]).unwrap();
        let cfg = rustls::ServerConfig::builder_with_provider(super::super::tlsout::provider())
            .with_protocol_versions(&[&rustls::version::TLS13])
            .unwrap()
            .with_no_client_auth()
            .with_single_cert(
                vec![c.cert.der().clone()],
                PrivateKeyDer::try_from(c.signing_key.serialize_der()).unwrap(),
            )
            .unwrap();
        let acceptor = tokio_rustls::TlsAcceptor::from(Arc::new(cfg));
        let dest = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let dest_addr = dest.local_addr().unwrap();
        tokio::spawn(async move {
            while let Ok((s, _)) = dest.accept().await {
                let acc = acceptor.clone();
                tokio::spawn(async move {
                    let _ = acc.accept(s).await;
                });
            }
        });

        let sk = [5u8; 32];
        let pk = PrivateKey::from_private_key(&X25519, &sk)
            .unwrap()
            .compute_public_key()
            .unwrap();
        let target = pdnd_reality::RealityServerTarget {
            private_key: sk,
            short_ids: vec![[0x01, 0x23, 0xab, 0xcd, 0, 0, 0, 0]],
            server_names: HashSet::from(["example.test".to_owned()]),
            dest: dest_addr.to_string(),
            max_time_diff: None,
            cipher_suites: Vec::new(),
            xver: 0,
        };
        let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = l.local_addr().unwrap().port();
        tokio::spawn(async move {
            let (s, peer) = l.accept().await.unwrap();
            let local = s.local_addr().unwrap();
            let r = pdnd_reality::setup_reality_server_stream(s, &target, peer, local).await;
            let Ok(pdnd_reality::RealityAccept::Authenticated(mut tls)) = r else {
                panic!("REALITY 认证应通过");
            };
            let rest = carrier::accept(&mut *tls, Carrier::Ftps).await.unwrap();
            assert!(rest.is_empty());
            let mut b = [0u8; 5];
            tls.read_exact(&mut b).await.unwrap();
            tls.write_all(&b).await.unwrap();
            tls.flush().await.unwrap();
        });

        let ep = Endpoint {
            server: Target::Ip(SocketAddr::from(([127, 0, 0, 1], port))),
            server_name: "example.test".into(),
            public_key: pk.as_ref().try_into().unwrap(),
            short_id: vec![0x01, 0x23, 0xab, 0xcd],
            carrier: Carrier::Ftps,
            fragment: true,
            via: Direct::default(),
            plain: false,
        };
        let (mut io, pending, _) = tokio::time::timeout(Duration::from_secs(10), ep.connect())
            .await
            .expect("握手超时")
            .expect("REALITY 握手");
        assert!(pending.is_empty());
        io.write_all(b"hello").await.unwrap();
        io.flush().await.unwrap();
        let mut b = [0u8; 5];
        io.read_exact(&mut b).await.unwrap();
        assert_eq!(&b, b"hello");

        // 公钥不对：握手失败
        let mut wrong = ep.clone();
        wrong.public_key = [3u8; 32];
        assert!(wrong.connect().await.is_err());
    }
}
