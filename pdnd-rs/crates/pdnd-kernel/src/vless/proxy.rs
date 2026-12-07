//! socks / http 入站，与 Go 版 `kernel/proxy.go`、`proxy_udp.go` 同口径：
//! SOCKS4/4a CONNECT、SOCKS5 CONNECT 与 UDP ASSOCIATE（只收用户名口令认证）、HTTP CONNECT 与明文 GET 转发。
//! 用户名与口令都是用户 UUID 原文；没有用户时也不开放免认证代理。可选 TLS（握手在连接层做完）。
//! 握手阶段限时 10 秒；拨目标失败直接断开，不回失败应答（同 Go）。

use std::collections::HashMap;
use std::io;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr};
use std::sync::Arc;
use std::sync::atomic::Ordering;
use std::time::Duration;

use base64::Engine;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::net::UdpSocket;
use tokio::sync::watch;

use super::request::{CMD_TCP, Request};
use super::{Proto, Shared, UserEntry, conn};
use crate::connerr::{self, Category, Stage};
use crate::idle::Activity;
use crate::target::Target;
use crate::{outbound, wait_true};

/// 握手（读到完整请求）的限时，同 Go。
const HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(10);
/// HTTP 请求头上限。
const MAX_HEAD: usize = 64 << 10;
const MAX_HEADERS: usize = 96;
/// 明文 GET 转发时请求体的上限（GET 带体本就少见）。
const MAX_FORWARD_BODY: usize = 1 << 20;
const UDP_MAX: usize = 65535;
const SOCKS5_OK: [u8; 10] = [5, 0, 0, 1, 0, 0, 0, 0, 0, 0];
const HTTP_OK: &[u8] = b"HTTP/1.1 200 Connection Established\r\nProxy-Agent: Pandora\r\n\r\n";
const HTTP_405: &[u8] = b"HTTP/1.1 405 Method Not Allowed\r\nConnection: close\r\n\r\n";
const HTTP_407_ASK: &[u8] = b"HTTP/1.1 407 Proxy Authentication Required\r\nProxy-Authenticate: Basic realm=Pandora\r\nConnection: close\r\n\r\n";
const HTTP_407: &[u8] = b"HTTP/1.1 407 Proxy Authentication Required\r\nConnection: close\r\n\r\n";

type Raw = serde_json::Map<String, serde_json::Value>;

/// 按 Go 版 `proxyAdapter.Validate` 校验：socks 可写 network tcp / udp，http 只能 tcp；
/// security 只能空或 none；`tls` 为布尔 true 时按普通 TLS 的键加载证书。
pub(crate) fn parse_spec(raw: &Raw, proto: Proto) -> Result<super::Spec, String> {
    let name = proto.name();
    let s = |k: &str| {
        raw.get(k)
            .and_then(|v| v.as_str())
            .unwrap_or_default()
            .to_ascii_lowercase()
    };
    let net = s("network");
    if !net.is_empty() && net != "tcp" && !(proto == Proto::Socks && net == "udp") {
        return Err(format!("native {name} transport is unsupported"));
    }
    let sec = s("security");
    if !sec.is_empty() && sec != "none" {
        return Err(format!(
            "native {name} rejects unsupported security {sec:?}"
        ));
    }
    let tls = if raw.get("tls").and_then(serde_json::Value::as_bool) == Some(true) {
        Some(crate::tls::build(raw, false)?)
    } else {
        None
    };
    Ok(super::Spec {
        proto,
        reality: None,
        tls,
        fallback: None,
        network: Arc::new(crate::transport::Network::Tcp),
        h3: None,
        anytls: None,
        fless: None,
        fraw: None,
    })
}

/// 握手读出的结果。
enum Ask {
    /// 建隧道：目标、拨通后回给客户端的应答、请求之后已读到的客户端数据。
    Connect(Target, Vec<u8>, Vec<u8>),
    /// SOCKS5 UDP ASSOCIATE。
    Udp,
    /// HTTP 明文转发：目标、改写好的请求（含体）。
    Forward(Target, Vec<u8>),
}

fn bad(msg: &'static str) -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, msg)
}

/// 认证没过（同 Go：这几处打 auth 标记）。
fn auth(msg: &'static str) -> io::Error {
    connerr::mark(Category::Auth, msg)
}

