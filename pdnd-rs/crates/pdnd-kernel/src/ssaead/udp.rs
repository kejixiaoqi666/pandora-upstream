//! 经典 Shadowsocks AEAD UDP：每包 `salt | AEAD(子密钥, nonce 0)(地址 | 负载)`，回包同格式、每包新 salt。
//! 会话键 (客户端地址, 用户)，每会话一个上游 socket；每个认证通过的包都查 UDP salt 表防重放。
//!
//! 读循环只试“这个客户端地址已有会话的用户”（便宜）；试不中的包交给慢路径线程按提示与全表试解，
//! 队列有界（256），满了丢包，免得乱发的包把读循环拖死。

use std::collections::HashMap;
use std::io;
use std::net::{IpAddr, SocketAddr};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use rand::RngCore;
use tokio::net::UdpSocket;

use crate::plane::UdpUp;
use tokio::sync::mpsc;

use super::crypto::TAG_LEN;
use super::{Shared, UserEntry};
use crate::connerr::{self, Category, Stage};
use crate::idle::IDLE_TIMEOUT;
use crate::limit::{Bucket, UDP_UPLINK_MAX_DEBT};
use crate::outbound;
use crate::plane::{Admit, UdpGate};
use crate::quota::ConnPermit;
use crate::replay::shared_ss_udp_salts;
use crate::stats::OnlineGuard;
use crate::target::Target;
use crate::wait_true;
use crate::{Current, lock};

const MAX_PACKET: usize = 65535;
const IDLE_CHECK: Duration = Duration::from_secs(30);
/// 慢路径队列长度与线程数。
const SLOW_QUEUE: usize = 256;
const SLOW_WORKERS: usize = 2;
/// 同 Go `errSSUDPAuth`：试不出用户，或认出用户但地址解不开。
const AUTH_FAILED: &str = "shadowsocks UDP user authentication failed";

fn auth(msg: &'static str) -> io::Error {
    connerr::mark(Category::Auth, msg)
}

/// 一代入站的 UDP 会话表：客户端地址 → 该地址上各用户的会话。
#[derive(Default)]
pub(crate) struct Sessions(Mutex<HashMap<SocketAddr, Vec<Arc<Session>>>>);

pub(crate) struct Session {
    client: SocketAddr,
    user: Arc<UserEntry>,
    gate: UdpGate,
    upstream: UdpUp,
    device: Mutex<Option<OnlineGuard>>,
    conn: Mutex<Option<ConnPermit>>,
    limiter: Option<Arc<Bucket>>,
    last_up: AtomicU64,
}

fn now_secs() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| d.as_secs())
}

fn unmap(a: SocketAddr) -> SocketAddr {
    match a.ip() {
        IpAddr::V6(v6) => v6
            .to_ipv4_mapped()
            .map_or(a, |v4| SocketAddr::new(IpAddr::V4(v4), a.port())),
        IpAddr::V4(_) => a,
    }
}

struct Job {
    sh: Arc<Shared>,
    wire: Vec<u8>,
    from: SocketAddr,
}

pub(crate) async fn serve(sock: Arc<UdpSocket>, current: Current<Shared>) {
    let (tx, rx) = mpsc::channel::<Job>(SLOW_QUEUE);
    let rx = Arc::new(Mutex::new(rx));
    let rt = tokio::runtime::Handle::current();
    for _ in 0..SLOW_WORKERS {
        let (rx, sock, rt) = (rx.clone(), sock.clone(), rt.clone());
        // 试解是纯计算（每个候选一次 HKDF + AEAD），放独立线程，不占运行时
        std::thread::spawn(move || {
            let _g = rt.enter();
            loop {
                let job = lock(&rx).blocking_recv();
                let Some(j) = job else { return };
                if let Err(e) = slow_path(&sock, &j.sh, &j.wire, j.from) {
                    j.sh.stats.report_udp(Stage::Session, j.from, &e);
                }
            }
        });
    }
    let mut buf = vec![0u8; MAX_PACKET];
    loop {
        let (n, from) = match sock.recv_from(&mut buf).await {
            Ok(x) => x,
            Err(e) => {
                tracing::debug!(err = %e, "shadowsocks UDP 读失败");
                tokio::time::sleep(Duration::from_millis(10)).await;
                continue;
            }
        };
        let sh = current.read().unwrap_or_else(|e| e.into_inner()).clone();
        if *sh.closed.borrow() {
            continue;
        }
        let from = unmap(from);
        let wire = &buf[..n];
        if wire.len() < sh.spec.method.salt_len() + TAG_LEN + 1 {
            let e = auth("shadowsocks UDP packet too short");
            sh.stats.report_udp(Stage::Session, from, &e);
            continue;
        }
        match fast_path(&sock, &sh, wire, from) {
            Some(Ok(())) => {}
            Some(Err(e)) => sh.stats.report_udp(Stage::Session, from, &e),
            None => {
                let job = Job {
                    sh,
                    wire: wire.to_vec(),
                    from,
                };
                if tx.try_send(job).is_err() {
                    tracing::debug!(%from, "shadowsocks UDP 慢路径队列满，丢包");
                }
            }
        }
    }
}

