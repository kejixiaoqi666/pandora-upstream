//! juicity 的连接处理：握手 → 第一条单向流认证 → 每条双向流一个 TCP 代理或一组 UDP 转发。

use std::collections::HashMap;
use std::io;
use std::net::SocketAddr;
use std::sync::atomic::Ordering;
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use crate::plane::UdpUp;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWriteExt};
use tokio::sync::mpsc;
use tokio::task::JoinSet;

use super::Shared;
use crate::Current;
use crate::connerr::{self, Category, Stage};
use crate::idle::Activity;
use crate::limit::Bucket;
use crate::outbound;
use crate::quicuser::{UdpSeat, UserEntry};
use crate::stats::Stats;
use crate::target::Target;

const VERSION: u8 = 0;
const CMD_AUTHENTICATE: u8 = 0;
const NETWORK_TCP: u8 = 1;
const NETWORK_UDP: u8 = 3;
/// 认证体：版本、命令、UUID 16、token 32。
pub(crate) const AUTH_BYTES: usize = 2 + 16 + 32;
/// 域名最长 253（同 Go）。
const DOMAIN_MAX: usize = 253;

/// 握手、等认证流、读请求头的截止。
const HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(10);
/// 一条 UDP 路由没有上行也没有下行多久就回收。
const UDP_IDLE: Duration = Duration::from_secs(300);
/// 域名目标的解析结果在路由内复用多久。
const RESOLVE_TTL: Duration = Duration::from_secs(30);
const COPY_BUF: usize = crate::quicuser::QUIC_COPY_BUF;
const UDP_MAX: usize = 65535;
/// 一条 UDP 流上等着写回客户端的帧数；满了下行读就等（背压）。
const DOWNLINK_QUEUE: usize = 64;

// 关连接的错误码与文案同 Go 版。
const NO_AUTH_STREAM: (u32, &str) = (0x100, "authentication stream required");
const AUTH_FAILED: (u32, &str) = (0x101, "authentication failed");
const DEVICE_LIMIT: (u32, &str) = (0x102, "device limit");
const USER_REMOVED: (u32, &str) = (0x103, "user removed");
const DONE: (u32, &str) = (0, "connection complete");
/// 关连接的码与文案。
type Close = (u32, &'static str);
/// 等认证流出错、超时上报的文案（同 Go 的前缀）。
const AUTH_STREAM: &str = "juicity authentication stream";

/// accept 循环：每条新连接按当时那一代的配置握手。
pub(crate) async fn serve(ep: quinn::Endpoint, current: Current<Shared>) {
    while let Some(inc) = ep.accept().await {
        let sh = crate::load(&current);
        let peer = inc.remote_address();
        let connecting = match inc.accept_with(sh.spec.server.clone()) {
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
            let (code, reason) = tokio::select! {
                r = handle(&conn, &sh) => r,
                () = crate::wait_true(closed) => (0, "server closed"),
            };
            tracing::debug!(%peer, code, reason, "juicity 连接关闭");
            conn.close(code.into(), reason.as_bytes());
        });
    }
}

/// 跑一条连接，返回关闭码与原因。认证、入场失败同 Go 报一条；连接结束不报（同 Go）。
async fn handle(conn: &quinn::Connection, sh: &Arc<Shared>) -> Close {
    let peer = conn.remote_address();
    let report = |e: io::Error| sh.stats.report_udp(Stage::Session, peer, &e);
    let user = match authenticate(conn, sh).await {
        Ok(u) => u,
        Err((close, e)) => {
            report(e);
            return close;
        }
    };
    // 设备数按连接占：连接在就算在线
    let Some(_online) = sh.stats.enter(user.id, peer.ip(), user.caps.device_limit()) else {
        report(sh.stats.device_limit());
        return DEVICE_LIMIT;
    };
    // 认证过了、还没入场就被移出名单（Go errSessionRevoked）
    if user.retired() {
        report(connerr::mark(Category::Auth, "用户已被移出名单"));
        return USER_REMOVED;
    }
    tracing::debug!(%peer, id = user.id, "juicity 认证通过");
    // 任务挂在集合上：连接结束时一并取消
    let mut set = JoinSet::new();
    let mut kick = std::pin::pin!(crate::wait_true(user.kick.subscribe()));
    loop {
        tokio::select! {
            biased;
            () = &mut kick => return USER_REMOVED,
            Some(_) = set.join_next(), if !set.is_empty() => {}
            s = conn.accept_bi() => {
                let Ok((send, recv)) = s else { return DONE };
                set.spawn(stream(send, recv, sh.clone(), user.clone(), peer));
            }
        }
    }
}