fn lookup(sh: &Shared, name: &[u8], pw: &[u8]) -> Option<Arc<UserEntry>> {
    (name == pw).then(|| sh.lookup(name)).flatten()
}

pub(super) async fn serve<S>(
    mut s: S,
    peer: SocketAddr,
    local: SocketAddr,
    sh: Arc<Shared>,
    closed: watch::Receiver<bool>,
) where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let proto = sh.spec.proto;
    let got = tokio::time::timeout(HANDSHAKE_TIMEOUT, async {
        if proto == Proto::Socks {
            read_socks(&mut s, &sh).await
        } else {
            read_http(&mut s, &sh).await
        }
    })
    .await;
    let (user, ask) = match got {
        Ok(Ok(v)) => v,
        Ok(Err(e)) => return sh.stats.report(Stage::Session, peer, &e),
        Err(_) => {
            let e = connerr::timed_out("代理握手超时");
            return sh.stats.report(Stage::Session, peer, &e);
        }
    };
    match ask {
        Ask::Connect(target, reply, rest) => {
            let req = Request {
                uuid: [0; 16],
                vision: false,
                cmd: CMD_TCP,
                target: Some(target),
                vmess: None,
                reply,
            };
            conn::dispatch(s, rest, true, req, user, peer, &sh, closed).await;
        }
        Ask::Udp => udp_associate(s, user, peer, local, &sh, closed).await,
        Ask::Forward(target, head) => forward(s, target, head, user, peer, &sh, closed).await,
    }
}

async fn read_u8<S: AsyncRead + Unpin>(s: &mut S) -> io::Result<u8> {
    let mut b = [0u8; 1];
    crate::connerr::read_full(s, &mut b).await?;
    Ok(b[0])
}

async fn read_vec<S: AsyncRead + Unpin>(s: &mut S, n: usize) -> io::Result<Vec<u8>> {
    let mut v = vec![0u8; n];
    crate::connerr::read_full(s, &mut v).await?;
    Ok(v)
}

/// 读到 NUL 为止（SOCKS4 的 userid 与 4a 的域名），空串与超长都算错。
async fn read_nul<S: AsyncRead + Unpin>(s: &mut S, max: usize) -> io::Result<Vec<u8>> {
    let mut v = Vec::new();
    while v.len() <= max {
        match read_u8(s).await? {
            0 if v.is_empty() => return Err(bad("空值")),
            0 => return Ok(v),
            b => v.push(b),
        }
    }
    Err(bad("值过长"))
}

/// SOCKS5 地址（不含端口）。
async fn read_addr<S: AsyncRead + Unpin>(s: &mut S, kind: u8) -> io::Result<Host> {
    Ok(match kind {
        1 => {
            let mut b = [0u8; 4];
            crate::connerr::read_full(s, &mut b).await?;
            Host::Ip(IpAddr::V4(Ipv4Addr::from(b)))
        }
        3 => {
            let n = read_u8(s).await?;
            if n == 0 || n > 253 {
                return Err(bad("proxy domain invalid"));
            }
            Host::Domain(
                String::from_utf8(read_vec(s, usize::from(n)).await?)
                    .map_err(|_| bad("proxy domain invalid"))?,
            )
        }
        4 => {
            let mut b = [0u8; 16];
            crate::connerr::read_full(s, &mut b).await?;
            Host::Ip(IpAddr::V6(Ipv6Addr::from(b)))
        }
        _ => return Err(bad("proxy address type unsupported")),
    })
}

enum Host {
    Ip(IpAddr),
    Domain(String),
}

impl Host {
    fn target(self, port: u16) -> Target {
        match self {
            Self::Ip(ip) => Target::Ip(SocketAddr::new(ip, port)),
            Self::Domain(d) => Target::Domain(d, port),
        }
    }
}

fn socks4_reply(code: u8, port: u16, ip: Option<Ipv4Addr>) -> [u8; 8] {
    let p = port.to_be_bytes();
    let a = ip.unwrap_or(Ipv4Addr::UNSPECIFIED).octets();
    [0, code, p[0], p[1], a[0], a[1], a[2], a[3]]
}

