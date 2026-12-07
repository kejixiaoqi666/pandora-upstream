//! hysteria2 的连接处理：握手 → HTTP/3 认证 → 双向流上的 TCP 代理与 DATAGRAM 上的 UDP 会话。

use std::collections::{HashMap, VecDeque};
use std::io;
use std::net::SocketAddr;
use std::sync::Arc;
use std::sync::atomic::Ordering;
use std::time::{Duration, Instant};

use crate::plane::UdpUp;
use bytes::Bytes;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::sync::mpsc;
use tokio::task::JoinSet;

use super::fec::{self, SendError};
use super::link::{self, ConnLink, Hub, Session};
use super::{Shared, UserEntry, cc, h3peer, hy3, masque, wire};
use crate::Current;
use crate::connerr::{self, Category, Stage};
use crate::idle::Activity;
use crate::limit::{self, Bucket};
use crate::outbound;
use crate::plane::UdpGate;
use crate::target::Target;

/// QUIC 握手的截止。
const HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(10);
/// 没认证的连接等下一个请求的上限（保活会让 QUIC 自己的空闲超时不触发）。
const AUTH_IDLE: Duration = Duration::from_secs(75);
/// 读一个请求（认证请求头、TCP 请求）的截止。
pub(super) const REQUEST_TIMEOUT: Duration = Duration::from_secs(10);
const COPY_BUF: usize = crate::quicuser::QUIC_COPY_BUF;
pub(super) const UDP_MAX: usize = 65535;
/// 一个 UDP 会话里记住的域名解析结果上限，超了清空重来。
const RESOLVED_MAX: usize = 256;
/// 认证成功的状态码。
const STATUS_AUTH_OK: u16 = 233;
/// 认证后读 TCP 请求失败的上报文案（同 Go：`handle stream request` 包着 `read TCP request`，原因 Go 也没留）。
const READ_REQUEST_FAILED: &str = "handle stream request: read TCP request";

pub(super) type H3Conn = h3::server::Connection<h3peer::Conn, Bytes>;
pub(super) type H3Stream = h3::server::RequestStream<h3_quinn::BidiStream<Bytes>, Bytes>;
pub(super) type Resolver = h3::server::RequestResolver<h3peer::Conn, Bytes>;

/// accept 循环：每条新连接按当时那一代的配置握手。
pub(crate) async fn serve(ep: quinn::Endpoint, current: Current<Shared>) {
    while let Some(inc) = ep.accept().await {
        let sh = crate::load(&current);
        let peer = inc.remote_address();
        let rate = Arc::<cc::Rate>::default();
        let connecting = match inc.accept_with(Arc::new(sh.spec.server_config(rate.clone()))) {
            Ok(c) => c,
            Err(e) => {
                sh.stats.report_udp(Stage::Tls, peer, &io::Error::other(e));
                continue;
            }
        };
        tokio::spawn(async move {
            let closed = sh.closed.subscribe();
            let conn = match tokio::time::timeout(HANDSHAKE_TIMEOUT, connecting).await {
                Ok(Ok(c)) => c,
                Ok(Err(e)) => return sh.stats.report_udp(Stage::Tls, peer, &io::Error::other(e)),
                Err(_) => {
                    let e = connerr::timed_out("QUIC 握手超时");
                    return sh.stats.report_udp(Stage::Tls, peer, &e);
                }
            };
            tokio::select! {
                h3 = handle(&conn, &sh, rate) => {
                    if let Some(e) = ended(&conn, h3) {
                        let e = connerr::cause("connection failed", e);
                        sh.stats.report_udp(Stage::Session, peer, &e);
                    }
                }
                () = crate::wait_true(closed) => {}
            }
            conn.close(0u32.into(), b"");
        });
    }
}

/// 连接结束时算失败的原因（同 Go `closeWithError` 那条 "connection failed"）：对端以错误码 0 关、我们自己关的
/// 由上报口跳过，空闲超时在这里跳过（Go `isQUICNormalClose`）；连接还开着而 HTTP/3 没建起来时报 HTTP/3 的错误。
fn ended(conn: &quinn::Connection, h3: Option<io::Error>) -> Option<io::Error> {
    match conn.close_reason() {
        Some(quinn::ConnectionError::TimedOut) => None,
        Some(why) => Some(io::Error::other(why)),
        None => h3,
    }
}