/// 用该用户试解，成功返回明文（地址 | 负载）。
fn try_user(sh: &Shared, u: &UserEntry, wire: &[u8]) -> Option<Vec<u8>> {
    let m = sh.spec.method;
    let (salt, ct) = wire.split_at(m.salt_len());
    let mut plain = ct.to_vec();
    m.aead(&m.subkey(&u.master, salt))
        .open(0, &mut plain)
        .then(|| {
            plain.truncate(plain.len() - TAG_LEN);
            plain
        })
}

/// 只试这个地址上已有会话的用户；认出来就处理掉并返回处理结果，认不出返回 None 交给慢路径。
fn fast_path(
    sock: &Arc<UdpSocket>,
    sh: &Arc<Shared>,
    wire: &[u8],
    from: SocketAddr,
) -> Option<io::Result<()>> {
    let users: Vec<Arc<UserEntry>> = lock(&sh.udp.0)
        .get(&from)?
        .iter()
        .map(|s| s.user.clone())
        .collect();
    users
        .iter()
        .filter(|u| !u.retired())
        .find_map(|u| try_user(sh, u, wire).map(|plain| deliver(sock, sh, wire, from, u, &plain)))
}

fn slow_path(
    sock: &Arc<UdpSocket>,
    sh: &Arc<Shared>,
    wire: &[u8],
    from: SocketAddr,
) -> io::Result<()> {
    let m = sh.spec.method;
    let (salt, ct) = wire.split_at(m.salt_len());
    let mut plain = Vec::new();
    let found = sh.find_user(salt, from.ip(), &[], |a| {
        plain.clear();
        plain.extend_from_slice(ct);
        a.open(0, &mut plain)
    });
    let Some((user, _)) = found else {
        tracing::debug!(%from, users = sh.user_count(), "shadowsocks UDP 认证失败");
        return Err(auth(AUTH_FAILED));
    };
    plain.truncate(plain.len() - TAG_LEN);
    deliver(sock, sh, wire, from, &user, &plain)
}

/// 认证通过的包：解地址、防重放、找或建会话、发往目标。
/// 错误交调用方上报；限速、路由丢的包不算错误（同 Go 只计诊断数）。
fn deliver(
    sock: &Arc<UdpSocket>,
    sh: &Arc<Shared>,
    wire: &[u8],
    from: SocketAddr,
    user: &Arc<UserEntry>,
    plain: &[u8],
) -> io::Result<()> {
    // 同 Go：地址解不开（含端口 0）算这个用户没认出来，salt 也不记
    let Some((target, n)) = Target::parse(plain).filter(|(t, _)| t.port() != 0) else {
        return Err(auth(AUTH_FAILED));
    };
    if !shared_ss_udp_salts().check(&wire[..sh.spec.method.salt_len()]) {
        return Err(crate::defense::replayed("shadowsocks UDP salt replayed"));
    }
    let sess = session(sock, sh, from, user)?;
    sess.last_up.store(now_secs(), Ordering::Relaxed);
    let payload = plain[n..].to_vec();
    // 读循环全入站共用，不能睡：最多预支 50ms，超过丢包
    if let Some(l) = &sess.limiter
        && !l.try_within(payload.len(), UDP_UPLINK_MAX_DEBT)
    {
        return Ok(());
    }
    let held = match sess.gate.admit(&target, &payload) {
        Admit::None => return Ok(()),
        Admit::One(_) => None,
        Admit::Many(v) => Some(v),
    };
    match (target, held) {
        (Target::Ip(a), None) => send_up(&sess, a, payload),
        // 域名要先解析；嗅探放行时攒下的包（含这一个）要保序：都交给一个小任务依次发
        (t, held) => {
            let pkts = held.unwrap_or_else(|| vec![payload]);
            tokio::spawn(async move { send_in_order(&sess, &t, pkts).await });
        }
    }
    Ok(())
}