async fn read_socks<S>(s: &mut S, sh: &Shared) -> io::Result<(Arc<UserEntry>, Ask)>
where
    S: AsyncRead + AsyncWrite + Unpin,
{
    match read_u8(s).await? {
        4 => return read_socks4(s, sh).await,
        5 => {}
        _ => return Err(bad("socks version unsupported")),
    }
    let n = usize::from(read_u8(s).await?);
    if n == 0 || n > 16 {
        return Err(bad("socks5 methods invalid"));
    }
    // 只收用户名口令认证：用户表还没下发时也不开放免认证代理
    if !read_vec(s, n).await?.contains(&2) {
        let _ = s.write_all(&[5, 0xff]).await;
        let _ = s.flush().await;
        return Err(auth("socks5 authentication method rejected"));
    }
    s.write_all(&[5, 2]).await?;
    s.flush().await?;
    let mut h = [0u8; 2];
    crate::connerr::read_full(s, &mut h).await?;
    if h[0] != 1 || h[1] == 0 || h[1] > 128 {
        return Err(bad("socks5 username invalid"));
    }
    let name = read_vec(s, usize::from(h[1])).await?;
    let n = read_u8(s).await?;
    if n == 0 || n > 128 {
        return Err(bad("socks5 password invalid"));
    }
    let pw = read_vec(s, usize::from(n)).await?;
    let Some(user) = lookup(sh, &name, &pw) else {
        let _ = s.write_all(&[1, 1]).await;
        let _ = s.flush().await;
        return Err(auth("socks5 credentials rejected"));
    };
    s.write_all(&[1, 0]).await?;
    s.flush().await?;
    let mut req = [0u8; 4];
    crate::connerr::read_full(s, &mut req).await?;
    if req[0] != 5 || (req[1] != 1 && req[1] != 3) || req[2] != 0 {
        return Err(bad("socks5 command unsupported"));
    }
    let host = read_addr(s, req[3]).await?;
    let mut p = [0u8; 2];
    crate::connerr::read_full(s, &mut p).await?;
    let port = u16::from_be_bytes(p);
    if req[1] == 3 {
        return Ok((user, Ask::Udp));
    }
    if port == 0 {
        return Err(bad("socks5 destination port invalid"));
    }
    Ok((
        user,
        Ask::Connect(host.target(port), SOCKS5_OK.to_vec(), Vec::new()),
    ))
}

/// SOCKS4 / 4a 只收 CONNECT；userid 就是用户 UUID（没有口令字段）。
async fn read_socks4<S>(s: &mut S, sh: &Shared) -> io::Result<(Arc<UserEntry>, Ask)>
where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let mut h = [0u8; 7];
    crate::connerr::read_full(s, &mut h).await?;
    let port = u16::from_be_bytes([h[1], h[2]]);
    if h[0] != 1 || port == 0 {
        let _ = s.write_all(&socks4_reply(91, 0, None)).await;
        let _ = s.flush().await;
        return Err(bad("socks4 command or port invalid"));
    }
    let name = read_nul(s, 128).await?;
    let (host, ip) = if h[3] == 0 && h[4] == 0 && h[5] == 0 && h[6] != 0 {
        let d = String::from_utf8(read_nul(s, 253).await?).map_err(|_| bad("socks4a domain"))?;
        (Host::Domain(d), None)
    } else {
        let ip = Ipv4Addr::new(h[3], h[4], h[5], h[6]);
        (Host::Ip(IpAddr::V4(ip)), Some(ip))
    };
    let Some(user) = lookup(sh, &name, &name) else {
        let _ = s.write_all(&socks4_reply(93, port, ip)).await;
        let _ = s.flush().await;
        return Err(auth("socks4 credentials rejected"));
    };
    let reply = socks4_reply(90, port, ip).to_vec();
    Ok((user, Ask::Connect(host.target(port), reply, Vec::new())))
}

