//! HY3 的 masque 模式：同一个 HTTP/3 监听上接标准 RFC 9298 CONNECT-UDP。
//!
//! - 握手是扩展 CONNECT：`:protocol = connect-udp`，路径 `/.well-known/masque/udp/{host}/{port}/`；
//!   凭据走 `Proxy-Authorization`（Bearer 口令，或 Basic 的口令部分），查的是 hy2 同一张用户表。
//!   认证不过、请求不合法一律回 404（同伪装站），不暴露代理特征。
//! - UDP 载荷走 HTTP Datagram（RFC 9297）：四分之一流号（varint）‖ Context ID（varint，只认 0）‖ 载荷。
//! - 一条连接要么是 hy2 / HY3，要么是 masque：先认证成哪种就是哪种（数据报只能有一种读法）。

use std::collections::{HashMap, VecDeque};
use std::io;
use std::net::{IpAddr, SocketAddr};
use std::sync::atomic::Ordering;
use std::sync::{Arc, Mutex};
use std::time::Duration;

use base64::Engine;
use bytes::{Bytes, BytesMut};
use h3::ConnectionState;
use tokio::sync::mpsc;
use tokio::task::JoinSet;

use super::conn::{self, H3Conn, H3Stream, Resolver};
use super::{Shared, UserEntry, wire};
use crate::connerr::{self, Category, Stage};
use crate::limit;
use crate::outbound;
use crate::target::Target;

/// `hy3_mode`。
#[derive(Clone, Copy, PartialEq, Eq, Debug, Default)]
pub(crate) enum Mode {
    /// 只接 hy2 / HY3（缺省，配置里写 turbo）。
    #[default]
    Off,
    /// 只接 CONNECT-UDP，hy2 认证按伪装站处理。
    Only,
    /// 两种都接。
    Auto,
}

/// 等对端 SETTINGS 的上限：对端没声明 H3_DATAGRAM 就收不到数据报，CONNECT-UDP 没法用。
pub(super) const SETTINGS_TIMEOUT: Duration = Duration::from_secs(3);
const SETTINGS_POLL: Duration = Duration::from_millis(20);
const PATH_PREFIX: &str = "/.well-known/masque/udp/";

/// 读 `hy3_mode`；`obfs` 是已配的混淆类型名。标准 MASQUE 客户端不会混淆，配了混淆等于谁也连不上，直接报错。
pub(super) fn parse_mode(value: &str, obfs: Option<&str>) -> Result<Mode, String> {
    let mode = match value.to_ascii_lowercase().as_str() {
        "" | "turbo" => return Ok(Mode::Off),
        "masque" => Mode::Only,
        "auto" => Mode::Auto,
        other => {
            return Err(format!(
                "hysteria2 hy3_mode must be turbo, masque or auto, got {other:?}"
            ));
        }
    };
    match obfs {
        Some(typ) => Err(format!(
            "hysteria2 hy3_mode {value} conflicts with obfs {typ}"
        )),
        None => Ok(mode),
    }
}

/// 是不是 CONNECT-UDP：必须是扩展 CONNECT 且 `:protocol` 为 connect-udp，只看路径前缀不算。
pub(super) fn is_request(req: &http::Request<()>) -> bool {
    req.method() == http::Method::CONNECT
        && req.extensions().get::<h3::ext::Protocol>() == Some(&h3::ext::Protocol::CONNECT_UDP)
}

fn hex(b: u8) -> Option<u8> {
    char::from(b)
        .to_digit(16)
        .and_then(|d| u8::try_from(d).ok())
}

/// 解一段路径里的 `%XX`；写法不对或解出来不是 UTF-8 返回 None。
fn unescape(s: &str) -> Option<String> {
    let b = s.as_bytes();
    let mut out = Vec::with_capacity(b.len());
    let mut i = 0;
    while i < b.len() {
        if b[i] == b'%' {
            let (h, l) = (hex(*b.get(i + 1)?)?, hex(*b.get(i + 2)?)?);
            out.push(h << 4 | l);
            i += 3;
        } else {
            out.push(b[i]);
            i += 1;
        }
    }
    String::from_utf8(out).ok()
}