/// 一条 Brutal 连接的速率控制；有每用户上限时还占着预算里的席位。
struct Brutal {
    ctl: Arc<cc::Ctl>,
    _seat: Option<cc::Seat>,
}

/// 返回 HTTP/3 没建起来时的错误；其余的结束原因看连接自己的 close_reason。
async fn handle(
    conn: &quinn::Connection,
    sh: &Arc<Shared>,
    rate: Arc<cc::Rate>,
) -> Option<io::Error> {
    let peer = conn.remote_address();
    let mut qc = h3peer::Conn::new(conn.clone());
    // auto：客户端自己没声明 H3_DATAGRAM 的连接按 turbo 处理，不声明（否则 quic-go 客户端的 hy2 UDP 全断，见 h3peer）
    let mode = match sh.spec.masque {
        masque::Mode::Auto if !qc.peer_datagram(masque::SETTINGS_TIMEOUT).await => {
            masque::Mode::Off
        }
        m => m,
    };
    let mut builder = h3::server::builder();
    if mode != masque::Mode::Off {
        // 标准客户端看到这两项设置才会发 CONNECT-UDP 和数据报
        builder.enable_extended_connect(true).enable_datagram(true);
    }
    let built = builder.build::<_, Bytes>(qc).await;
    // 认证后不再经它收请求，但要留到连接结束：丢掉它会把 QUIC 连接一起关掉
    let mut h = match built {
        Ok(h) => h,
        Err(e) => return Some(io::Error::other(e)),
    };
    let (user, brutal, link, hub) = match authenticate(&mut h, conn, sh, &rate, mode).await {
        None => return None,
        Some(Auth::Hy2(user, brutal, link, hub)) => (user, brutal, link, hub),
        Some(Auth::Masque(user, first, backlog)) => {
            tracing::debug!(%peer, id = user.id, "masque 认证通过");
            tokio::select! {
                () = masque::run(&mut h, backlog, conn, sh, &user, *first) => {}
                () = crate::wait_true(user.kick.subscribe()) => {}
            }
            return None;
        }
    };
    // 连接结束（含任务被取消）时退出会话表 / 会话组
    let _member = Member {
        sh,
        hub: &hub,
        link: &link,
    };
    tracing::debug!(%peer, id = user.id, brutal = brutal.is_some(), "hysteria2 认证通过");
    let adapt = async {
        match &brutal {
            Some(b) if b.ctl.adaptive() => {
                let mut tick = tokio::time::interval(Duration::from_secs(1));
                loop {
                    tick.tick().await;
                    b.ctl.tick(Instant::now(), conn.rtt());
                }
            }
            _ => std::future::pending::<()>().await,
        }
    };
    tokio::select! {
        () = streams(conn, sh, &user, peer) => {}
        () = datagrams(conn, &link, &hub, sh, &user, peer) => {}
        () = crate::wait_true(user.kick.subscribe()) => {}
        () = adapt => {}
    }
    None
}

struct Member<'a> {
    sh: &'a Shared,
    hub: &'a Arc<Hub>,
    link: &'a Arc<ConnLink>,
}

impl Drop for Member<'_> {
    fn drop(&mut self) {
        self.sh.mp.leave(self.hub, self.link);
    }
}

pub(super) fn header<'a>(req: &'a http::Request<()>, name: &str) -> &'a str {
    req.headers()
        .get(name)
        .and_then(|v| v.to_str().ok())
        .unwrap_or_default()
}

pub(super) async fn respond(mut stream: H3Stream, resp: http::Response<()>) {
    if stream.send_response(resp).await.is_ok() {
        let _ = stream.finish().await;
    }
}

/// 伪装站接到的不是认证请求（同 Go `hysteria2RejectHandler` 的另一支）：多半是探测，归 protocol。
pub(super) fn non_auth() -> io::Error {
    io::Error::other("hysteria2 non-auth HTTP/3 request")
}

pub(super) fn not_found() -> http::Response<()> {
    let mut r = http::Response::new(());
    *r.status_mut() = http::StatusCode::NOT_FOUND;
    r
}

/// 一条连接认证成了哪一种。
enum Auth {
    Hy2(Arc<UserEntry>, Option<Brutal>, Arc<ConnLink>, Arc<Hub>),
    /// 第一个 CONNECT-UDP 请求（已认证，还没回应）和等 SETTINGS 期间攒下的请求。
    Masque(Arc<UserEntry>, Box<(H3Stream, Target)>, VecDeque<Resolver>),
}

