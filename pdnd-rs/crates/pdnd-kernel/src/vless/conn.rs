//! VLESS / Trojan / VMess 连接：REALITY 或普通 TLS 握手（或裸 TCP）→ 请求头 → 查用户 → TCP 转发（可带 Vision）、UDP 帧转发或 mux。

use std::io;
use std::net::SocketAddr;
use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::Duration;

use pdnd_reality::{
    AsyncStream, CryptoTlsStream, RealityAccept, VisionStream,
    setup_reality_server_stream_observed, setup_tls_server_stream_observed,
};
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::net::TcpListener;
use tokio::sync::watch;

use super::request::{self, CMD_MUX, CMD_TCP, CMD_UDP, MAX_HEADER, Request};
use super::vmess_body::VmessStream;
use super::{Proto, Shared, UserEntry, anytls, mux, naive, proxy, trojan, vmess};
use crate::connerr::{self, Category, Stage};
use crate::idle::Activity;
use crate::limit::Bucket;
use crate::plane::{UdpGate, UdpUp};
use crate::target::Target;
use crate::{Current, defense, fallback, outbound, singmux, transport, wait_true};

const HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(60);
/// 普通 TLS 握手上限，同 Go 版 `inboundHandshakeTimeout`。
const TLS_HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(10);
const BUF: usize = 16 * 1024;
/// VMess 认证失败排空的上限。
const DRAIN_TIMEOUT: Duration = Duration::from_secs(120);
const UDP_MAX: usize = 65535;

/// accept 循环：每个连接按当时的那一代状态处理。
pub(crate) async fn serve(listener: TcpListener, current: Current<Shared>) {
    loop {
        match listener.accept().await {
            Ok((c, peer)) => {
                let sh = current.read().unwrap_or_else(|e| e.into_inner()).clone();
                if crate::defense::deny_by_rules(&sh.stats, peer) {
                    continue;
                }
                let _ = c.set_nodelay(true);
                let Ok(local) = c.local_addr() else { continue };
                if crate::fless::on_relay(&sh.spec, local) {
                    // fless owner 的内部链监听：不过 REALITY，走专用 mTLS
                    tokio::spawn(crate::fless::relay::accept(c, sh));
                    continue;
                }
                tokio::spawn(async move {
                    // 可信前置先读 PROXY 头换成真实来源（D6），换了来源再按封禁规则判一次（同 Go acceptProxyProtocol）
                    if let Some((c, real)) = crate::proxyproto::resolve(c, peer, &sh.stats).await {
                        if real.ip() != peer.ip() && crate::defense::deny_by_rules(&sh.stats, real)
                        {
                            return;
                        }
                        handle(c, real, local, sh).await;
                    }
                });
            }
            Err(e) => {
                tracing::debug!(err = %e, "入站 accept 失败");
                tokio::time::sleep(Duration::from_millis(50)).await;
            }
        }
    }
}

/// mKCP 的 accept 循环（同 Go 版：mKCP 监听器对上层就是普通 listener，之后与 tcp 相同）。
pub(crate) async fn serve_mkcp(
    mut listener: transport::mkcp::Listener,
    local: SocketAddr,
    current: Current<Shared>,
) {
    while let Some((c, peer)) = listener.accept().await {
        let sh = current.read().unwrap_or_else(|e| e.into_inner()).clone();
        if crate::defense::deny_by_rules(&sh.stats, peer) {
            continue;
        }
        tokio::spawn(handle(c, peer, local, sh));
    }
}

/// xhttp-h3 的 accept 循环：每个新连接按当时那一代的证书握手，连接上的请求交给 xhttp。
pub(crate) async fn serve_h3(endpoint: quinn::Endpoint, current: Current<Shared>) {
    while let Some(inc) = endpoint.accept().await {
        let sh = current.read().unwrap_or_else(|e| e.into_inner()).clone();
        let (Some(qc), transport::Network::XhttpH3(x)) = (sh.spec.h3.clone(), &*sh.spec.network)
        else {
            inc.refuse();
            continue;
        };
        let x = x.clone();
        let peer = inc.remote_address();
        tokio::spawn(async move {
            let closed = sh.closed.subscribe();
            let conn = match inc.accept_with(qc) {
                Ok(c) => tokio::time::timeout(TLS_HANDSHAKE_TIMEOUT, c).await,
                Err(e) => return sh.stats.report_udp(Stage::Tls, peer, &io::Error::other(e)),
            };
            let conn = match conn {
                Ok(Ok(c)) => c,
                Ok(Err(e)) => return sh.stats.report_udp(Stage::Tls, peer, &io::Error::other(e)),
                Err(_) => {
                    let e = connerr::timed_out("QUIC 握手超时");
                    return sh.stats.report_udp(Stage::Tls, peer, &e);
                }
            };
            let on = on_conn(peer, &sh, &closed);
            tokio::select! {
                () = transport::h3::serve_conn(conn.clone(), x, on) => {}
                () = wait_true(closed) => conn.close(0u32.into(), b""),
            }
        });
    }
}

