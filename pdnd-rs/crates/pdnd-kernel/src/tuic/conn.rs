//! TUIC 的连接处理：握手 → 单向流认证 → 双向流上的 TCP 代理、DATAGRAM 或单向流上的 UDP 会话、定时心跳。

use std::collections::HashMap;
use std::collections::hash_map::Entry;
use std::io;
use std::net::SocketAddr;
use std::sync::Arc;
use std::sync::atomic::Ordering;
use std::time::Duration;

use crate::plane::UdpUp;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::sync::mpsc;
use tokio::task::JoinSet;

use super::{Shared, UDP_QUEUE, wire};
use crate::Current;
use crate::connerr::{self, Category, Stage};
use crate::idle::Activity;
use crate::limit::{self, Bucket};
use crate::outbound;
use crate::plane::UdpGate;
use crate::quicuser::UserEntry;
use crate::target::Target;

/// QUIC 握手的截止。
const HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(10);
/// 读一个请求（Connect 头、单向流上的命令）的截止。
const REQUEST_TIMEOUT: Duration = Duration::from_secs(10);
/// 回程包走单向流时，等对端放出流额度的上限；等不到就丢这个包。
const OPEN_UNI_TIMEOUT: Duration = Duration::from_secs(3);
/// 认证前先到的 Packet / Dissociate 流最多暂存这么多条（同 Go `preAuthMaxParkedUniStreams`）。
const PRE_AUTH_PARKED: usize = 64;
const COPY_BUF: usize = crate::quicuser::QUIC_COPY_BUF;
const UDP_MAX: usize = 65535;
/// 一个 UDP 会话里记住的解析结果上限，超了清空重来。
const RESOLVED_MAX: usize = 256;
/// 流上请求读不出的上报前缀（同 Go `handle stream request`）。
const STREAM_REQUEST: &str = "handle stream request";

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
            let reason = tokio::select! {
                r = handle(&conn, &sh) => r,
                () = crate::wait_true(closed) => "",
            };
            // 对端那头断的（Go 在发心跳、收包失败时报）：空闲超时同 Go 不算，正常关闭由上报口滤掉
            if let Some(why) = conn.close_reason()
                && !matches!(why, quinn::ConnectionError::TimedOut)
            {
                failed(&sh, peer, io::Error::other(why));
            }
            if !reason.is_empty() {
                tracing::debug!(%peer, reason, "tuic 连接关闭");
            }
            conn.close(0u32.into(), reason.as_bytes());
        });
    }
}

/// 同 Go closeWithError：关连接的原因报一条 "connection failed: …"（Go 的上游日志不带对端，这里带打码的）。
fn failed(sh: &Shared, peer: SocketAddr, e: io::Error) {
    sh.stats.report_udp(
        Stage::Session,
        peer,
        &connerr::cause("connection failed", e),
    );
}

/// 认证前暂存的单向流：命令头已读掉。
type Parked = Vec<(u8, quinn::RecvStream)>;

/// 跑一条连接，返回关闭原因（给对端的文案同 Go 版；空串是正常结束）。
async fn handle(conn: &quinn::Connection, sh: &Arc<Shared>) -> &'static str {
    let peer = conn.remote_address();
    let (user, parked) =
        match tokio::time::timeout(sh.spec.auth_timeout, authenticate(conn, sh)).await {
            Ok(Ok(v)) => v,
            Ok(Err(reason)) => return reason,
            Err(_) => {
                // 同 Go：普通错误，归 protocol
                failed(sh, peer, io::Error::other("authentication timeout"));
                return "authentication timeout";
            }
        };
    tracing::debug!(%peer, id = user.id, "tuic 认证通过");
    let heartbeat = async {
        let mut tick = tokio::time::interval(sh.spec.heartbeat);
        tick.tick().await;
        loop {
            tick.tick().await;
            let beat = [wire::VERSION, wire::CMD_HEARTBEAT];
            if let Err(e) = conn.send_datagram(beat.to_vec().into()) {
                // 连接已断的在收尾按关闭原因判断
                if !matches!(e, quinn::SendDatagramError::ConnectionLost(_)) {
                    failed(
                        sh,
                        peer,
                        connerr::cause("send heartbeat", io::Error::other(e)),
                    );
                }
                return "heartbeat failed";
            }
        }
    };
    tokio::select! {
        () = streams(conn, sh, &user, peer) => "",
        r = udp_hub(conn, sh, &user, peer, parked) => r,
        r = heartbeat => r,
        () = crate::wait_true(user.kick.subscribe()) => "user removed",
    }
}