/// `host:port`（IPv6 带方括号）；GET 没写端口补 80。
fn host_port(raw: &str, default80: bool) -> Option<(Host, u16)> {
    let (h, p) = match raw.rsplit_once(':') {
        Some((h, p)) if !h.ends_with(':') && (h.starts_with('[') || !h.contains(':')) => (h, p),
        None if default80 => (raw, "80"),
        _ => return None,
    };
    let h = h
        .strip_prefix('[')
        .and_then(|x| x.strip_suffix(']'))
        .unwrap_or(h);
    let port: u16 = p.parse().ok().filter(|p| *p != 0)?;
    if h.is_empty() {
        return None;
    }
    Some(match h.parse::<IpAddr>() {
        Ok(ip) => (Host::Ip(ip), port),
        Err(_) => (Host::Domain(h.to_owned()), port),
    })
}

/// Basic 凭据：先看 `Authorization`，没有再看 `Proxy-Authorization`（同 Go `req.BasicAuth` 后补的那段）。
fn basic(headers: &[httparse::Header<'_>]) -> Option<(Vec<u8>, Vec<u8>)> {
    let find = |n: &str| {
        headers
            .iter()
            .find(|h| h.name.eq_ignore_ascii_case(n))
            .and_then(|h| std::str::from_utf8(h.value).ok())
    };
    let decode = |v: &str, strict: bool| {
        let b64 = match v.get(..6) {
            Some(p) if p.eq_ignore_ascii_case("basic ") => &v[6..],
            _ if strict => return None,
            _ => v,
        };
        let raw = base64::engine::general_purpose::STANDARD
            .decode(b64.trim())
            .ok()?;
        let i = raw.iter().position(|b| *b == b':')?;
        Some((raw[..i].to_vec(), raw[i + 1..].to_vec()))
    };
    find("authorization")
        .and_then(|v| decode(v, true))
        .or_else(|| find("proxy-authorization").and_then(|v| decode(v, false)))
}

async fn deny<S: AsyncWrite + Unpin>(s: &mut S, page: &[u8], err: io::Error) -> io::Error {
    let _ = s.write_all(page).await;
    let _ = s.flush().await;
    err
}

async fn read_http<S>(s: &mut S, sh: &Shared) -> io::Result<(Arc<UserEntry>, Ask)>
where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let mut buf = Vec::with_capacity(2048);
    let mut chunk = [0u8; 4096];
    let head_len = loop {
        let n = s.read(&mut chunk).await?;
        if n == 0 {
            // 同 Go：一个字节都没收到就关了是正常关闭，收了半截才算截断
            return Err(if buf.is_empty() {
                pdnd_reality::clean_eof("EOF")
            } else {
                io::ErrorKind::UnexpectedEof.into()
            });
        }
        buf.extend_from_slice(&chunk[..n]);
        let mut hs = [httparse::EMPTY_HEADER; MAX_HEADERS];
        match httparse::Request::new(&mut hs).parse(&buf) {
            Ok(httparse::Status::Complete(n)) => break n,
            Ok(httparse::Status::Partial) if buf.len() < MAX_HEAD => {}
            _ => return Err(bad("http 请求头无效或过长")),
        }
    };
    let mut hs = [httparse::EMPTY_HEADER; MAX_HEADERS];
    let mut req = httparse::Request::new(&mut hs);
    req.parse(&buf[..head_len])
        .map_err(|_| bad("http 请求头无效"))?;
    let method = req.method.unwrap_or_default();
    let path = req.path.unwrap_or_default();
    let connect = method == "CONNECT";
    // 同 Go：只收 CONNECT 与绝对地址的 GET
    let (authority, origin) = if connect {
        (path, "")
    } else {
        let rest = path
            .get(..7)
            .filter(|p| p.eq_ignore_ascii_case("http://"))
            .map(|_| &path[7..])
            .unwrap_or_default();
        let i = rest.find(['/', '?']).unwrap_or(rest.len());
        (&rest[..i], &rest[i..])
    };
    if authority.is_empty() || (!connect && method != "GET") {
        return Err(deny(s, HTTP_405, bad("http proxy supports CONNECT and GET only")).await);
    }
    let authority = authority.rsplit_once('@').map_or(authority, |(_, h)| h);
    let (host, port) =
        host_port(authority, !connect).ok_or_else(|| bad("http proxy target invalid"))?;
    let Some((name, pw)) = basic(req.headers) else {
        return Err(deny(s, HTTP_407_ASK, auth("http proxy authentication required")).await);
    };
    let Some(user) = lookup(sh, &name, &pw) else {
        return Err(deny(s, HTTP_407, auth("http proxy credentials rejected")).await);
    };
    let target = host.target(port);
    if connect {
        return Ok((
            user,
            Ask::Connect(target, HTTP_OK.to_vec(), buf[head_len..].to_vec()),
        ));
    }
    // 明文转发：请求行改成源站形式，去掉代理头；加 Connection: close，响应发完上游就关
    // （不在同一条连接上接着转后续请求，免得把代理口令带给源站）
    let header = |n: &str| {
        req.headers
            .iter()
            .find(|h| h.name.eq_ignore_ascii_case(n))
            .map(|h| h.value)
    };
    if header("transfer-encoding").is_some() {
        return Err(bad("http 明文转发不收分块请求体"));
    }
    let body_len = match header("content-length") {
        Some(v) => std::str::from_utf8(v)
            .ok()
            .and_then(|v| v.trim().parse::<usize>().ok())
            .filter(|n| *n <= MAX_FORWARD_BODY)
            .ok_or_else(|| bad("http 请求体长度无效或过大"))?,
        None => 0,
    };
    let origin = match origin {
        "" => "/".to_owned(),
        o if o.starts_with('?') => format!("/{o}"),
        o => o.to_owned(),
    };
    let mut out = format!("GET {origin} HTTP/1.1\r\n").into_bytes();
    if header("host").is_none() {
        out.extend_from_slice(format!("Host: {authority}\r\n").as_bytes());
    }
    for h in req.headers.iter() {
        if ["proxy-authorization", "proxy-connection", "connection"]
            .iter()
            .any(|n| h.name.eq_ignore_ascii_case(n))
        {
            continue;
        }
        out.extend_from_slice(h.name.as_bytes());
        out.extend_from_slice(b": ");
        out.extend_from_slice(h.value);
        out.extend_from_slice(b"\r\n");
    }
    out.extend_from_slice(b"Connection: close\r\n\r\n");
    let mut body = buf[head_len..].to_vec();
    body.truncate(body_len);
    while body.len() < body_len {
        let n = s.read(&mut chunk).await?;
        if n == 0 {
            return Err(io::ErrorKind::UnexpectedEof.into());
        }
        let take = n.min(body_len - body.len());
        body.extend_from_slice(&chunk[..take]);
    }
    out.extend_from_slice(&body);
    Ok((user, Ask::Forward(target, out)))
}