/// 从没解码的请求路径取目标。各段单独解码，主机里编码的「/」不会被当成分段。
pub(super) fn parse_target(path: &str) -> Option<Target> {
    let rest = path.strip_prefix(PATH_PREFIX)?;
    let rest = rest.strip_suffix('/').unwrap_or(rest);
    let mut parts = rest.split('/');
    let (host, port) = (parts.next()?, parts.next()?);
    if parts.next().is_some() {
        return None;
    }
    let host = unescape(host)?;
    let host = host.strip_prefix('[').unwrap_or(&host);
    let host = host.strip_suffix(']').unwrap_or(host);
    if host.is_empty() || port.is_empty() || !port.bytes().all(|c| c.is_ascii_digit()) {
        return None;
    }
    let port = port.parse::<u16>().ok().filter(|p| *p != 0)?;
    Some(match host.parse::<IpAddr>() {
        Ok(ip) => Target::Ip(SocketAddr::new(ip, port)),
        Err(_) => Target::Domain(host.to_owned(), port),
    })
}

/// 从 `Proxy-Authorization` 取口令：Bearer 的令牌，或 Basic 的口令部分。
pub(super) fn credential(header: &str) -> Option<String> {
    let (scheme, value) = header.trim().split_once(' ')?;
    let value = value.trim();
    let out = if scheme.eq_ignore_ascii_case("bearer") {
        value.to_owned()
    } else if scheme.eq_ignore_ascii_case("basic") {
        let raw = base64::engine::general_purpose::STANDARD
            .decode(value)
            .ok()?;
        let raw = String::from_utf8(raw).ok()?;
        raw.split_once(':')?.1.to_owned()
    } else {
        return None;
    };
    (!out.is_empty()).then_some(out)
}

/// 等对端 SETTINGS，返回它是否声明了 H3_DATAGRAM。SETTINGS 靠 `accept` 推进，期间到的请求先存进 `backlog`。
async fn peer_datagrams(h: &mut H3Conn, backlog: &mut VecDeque<Resolver>) -> bool {
    let deadline = tokio::time::sleep(SETTINGS_TIMEOUT);
    tokio::pin!(deadline);
    loop {
        if h.settings().enable_datagram() {
            return true;
        }
        tokio::select! {
            () = &mut deadline => return false,
            () = tokio::time::sleep(SETTINGS_POLL) => {}
            r = h.accept() => match r {
                Ok(Some(r)) => backlog.push_back(r),
                _ => return false,
            },
        }
    }
}

/// 没认证的连接上来了一个 CONNECT-UDP：目标合法、对端能收数据报、口令认得出才接。
pub(super) async fn admit(
    h: &mut H3Conn,
    backlog: &mut VecDeque<Resolver>,
    req: &http::Request<()>,
    sh: &Shared,
) -> Option<(Arc<UserEntry>, Target)> {
    let target = parse_target(req.uri().path())?;
    if !peer_datagrams(h, backlog).await {
        return None;
    }
    let user = sh.find(&credential(conn::header(req, "proxy-authorization"))?)?;
    Some((user, target))
}

/// 四分之一流号 → 该请求的上行队列。
type Table = Arc<Mutex<HashMap<u64, mpsc::Sender<Bytes>>>>;

#[derive(Clone)]
struct Ctx {
    conn: quinn::Connection,
    sh: Arc<Shared>,
    user: Arc<UserEntry>,
    peer: SocketAddr,
    table: Table,
}

/// 一条 masque 连接：之后每个 CONNECT-UDP 请求是一个 UDP 会话（同一用户才接），数据报按流号分给各会话。
pub(super) async fn run(
    h: &mut H3Conn,
    mut backlog: VecDeque<Resolver>,
    conn: &quinn::Connection,
    sh: &Arc<Shared>,
    user: &Arc<UserEntry>,
    first: (H3Stream, Target),
) {
    let ctx = Ctx {
        conn: conn.clone(),
        sh: sh.clone(),
        user: user.clone(),
        peer: conn.remote_address(),
        table: Table::default(),
    };
    // 任务挂在集合上：连接结束时一并取消
    let mut set = JoinSet::new();
    set.spawn(session(ctx.clone(), first.0, first.1));
    loop {
        tokio::select! {
            Some(_) = set.join_next(), if !set.is_empty() => {}
            d = conn.read_datagram() => {
                let Ok(d) = d else { return };
                // 不认识的流号（请求还没到、会话已收尾）、队列满：丢
                if let Some((q, n)) = wire::get_varint(&d)
                    && let Some(tx) = crate::lock(&ctx.table).get(&q)
                {
                    let _ = tx.try_send(d.slice(n..));
                }
            }
            r = next(h, &mut backlog) => {
                let Some(r) = r else { return };
                set.spawn(request(ctx.clone(), r));
            }
        }
    }
}