/// 认证阶段：顺序收单向流，每条只读两字节命令头。认证流当场校验；先到的 Packet / Dissociate 流暂存。
/// 关连接的原因同 Go 报一条 "connection failed: handle uni stream: …"；头都读不出的流只丢这条，不报。
async fn authenticate(
    conn: &quinn::Connection,
    sh: &Arc<Shared>,
) -> Result<(Arc<UserEntry>, Parked), &'static str> {
    let fail = |reason: &'static str, e: io::Error| {
        let e = connerr::cause("handle uni stream", e);
        failed(sh, conn.remote_address(), e);
        reason
    };
    let mut parked = Parked::new();
    loop {
        let mut r = conn.accept_uni().await.map_err(|_| "")?;
        let mut head = [0u8; 2];
        if r.read_exact(&mut head).await.is_err() {
            continue;
        }
        if head[0] != wire::VERSION {
            let e = io::Error::other(format!("unknown version {}", head[0]));
            return Err(fail("unsupported version", e));
        }
        match head[1] {
            wire::CMD_AUTHENTICATE => {
                let mut body = [0u8; wire::AUTH_BODY];
                if let Err(e) = connerr::read_full(&mut r, &mut body).await {
                    let e = connerr::cause("authentication: read request", e);
                    return Err(fail("authentication: bad request", e));
                }
                // 同 Go markTUICAuthError：不认识的用户、token 不对归 auth
                return verify(conn, sh, &body)
                    .map(|u| (u, parked))
                    .map_err(|reason| fail(reason, connerr::mark(Category::Auth, reason)));
            }
            wire::CMD_PACKET | wire::CMD_DISSOCIATE => {
                if parked.len() >= PRE_AUTH_PARKED {
                    let reason = "too many streams before authentication";
                    return Err(fail(reason, io::Error::other(reason)));
                }
                parked.push((head[1], r));
            }
            c => {
                let e = io::Error::other(format!("unknown command {c}"));
                return Err(fail("unknown command", e));
            }
        }
    }
}

/// 校验认证体：UUID 找人，token 是 TLS exporter（label = UUID 原文，context = 口令即规范 UUID 文本）。
fn verify(
    conn: &quinn::Connection,
    sh: &Shared,
    body: &[u8; wire::AUTH_BODY],
) -> Result<Arc<UserEntry>, &'static str> {
    let (uuid, token) = body.split_at(16);
    let key = wire::uuid_str(uuid.try_into().expect("前 16 字节"));
    let user = sh.find(&key).ok_or("authentication: unknown user")?;
    let mut want = [0u8; 32];
    conn.export_keying_material(&mut want, uuid, key.as_bytes())
        .map_err(|_| "authentication: token mismatch")?;
    // 逐字节或起来再比，不因前缀相同而提前返回
    let diff = want.iter().zip(token).fold(0u8, |d, (a, b)| d | (a ^ b));
    if diff != 0 {
        return Err("authentication: token mismatch");
    }
    Ok(user)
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