/// HTTP 明文转发：请求发给上游，只把上游的响应拷回客户端，上游结束就半关客户端（同 Go）。
async fn forward<S>(
    s: S,
    target: Target,
    head: Vec<u8>,
    user: Arc<UserEntry>,
    peer: SocketAddr,
    sh: &Shared,
    closed: watch::Receiver<bool>,
) where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let kick = user.kick.subscribe();
    let Some(_online) = sh.stats.enter(user.id, peer.ip(), user.caps.device_limit()) else {
        let e = connerr::device_limit(sh.spec.proto.name());
        return sh.stats.report(Stage::Session, peer, &e);
    };
    let Some(_conn) = user.caps.conn_permit(user.id) else {
        return sh
            .stats
            .report(Stage::Session, peer, &connerr::conn_limit());
    };
    let limiter = sh.limiter(&user);
    let lim = limiter.as_deref();
    let up = tokio::select! {
        r = user.caps.dial_tcp(user.id, peer, &target) => r,
        () = wait_true(kick.clone()) => return,
        () = wait_true(closed.clone()) => return,
    };
    let mut up = match up {
        Ok(u) => u,
        Err(e) => return sh.stats.report(Stage::Session, peer, &e),
    };
    if up.write_all(&head).await.is_err() {
        return;
    }
    user.counter
        .up
        .fetch_add(head.len() as u64, Ordering::Relaxed);
    let act = Activity::new();
    act.touch();
    let (ur, _uw) = up.into_split();
    let (_cr, cw) = tokio::io::split(s);
    let down = conn::copy(ur, cw, Vec::new(), &user.counter.down, &act, lim);
    conn::pump(async { Ok(()) }, down, kick, closed, &act).await;
}