async fn next(h: &mut H3Conn, backlog: &mut VecDeque<Resolver>) -> Option<Resolver> {
    match backlog.pop_front() {
        Some(r) => Some(r),
        None => h.accept().await.ok()?,
    }
}

/// masque 连接上的后续请求：同一用户的 CONNECT-UDP 才接，别的回 404。
async fn request(ctx: Ctx, r: Resolver) {
    let Ok(Ok((req, stream))) =
        tokio::time::timeout(conn::REQUEST_TIMEOUT, r.resolve_request()).await
    else {
        return;
    };
    let same_user = || {
        let found = ctx
            .sh
            .find(&credential(conn::header(&req, "proxy-authorization"))?)?;
        (found.id == ctx.user.id).then_some(())
    };
    let target = is_request(&req)
        .then(|| parse_target(req.uri().path()))
        .flatten()
        .filter(|_| same_user().is_some());
    match target {
        Some(t) => session(ctx, stream, t).await,
        // 同 Go：交给伪装站的请求都报一条 non-auth
        None => {
            ctx.sh
                .stats
                .report_udp(Stage::Session, ctx.peer, &conn::non_auth());
            conn::respond(stream, conn::not_found()).await;
        }
    }
}

/// 会话收尾时把自己从分发表里摘掉。
struct Entry {
    table: Table,
    quarter: u64,
}

impl Drop for Entry {
    fn drop(&mut self) {
        crate::lock(&self.table).remove(&self.quarter);
    }
}

/// 收尾：结束发送方向；接收方向随流一起丢掉（quinn 丢流时自己发 STOP_SENDING）。
/// 不调 `stop_sending`：h3-quinn 在一次读被取消之后再调它会 panic。
async fn close(mut stream: H3Stream) {
    let _ = stream.finish().await;
}

