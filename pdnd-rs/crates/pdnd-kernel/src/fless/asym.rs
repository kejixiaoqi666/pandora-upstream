//! Fless 非对称模式的服务端，同 Go 版 `flesswire/direction_{owner,gate,confirm,stream}.go` 与
//! `kernel/fless_asymmetric.go`。
//!
//! 一条逻辑流由两条物理连接拼成：上行连接只收客户端的数据帧，下行连接只发数据帧、收确认。
//! 下行可以换（代次加一、从客户端报的位置续传），上行断了整条逻辑流就结束。
//! 逻辑流里面跑的还是标准模式那一套（AnyTLS 认证 + 子流），认出的用户必须与票据一致。
//!
//! 每条物理连接由自己的连接任务处理，不另起任务：上行任务负责收帧、跑内层会话、把内层的
//! 输出灌进回放窗口；下行任务负责从窗口发帧、收确认。

use std::collections::HashMap;
use std::io;
use std::net::SocketAddr;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex, MutexGuard};
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt, DuplexStream};
use tokio::sync::watch;
use tokio::time::timeout;

use super::direction::{self as d, Budget, Fault, Reader, Window};
use crate::vless::{Shared, anytls};
use crate::wait_true;

/// 方向握手（读票据、回状态）的时限。
const HANDSHAKE: Duration = Duration::from_secs(10);
/// 同时在握手的连接上限。
const MAX_NEGOTIATING: usize = 32;
/// 逻辑流上限：整个入站、每个用户。
const MAX_SESSIONS: usize = 256;
const MAX_PER_USER: usize = 16;
/// 记着的 nonce、逻辑流加墓碑的上限。
const MAX_TRACKED: usize = 8192;
/// 一条逻辑流最长活多久。
const LIFETIME: Duration = Duration::from_secs(30 * 60);
/// 结束的逻辑流留墓碑到建立后这么久，期间同一会话号不能重用。
const TOMBSTONE: Duration = Duration::from_secs(30 * 60 + 30);
/// 没配上对、或丢了下行，等这么久还没恢复就结束（测试里缩短）。
const DETACHED: Duration = Duration::from_secs(if cfg!(test) { 2 } else { 30 });

/// （用户号，会话号或 nonce）。
type Key = (i64, [u8; 16]);

/// 配对成功后的逻辑流。
struct Logical {
    window: Window,
    /// 逻辑流的两端（内层会话一端、路径一端），由上行任务取走。
    ends: Mutex<Option<(DuplexStream, DuplexStream)>>,
}

struct Sess {
    created: Instant,
    /// 建会话时的口令；之后的路径口令不一致就拒。
    password: String,
    /// （路径号，握手响应是否已写出）。上行一条逻辑流只能有一条。
    up: Option<(u64, bool)>,
    down: Option<(u64, bool)>,
    /// 当前下行的代次；0 表示还没有过下行。下行任务靠它知道自己被换掉了。
    generation: watch::Sender<u64>,
    logical: watch::Sender<Option<Arc<Logical>>>,
    kill: watch::Sender<bool>,
}

#[derive(Default)]
struct Inner {
    sessions: HashMap<Key, Sess>,
    /// 用过的票据 nonce → 票据过期时间（Unix 秒）。
    nonces: HashMap<Key, i64>,
    retired: HashMap<Key, Instant>,
    next_path: u64,
}

/// 一个入站的非对称准入状态。
pub(crate) struct Owner {
    scope: [u8; 16],
    budget: Arc<Budget>,
    negotiating: AtomicUsize,
    inner: Mutex<Inner>,
}

impl std::fmt::Debug for Owner {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("fless::asym::Owner")
    }
}

/// 握手名额：析构时归还。
struct Gate<'a>(&'a AtomicUsize);

impl Drop for Gate<'_> {
    fn drop(&mut self) {
        self.0.fetch_sub(1, Ordering::Relaxed);
    }
}

/// 准入成功后路径任务手里的东西。
struct Admitted {
    key: Key,
    path: u64,
    created: Instant,
    generation: watch::Receiver<u64>,
    logical: watch::Receiver<Option<Arc<Logical>>>,
    kill: watch::Receiver<bool>,
}

impl Owner {
    pub(crate) fn new(scope: [u8; 16]) -> Self {
        Self {
            scope,
            budget: Arc::default(),
            negotiating: AtomicUsize::new(0),
            inner: Mutex::default(),
        }
    }