async fn handle<S: AsyncStream + 'static>(
    c: S,
    peer: SocketAddr,
    local: SocketAddr,
    sh: Arc<Shared>,
) {
    let closed = sh.closed.subscribe();
    if *closed.borrow() {
        return;
    }
    let grpc = sh.spec.network.is_grpc();
    if let Some(tls) = sh.spec.tls.clone() {
        let Ok(slot) = defense::admit(&sh.stats, peer, &closed).await else {
            return;
        };
        let hs = tokio::time::timeout(
            TLS_HANDSHAKE_TIMEOUT,
            setup_tls_server_stream_observed(
                c,
                |raw| defense::observe_hello(&sh.stats, peer, raw),
                |hello| tls.choose(hello, grpc, sh.spec.fraw.is_some()),
            ),
        )
        .await;
        drop(slot);
        match hs {
            Ok(Ok(mut s)) if sh.spec.proto == Proto::Naive => {
                s.allow_streaming_reads();
                naive::serve(s, peer, sh, closed).await;
            }
            Ok(Ok(mut s)) if sh.spec.proto == Proto::Fraw => {
                s.allow_streaming_reads();
                crate::fraw::serve(s, peer, local, sh, closed).await;
            }
            Ok(Ok(mut s)) if matches!(sh.spec.proto, Proto::Socks | Proto::Http) => {
                s.allow_streaming_reads();
                proxy::serve(s, peer, local, sh, closed).await;
            }
            Ok(Ok(s)) => secured_or_carry(s, peer, sh, closed).await,
            Ok(Err(e)) => sh.stats.report(Stage::Tls, peer, &e),
            Err(_) => sh
                .stats
                .report(Stage::Tls, peer, &connerr::timed_out("TLS 握手超时")),
        }
        return;
    }
    // fless 的附加入口各有自己的 REALITY 配置，按连接落在哪个本地地址选
    let extra = sh.spec.fless.as_ref().and_then(|f| f.endpoint(local.ip()));
    let reality = extra.map_or_else(|| sh.spec.reality.clone(), |e| e.reality.clone());
    let Some(target) = reality else {
        if sh.spec.fless.is_some() {
            // 没有 REALITY 的 fless 只在测试里构造得出来
            return crate::fless::serve(c, peer, local, &sh, closed).await;
        }
        if matches!(sh.spec.proto, Proto::Socks | Proto::Http) {
            proxy::serve(c, peer, local, sh, closed).await;
        } else if sh.spec.network.is_tcp() {
            plain(c, peer, sh, closed).await;
        } else {
            carry(c, peer, sh, closed).await;
        }
        return;
    };
    let Ok(slot) = defense::admit(&sh.stats, peer, &closed).await else {
        return;
    };
    let accept = tokio::time::timeout(
        HANDSHAKE_TIMEOUT,
        setup_reality_server_stream_observed(c, &target, peer, local, |raw| {
            defense::observe_hello(&sh.stats, peer, raw);
        }),
    )
    .await;
    drop(slot);
    match accept {
        Ok(Ok(RealityAccept::Authenticated(mut tls))) if sh.spec.fless.is_some() => {
            tls.allow_streaming_reads();
            crate::fless::serve(*tls, peer, local, &sh, closed).await;
        }
        Ok(Ok(RealityAccept::Authenticated(tls))) => secured_or_carry(*tls, peer, sh, closed).await,
        Ok(Ok(RealityAccept::Forwarded(fallback, why))) => {
            // 先报失败：透传会话可能持续到对端断开，观测不能等它（同 Go）
            sh.stats
                .report(Stage::Tls, peer, &defense::reality_reject(why));
            // 来源的回落名额（Go realityHost.Fallback）：超限直接关
            let Ok(_fb) = defense::Source::of(&sh.stats, peer).acquire() else {
                return;
            };
            tokio::select! {
                () = fallback => {}
                () = wait_true(closed) => {}
            }
        }
        Ok(Err(e)) => sh.stats.report(Stage::Tls, peer, &e),
        Err(_) => sh
            .stats
            .report(Stage::Tls, peer, &connerr::timed_out("REALITY 握手超时")),
    }
}