/// 等认证请求：`POST https://hysteria/auth`，口令在 `Hysteria-Auth`。别的请求、认不出的口令一律回 404（同伪装站）。
/// 成功时按客户端声明的接收速率选拥塞控制（同 Go 版）：声明了且节点没让忽略 → Brutal，否则 BBR。
async fn authenticate(
    h: &mut H3Conn,
    conn: &quinn::Connection,
    sh: &Arc<Shared>,
    rate: &Arc<cc::Rate>,
    mode: masque::Mode,
) -> Option<Auth> {
    let mut backlog: VecDeque<Resolver> = VecDeque::new();
    loop {
        let resolver = match backlog.pop_front() {
            Some(r) => r,
            None => tokio::time::timeout(AUTH_IDLE, h.accept())
                .await
                .ok()?
                .ok()??,
        };
        let Ok(Ok((req, stream))) =
            tokio::time::timeout(REQUEST_TIMEOUT, resolver.resolve_request()).await
        else {
            continue;
        };
        if mode != masque::Mode::Off && masque::is_request(&req) {
            match masque::admit(h, &mut backlog, &req, sh).await {
                Some((user, target)) => {
                    return Some(Auth::Masque(user, Box::new((stream, target)), backlog));
                }
                None => {
                    sh.stats
                        .report_udp(Stage::Session, conn.remote_address(), &non_auth());
                    respond(stream, not_found()).await;
                }
            }
            continue;
        }
        // masque 专用节点不接 hy2 认证，按伪装站处理
        let is_auth = mode != masque::Mode::Only
            && req.method() == http::Method::POST
            && req.uri().host() == Some("hysteria")
            && req.uri().path() == "/auth";
        let user = is_auth
            .then(|| sh.find(header(&req, "hysteria-auth")))
            .flatten();
        let Some(user) = user else {
            // 同 Go hysteria2RejectHandler：照旧回 404（探测者看不出差别），只是先报一条。
            // 认证尝试的凭据哈希（Go MarkAuthAttempt）D5 再加，现在按认证失败报
            let e = if is_auth {
                connerr::mark(Category::Auth, "hysteria2 auth rejected")
            } else {
                non_auth()
            };
            sh.stats
                .report_udp(Stage::Session, conn.remote_address(), &e);
            respond(stream, not_found()).await;
            continue;
        };
        let spec = &sh.spec;
        let rx: u64 = header(&req, "hysteria-cc-rx").parse().unwrap_or(0);
        let brutal = (!spec.ignore_client_bandwidth && rx > 0).then(|| {
            let mut base = rx;
            if spec.send_bps > 0 {
                base = base.min(spec.send_bps);
            }
            if spec.cap_bps > 0 {
                base = base.min(spec.cap_bps);
                let seat =
                    sh.budgets
                        .join(user.id, spec.cap_bps, base, rate.clone(), spec.adaptive);
                Brutal {
                    ctl: seat.ctl.clone(),
                    _seat: Some(seat),
                }
            } else {
                Brutal {
                    ctl: Arc::new(cc::Ctl::new(
                        rate.clone(),
                        base,
                        base,
                        spec.adaptive,
                        Instant::now(),
                    )),
                    _seat: None,
                }
            }
        });
        // 没用 Brutal 时让客户端自己探测上行，否则告诉它节点的接收上限
        let cc_rx = if brutal.is_some() {
            spec.receive_bps.to_string()
        } else {
            "auto".to_owned()
        };
        let mut resp = http::Response::builder()
            .status(STATUS_AUTH_OK)
            .header("hysteria-udp", "true")
            .header("hysteria-cc-rx", cc_rx)
            .header("hysteria-padding", wire::padding(wire::AUTH_PADDING));
        // HY3：节点声明了能力位才写回协商结果（客户端 ∩ 节点），没声明时一个头都不多
        let (mut fec_k, mut mp) = (None, None);
        if !spec.caps.is_empty() {
            let effective = hy3::Caps::parse(header(&req, hy3::HEADER_CAPS)).and(spec.caps);
            resp = resp.header(hy3::HEADER_CAPS, effective.to_string());
            if spec.receive_bps > 0 {
                resp = resp.header(hy3::HEADER_BW, spec.receive_bps.to_string());
            }
            if effective.has(hy3::Caps::FEC) {
                // 组大小由客户端要（它知道自己这边丢不丢包），两个方向用同一个 k
                let k = fec::parse_param(header(&req, fec::HEADER));
                resp = resp.header(fec::HEADER, fec::format_param(k));
                fec_k = Some(k);
            }
            if effective.has(hy3::Caps::MULTIPATH) {
                let redundant = header(&req, link::HEADER_MP)
                    .trim()
                    .eq_ignore_ascii_case(link::MP_REDUNDANT);
                mp = Some((header(&req, link::HEADER_JOIN).trim().to_owned(), redundant));
            }
            if effective.has(hy3::Caps::PORT_POOL) && !spec.port_pool.is_empty() {
                let ports = hy3::pick_ports(
                    &spec.port_pool_secret,
                    header(&req, "hysteria-auth"),
                    &spec.port_pool,
                    hy3::PORT_POOL_SIZE,
                );
                resp = resp.header(
                    hy3::HEADER_PORT_POOL,
                    hy3::format_port_pool(&ports, spec.port_pool_interval),
                );
            }
        }
        let link = Arc::new(ConnLink::new(conn.clone(), fec_k));
        let hub = match mp {
            None => Hub::solo(link.clone()),
            Some((join, redundant)) => {
                let hub = sh.mp.join(link.clone(), user.id, &join, redundant);
                resp = resp.header(link::HEADER_SESSION, hub.token());
                if hub.redundant {
                    resp = resp.header(link::HEADER_MP, link::MP_REDUNDANT);
                }
                hub
            }
        };
        let resp = resp.body(()).expect("响应头都是合法 ASCII");
        respond(stream, resp).await;
        return Some(Auth::Hy2(user, brutal, link, hub));
    }
}