/// 等第一条单向流并读认证体；失败时带上关给客户端的码。
async fn authenticate(
    conn: &quinn::Connection,
    sh: &Shared,
) -> Result<Arc<UserEntry>, (Close, io::Error)> {
    let mut uni = match tokio::time::timeout(HANDSHAKE_TIMEOUT, conn.accept_uni()).await {
        Ok(Ok(s)) => s,
        Ok(Err(e)) => {
            let e = connerr::cause(AUTH_STREAM, io::Error::other(e));
            return Err((NO_AUTH_STREAM, e));
        }
        Err(_) => return Err((NO_AUTH_STREAM, connerr::timed_out(AUTH_STREAM))),
    };
    let mut auth = [0u8; AUTH_BYTES];
    // 同 Go io.ReadFull：一个字节没发就关算正常关闭，发了半截算截断
    let read = tokio::time::timeout(HANDSHAKE_TIMEOUT, connerr::read_full(&mut uni, &mut auth))
        .await
        .unwrap_or_else(|_| Err(connerr::timed_out(AUTH_STREAM)));
    let user = read
        .and_then(|()| verify(conn, sh, &auth))
        .map_err(|e| (AUTH_FAILED, e))?;
    // 认证流上后面的内容不看
    let _ = uni.stop(0u32.into());
    Ok(user)
}

/// 校验认证体：token 是 TLS exporter（label = UUID 原文，context = 规范 UUID 文本）。错误文案同 Go。
fn verify(
    conn: &quinn::Connection,
    sh: &Shared,
    auth: &[u8; AUTH_BYTES],
) -> io::Result<Arc<UserEntry>> {
    if auth[..2] != [VERSION, CMD_AUTHENTICATE] {
        return Err(invalid("unsupported juicity authentication header"));
    }
    let (uuid, token) = auth[2..].split_at(16);
    let key = crate::tuic::uuid_str(uuid.try_into().expect("16 字节"));
    // 认证尝试的凭据哈希（Go MarkAuthAttempt）D5 再加，现在按认证失败报
    let user = sh
        .find(&key)
        .ok_or_else(|| connerr::mark(Category::Auth, "unknown juicity user"))?;
    let bad = || connerr::mark(Category::Auth, "invalid juicity token");
    let mut want = [0u8; 32];
    // 导出失败同 token 不对（tuic 同此）
    conn.export_keying_material(&mut want, uuid, key.as_bytes())
        .map_err(|_| bad())?;
    // 逐字节或起来再比，不因前缀相同而提前返回
    let diff = want.iter().zip(token).fold(0u8, |d, (a, b)| d | (a ^ b));
    if diff == 0 { Ok(user) } else { Err(bad()) }
}

fn invalid(msg: impl Into<Box<dyn std::error::Error + Send + Sync>>) -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, msg)
}

/// 读一个地址（SOCKS 式：1 = IPv4，3 = 域名，4 = IPv6）；域名转小写，端口 0 不收。
pub(crate) async fn read_addr<R: AsyncRead + Unpin>(r: &mut R) -> io::Result<Target> {
    let mut b = [0u8; 2 + DOMAIN_MAX + 2];
    // 每段同 Go io.ReadFull：段首就关算正常关闭，读了半截算截断
    connerr::read_full(r, &mut b[..1]).await?;
    let (from, n) = match b[0] {
        1 => (1, 7),
        4 => (1, 19),
        3 => {
            connerr::read_full(r, &mut b[1..2]).await?;
            let len = usize::from(b[1]);
            if len == 0 || len > DOMAIN_MAX {
                return Err(invalid("juicity domain length is invalid"));
            }
            (2, 2 + len + 2)
        }
        t => return Err(invalid(format!("juicity address type {t} is unsupported"))),
    };
    connerr::read_full(r, &mut b[from..n]).await?;
    let t = match Target::parse(&b[..n]) {
        Some((Target::Domain(h, p), _)) => Target::Domain(h.to_ascii_lowercase(), p),
        Some((t, _)) => t,
        None => return Err(invalid("juicity address is invalid")),
    };
    let port = match &t {
        Target::Ip(a) => a.port(),
        Target::Domain(_, p) => *p,
    };
    if port == 0 {
        return Err(invalid("juicity destination port is zero"));
    }
    Ok(t)
}