/// 一条 TCP 代理流：`[5, 1, 地址]` 之后就是数据，没有响应头；出错只关这条流。
async fn tcp(
    mut send: quinn::SendStream,
    mut recv: quinn::RecvStream,
    sh: Arc<Shared>,
    user: Arc<UserEntry>,
    peer: SocketAddr,
) {
    let abort = |mut send: quinn::SendStream, mut recv: quinn::RecvStream| {
        let _ = send.reset(0u32.into());
        let _ = recv.stop(0u32.into());
    };
    let target = match tokio::time::timeout(REQUEST_TIMEOUT, read_request(&mut recv)).await {
        Ok(Ok(t)) => t,
        Ok(Err(e)) => {
            sh.stats
                .report_udp(Stage::Session, peer, &connerr::cause(STREAM_REQUEST, e));
            return abort(send, recv);
        }
        Err(_) => {
            let e = connerr::timed_out("handle stream request: read request");
            sh.stats.report_udp(Stage::Session, peer, &e);
            return abort(send, recv);
        }
    };
    // 入场：同 Go AdmissionError（不在名单、设备数）；连接数归 limit
    if user.retired() {
        sh.stats
            .report_udp(Stage::Session, peer, &sh.stats.not_authorized());
        return abort(send, recv);
    }
    let Some(_online) = sh.stats.enter(user.id, peer.ip(), user.caps.device_limit()) else {
        sh.stats
            .report_udp(Stage::Session, peer, &sh.stats.device_limit());
        return abort(send, recv);
    };
    let Some(_conn) = user.caps.conn_permit(user.id) else {
        sh.stats
            .report_udp(Stage::Session, peer, &connerr::conn_limit());
        return abort(send, recv);
    };
    let up = match user.caps.dial_tcp(user.id, peer, &target).await {
        Ok(u) => u,
        Err(e) => {
            // 路由拒绝、连不上目标：plane 已归 upstream
            sh.stats.report_udp(Stage::Session, peer, &e);
            return abort(send, recv);
        }
    };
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
    // 已写进流的下行数据照常送完
    let _ = send.finish();
    let _ = recv.stop(0u32.into());
}

/// 读流上的请求头，说法同 Go handleStream（外层再包 "handle stream request"）。
async fn read_request(recv: &mut quinn::RecvStream) -> io::Result<Target> {
    let mut head = [0u8; 2];
    connerr::read_full(recv, &mut head)
        .await
        .map_err(|e| connerr::cause("read request", e))?;
    if head[0] != wire::VERSION {
        return Err(io::Error::other(format!("unknown version {}", head[0])));
    }
    if head[1] != wire::CMD_CONNECT {
        let e = format!("unsupported stream command {}", head[1]);
        return Err(io::Error::other(e));
    }
    match wire::read_addr(recv).await {
        Ok(Some(t)) => Ok(t),
        Ok(None) => Err(io::Error::other("read request destination: empty address")),
        Err(e) => Err(connerr::cause("read request destination", e)),
    }
}

/// UDP 回程走哪条路：跟着会话首包的到达方式。
#[derive(Clone, Copy, PartialEq, Eq, Debug)]
enum Mode {
    Datagram,
    Stream,
}