/// 认证后的双向流：每条是一个 TCP 代理请求。
async fn streams(
    conn: &quinn::Connection,
    sh: &Arc<Shared>,
    user: &Arc<UserEntry>,
    peer: SocketAddr,
) {
    // 任务挂在集合上：连接结束时一并取消
    let mut set = JoinSet::new();
    loop {
        tokio::select! {
            biased;
            Some(_) = set.join_next(), if !set.is_empty() => {}
            s = conn.accept_bi() => {
                let Ok((send, recv)) = s else { return };
                set.spawn(tcp(send, recv, sh.clone(), user.clone(), peer));
            }
        }
    }
}

async fn tcp(
    mut send: quinn::SendStream,
    mut recv: quinn::RecvStream,
    sh: Arc<Shared>,
    user: Arc<UserEntry>,
    peer: SocketAddr,
) {
    let deadline = tokio::time::Instant::now() + REQUEST_TIMEOUT;
    let req = match tokio::time::timeout_at(deadline, wire::read_varint(&mut recv)).await {
        Ok(Ok(wire::FRAME_TCP)) => {
            Some(tokio::time::timeout_at(deadline, wire::read_tcp_request(&mut recv)).await)
        }
        _ => None,
    };
    let addr = match req {
        Some(Ok(Ok(addr))) => addr,
        r => {
            let _ = send.reset(0u32.into());
            let _ = recv.stop(0u32.into());
            // 帧类型读不出、不是 TCP 请求：Go 交给 HTTP/3 层，不报。读请求失败才报；
            // 读超时归 timeout（Go 认证后读请求不限时，没有这一支）
            let e = match r {
                None => return,
                Some(Ok(_)) => io::Error::other(READ_REQUEST_FAILED),
                Some(Err(_)) => connerr::timed_out(READ_REQUEST_FAILED),
            };
            return sh.stats.report_udp(Stage::Session, peer, &e);
        }
    };
    let refuse = async |mut send: quinn::SendStream, msg: &str| {
        let _ = send.write_all(&wire::tcp_response(false, msg)).await;
        let _ = send.finish();
    };
    let Some(target) = wire::parse_addr(&addr) else {
        sh.stats
            .report_udp(Stage::Session, peer, &io::Error::other("invalid address"));
        return refuse(send, "invalid address").await;
    };
    // 入场拒绝同 Go：未授权归 auth，设备数、连接数归 limit，拨号失败（plane 已标 upstream）照报
    if user.retired() {
        sh.stats
            .report_udp(Stage::Session, peer, &sh.stats.not_authorized());
        return refuse(send, "user removed").await;
    }
    let Some(_online) = sh.stats.enter(user.id, peer.ip(), user.caps.device_limit()) else {
        sh.stats
            .report_udp(Stage::Session, peer, &sh.stats.device_limit());
        return refuse(send, "device limit reached").await;
    };
    let Some(_conn) = user.caps.conn_permit(user.id) else {
        sh.stats
            .report_udp(Stage::Session, peer, &connerr::conn_limit());
        return refuse(send, "connection limit reached").await;
    };
    let up = match user.caps.dial_tcp(user.id, peer, &target).await {
        Ok(u) => u,
        Err(e) => {
            sh.stats.report_udp(Stage::Session, peer, &e);
            return refuse(send, &e.to_string()).await;
        }
    };
    if send
        .write_all(&wire::tcp_response(true, "Connected"))
        .await
        .is_err()
    {
        return;
    }
    let limiter = sh.limiter(&user);
    let lim = limiter.as_deref();
    let act = Activity::new();
    let (mut ur, mut uw) = up.into_split();
    let uplink = async {
        let mut buf = vec![0u8; COPY_BUF];
        loop {
            let n = match recv.read(&mut buf).await {
                Ok(Some(n)) if n > 0 => n,
                _ => break,
            };
            act.touch();
            if let Some(l) = lim {
                l.wait(n).await;
            }
            if uw.write_all(&buf[..n]).await.is_err() {
                break;
            }
            user.counter.up.fetch_add(n as u64, Ordering::Relaxed);
        }
        // 半关闭：只把「不再发」传给目标
        let _ = uw.shutdown().await;
    };
    let downlink = async {
        let mut buf = vec![0u8; COPY_BUF];
        loop {
            let n = match ur.read(&mut buf).await {
                Ok(0) | Err(_) => break,
                Ok(n) => n,
            };
            act.touch();
            if let Some(l) = lim {
                l.wait(n).await;
            }
            if send.write_all(&buf[..n]).await.is_err() {
                break;
            }
            user.counter.down.fetch_add(n as u64, Ordering::Relaxed);
        }
        let _ = send.finish();
    };
    tokio::select! {
        ((), ()) = async { tokio::join!(uplink, downlink) } => {}
        () = act.idle() => {}
    }
}

