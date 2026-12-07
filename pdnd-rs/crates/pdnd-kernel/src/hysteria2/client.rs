//! HY3 / HY2 客户端（Go 版 `hy3wire/client`），hy3 出站用。
//!
//! 承载：UDP 上的 QUIC（可选 obfs2 包级混淆），或 tcp-fallback（TCP + TLS + 前言，QUIC 包在帧里走这条流）。
//! 认证是 HTTP/3 `POST https://hysteria/auth`，回 233 才算过；TCP 代理每条一个双向流（0x401 请求，
//! 等服务端确认目标连上才交出去），UDP 每个会话一个会话号，消息走 DATAGRAM（协商了 fec 就加 fec 头）。
//! 线格式、fec、obfs2、TCP 回落的帧都与入站共用同一份实现（[`super::wire`]、[`super::fec`]、[`super::hy3`]、[`super::tcpmux`]）。
//!
//! 报错只给能可靠识别的类别（认证失败、TLS、连接或协议握手、目标未确认），不带底层错误里可能有的节点地址与凭据（同 Go）。

use std::collections::HashMap;
use std::io;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr};
use std::sync::atomic::{AtomicU32, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use bytes::Bytes;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::sync::mpsc;
use tokio::task::AbortHandle;
use tokio_rustls::TlsConnector;
use tokio_rustls::rustls::{self, pki_types::ServerName};

use super::hy3::{Caps, HEADER_CAPS};
use super::link::ConnLink;
use super::socket::{Obfs, ResetKey, Socket};
use super::{fec, tcpmux, wire};
use crate::lock;
use crate::outbound::Direct;
use crate::target::Target;

const AUTH_OK: u16 = 233;
/// 认证与 TCP 请求确认各自的截止（Go `handshakeExpiry`）。
const HANDSHAKE: Duration = Duration::from_secs(15);
/// 请求填充的长度范围（同官方客户端）。
const AUTH_PADDING: (usize, usize) = (64, 512);
const UDP_QUEUE: usize = 256;
const MAX_UDP_SESSIONS: usize = 1024;
const MAX_UDP_PAYLOAD: usize = 4096;
const MAX_MESSAGE: u64 = 2048;
const MAX_PADDING: u64 = 4096;

pub(crate) const ERR_AUTH: &str = "hy3 上游认证失败";
pub(crate) const ERR_TLS: &str = "hy3 上游 TLS 校验或握手失败";
pub(crate) const ERR_CONNECT: &str = "hy3 上游连接或协议握手失败";
pub(crate) const ERR_TARGET: &str = "hy3 目标连接未确认";

fn err(kind: io::ErrorKind, what: &str) -> io::Error {
    io::Error::new(kind, what.to_owned())
}

fn connect_err() -> io::Error {
    err(io::ErrorKind::ConnectionRefused, ERR_CONNECT)
}

/// 认证失败（口令不对时服务端按伪装站回 404）：换承载也不会对。
pub(crate) fn is_auth_failed(e: &io::Error) -> bool {
    e.kind() == io::ErrorKind::PermissionDenied
}

/// 一次连接的参数。
#[derive(Clone)]
pub(crate) struct Options {
    pub(crate) server: Target,
    pub(crate) via: Direct,
    pub(crate) password: String,
    /// 非空时整条连接走 obfs2（tcp-fallback 时不用）
    pub(crate) obfs2: Option<String>,
    /// 不含 ALPN：QUIC 用 h3，TCP 回落按普通浏览器给 h2 / http/1.1
    pub(crate) tls: Arc<rustls::ClientConfig>,
    pub(crate) server_name: String,
    pub(crate) caps: Caps,
    pub(crate) fec_group: usize,
    pub(crate) tcp_fallback: bool,
}

type Sessions = Arc<Mutex<HashMap<u32, mpsc::Sender<(String, Vec<u8>)>>>>;

/// 一条已认证的连接。TCP 流与 UDP 会话各持一份 `Arc<Client>`：出站换代后旧连接上的流照常跑完。
pub(crate) struct Client {
    conn: quinn::Connection,
    link: ConnLink,
    udp: bool,
    sessions: Sessions,
    next: AtomicU32,
    local: SocketAddr,
    tasks: Vec<AbortHandle>,
    _send: Sender,
    _ep: quinn::Endpoint,
}

impl Drop for Client {
    fn drop(&mut self) {
        self.conn.close(0u32.into(), b"");
        for t in &self.tasks {
            t.abort();
        }
    }
}

/// 认证头里的布尔值（Go `strconv.ParseBool` 认的写法）。
fn parse_bool(v: &str) -> bool {
    matches!(v.trim(), "1" | "t" | "T" | "true" | "TRUE" | "True")
}

fn quic_err(e: &quinn::ConnectionError) -> io::Error {
    match e {
        // QUIC 的 CRYPTO_ERROR（0x100–0x1ff）就是 TLS 告警
        quinn::ConnectionError::TransportError(t)
            if (0x100..=0x1ff).contains(&u64::from(t.code)) =>
        {
            err(io::ErrorKind::InvalidData, ERR_TLS)
        }
        quinn::ConnectionError::ConnectionClosed(c)
            if (0x100..=0x1ff).contains(&u64::from(c.error_code)) =>
        {
            err(io::ErrorKind::InvalidData, ERR_TLS)
        }
        _ => connect_err(),
    }
}

/// UDP 承载：按出站的源 IP / 解析策略选地址，绑同族 socket，配了 obfs2 就套上。
async fn open_udp(o: &Options) -> io::Result<(Arc<dyn quinn::AsyncUdpSocket>, SocketAddr)> {
    let peer = o.via.addrs(&o.server, false).await?;
    let peer = peer.first().ok_or_else(connect_err)?;
    let peer = SocketAddr::new(peer.ip().to_canonical(), peer.port());
    let bind = match o.via.source {
        Some(src) => SocketAddr::new(src.to_canonical(), 0),
        None if peer.is_ipv4() => SocketAddr::new(IpAddr::V4(Ipv4Addr::UNSPECIFIED), 0),
        None => SocketAddr::new(IpAddr::V6(Ipv6Addr::UNSPECIFIED), 0),
    };
    let udp = std::net::UdpSocket::bind(bind)?;
    udp.set_nonblocking(true)?;
    let obfs = match &o.obfs2 {
        Some(pw) => Some((
            Obfs::obfs2(pw).map_err(io::Error::other)?,
            Arc::new(ResetKey::new()),
        )),
        None => None,
    };
    Ok((Arc::new(Socket::new(vec![udp], obfs)?), peer))
}

/// TCP 回落承载：连 TCP、TLS、发前言，之后这条流交给帧复用器当 QUIC 的 socket。
async fn open_tcp(
    o: &Options,
) -> io::Result<(Arc<dyn quinn::AsyncUdpSocket>, SocketAddr, AbortHandle)> {
    let s = o.via.dial(&o.server, false).await?;
    let (peer, local) = (s.peer_addr()?, s.local_addr()?);
    let mut cfg = (*o.tls).clone();
    cfg.alpn_protocols = vec![b"h2".to_vec(), b"http/1.1".to_vec()];
    let name = ServerName::try_from(o.server_name.clone())
        .map_err(|_| err(io::ErrorKind::InvalidInput, ERR_TLS))?;
    let mut t = TlsConnector::from(Arc::new(cfg))
        .connect(name, s)
        .await
        .map_err(|_| err(io::ErrorKind::InvalidData, ERR_TLS))?;
    t.write_all(tcpmux::PREFACE).await?;
    let mux = tcpmux::Mux::new(local, Arc::new(ResetKey::new()));
    let m = mux.clone();
    let task = tokio::spawn(async move { m.serve(t, peer).await });
    Ok((mux, peer, task.abort_handle()))
}

/// 建连接并认证。
pub(crate) async fn dial(o: &Options) -> io::Result<Client> {
    let mut tasks = Vec::new();
    let (sock, peer) = if o.tcp_fallback {
        let (sock, peer, t) = open_tcp(o).await?;
        tasks.push(t);
        (sock, peer)
    } else {
        open_udp(o).await?
    };
    // 中途失败时收掉已经起的任务
    let guard = Tasks(tasks);
    let mut tls = (*o.tls).clone();
    tls.alpn_protocols = vec![b"h3".to_vec()];
    let qc = quinn::crypto::rustls::QuicClientConfig::try_from(tls).map_err(io::Error::other)?;
    let mut cc = quinn::ClientConfig::new(Arc::new(qc));
    let mut tr = quinn::TransportConfig::default();
    tr.max_idle_timeout(Some(
        quinn::IdleTimeout::try_from(Duration::from_secs(30)).expect("30 秒在范围内"),
    ))
    .keep_alive_interval(Some(Duration::from_secs(10)));
    cc.transport_config(Arc::new(tr));
    let mut ep = quinn::Endpoint::new_with_abstract_socket(
        quinn::EndpointConfig::default(),
        None,
        sock,
        Arc::new(quinn::TokioRuntime),
    )?;
    ep.set_default_client_config(cc);
    let local = ep.local_addr()?;
    let conn = ep
        .connect(peer, &o.server_name)
        .map_err(|_| connect_err())?
        .await
        .map_err(|e| quic_err(&e))?;
    let (send, drv, headers) = tokio::time::timeout(HANDSHAKE, authenticate(&conn, o))
        .await
        .unwrap_or_else(|_| Err(err(io::ErrorKind::TimedOut, ERR_CONNECT)))?;
    let header = |k: &str| {
        headers
            .get(k)
            .and_then(|v| v.to_str().ok())
            .unwrap_or("")
            .to_owned()
    };
    let mut tasks = guard.take();
    tasks.push(drv);
    let caps = Caps::parse(&header(HEADER_CAPS));
    let fec_k = caps
        .has(Caps::FEC)
        .then(|| fec::parse_param(&header(fec::HEADER)));
    let sessions = Sessions::default();
    let rx = tokio::spawn(recv_loop(
        conn.clone(),
        sessions.clone(),
        fec_k.map(|_| fec::Decoder::new()),
    ));
    tasks.push(rx.abort_handle());
    Ok(Client {
        link: ConnLink::new(conn.clone(), fec_k),
        conn,
        udp: parse_bool(&header("hysteria-udp")),
        sessions,
        next: AtomicU32::new(0),
        local,
        tasks,
        _send: send,
        _ep: ep,
    })
}

/// 收掉还没交给 [`Client`] 的任务。
struct Tasks(Vec<AbortHandle>);

impl Tasks {
    fn take(mut self) -> Vec<AbortHandle> {
        std::mem::take(&mut self.0)
    }
}

impl Drop for Tasks {
    fn drop(&mut self) {
        for t in &self.0 {
            t.abort();
        }
    }
}

type Sender = h3::client::SendRequest<h3_quinn::OpenStreams, Bytes>;

/// 认证：返回（请求句柄、h3 驱动任务、响应头）。请求句柄要留着：h3 在最后一个句柄丢掉时关连接。
async fn authenticate(
    conn: &quinn::Connection,
    o: &Options,
) -> io::Result<(Sender, AbortHandle, http::HeaderMap)> {
    let (mut driver, mut send) = h3::client::builder()
        .build(h3_quinn::Connection::new(conn.clone()))
        .await
        .map_err(|_| connect_err())?;
    let drv = tokio::spawn(async move {
        let _ = std::future::poll_fn(|cx| driver.poll_close(cx)).await;
    });
    let guard = Tasks(vec![drv.abort_handle()]);
    let mut b = http::Request::builder()
        .method(http::Method::POST)
        .uri("https://hysteria/auth")
        .header("hysteria-auth", &o.password)
        .header("hysteria-cc-rx", "0")
        .header("hysteria-padding", wire::padding(AUTH_PADDING));
    if !o.caps.is_empty() {
        b = b.header(HEADER_CAPS, o.caps.to_string());
    }
    if o.caps.has(Caps::FEC) && o.fec_group > 0 {
        b = b.header(fec::HEADER, fec::format_param(o.fec_group));
    }
    let req = b.body(()).map_err(|_| connect_err())?;
    let mut r = send.send_request(req).await.map_err(|_| connect_err())?;
    r.finish().await.map_err(|_| connect_err())?;
    let resp = r.recv_response().await.map_err(|_| connect_err())?;
    if resp.status().as_u16() != AUTH_OK {
        return Err(err(io::ErrorKind::PermissionDenied, ERR_AUTH));
    }
    let mut t = guard.take();
    Ok((send, t.remove(0), resp.headers().clone()))
}

/// 收 DATAGRAM、按会话号分发（分片在这里拼）；连接断了就退出。
async fn recv_loop(conn: quinn::Connection, sessions: Sessions, mut dec: Option<fec::Decoder>) {
    let mut frags: HashMap<u32, wire::Defrag> = HashMap::new();
    while let Ok(d) = conn.read_datagram().await {
        let mut deliver = |b: &[u8]| dispatch(&sessions, &mut frags, b);
        match &mut dec {
            // 坏的 fec 头只丢这个包（同 Go 客户端）
            Some(dec) => {
                let _ = dec.feed(&d, &mut deliver);
            }
            None => deliver(&d),
        }
    }
}

fn dispatch(sessions: &Sessions, frags: &mut HashMap<u32, wire::Defrag>, b: &[u8]) {
    let Some(m) = wire::decode_udp(b) else { return };
    if m.frag_count == 0 || m.frag_id >= m.frag_count || m.data.len() > MAX_UDP_PAYLOAD {
        return;
    }
    let Some(tx) = lock(sessions).get(&m.session).cloned() else {
        frags.remove(&m.session);
        return;
    };
    let data = if m.frag_count > 1 {
        match frags.entry(m.session).or_default().feed(&m) {
            Some(d) if d.len() <= MAX_UDP_PAYLOAD => d,
            _ => return,
        }
    } else {
        m.data.to_vec()
    };
    // 队列满了丢（UDP 语义）
    let _ = tx.try_send((m.addr.to_owned(), data));
}

/// 目标写成 HY2 地址串（IPv6 带方括号）。
pub(crate) fn addr_string(t: &Target) -> String {
    match t {
        Target::Ip(a) => SocketAddr::new(a.ip().to_canonical(), a.port()).to_string(),
        Target::Domain(h, p) => format!("{h}:{p}"),
    }
}

impl Client {
    /// 连接还活着。
    pub(crate) fn alive(&self) -> bool {
        self.conn.close_reason().is_none()
    }

    /// 开一条到 `addr` 的 TCP 代理流，等服务端确认目标已连上（Go `DialTCPConfirmed`）。
    pub(crate) async fn dial_tcp(self: &Arc<Self>, addr: &str) -> io::Result<Stream> {
        if addr.is_empty() || addr.len() > wire::MAX_ADDR {
            return Err(err(io::ErrorKind::InvalidInput, "hy3 目标地址长度不合法"));
        }
        let (mut s, mut r) = self.conn.open_bi().await.map_err(|e| quic_err(&e))?;
        let mut req = Vec::with_capacity(addr.len() + 12);
        wire::put_varint(&mut req, wire::FRAME_TCP);
        wire::put_varint(&mut req, addr.len() as u64);
        req.extend_from_slice(addr.as_bytes());
        wire::put_varint(&mut req, 0);
        let confirm = async {
            s.write_all(&req).await?;
            read_response(&mut r).await
        };
        match tokio::time::timeout(HANDSHAKE, confirm).await {
            Ok(Ok(())) => Ok(Stream {
                send: s,
                recv: r,
                local: self.local,
                keep: self.clone(),
            }),
            Ok(Err(e)) if e.kind() == io::ErrorKind::ConnectionRefused => Err(e),
            _ => Err(err(io::ErrorKind::ConnectionAborted, ERR_TARGET)),
        }
    }

    /// 开一个 UDP 会话。
    pub(crate) fn listen_udp(self: &Arc<Self>) -> io::Result<UdpSession> {
        if !self.udp {
            return Err(err(io::ErrorKind::Unsupported, "hy3 上游没开 UDP"));
        }
        if !self.alive() {
            return Err(connect_err());
        }
        let mut s = lock(&self.sessions);
        if s.len() >= MAX_UDP_SESSIONS {
            return Err(io::Error::other("hy3 UDP 会话数到上限"));
        }
        let id = self.next.fetch_add(1, Ordering::Relaxed);
        let (tx, rx) = mpsc::channel(UDP_QUEUE);
        s.insert(id, tx);
        Ok(UdpSession {
            client: self.clone(),
            id,
            rx: tokio::sync::Mutex::new(rx),
        })
    }
}

/// TCP 响应：`状态 ‖ varint 消息长 ‖ 消息 ‖ varint 填充长 ‖ 填充`，状态 0 才是连上了。
async fn read_response(r: &mut quinn::RecvStream) -> io::Result<()> {
    let status = r.read_u8().await?;
    let n = wire::read_varint(r).await?;
    if n > MAX_MESSAGE {
        return Err(err(io::ErrorKind::InvalidData, "hy3 响应消息过长"));
    }
    let mut msg = vec![0u8; n as usize];
    AsyncReadExt::read_exact(r, &mut msg).await?;
    let pad = wire::read_varint(r).await?;
    if pad > MAX_PADDING {
        return Err(err(io::ErrorKind::InvalidData, "hy3 响应填充过长"));
    }
    AsyncReadExt::read_exact(r, &mut vec![0u8; pad as usize]).await?;
    if status != 0 {
        return Err(err(io::ErrorKind::ConnectionRefused, ERR_TARGET));
    }
    Ok(())
}

/// 一条 TCP 代理流。
#[derive(Debug)]
pub(crate) struct Stream {
    pub(crate) send: quinn::SendStream,
    pub(crate) recv: quinn::RecvStream,
    pub(crate) local: SocketAddr,
    pub(crate) keep: Arc<Client>,
}

/// 一个 UDP 会话（对应服务端一个上游 socket）；丢掉即在本地注销，服务端靠空闲回收。
pub(crate) struct UdpSession {
    client: Arc<Client>,
    id: u32,
    rx: tokio::sync::Mutex<mpsc::Receiver<(String, Vec<u8>)>>,
}

impl Drop for UdpSession {
    fn drop(&mut self) {
        lock(&self.client.sessions).remove(&self.id);
    }
}

impl UdpSession {
    /// 发往 `addr`（HY2 地址串）；装不下一个 DATAGRAM 时分片。单包发不出按 UDP 语义丢，连接断了才报错。
    pub(crate) fn send(&self, data: &[u8], addr: &str) -> io::Result<()> {
        if data.len() > MAX_UDP_PAYLOAD {
            return Err(err(
                io::ErrorKind::InvalidInput,
                "hy3 UDP 负载超过 4096 字节",
            ));
        }
        let max = self
            .client
            .link
            .max()
            .ok_or_else(|| err(io::ErrorKind::Unsupported, "hy3 上游不收 DATAGRAM"))?;
        let mut lost = false;
        let fits = wire::frag_udp(self.id, addr, data, max, |b| {
            lost |= self.client.link.send(b) == Err(fec::SendError::Lost);
        });
        if lost || !self.client.alive() {
            return Err(connect_err());
        }
        if !fits {
            return Err(err(io::ErrorKind::InvalidInput, "hy3 UDP 包分片后仍装不下"));
        }
        Ok(())
    }

    /// 等下一个回包：（来源地址串, 负载）。
    pub(crate) async fn recv(&self) -> io::Result<(String, Vec<u8>)> {
        let mut rx = self.rx.lock().await;
        rx.recv()
            .await
            .ok_or_else(|| err(io::ErrorKind::ConnectionAborted, ERR_CONNECT))
    }
}

impl std::fmt::Debug for Client {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("hy3 Client")
    }
}

impl tokio::io::AsyncWrite for Stream {
    fn poll_write(
        self: std::pin::Pin<&mut Self>,
        cx: &mut std::task::Context<'_>,
        buf: &[u8],
    ) -> std::task::Poll<io::Result<usize>> {
        tokio::io::AsyncWrite::poll_write(std::pin::Pin::new(&mut self.get_mut().send), cx, buf)
    }

    fn poll_flush(
        self: std::pin::Pin<&mut Self>,
        cx: &mut std::task::Context<'_>,
    ) -> std::task::Poll<io::Result<()>> {
        tokio::io::AsyncWrite::poll_flush(std::pin::Pin::new(&mut self.get_mut().send), cx)
    }

    fn poll_shutdown(
        self: std::pin::Pin<&mut Self>,
        cx: &mut std::task::Context<'_>,
    ) -> std::task::Poll<io::Result<()>> {
        tokio::io::AsyncWrite::poll_shutdown(std::pin::Pin::new(&mut self.get_mut().send), cx)
    }
}