/// 一条双向流：1 字节网络类型 + 地址，然后按类型走。出错只关这条流，同 Go 报一条。
async fn stream(
    mut send: quinn::SendStream,
    mut recv: quinn::RecvStream,
    sh: Arc<Shared>,
    user: Arc<UserEntry>,
    peer: SocketAddr,
) {
    // 请求头读超时归 timeout（Go 这里没有截止）
    let head = tokio::time::timeout(HANDSHAKE_TIMEOUT, async {
        let mut network = [0u8; 1];
        connerr::read_full(&mut recv, &mut network).await?;
        Ok::<_, io::Error>((network[0], read_addr(&mut recv).await?))
    })
    .await
    .unwrap_or_else(|_| Err(connerr::timed_out("juicity stream request")));
    let limiter = sh.limiter(&user);
    let done = match head {
        Ok((NETWORK_TCP, target)) => match user.caps.conn_permit(user.id) {
            Some(_conn) => {
                tcp(
                    &mut send,
                    &mut recv,
                    &user,
                    limiter.as_deref(),
                    (peer, &target),
                )
                .await
            }
            None => Err(connerr::conn_limit()),
        },
        // 流头上的地址只是客户端报的缺省目标，每个包自带目标
        Ok((NETWORK_UDP, _)) => match user.caps.conn_permit(user.id) {
            Some(_conn) => {
                udp(&mut send, &mut recv, &user, limiter, peer, &sh.stats).await;
                Ok(())
            }
            None => Err(connerr::conn_limit()),
        },
        Ok((n, _)) => Err(invalid(format!("juicity network {n} unsupported"))),
        Err(e) => Err(e),
    };
    if let Err(e) = done {
        sh.stats.report_udp(Stage::Session, peer, &e);
    }
    let _ = send.finish();
    let _ = recv.stop(0u32.into());
}

/// TCP 代理；连不上目标的错误交给调用方上报。
async fn tcp(
    send: &mut quinn::SendStream,
    recv: &mut quinn::RecvStream,
    user: &UserEntry,
    lim: Option<&Bucket>,
    (peer, target): (SocketAddr, &Target),
) -> io::Result<()> {
    let up = user.caps.dial_tcp(user.id, peer, target).await?;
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
    };
    // 同 Go 版（NoHalfClose）：任何一个方向结束，两端都收尾
    tokio::select! {
        () = uplink => {}
        () = downlink => {}
        () = act.idle() => {}
    }
    Ok(())
}

/// 一条 UDP 路由：发往同一目标的包共用一个上游 socket。
struct Route {
    serial: u64,
    sock: Arc<UdpUp>,
    /// 解析结果与解析时刻（IP 目标不过期）。
    addr: Option<(SocketAddr, Instant)>,
    /// 最近一次上行或下行。
    last: Arc<Mutex<Instant>>,
}

type Routes = Arc<Mutex<HashMap<Target, Route>>>;