/// 认证后的 DATAGRAM：按会话号分给各自的会话任务；队列满了就丢。
async fn datagrams(
    conn: &quinn::Connection,
    link: &Arc<ConnLink>,
    hub: &Arc<Hub>,
    sh: &Arc<Shared>,
    user: &Arc<UserEntry>,
    peer: SocketAddr,
) {
    // 协商了 fec：上行先去掉 fec 头、必要时恢复丢的包，再逐个当 HY2 消息处理
    let mut dec = link.fec().then(fec::Decoder::new);
    let mut batch: Vec<Bytes> = Vec::new();
    loop {
        let Ok(d) = conn.read_datagram().await else {
            return;
        };
        match &mut dec {
            None => batch.push(d),
            // 头不对：同 Go 版，关连接
            Some(dec) => {
                if dec
                    .feed(&d, |p| batch.push(Bytes::copy_from_slice(p)))
                    .is_err()
                {
                    return;
                }
            }
        }
        for d in batch.drain(..) {
            let Some(m) = wire::decode_udp(&d) else {
                continue;
            };
            hub.touch(link);
            let mut tab = crate::lock(&hub.sessions);
            // 没有这个会话，或它的任务已经收尾（空闲回收、上游出错）：新建
            if tab.get(&m.session).is_none_or(|s| s.tx.is_closed()) {
                // 拒了的会话不进表：同一会话号的下一个包再过一遍入场、再报一条（同 Go 每次建会话都过检查）
                let (up, guards) = match user.udp_admit(&sh.stats, peer) {
                    Ok(v) => v,
                    Err(e) => {
                        sh.stats.report_udp(Stage::Session, peer, &e);
                        continue;
                    }
                };
                let (tx, rx) = mpsc::channel(sh.spec.udp_queue);
                let serial = hub.next_serial();
                tokio::spawn(udp_session(
                    (m.session, serial),
                    rx,
                    hub.clone(),
                    user.clone(),
                    (sh.limiter(user), sh.spec.udp_timeout),
                    up,
                    guards,
                ));
                let dup = hub.redundant.then(link::DupFilter::new);
                tab.insert(
                    m.session,
                    Session {
                        tx,
                        defrag: wire::Defrag::default(),
                        dup,
                        serial,
                    },
                );
            }
            let Some(s) = tab.get_mut(&m.session) else {
                continue;
            };
            if let Some(dup) = &mut s.dup
                && dup.seen(m.packet, m.frag_id)
            {
                continue;
            }
            if let Some(data) = s.defrag.feed(&m) {
                let _ = s.tx.try_send((m.addr.to_owned(), data));
            }
        }
    }
}

