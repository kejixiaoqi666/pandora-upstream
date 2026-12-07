//! SS2022 UDP：分离头与 EIH 用 iPSK 直接 AES 解，按 (客户端 session id, 用户) 建会话，
//! 每会话一个上游 socket；包号走滑动窗口、时间戳 ±30 秒；回包分离头与 AEAD 用 uPSK、包号从 0 递增。

use std::collections::HashMap;
use std::io;
use std::net::{IpAddr, SocketAddr};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use rand::RngCore;
use tokio::net::UdpSocket;

use crate::plane::UdpUp;

use super::crypto::{self, Aead, TAG_LEN};
use super::{Shared, Target, UserEntry, fresh, now_unix};
use crate::connerr::{self, Category, Stage};
use crate::idle::IDLE_TIMEOUT;
use crate::limit::{Bucket, UDP_UPLINK_MAX_DEBT};
use crate::outbound;
use crate::plane::{Admit, UdpGate};
use crate::quota::ConnPermit;
use crate::replay::SlidingWindow;
use crate::stats::OnlineGuard;
use crate::wait_true;
use crate::{Current, lock};

/// 最短合法包：分离头 + EIH + 类型 + 时间戳 + 填充长度 + 最短地址 + 标签。
const MIN_PACKET: usize = 16 + 16 + 1 + 8 + 2 + 7 + TAG_LEN;
const MAX_PACKET: usize = 65535;
const IDLE_CHECK: Duration = Duration::from_secs(30);
/// 同 Go `errSS2022UDP*`（全按认证失败分类；包号重放的信号 D5 再分出来）。
const TOO_SHORT: &str = "shadowsocks 2022 UDP packet too short";
const AUTH_FAILED: &str = "shadowsocks 2022 UDP user authentication failed";
const HEADER_INVALID: &str = "shadowsocks 2022 UDP header invalid";
const STALE: &str = "shadowsocks 2022 UDP timestamp outside 30 seconds";
const REPLAYED: &str = "shadowsocks 2022 UDP packet id replayed or outside window";
/// UDP 一侧的协议名（同 Go `udpProto`，与 TCP 的 "shadowsocks 2022" 写法不同）。
const UDP_PROTO: &str = "shadowsocks-2022";

fn auth(msg: &'static str) -> io::Error {
    connerr::mark(Category::Auth, msg)
}

type Key = (u64, [u8; 16]);

/// 一代入站的 UDP 会话表。
#[derive(Default)]
pub(crate) struct Sessions(Mutex<HashMap<Key, Arc<Session>>>);

struct Session {
    client_sid: u64,
    remote: Aead,
    window: Mutex<SlidingWindow>,
    client: Mutex<SocketAddr>,
    device: Mutex<Option<OnlineGuard>>,
    /// 占着的连接数名额（一个会话算一条），会话结束时还。
    conn: Mutex<Option<ConnPermit>>,
    upstream: UdpUp,
    user: Arc<UserEntry>,
    gate: UdpGate,
    /// 建会话时取一次；None 不限速。
    limiter: Option<Arc<Bucket>>,
    last_up: AtomicU64,
}

fn unmap(a: SocketAddr) -> SocketAddr {
    match a.ip() {
        IpAddr::V6(v6) => v6
            .to_ipv4_mapped()
            .map_or(a, |v4| SocketAddr::new(IpAddr::V4(v4), a.port())),
        IpAddr::V4(_) => a,
    }
}

/// 读循环：只解头、查表、转发，不按包起任务（域名目标的解析除外）。
pub(crate) async fn serve(sock: Arc<UdpSocket>, current: Current<Shared>) {
    let mut buf = vec![0u8; MAX_PACKET];
    loop {
        let (n, from) = match sock.recv_from(&mut buf).await {
            Ok(x) => x,
            Err(e) => {
                tracing::debug!(err = %e, "ss2022 UDP 读失败");
                tokio::time::sleep(Duration::from_millis(10)).await;
                continue;
            }
        };
        let sh = current.read().unwrap_or_else(|e| e.into_inner()).clone();
        if *sh.closed.borrow() {
            continue;
        }
        let from = unmap(from);
        if let Err(e) = handle_packet(&sock, &sh, &buf[..n], from) {
            sh.stats.report_udp(Stage::Session, from, &e);
        }
    }
}

struct Opened {
    target: Target,
    payload_off: usize,
}