/// 读请求头的结果。
enum Header {
    /// 用户已认证：请求、用户与头后面已读到的数据。
    Accepted(Request, Arc<UserEntry>, Vec<u8>),
    /// 认证判定失败（版本字节不对、UUID 不在名单）：交给回落，带上已读到的全部字节。
    Rejected(Vec<u8>),
}

/// 对已读到的请求头的判定。
pub(super) enum Step {
    /// 还要再读。
    More,
    /// 认证判定失败：交给回落。带着按 Go 文案与分类标好的原因，先报再回落。
    Rejected(io::Error),
    /// 认证通过：请求、用户、头占用的字节数。
    Accepted(Request, Arc<UserEntry>, usize),
}

/// VLESS：同 Go 版 `vless_fallback.go`，首字节一到就判版本，前 17 字节一到就查用户，
/// 这两种失败交给回落；之后的格式错误（flow、命令、地址）照旧断开。
fn judge_vless(b: &[u8], sh: &Shared) -> Result<Step, String> {
    if b[0] != 0 {
        return Ok(Step::Rejected(io::Error::other("vless 版本字节不对")));
    }
    let Some(uuid) = b.get(1..17) else {
        return Ok(Step::More);
    };
    let Some(user) = sh.lookup(uuid) else {
        let e = connerr::mark(Category::Auth, "vless 用户未授权");
        return Ok(Step::Rejected(e));
    };
    Ok(match request::parse(b)? {
        Some((req, used)) => Step::Accepted(req, user, used),
        None => Step::More,
    })
}

/// 认证前读请求头的时限：vless 60 秒；trojan 同 Go 版 10 秒。
fn header_timeout(sh: &Shared) -> Duration {
    match sh.spec.proto {
        Proto::Trojan => trojan::HEADER_TIMEOUT,
        Proto::Vmess => vmess::HEADER_TIMEOUT,
        _ => HANDSHAKE_TIMEOUT,
    }
}

/// 读请求头，按协议判定；认证判定失败带上已读到的全部字节交给回落。
async fn read_header<S: AsyncRead + Unpin>(
    s: &mut S,
    sh: &Shared,
    peer: SocketAddr,
) -> io::Result<Header> {
    let bad = |m: String| io::Error::new(io::ErrorKind::InvalidData, m);
    let mut buf = Vec::with_capacity(BUF);
    let mut chunk = vec![0u8; BUF];
    loop {
        let n = s.read(&mut chunk).await?;
        if n == 0 {
            // 一个字节都没收到就关了是正常关闭（不报），收了半截才算截断
            return Err(if buf.is_empty() {
                pdnd_reality::clean_eof("EOF")
            } else {
                io::ErrorKind::UnexpectedEof.into()
            });
        }
        buf.extend_from_slice(&chunk[..n]);
        let step = match sh.spec.proto {
            Proto::Vless => judge_vless(&buf, sh),
            Proto::Trojan => trojan::judge(&buf, sh),
            Proto::Vmess => vmess::judge(&buf, sh),
            Proto::Anytls => Ok(anytls::judge(&buf, sh)),
            // naive 走 HTTP 服务，不读这种请求头
            Proto::Naive | Proto::Socks | Proto::Http | Proto::Fless | Proto::Fraw => {
                Ok(Step::Rejected(io::Error::other(format!(
                    "{} 不读这种请求头",
                    sh.spec.proto.name()
                ))))
            }
        };
        match step.map_err(bad)? {
            Step::More => {}
            Step::Rejected(why) => {
                // 先报失败：回落会话可能持续到对端断开或空闲超时，观测不能等它（同 Go）
                sh.stats.report(Stage::Session, peer, &why);
                return Ok(Header::Rejected(buf));
            }
            Step::Accepted(req, user, used) => {
                return Ok(Header::Accepted(req, user, buf.split_off(used)));
            }
        }
        let max = if sh.spec.proto == Proto::Vmess {
            vmess::MAX_HEADER
        } else {
            MAX_HEADER
        };
        if buf.len() > max {
            return Err(bad("请求头过长".into()));
        }
    }
}