fn session(
    sock: &Arc<UdpSocket>,
    sh: &Arc<Shared>,
    from: SocketAddr,
    user: &Arc<UserEntry>,
) -> io::Result<Arc<Session>> {
    let mut map = lock(&sh.udp.0);
    if let Some(s) = map
        .get(&from)
        .and_then(|v| v.iter().find(|s| Arc::ptr_eq(&s.user, user)))
    {
        return Ok(s.clone());
    }
    let Some(device) = sh.stats.enter(user.id, from.ip(), user.caps.device_limit()) else {
        return Err(connerr::device_limit("shadowsocks"));
    };
    let Some(conn) = user.caps.conn_permit(user.id) else {
        return Err(connerr::conn_limit());
    };
    let gate = user.caps.udp_gate(user.id, from);
    let upstream = gate
        .upstream()
        .map_err(|e| connerr::mark(Category::Upstream, e))?;
    let s = Arc::new(Session {
        client: from,
        gate,
        user: user.clone(),
        upstream,
        device: Mutex::new(Some(device)),
        conn: Mutex::new(Some(conn)),
        limiter: sh.limiter(user),
        last_up: AtomicU64::new(now_secs()),
    });
    map.entry(from).or_default().push(s.clone());
    drop(map);
    tokio::spawn(downlink(sock.clone(), sh.clone(), s.clone()));
    Ok(s)
}

fn send_up(sess: &Arc<Session>, to: SocketAddr, payload: Vec<u8>) {
    if outbound::blocked(&to) {
        return;
    }
    let to = outbound::to_v6(to);
    match sess.upstream.try_send_to(&payload, to) {
        Ok(_) => count_up(sess, payload.len()),
        // 新 socket 还没登记可写、或发送缓冲满：交给小任务异步发，读循环不等
        Err(e) if e.kind() == io::ErrorKind::WouldBlock => {
            let sess = sess.clone();
            tokio::spawn(async move {
                let r = tokio::time::timeout(
                    Duration::from_secs(1),
                    sess.upstream.send_to(&payload, to),
                )
                .await;
                if matches!(r, Ok(Ok(_))) {
                    count_up(&sess, payload.len());
                }
            });
        }
        Err(_) => {}
    }
}

fn count_up(sess: &Session, n: usize) {
    sess.user.counter.up.fetch_add(n as u64, Ordering::Relaxed);
}

/// 在小任务里按顺序发一批包（域名目标、嗅探放行时攒下的包）：先解析，再逐个等可写发出。
async fn send_in_order(sess: &Session, t: &Target, pkts: Vec<Vec<u8>>) {
    let to = match t {
        Target::Ip(a) => *a,
        t => match sess.upstream.resolve(t).await {
            Ok(v) => v[0],
            Err(_) => return,
        },
    };
    if outbound::blocked(&to) {
        return;
    }
    let to = outbound::to_v6(to);
    for p in pkts {
        let r = tokio::time::timeout(Duration::from_secs(1), sess.upstream.send_to(&p, to)).await;
        if matches!(r, Ok(Ok(_))) {
            count_up(sess, p.len());
        }
    }
}

/// 编码回包：新 salt | AEAD(地址 | 负载)。
pub(crate) fn encode(
    m: super::Method,
    master: &[u8],
    src: SocketAddr,
    payload: &[u8],
    out: &mut Vec<u8>,
) {
    out.clear();
    let sl = m.salt_len();
    out.resize(sl, 0);
    rand::rng().fill_bytes(&mut out[..sl]);
    let aead = m.aead(&m.subkey(master, &out[..sl]));
    Target::write_addr(src, out);
    out.extend_from_slice(payload);
    aead.seal_at(0, out, sl);
}

/// 会话的下行与收尾：上游回包加密发回客户端；上行空闲、删人、关入站时结束。
async fn downlink(sock: Arc<UdpSocket>, sh: Arc<Shared>, sess: Arc<Session>) {
    let m = sh.spec.method;
    let mut buf = vec![0u8; MAX_PACKET];
    let mut out = Vec::with_capacity(MAX_PACKET + 128);
    let kick = sess.user.kick.subscribe();
    let closed = sh.closed.subscribe();
    let mut tick = tokio::time::interval(IDLE_CHECK);
    loop {
        tokio::select! {
            r = sess.upstream.recv_from(&mut buf) => {
                let Ok((n, src)) = r else { continue };
                if let Some(l) = &sess.limiter {
                    l.wait(n).await;
                }
                encode(m, &sess.user.master, unmap(src), &buf[..n], &mut out);
                if sock.send_to(&out, sess.client).await.is_ok() {
                    sess.user.counter.down.fetch_add(n as u64, Ordering::Relaxed);
                }
            }
            _ = tick.tick() => {
                let last = sess.last_up.load(Ordering::Relaxed);
                if now_secs().saturating_sub(last) >= IDLE_TIMEOUT.as_secs() {
                    break;
                }
            }
            () = wait_true(kick.clone()) => break,
            () = wait_true(closed.clone()) => break,
        }
    }
    let mut map = lock(&sh.udp.0);
    if let Some(v) = map.get_mut(&sess.client) {
        v.retain(|s| !Arc::ptr_eq(s, &sess));
        if v.is_empty() {
            map.remove(&sess.client);
        }
    }
    drop(map);
    lock(&sess.device).take();
    lock(&sess.conn).take();
}