/// 解客户端包体（type 0、时间戳、填充、地址、负载），明文留在 plain 里；失败给 Go 同款错误。
fn open_body(
    remote: &Aead,
    hdr: &[u8; 16],
    wire: &[u8],
    plain: &mut Vec<u8>,
) -> io::Result<Opened> {
    let ct = &wire[32..];
    plain.clear();
    plain.extend_from_slice(&ct[..ct.len() - TAG_LEN]);
    let nonce: [u8; 12] = hdr[4..16].try_into().expect("12 字节");
    if !remote.open(&nonce, plain, &ct[ct.len() - TAG_LEN..]) {
        return Err(auth(AUTH_FAILED));
    }
    let body = plain.as_slice();
    if body.len() < 11 || body[0] != 0 {
        return Err(auth(HEADER_INVALID));
    }
    if !fresh(u64::from_be_bytes(body[1..9].try_into().expect("8 字节"))) {
        return Err(auth(STALE));
    }
    let pad = usize::from(u16::from_be_bytes([body[9], body[10]]));
    let addr_at = 11 + pad;
    // 地址解不开、端口 0（UDP 不放行 UoT 魔术地址）都按头不合法（同 Go）
    let (target, n) = body
        .get(addr_at..)
        .and_then(Target::parse)
        .filter(|(t, _)| t.port() != 0)
        .ok_or_else(|| auth(HEADER_INVALID))?;
    Ok(Opened {
        target,
        payload_off: addr_at + n,
    })
}