    fn lock(&self) -> MutexGuard<'_, Inner> {
        self.inner.lock().unwrap_or_else(|e| e.into_inner())
    }

    fn gate(&self) -> Option<Gate<'_>> {
        let n = self.negotiating.fetch_add(1, Ordering::Relaxed);
        let g = Gate(&self.negotiating);
        (n < MAX_NEGOTIATING).then_some(g)
    }

    /// 票据验过 MAC 之后的准入：消费 nonce，核对方向、代次与续传位置，登记路径。
    fn admit(&self, c: &d::Claims, offset: u64, password: &str, now: i64) -> Option<Admitted> {
        let mut guard = self.lock();
        let inner = &mut *guard;
        let at = Instant::now();
        inner.nonces.retain(|_, expires| *expires > now);
        inner.retired.retain(|_, until| *until > at);
        let key = (c.user, c.session);
        let nonce = (c.user, c.nonce);
        if inner.nonces.contains_key(&nonce) || inner.nonces.len() >= MAX_TRACKED {
            return None;
        }
        inner.nonces.insert(nonce, c.expires);
        if !inner.sessions.contains_key(&key) {
            // 新会话只能从第一代开始；结束过的会话号在墓碑期内不能重用
            let full = inner.sessions.len() >= MAX_SESSIONS
                || inner.sessions.len() + inner.retired.len() >= MAX_TRACKED
                || inner.sessions.keys().filter(|k| k.0 == c.user).count() >= MAX_PER_USER;
            if c.generation != 1 || offset != 0 || full || inner.retired.contains_key(&key) {
                return None;
            }
            inner.sessions.insert(
                key,
                Sess {
                    created: at,
                    password: password.to_owned(),
                    up: None,
                    down: None,
                    generation: watch::Sender::new(0),
                    logical: watch::Sender::new(None),
                    kill: watch::Sender::new(false),
                },
            );
        }
        let s = inner.sessions.get_mut(&key)?;
        if s.password != password {
            return None;
        }
        let path = inner.next_path;
        if c.direction == d::UP {
            if s.up.is_some() {
                return None;
            }
            s.up = Some((path, false));
        } else {
            if c.generation != *s.generation.borrow() + 1 {
                return None;
            }
            // 还没有逻辑流：只能是第一代、从头开始；已有：从客户端报的位置续传
            let ok = match &*s.logical.borrow() {
                None => c.generation == 1 && offset == 0,
                Some(l) => l.window.resume(offset).is_ok(),
            };
            if !ok {
                return None;
            }
            s.down = Some((path, false));
            // 旧下行看到代次变了自己退出
            s.generation.send_replace(c.generation);
        }
        inner.next_path += 1;
        Some(Admitted {
            key,
            path,
            created: s.created,
            generation: s.generation.subscribe(),
            logical: s.logical.subscribe(),
            kill: s.kill.subscribe(),
        })
    }

    /// 握手响应已写出：路径就绪；上下行都就绪就建逻辑流。
    fn confirm(&self, key: Key, path: u64, direction: u8) -> bool {
        let mut guard = self.lock();
        let Some(s) = guard.sessions.get_mut(&key) else {
            return false;
        };
        let slot = if direction == d::UP {
            &mut s.up
        } else {
            &mut s.down
        };
        match slot {
            Some((p, ready)) if *p == path => *ready = true,
            _ => return false,
        }
        let both = s.up.is_some_and(|u| u.1) && s.down.is_some_and(|d| d.1);
        if both && s.logical.borrow().is_none() {
            let logical = Logical {
                window: Window::new(self.budget.clone()),
                ends: Mutex::new(Some(tokio::io::duplex(64 * 1024))),
            };
            s.logical.send_replace(Some(Arc::new(logical)));
        }
        true
    }

    /// 结束整条逻辑流：叫停各路径任务，归还回放额度，留墓碑。
    fn end(&self, key: Key) {
        let mut guard = self.lock();
        let Some(s) = guard.sessions.remove(&key) else {
            return;
        };
        guard.retired.insert(key, s.created + TOMBSTONE);
        drop(guard);
        s.kill.send_replace(true);
        if let Some(l) = &*s.logical.borrow() {
            l.window.close();
        }
    }

    /// 下行链路断了：还是当前下行就摘掉，返回是否摘了。
    fn detach(&self, key: Key, path: u64) -> bool {
        let mut guard = self.lock();
        let Some(s) = guard.sessions.get_mut(&key) else {
            return false;
        };
        if s.down.is_some_and(|d| d.0 == path) {
            s.down = None;
            return true;
        }
        false
    }

    /// 摘掉下行后等够了时间：还没有新下行接上就结束。
    fn expire(&self, key: Key, generation: u64) {
        let stale = self
            .lock()
            .sessions
            .get(&key)
            .is_some_and(|s| s.down.is_none() && *s.generation.borrow() == generation);
        if stale {
            self.end(key);
        }
    }
}