/// 单向流读出来的东西。
enum Uni {
    Packet(wire::Packet),
    Dissociate(u16),
    /// 读不出、超时、流被重置：只丢这条流。
    Skip,
    /// 要关整条连接：给对端的短句，与要上报的错误（说法同 Go handleUniStream）。
    Fatal(&'static str, io::Error),
}

/// 读一条单向流；`cmd` 是认证前已经读掉的命令头。
async fn read_uni(mut r: quinn::RecvStream, cmd: Option<u8>) -> Uni {
    let read = async {
        let cmd = match cmd {
            Some(c) => c,
            None => {
                let mut head = [0u8; 2];
                if r.read_exact(&mut head).await.is_err() {
                    return Uni::Skip;
                }
                if head[0] != wire::VERSION {
                    let e = io::Error::other(format!("unknown version {}", head[0]));
                    return Uni::Fatal("unsupported version", e);
                }
                head[1]
            }
        };
        match cmd {
            wire::CMD_PACKET => match r.read_to_end(wire::STREAM_PACKET_MAX).await {
                Ok(b) => wire::decode_packet(&b, false).map_or(Uni::Skip, Uni::Packet),
                Err(_) => Uni::Skip,
            },
            wire::CMD_DISSOCIATE => {
                let mut id = [0u8; 2];
                match r.read_exact(&mut id).await {
                    Ok(()) => Uni::Dissociate(u16::from_be_bytes(id)),
                    Err(_) => Uni::Skip,
                }
            }
            wire::CMD_AUTHENTICATE => {
                let reason = "authentication: multiple authentication requests";
                Uni::Fatal(reason, io::Error::other(reason))
            }
            c => Uni::Fatal(
                "unknown command",
                io::Error::other(format!("unknown command {c}")),
            ),
        }
    };
    tokio::time::timeout(REQUEST_TIMEOUT, read)
        .await
        .unwrap_or(Uni::Skip)
}

/// 一个 UDP 会话在枢纽里的那一半：重组器与送往会话任务的队列。
struct Session {
    /// 同一个会话号被关掉再开时，用它认出旧任务的收尾。
    serial: u64,
    tx: mpsc::Sender<(Target, Vec<u8>)>,
    defrag: wire::Defrag,
}

/// 认证后的 UDP：DATAGRAM 与单向流两路进来的包按会话号分给各自的会话任务；队列满了就丢。
/// 返回关连接的原因。
async fn udp_hub(
    conn: &quinn::Connection,
    sh: &Arc<Shared>,
    user: &Arc<UserEntry>,
    peer: SocketAddr,
    parked: Parked,
) -> &'static str {
    let mut sessions: HashMap<u16, Session> = HashMap::new();
    let mut tasks: JoinSet<(u16, u64)> = JoinSet::new();
    let mut readers: JoinSet<Uni> = JoinSet::new();
    let mut serial = 0u64;
    for (cmd, r) in parked {
        readers.spawn(read_uni(r, Some(cmd)));
    }
    loop {
        let (pkt, mode) = tokio::select! {
            biased;
            Some(done) = tasks.join_next(), if !tasks.is_empty() => {
                if let Ok((id, serial)) = done
                    && sessions.get(&id).is_some_and(|s| s.serial == serial)
                {
                    sessions.remove(&id);
                }
                continue;
            }
            Some(u) = readers.join_next(), if !readers.is_empty() => match u {
                Ok(Uni::Packet(p)) => (p, Mode::Stream),
                Ok(Uni::Dissociate(id)) => {
                    // 丢掉队列的发送端，会话任务随之收尾
                    sessions.remove(&id);
                    continue;
                }
                Ok(Uni::Fatal(reason, e)) => {
                    failed(sh, peer, connerr::cause("handle uni stream", e));
                    return reason;
                }
                Ok(Uni::Skip) | Err(_) => continue,
            },
            r = conn.accept_uni() => {
                let Ok(r) = r else { return "" };
                readers.spawn(read_uni(r, None));
                continue;
            }
            d = conn.read_datagram() => {
                let Ok(d) = d else { return "" };
                let p = match d.get(..2) {
                    Some([wire::VERSION, wire::CMD_HEARTBEAT]) => continue,
                    Some([wire::VERSION, wire::CMD_PACKET]) => wire::decode_packet(&d[2..], true),
                    _ => None,
                };
                let Some(p) = p else {
                    failed(sh, peer, connerr::cause("handle message", bad_message(&d)));
                    return "bad datagram";
                };
                (p, Mode::Datagram)
            }
        };
        let s = match sessions.entry(pkt.assoc) {
            Entry::Occupied(o) => o.into_mut(),
            Entry::Vacant(v) => {
                // 拒了的会话不进表：同一会话号的下一个包再过一遍入场、再报一条（同 Go 每次建会话都过检查）
                let (up, guards) = match user.udp_admit(&sh.stats, peer) {
                    Ok(a) => a,
                    Err(e) => {
                        sh.stats.report_udp(Stage::Session, peer, &e);
                        continue;
                    }
                };
                serial += 1;
                let (tx, rx) = mpsc::channel(UDP_QUEUE);
                tasks.spawn(udp_session(
                    (pkt.assoc, serial),
                    mode,
                    rx,
                    conn.clone(),
                    user.clone(),
                    sh.limiter(user),
                    sh.spec.udp_timeout,
                    up,
                    guards,
                ));
                v.insert(Session {
                    serial,
                    tx,
                    defrag: wire::Defrag::default(),
                })
            }
        };
        if let Some(m) = s.defrag.feed(pkt) {
            let _ = s.tx.try_send(m);
        }
    }
}