/// 读头并分流：认证通过返回请求；认证失败交给回落（阻塞到回落会话结束），其余失败直接断开。
/// `h2`：TLS 协商出了 h2，回落按 HTTP/2 服务。
async fn accept_header<S>(
    mut s: S,
    h2: bool,
    peer: SocketAddr,
    sh: &Shared,
    closed: &watch::Receiver<bool>,
) -> Option<(S, Request, Arc<UserEntry>, Vec<u8>)>
where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let got = tokio::time::timeout(header_timeout(sh), read_header(&mut s, sh, peer)).await;
    report_header(&got, peer, sh);
    match got {
        Ok(Ok(Header::Accepted(req, user, rest))) => Some((s, req, user, rest)),
        // VMess 没有回落：认证失败、头解不开、重放、读头超时都排空到对端关（同 Go 版 drainAfterReport）
        Ok(Ok(Header::Rejected(_))) | Err(_) if sh.spec.proto == Proto::Vmess => {
            drain(s, closed).await;
            None
        }
        Ok(Ok(Header::Rejected(prefix))) => {
            let src = &defense::Source::of(&sh.stats, peer);
            tokio::select! {
                () = fallback::serve(s, prefix, h2, sh.spec.fallback.as_deref(), src) => {}
                () = wait_true(closed.clone()) => {}
            }
            None
        }
        _ => None,
    }
}

/// 读头出错或超时时上报（认证判定失败在 read_header 里已报过）。
fn report_header(
    got: &Result<io::Result<Header>, tokio::time::error::Elapsed>,
    peer: SocketAddr,
    sh: &Shared,
) {
    match got {
        Ok(Err(e)) => sh.stats.report(Stage::Session, peer, e),
        Err(_) => sh
            .stats
            .report(Stage::Session, peer, &connerr::timed_out("读请求头超时")),
        Ok(Ok(_)) => {}
    }
}

/// 排空到对端关闭（不回任何字节，不给探测者特征），最长 120 秒。
async fn drain<S: AsyncRead + Unpin>(mut s: S, closed: &watch::Receiver<bool>) {
    let mut sink = tokio::io::sink();
    tokio::select! {
        _ = tokio::time::timeout(DRAIN_TIMEOUT, tokio::io::copy(&mut s, &mut sink)) => {}
        () = wait_true(closed.clone()) => {}
    }
}

/// 认证之后的命令检查。
fn admit(req: &Request, peer: SocketAddr, sh: &Shared) -> bool {
    match (req.cmd, req.vision) {
        (CMD_TCP | CMD_MUX, _) | (CMD_UDP, false) => true,
        _ => {
            // 同 Go 版：Vision 下的裸 UDP 上游客户端本就不发，UDP 走 mux（XUDP）
            let e =
                io::Error::other("vless flow xtls-rprx-vision 不支持裸 UDP 命令，请使用 XUDP/mux");
            sh.stats.report(Stage::Session, peer, &e);
            false
        }
    }
}

async fn plain<S: AsyncStream>(
    c: S,
    peer: SocketAddr,
    sh: Arc<Shared>,
    closed: watch::Receiver<bool>,
) {
    let Some((c, req, user, rest)) = accept_header(c, false, peer, &sh, &closed).await else {
        return;
    };
    if req.vision {
        let e = io::Error::other("vless Vision 只在 TLS / REALITY 上收");
        return sh.stats.report(Stage::Session, peer, &e);
    }
    if !admit(&req, peer, &sh) {
        return;
    }
    run(c, rest, req, user, peer, &sh, closed).await;
}

/// 安全层握完：tcp 直接读 VLESS 头，其余传输先过 HTTP 承载。
async fn secured_or_carry<S: AsyncStream + 'static>(
    mut tls: CryptoTlsStream<S>,
    peer: SocketAddr,
    sh: Arc<Shared>,
    closed: watch::Receiver<bool>,
) {
    if sh.spec.network.is_tcp() {
        secured(tls, peer, sh, closed).await;
    } else {
        tls.allow_streaming_reads();
        carry(tls, peer, sh, closed).await;
    }
}