/// 方向握手失败（同 Go `errDirectionTicket`，不细分原因）。
fn ticket_failed() -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, "fless 方向认证失败")
}

fn unix_now() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| i64::try_from(d.as_secs()).unwrap_or(i64::MAX))
}

/// 等到上下行配上对；超时没配上返回 None。
async fn paired(rx: &mut watch::Receiver<Option<Arc<Logical>>>) -> Option<Arc<Logical>> {
    let wait = async {
        loop {
            if let Some(l) = rx.borrow_and_update().clone() {
                return Some(l);
            }
            rx.changed().await.ok()?;
        }
    };
    timeout(DETACHED, wait).await.ok().flatten()
}

/// 当前下行的代次不再是 `mine`（被新下行换掉）。
async fn moved(mut rx: watch::Receiver<u64>, mine: u64) {
    while *rx.borrow_and_update() == mine {
        if rx.changed().await.is_err() {
            return std::future::pending().await;
        }
    }
}

/// 用户被删或换了凭据、入站换代。
async fn stopped(kick: watch::Receiver<bool>, closed: watch::Receiver<bool>) {
    tokio::select! {
        () = wait_true(kick) => {}
        () = wait_true(closed) => {}
    }
}

/// 外壳握手之后的一条物理连接：方向握手 → 按方向跑到结束。`permit` 是外层连接名额，握手完就还。
/// 握手失败交调用方上报（同 Go，一律「方向认证失败」）；握手过了之后的结束不算失败。
pub(crate) async fn serve<S, P>(
    s: S,
    first: Vec<u8>,
    peer: SocketAddr,
    sh: &Shared,
    closed: watch::Receiver<bool>,
    owner: &Owner,
    permit: P,
) -> io::Result<()>
where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let Some(gate) = owner.gate() else {
        return Err(ticket_failed());
    };
    let mut rd = Reader::new(s, first);
    let Ok(Ok(hello)) = timeout(HANDSHAKE, rd.exact(d::TICKET + 8)).await else {
        return Err(ticket_failed());
    };
    let (wire, tail) = hello.split_at(d::TICKET);
    let offset = u64::from_be_bytes(tail.try_into().expect("8 字节"));
    let admitted = (|| {
        let user = d::decode(wire)?.user;
        let (password, entry) = anytls::by_id(sh, user)?;
        let c = d::verify(wire, &password, &owner.scope, unix_now())?;
        if c.direction == d::UP && offset != 0 {
            return None;
        }
        let adm = owner.admit(&c, offset, &password, unix_now())?;
        Some((c, entry, adm))
    })();
    let Some((claims, user, mut adm)) = admitted else {
        let refuse = async {
            let w = rd.get_mut();
            w.write_all(&[1, 1]).await?;
            w.flush().await
        };
        let _ = timeout(HANDSHAKE, refuse).await;
        return Err(ticket_failed());
    };
    let key = adm.key;
    let reply = async {
        let w = rd.get_mut();
        w.write_all(&[1, 0]).await?;
        w.flush().await
    };
    let sent = matches!(timeout(HANDSHAKE, reply).await, Ok(Ok(())));
    // 已准入但响应没写出去：对端状态不明，整条逻辑流作废
    if !sent || !owner.confirm(key, adm.path, claims.direction) {
        owner.end(key);
        return Err(ticket_failed());
    }
    drop(gate);
    drop(permit);
    let kick = user.kick.subscribe();
    let killed = adm.kill.clone();
    if claims.direction == d::UP {
        // 上行在，逻辑流就在；上行任务不管怎么退出都结束整条逻辑流
        tokio::select! {
            () = uplink(rd, &mut adm, user.id, peer, sh, closed.clone()) => {}
            () = stopped(kick, closed) => {}
            () = wait_true(killed) => {}
        }
        owner.end(key);
        return Ok(());
    }
    let mine = claims.generation;
    let out = tokio::select! {
        r = downlink(rd, &mut adm.logical, offset) => Some(r),
        () = stopped(kick.clone(), closed.clone()) => Some(Err(Fault::Closed)),
        () = wait_true(adm.kill.clone()) => None,
        () = moved(adm.generation.clone(), mine) => None,
    };
    match out {
        None => {}
        // 链路断了（或已收尾）：摘掉自己，给客户端留时间换一条下行
        Some(Ok(()) | Err(Fault::Io)) => {
            if !owner.detach(key, adm.path) {
                return Ok(());
            }
            tracing::debug!(%peer, id = user.id, "fless 下行断开，等待续接");
            tokio::select! {
                () = tokio::time::sleep(DETACHED) => owner.expire(key, mine),
                () = stopped(kick, closed) => owner.end(key),
                () = wait_true(adm.kill.clone()) => {}
                () = moved(adm.generation.clone(), mine) => {}
            }
        }
        Some(Err(_)) => owner.end(key),
    }
    Ok(())
}