/// SOCKS5 UDP 数据报：`RSV(2)=0 | FRAG=0 | ATYP | 地址 | 端口 | 数据`。
fn parse_datagram(p: &[u8]) -> Option<(Target, &[u8])> {
    if p.len() < 4 || p[..3] != [0, 0, 0] {
        return None;
    }
    let (host, at) = match p[3] {
        1 => (
            Host::Ip(IpAddr::V4(Ipv4Addr::from(
                <[u8; 4]>::try_from(p.get(4..8)?).ok()?,
            ))),
            8,
        ),
        3 => {
            let n = usize::from(*p.get(4)?);
            if n == 0 {
                return None;
            }
            let d = std::str::from_utf8(p.get(5..5 + n)?).ok()?;
            (Host::Domain(d.to_owned()), 5 + n)
        }
        4 => (
            Host::Ip(IpAddr::V6(Ipv6Addr::from(
                <[u8; 16]>::try_from(p.get(4..20)?).ok()?,
            ))),
            20,
        ),
        _ => return None,
    };
    let port = u16::from_be_bytes([*p.get(at)?, *p.get(at + 1)?]);
    (port != 0).then(|| (host.target(port), &p[at + 2..]))
}

fn write_datagram(from: SocketAddr, payload: &[u8], out: &mut Vec<u8>) {
    out.clear();
    out.extend_from_slice(&[0, 0, 0]);
    // 双栈上游 socket 收到的 IPv4 来源是映射地址，还原成 IPv4 再写
    match from.ip().to_canonical() {
        IpAddr::V4(v4) => {
            out.push(1);
            out.extend_from_slice(&v4.octets());
        }
        IpAddr::V6(v6) => {
            out.push(4);
            out.extend_from_slice(&v6.octets());
        }
    }
    out.extend_from_slice(&from.port().to_be_bytes());
    out.extend_from_slice(payload);
}