/// ws / httpupgrade / grpc / h2 / xhttp：在连接上跑 HTTP 承载，每条传输流各跑一个 VLESS 会话。
async fn carry<S>(s: S, peer: SocketAddr, sh: Arc<Shared>, closed: watch::Receiver<bool>)
where
    S: AsyncRead + AsyncWrite + Unpin + Send + 'static,
{
    let net = sh.spec.network.clone();
    let on = on_conn(peer, &sh, &closed);
    tokio::select! {
        () = transport::serve(s, net, on) => {}
        () = wait_true(closed) => {}
    }
}

/// 每条传输流各起一个 VLESS 会话。
fn on_conn(
    peer: SocketAddr,
    sh: &Arc<Shared>,
    closed: &watch::Receiver<bool>,
) -> transport::OnConn {
    let (sh, closed) = (sh.clone(), closed.clone());
    Arc::new(move |st, auth| {
        tokio::spawn(carried(st, auth, peer, sh.clone(), closed.clone()));
    })
}

/// 传输流上的 VLESS 会话：认证失败直接断开（回落只在 tcp 上，同 Go 版）；Vision 只在 tcp 上收。
async fn carried(
    mut s: transport::Stream,
    auth: Option<transport::AuthHook>,
    peer: SocketAddr,
    sh: Arc<Shared>,
    closed: watch::Receiver<bool>,
) {
    let got = tokio::time::timeout(header_timeout(&sh), read_header(&mut s, &sh, peer)).await;
    report_header(&got, peer, &sh);
    let Ok(Ok(Header::Accepted(req, user, rest))) = got else {
        if sh.spec.proto == Proto::Vmess && matches!(got, Ok(Ok(Header::Rejected(_))) | Err(_)) {
            drain(s, &closed).await;
        }
        return;
    };
    // 同 Go 版 SetReadDeadline 清零：认证通过，xhttp 会话不再占未认证名额
    if let Some(auth) = auth {
        auth();
    }
    if req.vision {
        let e = io::Error::other("vless Vision 只在 tcp 传输上收");
        return sh.stats.report(Stage::Session, peer, &e);
    }
    if !admit(&req, peer, &sh) {
        return;
    }
    run(s, rest, req, user, peer, &sh, closed).await;
}

/// REALITY 或普通 TLS 握手之后。
async fn secured<S: AsyncStream>(
    tls: CryptoTlsStream<S>,
    peer: SocketAddr,
    sh: Arc<Shared>,
    closed: watch::Receiver<bool>,
) {
    let h2 = tls.alpn_protocol() == Some(b"h2");
    let Some((mut tls, req, user, rest)) = accept_header(tls, h2, peer, &sh, &closed).await else {
        return;
    };
    if !admit(&req, peer, &sh) {
        return;
    }
    if req.vision {
        // Vision 自己写 VLESS 响应头，头后数据按 Vision 填充解开
        match VisionStream::new_server(tls, req.uuid, &rest) {
            Ok(v) => dispatch(v, Vec::new(), false, req, user, peer, &sh, closed).await,
            Err(e) => sh.stats.report(Stage::Session, peer, &e),
        }
    } else {
        tls.allow_streaming_reads();
        run(tls, rest, req, user, peer, &sh, closed).await;
    }
}

/// VMess 先包一层 body 编解码（头后已读到的字节交给它解），其余协议直接转发。
async fn run<S>(
    s: S,
    rest: Vec<u8>,
    mut req: Request,
    user: Arc<UserEntry>,
    peer: SocketAddr,
    sh: &Shared,
    closed: watch::Receiver<bool>,
) where
    S: AsyncRead + AsyncWrite + Unpin,
{
    match req.vmess.take() {
        Some(b) => {
            let v = VmessStream::new(s, &b, rest, req.cmd == CMD_UDP);
            dispatch(v, Vec::new(), true, req, user, peer, sh, closed).await;
        }
        None => dispatch(s, rest, true, req, user, peer, sh, closed).await,
    }
}