fn handle_packet(
    sock: &Arc<UdpSocket>,
    sh: &Arc<Shared>,
    wire: &[u8],
    from: SocketAddr,
) -> io::Result<()> {
    if wire.len() < MIN_PACKET {
        return Err(auth(TOO_SHORT));
    }
    let mut hdr = [0u8; 16];
    hdr.copy_from_slice(&wire[..16]);
    sh.spec.ipsk_block.decrypt(&mut hdr);
    let mut eih = [0u8; 16];
    eih.copy_from_slice(&wire[16..32]);
    sh.spec.ipsk_block.decrypt(&mut eih);
    for (e, h) in eih.iter_mut().zip(hdr) {
        *e ^= h;
    }
    let Some(user) = sh.lookup(&eih) else {
        tracing::debug!(%from, users = sh.user_count(), "ss2022 UDP 认证失败：身份头对不上任何用户");
        return Err(auth(AUTH_FAILED));
    };
    let sid = u64::from_be_bytes(hdr[..8].try_into().expect("8 字节"));
    let pid = u64::from_be_bytes(hdr[8..].try_into().expect("8 字节"));
    let key = (sid, eih);
    let mut plain = Vec::with_capacity(wire.len());

    let existing = lock(&sh.udp.0)
        .get(&key)
        .filter(|s| Arc::ptr_eq(&s.user, &user))
        .cloned();
    let (sess, opened) = match existing {
        Some(s) => {
            let o = open_body(&s.remote, &hdr, wire, &mut plain)?;
            (s, o)
        }
        None => {
            let remote = Aead::new(&crypto::session_key(&user.upsk, &hdr[..8]));
            let o = open_body(&remote, &hdr, wire, &mut plain)?;
            let Some(device) = sh.stats.enter(user.id, from.ip(), user.caps.device_limit()) else {
                return Err(connerr::device_limit(UDP_PROTO));
            };
            let Some(conn) = user.caps.conn_permit(user.id) else {
                return Err(connerr::conn_limit());
            };
            let gate = user.caps.udp_gate(user.id, from);
            let upstream = gate
                .upstream()
                .map_err(|e| connerr::mark(Category::Upstream, e))?;
            let s = Arc::new(Session {
                client_sid: sid,
                remote,
                window: Mutex::default(),
                client: Mutex::new(from),
                device: Mutex::new(Some(device)),
                conn: Mutex::new(Some(conn)),
                upstream,
                limiter: sh.limiter(&user),
                gate,
                user: user.clone(),
                last_up: AtomicU64::new(0),
            });
            // 同一个键上的旧会话（换了用户记录）随新会话入表而结束
            lock(&sh.udp.0).insert(key, s.clone());
            tokio::spawn(downlink(sock.clone(), sh.clone(), key, s.clone()));
            (s, o)
        }
    };
    if !lock(&sess.window).accept(pid) {
        return Err(crate::defense::replayed(REPLAYED));
    }
    {
        let mut c = lock(&sess.client);
        if *c != from {
            // SIP022：客户端换网络会话不断，回包改发新地址、设备键随之换。
            // 先放掉旧设备再登记新的（上限 1 时换网络不被自己挡住）；新设备超上限则丢包，会话留在旧地址。
            let old = lock(&sess.device).take();
            match sh.stats.enter(user.id, from.ip(), user.caps.device_limit()) {
                Some(g) => {
                    *c = from;
                    *lock(&sess.device) = Some(g);
                    drop(old);
                }
                None => {
                    *lock(&sess.device) = old;
                    return Err(connerr::device_limit(UDP_PROTO));
                }
            }
        }
    }
    sess.last_up
        .store(u64::try_from(now_unix()).unwrap_or(0), Ordering::Relaxed);
    let payload = plain[opened.payload_off..].to_vec();
    // 读循环全入站共用，不能睡：最多预支 50ms，超过丢包
    if let Some(l) = &sess.limiter
        && !l.try_within(payload.len(), UDP_UPLINK_MAX_DEBT)
    {
        return Ok(());
    }
    let held = match sess.gate.admit(&opened.target, &payload) {
        Admit::None => return Ok(()),
        Admit::One(_) => None,
        Admit::Many(v) => Some(v),
    };
    match (opened.target, held) {
        (Target::Ip(a), None) => send_up(&sess, a, payload),
        // 域名要先解析；嗅探放行时攒下的包（含这一个）要保序：都交给一个小任务依次发
        (t, held) => {
            let sess = sess.clone();
            let pkts = held.unwrap_or_else(|| vec![payload]);
            tokio::spawn(async move { send_in_order(&sess, &t, pkts).await });
        }
    }
    Ok(())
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

/// 编码一个回包。
fn encode(
    sess: &Session,
    local: &Aead,
    server_sid: u64,
    pid: u64,
    src: SocketAddr,
    payload: &[u8],
    out: &mut Vec<u8>,
) {
    let mut hdr = [0u8; 16];
    hdr[..8].copy_from_slice(&server_sid.to_be_bytes());
    hdr[8..].copy_from_slice(&pid.to_be_bytes());
    let nonce: [u8; 12] = hdr[4..16].try_into().expect("12 字节");
    out.clear();
    let mut enc_hdr = hdr;
    sess.user.block.encrypt(&mut enc_hdr);
    out.extend_from_slice(&enc_hdr);
    let start = out.len();
    out.push(1);
    out.extend_from_slice(&u64::try_from(now_unix()).unwrap_or(0).to_be_bytes());
    out.extend_from_slice(&sess.client_sid.to_be_bytes());
    out.extend_from_slice(&0u16.to_be_bytes());
    Target::write_addr(src, out);
    out.extend_from_slice(payload);
    let tag = local.seal(&nonce, &mut out[start..]);
    out.extend_from_slice(&tag);
}

/// 会话的下行与收尾：上游回包加密发回客户端当前地址；上行空闲、删人、关入站时结束。
async fn downlink(sock: Arc<UdpSocket>, sh: Arc<Shared>, key: Key, sess: Arc<Session>) {
    let mut sid_bytes = [0u8; 8];
    rand::rng().fill_bytes(&mut sid_bytes);
    let server_sid = u64::from_be_bytes(sid_bytes);
    let local = Aead::new(&crypto::session_key(&sess.user.upsk, &sid_bytes));
    let mut pid = 0u64;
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
                let to = *lock(&sess.client);
                encode(&sess, &local, server_sid, pid, unmap(src), &buf[..n], &mut out);
                pid += 1;
                if sock.send_to(&out, to).await.is_ok() {
                    sess.user.counter.down.fetch_add(n as u64, Ordering::Relaxed);
                }
            }
            _ = tick.tick() => {
                let last = sess.last_up.load(Ordering::Relaxed);
                let now = u64::try_from(now_unix()).unwrap_or(0);
                if now.saturating_sub(last) >= IDLE_TIMEOUT.as_secs() {
                    break;
                }
                // 被同键的新会话替换
                if !lock(&sh.udp.0).get(&key).is_some_and(|s| Arc::ptr_eq(s, &sess)) {
                    break;
                }
            }
            () = wait_true(kick.clone()) => break,
            () = wait_true(closed.clone()) => break,
        }
    }
    let mut m = lock(&sh.udp.0);
    if m.get(&key).is_some_and(|s| Arc::ptr_eq(s, &sess)) {
        m.remove(&key);
    }
    drop(m);
    lock(&sess.device).take();
    lock(&sess.conn).take();
}