/// UDP ASSOCIATE：关联 socket 绑在控制连接到达的本机地址上（回包源地址与入站一致），
/// 锁定第一个来源地址，此后只收同一 IP 的包；控制连接读到任何字节或断开即收尾。
/// 上游用一个双栈 socket 发往各目标（Go 版按目标各开一个，对外行为相同）。
async fn udp_associate<S>(
    mut s: S,
    user: Arc<UserEntry>,
    peer: SocketAddr,
    local: SocketAddr,
    sh: &Shared,
    closed: watch::Receiver<bool>,
) where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let kick = user.kick.subscribe();
    let Some(_online) = sh.stats.enter(user.id, peer.ip(), user.caps.device_limit()) else {
        let e = connerr::device_limit(sh.spec.proto.name());
        return sh.stats.report(Stage::Session, peer, &e);
    };
    let Some(_conn) = user.caps.conn_permit(user.id) else {
        return sh
            .stats
            .report(Stage::Session, peer, &connerr::conn_limit());
    };
    let gate = user.caps.udp_gate(user.id, peer);
    let (assoc, up) = match (
        UdpSocket::bind(SocketAddr::new(local.ip(), 0)).await,
        gate.upstream(),
    ) {
        (Ok(a), Ok(u)) => (a, u),
        (Err(e), _) | (_, Err(e)) => {
            let e = connerr::mark(Category::Upstream, e);
            return sh.stats.report(Stage::Session, peer, &e);
        }
    };
    let Ok(port) = assoc.local_addr().map(|a| a.port()) else {
        return;
    };
    let p = port.to_be_bytes();
    if s.write_all(&[5, 0, 0, 1, 0, 0, 0, 0, p[0], p[1]])
        .await
        .is_err()
        || s.flush().await.is_err()
    {
        return;
    }
    let limiter = sh.limiter(&user);
    let lim = limiter.as_deref();
    let act = Activity::new();
    act.touch();
    let client = std::sync::OnceLock::<SocketAddr>::new();
    let uplink = async {
        let mut buf = vec![0u8; UDP_MAX];
        // 域名目标在本次关联内只解析一次
        let mut resolved: HashMap<Target, SocketAddr> = HashMap::new();
        loop {
            let (n, src) = match assoc.recv_from(&mut buf).await {
                Ok(v) => v,
                Err(e) => break e,
            };
            if client.get_or_init(|| src).ip() != src.ip() {
                continue;
            }
            let Some((target, payload)) = parse_datagram(&buf[..n]) else {
                continue;
            };
            let out = gate.admit(&target, payload);
            if out.is_empty() {
                continue;
            }
            let addr = match resolved.get(&target) {
                Some(a) => *a,
                None => {
                    let Some(a) = up
                        .resolve(&target)
                        .await
                        .ok()
                        .and_then(|v| v.first().copied())
                    else {
                        continue;
                    };
                    resolved.insert(target, a);
                    a
                }
            };
            act.touch();
            for p in out.iter() {
                if let Some(l) = lim {
                    l.wait(p.len()).await;
                }
                if up.send_to(p, outbound::to_v6(addr)).await.is_ok() {
                    user.counter.up.fetch_add(p.len() as u64, Ordering::Relaxed);
                }
            }
        }
    };
    let downlink = async {
        let mut buf = vec![0u8; UDP_MAX];
        let mut out = Vec::with_capacity(UDP_MAX + 32);
        loop {
            let (n, from) = match up.recv_from(&mut buf).await {
                Ok(v) => v,
                Err(e) if e.kind() == io::ErrorKind::ConnectionRefused => continue,
                Err(e) => break e,
            };
            let Some(c) = client.get() else { continue };
            act.touch();
            if let Some(l) = lim {
                l.wait(n).await;
            }
            write_datagram(from, &buf[..n], &mut out);
            if assoc.send_to(&out, c).await.is_ok() {
                user.counter.down.fetch_add(n as u64, Ordering::Relaxed);
            }
        }
    };
    let control = async {
        let mut b = [0u8; 1];
        let _ = s.read(&mut b).await;
    };
    let relay = async {
        let e = tokio::select! {
            e = uplink => e,
            e = downlink => e,
        };
        tracing::debug!(%peer, err = %e, "socks UDP 关联结束");
    };
    tokio::select! {
        () = control => {}
        () = relay => {}
        () = wait_true(kick) => {}
        () = wait_true(closed) => {}
        () = act.idle() => {}
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn datagram_roundtrip() {
        let mut out = Vec::new();
        write_datagram("[::ffff:1.2.3.4]:53".parse().unwrap(), b"hi", &mut out);
        assert_eq!(out, [0, 0, 0, 1, 1, 2, 3, 4, 0, 53, b'h', b'i']);
        let (t, p) = parse_datagram(&out).unwrap();
        assert_eq!(t, Target::Ip("1.2.3.4:53".parse().unwrap()));
        assert_eq!(p, b"hi");
        let d = [&[0u8, 0, 0, 3, 5][..], b"a.com", &[1, 187], b"x"].concat();
        assert_eq!(
            parse_datagram(&d).unwrap().0,
            Target::Domain("a.com".into(), 443)
        );
        // FRAG 非 0、端口 0、截断都丢
        assert!(parse_datagram(&[0, 0, 1, 1, 1, 2, 3, 4, 0, 53]).is_none());
        assert!(parse_datagram(&[0, 0, 0, 1, 1, 2, 3, 4, 0, 0]).is_none());
        assert!(parse_datagram(&[0, 0, 0, 4, 1, 2]).is_none());
    }

    #[test]
    fn http_target_and_auth() {
        assert!(
            matches!(host_port("a.com:443", false), Some((Host::Domain(d), 443)) if d == "a.com")
        );
        assert!(matches!(
            host_port("a.com", true),
            Some((Host::Domain(_), 80))
        ));
        assert!(matches!(
            host_port("[::1]:8080", false),
            Some((Host::Ip(_), 8080))
        ));
        assert!(host_port("a.com", false).is_none());
        assert!(host_port("a.com:0", false).is_none());
        assert!(host_port("::1:80", false).is_none());
        let v = format!(
            "Basic {}",
            base64::engine::general_purpose::STANDARD.encode("u:p:q")
        );
        let h = [httparse::Header {
            name: "Proxy-Authorization",
            value: v.as_bytes(),
        }];
        assert_eq!(basic(&h), Some((b"u".to_vec(), b"p:q".to_vec())));
        assert_eq!(basic(&[]), None);
    }
}