/// 拨目标并转发。`initial` 是头后已读到的客户端数据；`respond` 为真时先回响应
/// （VLESS 回 `[0, 0]`；VMess 冲刷出 AEAD 响应头；trojan 没有）。
#[allow(clippy::too_many_arguments)]
pub(super) async fn dispatch<S>(
    mut s: S,
    initial: Vec<u8>,
    respond: bool,
    req: Request,
    user: Arc<UserEntry>,
    peer: SocketAddr,
    sh: &Shared,
    closed: watch::Receiver<bool>,
) where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let proto = sh.spec.proto;
    if proto == Proto::Anytls {
        // 设备数、连接数按子流算（同 Go 版）
        anytls::serve(s, initial, user, peer, sh, closed).await;
        return;
    }
    let respond = respond && proto != Proto::Trojan;
    let kick = user.kick.subscribe();
    let Some(_online) = sh.stats.enter(user.id, peer.ip(), user.caps.device_limit()) else {
        return sh
            .stats
            .report(Stage::Session, peer, &connerr::device_limit(proto.name()));
    };
    let limiter = sh.limiter(&user);
    if req.cmd == CMD_MUX {
        if respond && let Err(e) = write_response(&mut s, proto, &req.reply).await {
            return sh.stats.report(Stage::Session, peer, &e);
        }
        let who = (user, peer, sh.stats.clone());
        mux::serve(s, initial, who, limiter, kick, closed).await;
        return;
    }
    let Some(target) = req.target else { return };
    let outer = matches!(proto, Proto::Vless | Proto::Trojan | Proto::Vmess);
    if outer && req.cmd == CMD_TCP && singmux::is_dest(&target) {
        if respond && let Err(e) = write_response(&mut s, proto, &req.reply).await {
            return sh.stats.report(Stage::Session, peer, &e);
        }
        let ctx = singmux::Ctx {
            user,
            limiter,
            kick,
            closed,
            peer,
            proto: proto.name(),
            stats: sh.stats.clone(),
        };
        return singmux::serve(s, initial, ctx).await;
    }
    // mux 会话本身不占名额，其中每个子流各占一条（见 mux.rs）
    let Some(_conn) = user.caps.conn_permit(user.id) else {
        return sh
            .stats
            .report(Stage::Session, peer, &connerr::conn_limit());
    };
    let lim = limiter.as_deref();
    let gate = user.caps.udp_gate(user.id, peer);
    if req.cmd == CMD_UDP && sh.spec.proto == Proto::Trojan {
        trojan::udp(s, initial, (&user, &gate), lim, kick, closed).await;
        return;
    }
    let act = Activity::new();
    if req.cmd == CMD_UDP {
        if !gate.allows(&target) {
            let e = connerr::mark(Category::Upstream, "UDP 目标被分流规则拒绝");
            return sh.stats.report(Stage::Session, peer, &e);
        }
        let up = tokio::select! {
            r = connect_udp(&gate, &target) => r,
            () = wait_true(kick.clone()) => return,
            () = wait_true(closed.clone()) => return,
        };
        let up = match up {
            Ok(u) => u,
            Err(e) => {
                let e = connerr::mark(Category::Upstream, e);
                return sh.stats.report(Stage::Session, peer, &e);
            }
        };
        if respond && let Err(e) = write_response(&mut s, proto, &req.reply).await {
            return sh.stats.report(Stage::Session, peer, &e);
        }
        let (r, w) = tokio::io::split(s);
        let up_fut = udp_uplink(r, (&up, &gate, &target), initial, &user, &act, lim);
        let down_fut = udp_downlink(&up, w, &user, &act, lim);
        pump(up_fut, down_fut, kick, closed, &act).await;
        return;
    }
    let up = tokio::select! {
        r = user.caps.dial_tcp(user.id, peer, &target) => r,
        () = wait_true(kick.clone()) => return,
        () = wait_true(closed.clone()) => return,
    };
    let up = match up {
        Ok(u) => u,
        // 拨号失败已由 Plane 标成 upstream
        Err(e) => return sh.stats.report(Stage::Session, peer, &e),
    };
    if respond && let Err(e) = write_response(&mut s, proto, &req.reply).await {
        return sh.stats.report(Stage::Session, peer, &e);
    }
    let (cr, cw) = tokio::io::split(s);
    let (ur, uw) = up.into_split();
    let up_fut = copy(cr, uw, initial, &user.counter.up, &act, lim);
    let down_fut = copy(ur, cw, Vec::new(), &user.counter.down, &act, lim);
    pump(up_fut, down_fut, kick, closed, &act).await;
}

async fn write_response<S: AsyncWrite + Unpin>(
    s: &mut S,
    proto: Proto,
    reply: &[u8],
) -> io::Result<()> {
    // VMess 的响应头已在流里排队，冲刷即发出
    if proto == Proto::Vless {
        s.write_all(&[0, 0]).await?;
    }
    // socks / http 代理：拨通后才回成功应答
    s.write_all(reply).await?;
    s.flush().await
}