/// 一个 UDP 会话：自己的上游 socket，空闲 `timeout` 后回收。返回（会话号，序号）供枢纽清表。
#[allow(clippy::too_many_arguments)]
async fn udp_session(
    id: (u16, u64),
    mode: Mode,
    mut rx: mpsc::Receiver<(Target, Vec<u8>)>,
    conn: quinn::Connection,
    user: Arc<UserEntry>,
    lim: Option<Arc<Bucket>>,
    timeout: Duration,
    (up, gate): (UdpUp, UdpGate),
    _guards: impl Send + 'static,
) -> (u16, u64) {
    // 同一个目标在会话内只解析一次
    let mut resolved: HashMap<Target, SocketAddr> = HashMap::new();
    let mut buf = vec![0u8; UDP_MAX];
    let mut counter = 0u32;
    let idle = tokio::time::sleep(timeout);
    tokio::pin!(idle);
    loop {
        tokio::select! {
            m = rx.recv() => {
                let Some((target, data)) = m else { break };
                idle.as_mut().reset(tokio::time::Instant::now() + timeout);
                let out = gate.admit(&target, &data);
                if out.is_empty() {
                    continue;
                }
                let dst = match resolved.get(&target) {
                    Some(a) => *a,
                    None => {
                        let Some(a) = up.resolve(&target).await.ok().and_then(|v| v.first().copied())
                        else {
                            continue;
                        };
                        if resolved.len() >= RESOLVED_MAX {
                            resolved.clear();
                        }
                        resolved.insert(target, a);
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
                // 包号：计数器加一后对 65535 取模（同 Go）
                counter = counter.wrapping_add(1);
                let pkt = (counter % 65535) as u16;
                let alive = match mode {
                    Mode::Datagram => send_datagrams(&conn, id.0, pkt, from, &buf[..n]),
                    Mode::Stream => send_stream(&conn, id.0, pkt, from, &buf[..n]).await,
                };
                if !alive {
                    break;
                }
                user.counter.down.fetch_add(n as u64, Ordering::Relaxed);
            }
            () = &mut idle => break,
        }
    }
    id
}

/// 关连接的坏 DATAGRAM，说法同 Go handleMessage（Go 的 unknown command 误印了版本字节，这里印命令字节）。
fn bad_message(d: &[u8]) -> io::Error {
    io::Error::other(match d {
        [] | [_] => "invalid message".to_owned(),
        [v, ..] if *v != wire::VERSION => format!("unknown version {v}"),
        [_, wire::CMD_PACKET, ..] => "decode UDP message".to_owned(),
        [_, c, ..] => format!("unknown command {c}"),
    })
}

/// 回程包按对端能收的 DATAGRAM 大小分片发出；连接没了返回 false。
fn send_datagrams(
    conn: &quinn::Connection,
    assoc: u16,
    pkt: u16,
    from: SocketAddr,
    data: &[u8],
) -> bool {
    // 路径 MTU 变小时上限会跟着变：发的时候报过大就按新上限重分一次
    for _ in 0..2 {
        // 对端不收 DATAGRAM：丢
        let Some(max) = conn.max_datagram_size() else {
            return true;
        };
        let (mut too_large, mut lost) = (false, false);
        wire::frag_packet(assoc, pkt, from, data, max, |b| {
            match conn.send_datagram(b) {
                Ok(()) => {}
                Err(quinn::SendDatagramError::TooLarge) => too_large = true,
                Err(quinn::SendDatagramError::ConnectionLost(_)) => lost = true,
                Err(_) => {}
            }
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

/// 回程包整个写进一条新的单向流；连接没了返回 false。
async fn send_stream(
    conn: &quinn::Connection,
    assoc: u16,
    pkt: u16,
    from: SocketAddr,
    data: &[u8],
) -> bool {
    let Some(msg) = wire::encode_whole(assoc, pkt, from, data) else {
        return true;
    };
    match tokio::time::timeout(OPEN_UNI_TIMEOUT, conn.open_uni()).await {
        Ok(Ok(mut s)) => {
            if s.write_all(&msg).await.is_ok() {
                let _ = s.finish();
            }
            true
        }
        Ok(Err(_)) => false,
        // 对端迟迟不放流额度：丢这个包
        Err(_) => true,
    }
}