/// 一条 UDP 流：每帧 `地址 + 长度(u16) + 负载`，按目标分路由；每条路由占用户一个 UDP 会话名额。
/// 名额满、绑不上上游 socket 同 Go 报一条；逐包的分流拒绝、解析失败不报。
async fn udp(
    send: &mut quinn::SendStream,
    recv: &mut quinn::RecvStream,
    user: &Arc<UserEntry>,
    lim: Option<Arc<Bucket>>,
    peer: SocketAddr,
    stats: &Stats,
) {
    let gate = user.caps.udp_gate(user.id, peer);
    let routes: Routes = Routes::default();
    // 各路由的下行读任务；流结束时随集合一并取消，名额跟着归还
    let mut readers = JoinSet::new();
    let (tx, mut rx) = mpsc::channel::<Vec<u8>>(DOWNLINK_QUEUE);
    // 下行帧都经这一处写，同一条流上的写不交错
    let writer = async {
        while let Some(frame) = rx.recv().await {
            if send.write_all(&frame).await.is_err() {
                break;
            }
        }
    };
    let uplink = async {
        let mut buf = vec![0u8; UDP_MAX];
        let mut serial = 0u64;
        'up: loop {
            let Ok(target) = read_addr(recv).await else {
                break;
            };
            let Ok(size) = recv.read_u16().await.map(usize::from) else {
                break;
            };
            if size == 0 || recv.read_exact(&mut buf[..size]).await.is_err() {
                break;
            }
            while readers.try_join_next().is_some() {}
            let out = gate.admit(&target, &buf[..size]);
            if out.is_empty() {
                continue;
            }
            let found = {
                let mut g = crate::lock(&routes);
                g.get_mut(&target).map(|r| {
                    *crate::lock(&r.last) = Instant::now();
                    (r.sock.clone(), r.addr)
                })
            };
            let (sock, cached) = match found {
                Some(v) => v,
                None => {
                    // 名额到上限：丢这个包，已有路由不受影响
                    let Some(seat) = user.udp_seat() else {
                        stats.report_udp(Stage::Session, peer, &stats.udp_session_limit());
                        continue;
                    };
                    let sock = match gate.upstream() {
                        Ok(s) => Arc::new(s),
                        Err(e) => {
                            let e = connerr::mark(Category::Upstream, e);
                            stats.report_udp(Stage::Session, peer, &e);
                            break;
                        }
                    };
                    serial += 1;
                    let last = Arc::new(Mutex::new(Instant::now()));
                    crate::lock(&routes).insert(
                        target.clone(),
                        Route {
                            serial,
                            sock: sock.clone(),
                            addr: None,
                            last: last.clone(),
                        },
                    );
                    readers.spawn(route_reader(
                        (target.clone(), serial),
                        sock.clone(),
                        routes.clone(),
                        last,
                        tx.clone(),
                        user.clone(),
                        lim.clone(),
                        seat,
                    ));
                    (sock, None)
                }
            };
            let fresh = |(a, at): (SocketAddr, Instant)| {
                (matches!(target, Target::Ip(_)) || at.elapsed() < RESOLVE_TTL).then_some(a)
            };
            let dst = match cached.and_then(fresh) {
                Some(a) => a,
                None => {
                    let Some(a) = sock
                        .resolve(&target)
                        .await
                        .ok()
                        .and_then(|v| v.first().copied())
                    else {
                        break;
                    };
                    if let Some(r) = crate::lock(&routes).get_mut(&target) {
                        r.addr = Some((a, Instant::now()));
                    }
                    a
                }
            };
            for p in out.iter() {
                // 上行来自可靠流：等令牌就是对客户端的背压，不丢
                if let Some(l) = &lim {
                    l.wait(p.len()).await;
                }
                if sock.send_to(p, outbound::to_v6(dst)).await.is_err() {
                    break 'up;
                }
                user.counter.up.fetch_add(p.len() as u64, Ordering::Relaxed);
            }
        }
    };
    tokio::select! {
        () = uplink => {}
        () = writer => {}
    }
}

/// 一条路由的下行：读上游 socket，组帧 `来源地址 + 长度 + 负载` 交给写任务；空闲够久就回收路由。
#[allow(clippy::too_many_arguments)]
async fn route_reader(
    id: (Target, u64),
    sock: Arc<UdpUp>,
    routes: Routes,
    last: Arc<Mutex<Instant>>,
    tx: mpsc::Sender<Vec<u8>>,
    user: Arc<UserEntry>,
    lim: Option<Arc<Bucket>>,
    _seat: UdpSeat,
) {
    let mut buf = vec![0u8; UDP_MAX];
    loop {
        let wait = UDP_IDLE.saturating_sub(crate::lock(&last).elapsed());
        let (n, from) = match tokio::time::timeout(wait, sock.recv_from(&mut buf)).await {
            Ok(Ok(v)) => v,
            Ok(Err(e)) if e.kind() == io::ErrorKind::ConnectionRefused => continue,
            Ok(Err(_)) => break,
            Err(_) => {
                // 在表锁内判定，和上行查表不交错
                let mut g = crate::lock(&routes);
                if crate::lock(&last).elapsed() < UDP_IDLE {
                    continue;
                }
                if g.get(&id.0).is_some_and(|r| r.serial == id.1) {
                    g.remove(&id.0);
                }
                return;
            }
        };
        *crate::lock(&last) = Instant::now();
        if let Some(l) = &lim {
            l.wait(n).await;
        }
        let mut frame = Vec::with_capacity(19 + 2 + n);
        Target::write_addr(from, &mut frame);
        frame.extend_from_slice(&(n as u16).to_be_bytes());
        frame.extend_from_slice(&buf[..n]);
        if tx.send(frame).await.is_err() {
            break;
        }
        user.counter.down.fetch_add(n as u64, Ordering::Relaxed);
    }
    let mut g = crate::lock(&routes);
    if g.get(&id.0).is_some_and(|r| r.serial == id.1) {
        g.remove(&id.0);
    }
}