/// 两个方向跑到都结束，或出错、被踢、换代、空闲超时。
pub(super) async fn pump<A, B>(
    up: A,
    down: B,
    kick: watch::Receiver<bool>,
    closed: watch::Receiver<bool>,
    act: &Activity,
) where
    A: Future<Output = io::Result<()>>,
    B: Future<Output = io::Result<()>>,
{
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
            () = wait_true(kick.clone()) => break,
            () = wait_true(closed.clone()) => break,
            () = act.idle() => break,
        }
    }
}

/// 单向拷贝并计数；读到 EOF 时半关对端。
pub(super) async fn copy<R, W>(
    mut r: R,
    mut w: W,
    initial: Vec<u8>,
    counter: &AtomicU64,
    act: &Activity,
    lim: Option<&Bucket>,
) -> io::Result<()>
where
    R: AsyncRead + Unpin,
    W: AsyncWrite + Unpin,
{
    if !initial.is_empty() {
        if let Some(l) = lim {
            l.wait(initial.len()).await;
        }
        w.write_all(&initial).await?;
        w.flush().await?;
        counter.fetch_add(initial.len() as u64, Ordering::Relaxed);
    }
    let mut buf = vec![0u8; BUF];
    loop {
        let n = r.read(&mut buf).await?;
        if n == 0 {
            return w.shutdown().await;
        }
        act.touch();
        if let Some(l) = lim {
            l.wait(n).await;
        }
        w.write_all(&buf[..n]).await?;
        // TLS / Vision 写进会话后要冲刷才真正发出
        w.flush().await?;
        counter.fetch_add(n as u64, Ordering::Relaxed);
    }
}

/// UDP 固定目标：解析一次，上游 connect 到它（只收它的回包）。
pub(super) async fn connect_udp(gate: &UdpGate, t: &Target) -> io::Result<UdpUp> {
    let s = gate.upstream()?;
    let addr = *s
        .resolve(t)
        .await?
        .first()
        .ok_or_else(|| io::Error::other("无地址可连"))?;
    s.connect(outbound::to_v6(addr)).await?;
    Ok(s)
}

/// 客户端 → 目标：`u16 长度 | 数据` 一帧一个包。
async fn udp_uplink<R: AsyncRead + Unpin>(
    mut r: R,
    (up, gate, target): (&UdpUp, &UdpGate, &Target),
    mut pending: Vec<u8>,
    user: &UserEntry,
    act: &Activity,
    lim: Option<&Bucket>,
) -> io::Result<()> {
    let mut chunk = vec![0u8; BUF];
    loop {
        while pending.len() >= 2 {
            let len = usize::from(u16::from_be_bytes([pending[0], pending[1]]));
            if pending.len() < 2 + len {
                break;
            }
            if let Some(l) = lim {
                l.wait(len).await;
            }
            // 单包发送失败（目标不可达等）不断整条连接；规则要嗅探时头几个包先攒在闸门里
            for p in gate.admit(target, &pending[2..2 + len]).iter() {
                let _ = up.send(p).await;
                user.counter.up.fetch_add(p.len() as u64, Ordering::Relaxed);
            }
            pending.drain(..2 + len);
        }
        let n = r.read(&mut chunk).await?;
        if n == 0 {
            return Ok(());
        }
        act.touch();
        pending.extend_from_slice(&chunk[..n]);
    }
}

/// 目标 → 客户端：每个回包加长度前缀写回。
async fn udp_downlink<W: AsyncWrite + Unpin>(
    up: &UdpUp,
    mut w: W,
    user: &UserEntry,
    act: &Activity,
    lim: Option<&Bucket>,
) -> io::Result<()> {
    let mut buf = vec![0u8; UDP_MAX];
    let mut out = Vec::with_capacity(UDP_MAX + 2);
    loop {
        let n = match up.recv(&mut buf).await {
            Ok(n) => n,
            // ICMP 不可达在部分系统上会作为下一次 recv 的错误报上来，忽略
            Err(e) if e.kind() == io::ErrorKind::ConnectionRefused => continue,
            Err(e) => return Err(e),
        };
        act.touch();
        if let Some(l) = lim {
            l.wait(n).await;
        }
        out.clear();
        out.extend_from_slice(&u16::try_from(n).unwrap_or(u16::MAX).to_be_bytes());
        out.extend_from_slice(&buf[..n]);
        w.write_all(&out).await?;
        w.flush().await?;
        user.counter.down.fetch_add(n as u64, Ordering::Relaxed);
    }
}