/// 一个 UDP 会话：自己的上游 socket，空闲 `timeout` 后回收；会话表里的那一半被删（连接 / 会话组结束）也随之收尾。
async fn udp_session(
    (id, serial): (u32, u64),
    mut rx: mpsc::Receiver<(String, Vec<u8>)>,
    hub: Arc<Hub>,
    user: Arc<UserEntry>,
    (lim, timeout): (Option<Arc<Bucket>>, Duration),
    (up, gate): (UdpUp, UdpGate),
    _guards: impl Send + 'static,
) {
    // 域名目标在会话内只解析一次
    let mut resolved: HashMap<String, SocketAddr> = HashMap::new();
    let mut buf = vec![0u8; UDP_MAX];
    let idle = tokio::time::sleep(timeout);
    tokio::pin!(idle);
    loop {
        tokio::select! {
            m = rx.recv() => {
                let Some((addr, data)) = m else { break };
                idle.as_mut().reset(tokio::time::Instant::now() + timeout);
                let Some(t) = wire::parse_addr(&addr) else {
                    continue;
                };
                let out = gate.admit(&t, &data);
                if out.is_empty() {
                    continue;
                }
                let dst = match resolved.get(&addr) {
                    Some(a) => *a,
                    None => {
                        let Some(a) = up.resolve(&t).await.ok().and_then(|v| v.first().copied())
                        else {
                            continue;
                        };
                        if resolved.len() >= RESOLVED_MAX {
                            resolved.clear();
                        }
                        resolved.insert(addr, a);
                        a
                    }
                };
                for p in out.iter() {
                    // 上行超速直接丢，不排队（UDP 排队只会让延迟越积越大）
                    if let Some(l) = &lim
                        && !l.try_within(p.len(), limit::UDP_UPLINK_MAX_DEBT)
                    {
                        continue;
                    }
                    if up.send_to(p, outbound::to_v6(dst)).await.is_ok() {
                        user.counter.up.fetch_add(p.len() as u64, Ordering::Relaxed);
                    }
                }
            }
            r = up.recv_from(&mut buf) => {
                let (n, from) = match r {
                    Ok(v) => v,
                    Err(e) if e.kind() == io::ErrorKind::ConnectionRefused => continue,
                    Err(_) => break,
                };
                idle.as_mut().reset(tokio::time::Instant::now() + timeout);
                if let Some(l) = &lim {
                    l.wait(n).await;
                }
                // 上游 socket 是双栈的：IPv4 来源还原成 IPv4 写法
                let from = SocketAddr::new(from.ip().to_canonical(), from.port()).to_string();
                if !send_udp(&hub, id, &from, &buf[..n]) {
                    break;
                }
                user.counter.down.fetch_add(n as u64, Ordering::Relaxed);
            }
            () = &mut idle => break,
        }
    }
    hub.forget(id, serial);
}

/// 把一个下行包按对端能收的 DATAGRAM 大小分片发出；连接没了返回 false。
fn send_udp(hub: &Hub, session: u32, addr: &str, data: &[u8]) -> bool {
    // 路径 MTU 变小时上限会跟着变：发的时候报过大就按新上限重分一次
    for _ in 0..2 {
        // 对端不收 DATAGRAM：丢
        let Some(max) = hub.max() else {
            return true;
        };
        let (mut too_large, mut lost) = (false, false);
        wire::frag_udp(session, addr, data, max, |b| match hub.send(&b) {
            Ok(()) | Err(SendError::Other) => {}
            Err(SendError::TooLarge) => too_large = true,
            Err(SendError::Lost) => lost = true,
        });
        if lost {
            return false;
        }
        if !too_large {
            break;
        }
    }
    true
}