/// 上行路径：等配对 → 同时收帧、跑内层会话、把内层输出灌进回放窗口。任何一项结束都算逻辑流结束。
async fn uplink<S>(
    rd: Reader<S>,
    adm: &mut Admitted,
    user: i64,
    peer: SocketAddr,
    sh: &Shared,
    closed: watch::Receiver<bool>,
) where
    S: AsyncRead + Unpin,
{
    let Some(logical) = paired(&mut adm.logical).await else {
        return tracing::debug!(%peer, id = user, "fless 上行没等到下行");
    };
    let ends = logical
        .ends
        .lock()
        .unwrap_or_else(|e| e.into_inner())
        .take();
    let Some((inner, outer)) = ends else {
        return;
    };
    let (mut from_inner, mut to_inner) = tokio::io::split(outer);
    let pump = async {
        let mut buf = vec![0u8; d::MAX_PAYLOAD];
        loop {
            match from_inner.read(&mut buf).await {
                Ok(0) | Err(_) => break logical.window.finish(),
                Ok(n) => {
                    if logical.window.append(&buf[..n]).await.is_err() {
                        return;
                    }
                }
            }
        }
        // 内层写完了：等下行把剩下的和 FIN 发完，由别的分支收尾
        std::future::pending::<()>().await;
    };
    tokio::select! {
        fault = receive(rd, &mut to_inner) => {
            tracing::debug!(%peer, id = user, ?fault, "fless 上行结束");
        }
        // 内层再认证一次，认出的用户必须就是票据上的
        () = super::session(inner, Vec::new(), peer, sh, closed, Some(user)) => {}
        () = pump => {}
        () = tokio::time::sleep_until((adm.created + LIFETIME).into()) => {}
    }
}

/// 收上行的方向帧，按位置去重后写给内层。服务端不在上行写任何东西，所以上行只该有数据与 FIN。
async fn receive<S, W>(mut rd: Reader<S>, w: &mut W) -> Fault
where
    S: AsyncRead + Unpin,
    W: AsyncWrite + Unpin,
{
    let (mut next, mut fin) = (0u64, false);
    loop {
        let f = match rd.frame().await {
            Ok(f) => f,
            Err(e) => return e,
        };
        match f.kind {
            d::DATA => {
                let end = f.offset + f.payload.len() as u64;
                if f.offset > next {
                    return Fault::Bad;
                }
                if end <= next {
                    continue;
                }
                if fin {
                    return Fault::Bad;
                }
                let fresh = &f.payload[(next - f.offset) as usize..];
                if w.write_all(fresh).await.is_err() {
                    return Fault::Closed;
                }
                next = end;
            }
            d::FIN => {
                if f.offset != next {
                    return Fault::Bad;
                }
                if !fin {
                    fin = true;
                    let _ = w.shutdown().await;
                }
            }
            _ => return Fault::Bad,
        }
    }
}

/// 下行路径：等配对 → 从回放窗口按位置发帧，同时收客户端的确认。
/// `Ok` 是 FIN 已被确认；`Fault::Io` 是链路断了，可以换一条下行续接；其余要结束整条逻辑流。
async fn downlink<S>(
    rd: Reader<S>,
    logical: &mut watch::Receiver<Option<Arc<Logical>>>,
    mut offset: u64,
) -> Result<(), Fault>
where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let logical = paired(logical).await.ok_or(Fault::Closed)?;
    let window = &logical.window;
    let (s, buf) = rd.into_parts();
    let (r, mut w) = tokio::io::split(s);
    let mut rd = Reader::new(r, buf);
    let send = async {
        let mut out = Vec::with_capacity(d::MAX_PAYLOAD + 11);
        loop {
            let f = window.next(offset).await?;
            out.clear();
            d::encode_frame(f.kind, f.offset, &f.payload, &mut out);
            w.write_all(&out).await?;
            w.flush().await?;
            if f.kind == d::FIN {
                // FIN 发完只等确认
                return std::future::pending::<Result<(), Fault>>().await;
            }
            offset += f.payload.len() as u64;
        }
    };
    let acks = async {
        loop {
            let f = rd.frame().await?;
            match f.kind {
                d::ACK => window.acknowledge(f.offset)?,
                d::FINACK => return window.acknowledge_fin(f.offset),
                _ => return Err(Fault::Bad),
            }
        }
    };
    tokio::select! {
        r = send => r,
        r = acks => r,
    }
}