/// 一个 CONNECT-UDP 会话：目标固定，自己的上游 socket；空闲超时、请求流结束或出错就收尾。
async fn session(ctx: Ctx, mut stream: H3Stream, target: Target) {
    let quarter = stream.id().into_inner() / 4;
    let (tx, mut rx) = mpsc::channel::<Bytes>(ctx.sh.spec.udp_queue);
    // 先登记再回 200：客户端收到 200 之前就可能开始发数据报
    crate::lock(&ctx.table).insert(quarter, tx);
    let _entry = Entry {
        table: ctx.table.clone(),
        quarter,
    };
    let resp = http::Response::builder()
        .status(http::StatusCode::OK)
        .header("capsule-protocol", "?1")
        .body(())
        .expect("响应头都是合法 ASCII");
    if stream.send_response(resp).await.is_err() {
        return;
    }
    let user = &ctx.user;
    let ((up, gate), _guards) = match user.udp_admit(&ctx.sh.stats, ctx.peer) {
        Ok(v) => v,
        Err(e) => {
            ctx.sh.stats.report_udp(Stage::Session, ctx.peer, &e);
            return close(stream).await;
        }
    };
    // 目标固定：路由拒绝、解析不出同 UoT 固定目标那一路，归 upstream（同 Go ListenUDP 失败）
    let dst = if gate.allows(&target) {
        match up.resolve(&target).await {
            Ok(v) => v
                .first()
                .copied()
                .ok_or_else(|| io::Error::other("无地址可连")),
            Err(e) => Err(e),
        }
    } else {
        Err(io::Error::new(
            io::ErrorKind::PermissionDenied,
            "目标被规则拒绝",
        ))
    };
    let dst = match dst {
        Ok(a) => a,
        Err(e) => {
            let e = connerr::mark(Category::Upstream, e);
            ctx.sh.stats.report_udp(Stage::Session, ctx.peer, &e);
            return close(stream).await;
        }
    };
    let dst = outbound::to_v6(dst);
    let lim = ctx.sh.limiter(user);
    let mut head = Vec::with_capacity(9);
    wire::put_varint(&mut head, quarter);
    // Context ID 0：UDP 载荷
    head.push(0);
    let mut buf = vec![0u8; conn::UDP_MAX];
    let timeout = ctx.sh.spec.udp_timeout;
    let idle = tokio::time::sleep(timeout);
    tokio::pin!(idle);
    loop {
        tokio::select! {
            m = rx.recv() => {
                let Some(d) = m else { break };
                // RFC 9298：不认识的 Context ID 丢弃，不断会话
                let Some((0, n)) = wire::get_varint(&d) else { continue };
                idle.as_mut().reset(tokio::time::Instant::now() + timeout);
                for p in gate.admit(&target, &d[n..]).iter() {
                    // 上行超速直接丢，不排队
                    if let Some(l) = &lim
                        && !l.try_within(p.len(), limit::UDP_UPLINK_MAX_DEBT)
                    {
                        continue;
                    }
                    if up.send_to(p, dst).await.is_ok() {
                        user.counter.up.fetch_add(p.len() as u64, Ordering::Relaxed);
                    }
                }
            }
            r = up.recv_from(&mut buf) => {
                let (n, from) = match r {
                    Ok(v) => v,
                    // 目标端口没人听（ICMP 不可达）：Linux 报拒绝，Windows 报重置；会话不断
                    Err(e)
                        if matches!(
                            e.kind(),
                            std::io::ErrorKind::ConnectionRefused
                                | std::io::ErrorKind::ConnectionReset
                        ) =>
                    {
                        continue;
                    }
                    Err(_) => break,
                };
                // CONNECT-UDP 是「已连接」的 UDP：只回目标发来的包
                if from != dst {
                    continue;
                }
                idle.as_mut().reset(tokio::time::Instant::now() + timeout);
                if let Some(l) = &lim {
                    l.wait(n).await;
                }
                let mut out = BytesMut::with_capacity(head.len() + n);
                out.extend_from_slice(&head);
                out.extend_from_slice(&buf[..n]);
                match ctx.conn.send_datagram(out.freeze()) {
                    Ok(()) => {
                        user.counter.down.fetch_add(n as u64, Ordering::Relaxed);
                    }
                    Err(quinn::SendDatagramError::ConnectionLost(_)) => break,
                    // 超过路径上单个 DATAGRAM 的上限等：照 UDP 语义丢掉，不断会话
                    Err(_) => {}
                }
            }
            // 流上只有胶囊（不用）；读到流结束或出错就收尾
            d = stream.recv_data() => {
                if !matches!(d, Ok(Some(_))) {
                    break;
                }
            }
            () = &mut idle => break,
        }
    }
    close(stream).await;
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn mode() {
        assert_eq!(parse_mode("", None), Ok(Mode::Off));
        assert_eq!(parse_mode("Turbo", Some("salamander")), Ok(Mode::Off));
        assert_eq!(parse_mode("masque", None), Ok(Mode::Only));
        assert_eq!(parse_mode("AUTO", None), Ok(Mode::Auto));
        assert_eq!(
            parse_mode("x", None).unwrap_err(),
            "hysteria2 hy3_mode must be turbo, masque or auto, got \"x\""
        );
        assert_eq!(
            parse_mode("masque", Some("salamander")).unwrap_err(),
            "hysteria2 hy3_mode masque conflicts with obfs salamander"
        );
    }

    #[test]
    fn target() {
        let ip = |s: &str| Some(Target::Ip(s.parse().unwrap()));
        let p = |s: &str| parse_target(&format!("{PATH_PREFIX}{s}"));
        assert_eq!(p("192.0.2.1/53/"), ip("192.0.2.1:53"));
        assert_eq!(p("192.0.2.1/53"), ip("192.0.2.1:53"));
        assert_eq!(p("2001%3Adb8%3A%3A1/443/"), ip("[2001:db8::1]:443"));
        assert_eq!(p("%5B2001:db8::1%5D/443/"), ip("[2001:db8::1]:443"));
        assert_eq!(
            p("example.test/8443/"),
            Some(Target::Domain("example.test".into(), 8443))
        );
        for bad in [
            "", "/53/", "h/", "h/0/", "h/65536/", "h/+53/", "h/x/", "h/53/x/", "h%zz/53/",
            "%ff/53/",
        ] {
            assert_eq!(p(bad), None, "{bad}");
        }
        assert_eq!(parse_target("/other/192.0.2.1/53/"), None);
    }

    #[test]
    fn credentials() {
        assert_eq!(credential("Bearer pw").as_deref(), Some("pw"));
        assert_eq!(credential("  bearer   pw  ").as_deref(), Some("pw"));
        // Basic 的「用户:口令」
        assert_eq!(credential("Basic dTpwdzp4").as_deref(), Some("pw:x"));
        for bad in [
            "",
            "Bearer",
            "Bearer ",
            "Basic !!",
            "Basic dQ==",
            "Digest x",
        ] {
            assert_eq!(credential(bad), None, "{bad}");
        }
    }
}
