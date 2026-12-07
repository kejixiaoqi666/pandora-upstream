//! mieru 的 TCP 承载（同上游 `underlay_stream.go` 加流模式的 `session.go`）。
//!
//! 每个方向：首段密文前带 24 字节 nonce，之后每次加解密前 nonce 加 1。
//! 会话段：`密文元数据(48) | [密文负载] | 尾填充`；数据段：`密文元数据(48) | 前填充 | [密文负载] | 尾填充`。
//! 一条连接上可以开多个会话（按会话号分）。TCP 自己保序保达，所以不重传、不看窗口，确认段直接忽略。
//! 首段解不开、重放、不是开会话：读一阵再断，不回任何字节。

use std::collections::HashMap;
use std::io;
use std::net::SocketAddr;
use std::sync::atomic::{AtomicU32, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use rand::Rng;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWriteExt};
use tokio::net::TcpListener;
use tokio::net::tcp::OwnedWriteHalf;
use tokio::sync::{mpsc, watch};
use tokio::task::JoinSet;

use super::keys::{self, Cipher, NONCE_LEN, Nonce, TAG_LEN};
use super::meta::{
    ACK_C2S, CLOSE_REQ, CLOSE_RESP, DATA_C2S, DATA_C2S_LE, DATA_S2C, DataMeta, META_LEN, Meta,
    OPEN_REQ, OPEN_RESP, SessionMeta,
};
use super::pad::{self, Strategy};
use super::{Shared, UserEntry, socks};
use crate::{Current, lock, wait_true};

/// 读首段的截止。
const FIRST_TIMEOUT: Duration = Duration::from_secs(10);
const WRITE_TIMEOUT: Duration = Duration::from_secs(60);
/// 没有会话又这么久没收到段：断开连接。
const IDLE_NO_SESSION: Duration = Duration::from_secs(120);
/// 一个数据段的负载上限（上游 `MaxPDU`）。
const MAX_PDU: usize = 32768;
/// 发给对端的窗口值（流模式下对端不用它）。
const WINDOW: u16 = 4096;
/// 每个会话排队等转发的段数；满了就停读连接（背压）。
const QUEUE: usize = 32;
/// 一条连接上同时开着的会话上限。
const MAX_SESSIONS: usize = 1024;
const SEALED_META: usize = META_LEN + TAG_LEN;

pub(crate) async fn serve(listener: TcpListener, current: Current<Shared>) {
    loop {
        match listener.accept().await {
            Ok((c, peer)) => {
                let sh = current.read().unwrap_or_else(|e| e.into_inner()).clone();
                if crate::defense::deny_by_rules(&sh.stats, peer) {
                    continue;
                }
                let _ = c.set_nodelay(true);
                tokio::spawn(async move {
                    // 可信前置先读 PROXY 头换成真实来源（D6），换了来源再按封禁规则判一次（同 Go acceptProxyProtocol）
                    if let Some((c, real)) = crate::proxyproto::resolve(c, peer, &sh.stats).await {
                        if real.ip() != peer.ip() && crate::defense::deny_by_rules(&sh.stats, real)
                        {
                            return;
                        }
                        handle(c, real, sh).await;
                    }
                });
            }
            Err(e) => {
                tracing::debug!(err = %e, "mieru accept 失败");
                tokio::time::sleep(Duration::from_millis(50)).await;
            }
        }
    }
}

struct Writer {
    w: OwnedWriteHalf,
    cipher: Cipher,
    buf: Vec<u8>,
}

struct Session {
    tx: mpsc::Sender<Vec<u8>>,
    close: watch::Sender<bool>,
    next_send: AtomicU32,
}

struct Conn {
    sh: Arc<Shared>,
    user: Arc<UserEntry>,
    peer: SocketAddr,
    strategy: Strategy,
    writer: tokio::sync::Mutex<Writer>,
    sessions: Mutex<HashMap<u32, Arc<Session>>>,
    /// 最近一次收到段的时间。
    last: Mutex<Instant>,
}

impl Conn {
    fn session(&self, sid: u32) -> Option<Arc<Session>> {
        lock(&self.sessions).get(&sid).cloned()
    }

    fn remove(&self, sid: u32) -> Option<Arc<Session>> {
        lock(&self.sessions).remove(&sid)
    }

    async fn flush(w: &mut Writer) -> io::Result<()> {
        match tokio::time::timeout(WRITE_TIMEOUT, w.w.write_all(&w.buf)).await {
            Ok(r) => r,
            Err(_) => Err(io::ErrorKind::TimedOut.into()),
        }
    }

    /// 发一个会话段（开 / 关会话的应答或请求）。
    async fn send_session(&self, proto: u8, sid: u32, seq: u32, payload: &[u8]) -> io::Result<()> {
        let mut g = self.writer.lock().await;
        let w = &mut *g;
        let padding = pad::session(self.strategy, NONCE_LEN + SEALED_META + payload.len());
        let meta = SessionMeta {
            proto,
            sid,
            seq,
            status: 0,
            payload_len: payload.len() as u16,
            suffix_len: padding.len() as u8,
        };
        w.buf.clear();
        w.cipher.seal(&meta.encode(keys::unix_now()), &mut w.buf);
        if !payload.is_empty() {
            w.cipher.seal(payload, &mut w.buf);
        }
        w.buf.extend_from_slice(&padding);
        Self::flush(w).await
    }

    /// 发一个数据段（`payload` 不超过 [`MAX_PDU`]）。
    async fn send_data(&self, sid: u32, seq: u32, payload: &[u8]) -> io::Result<()> {
        let mut g = self.writer.lock().await;
        let w = &mut *g;
        let (prefix, suffix) = (pad::data(), pad::data());
        let meta = DataMeta {
            proto: DATA_S2C,
            sid,
            seq,
            unack: 0,
            window: WINDOW,
            fragment: 0,
            prefix_len: prefix.len() as u8,
            payload_len: payload.len() as u16,
            suffix_len: suffix.len() as u8,
            low_entropy: None,
        };
        w.buf.clear();
        w.cipher.seal(&meta.encode(keys::unix_now()), &mut w.buf);
        w.buf.extend_from_slice(&prefix);
        w.cipher.seal(payload, &mut w.buf);
        w.buf.extend_from_slice(&suffix);
        Self::flush(w).await
    }
}

/// 读循环结束的原因。
enum End {
    /// 对端关了或读写出错。
    Io,
    /// 密文解不开或段不合规：读一阵再断。
    Bad(&'static str),
}

impl From<io::Error> for End {
    fn from(_: io::Error) -> Self {
        Self::Io
    }
}

enum Segment {
    Session(SessionMeta, Vec<u8>),
    Data(DataMeta, Vec<u8>),
}

struct Reader<'a, R> {
    r: &'a mut R,
    cipher: Cipher,
}

impl<R: AsyncRead + Unpin> Reader<'_, R> {
    async fn skip(&mut self, n: u8) -> io::Result<()> {
        let mut pad = [0u8; 255];
        self.r.read_exact(&mut pad[..usize::from(n)]).await?;
        Ok(())
    }

    async fn sealed(&mut self, len: usize) -> Result<Vec<u8>, End> {
        let mut buf = vec![0u8; len + TAG_LEN];
        self.r.read_exact(&mut buf).await?;
        Ok(buf)
    }

    fn open(&mut self, mut buf: Vec<u8>) -> Result<Vec<u8>, End> {
        if !self.cipher.open(&mut buf) {
            return Err(End::Bad("负载解不开"));
        }
        buf.truncate(buf.len() - TAG_LEN);
        Ok(buf)
    }

    async fn meta(&mut self) -> Result<Meta, End> {
        let mut buf = [0u8; SEALED_META];
        self.r.read_exact(&mut buf).await?;
        if !self.cipher.open(&mut buf) {
            return Err(End::Bad("元数据解不开"));
        }
        let plain: &[u8; META_LEN] = buf[..META_LEN].try_into().expect("定长");
        Meta::parse(plain, keys::unix_now()).ok_or(End::Bad("元数据不合规"))
    }

    /// 元数据之后的部分：填充与负载。
    async fn body(&mut self, meta: Meta) -> Result<Segment, End> {
        match meta {
            Meta::Session(m) => {
                let payload = if m.payload_len > 0 {
                    let buf = self.sealed(usize::from(m.payload_len)).await?;
                    self.open(buf)?
                } else {
                    Vec::new()
                };
                self.skip(m.suffix_len).await?;
                Ok(Segment::Session(m, payload))
            }
            Meta::Data(m) => {
                self.skip(m.prefix_len).await?;
                let payload = if m.payload_len == 0 {
                    Vec::new()
                } else if let Some(le) = m.low_entropy {
                    // 低熵段：线上是编码过的密文，后面跟原样的标签
                    let buf = self.sealed(usize::from(m.payload_len)).await?;
                    let (encoded, tag) = buf.split_at(usize::from(m.payload_len));
                    let mut raw = le.decode(encoded).ok_or(End::Bad("低熵负载不合规"))?;
                    raw.extend_from_slice(tag);
                    self.open(raw)?
                } else {
                    let buf = self.sealed(usize::from(m.payload_len)).await?;
                    self.open(buf)?
                };
                self.skip(m.suffix_len).await?;
                Ok(Segment::Data(m, payload))
            }
        }
    }
}

/// 读一阵再断（上游 `drainAfterError`：1–60 秒）。
async fn drain<R: AsyncRead + Unpin>(r: &mut R) {
    let wait = Duration::from_millis(rand::rng().random_range(1000..60000));
    let mut sink = tokio::io::sink();
    let _ = tokio::time::timeout(wait, tokio::io::copy(r, &mut sink)).await;
}

/// 读首段的 nonce 与元数据并认出用户。
async fn first<R: AsyncRead + Unpin>(
    r: &mut R,
    sh: &Shared,
) -> Result<(Arc<UserEntry>, Cipher, Meta), End> {
    let mut head = [0u8; NONCE_LEN + SEALED_META];
    r.read_exact(&mut head).await?;
    let nonce: Nonce = head[..NONCE_LEN].try_into().expect("定长");
    let found = sh
        .discover(&nonce, &head[NONCE_LEN..], &[])
        .ok_or(End::Bad("认不出用户"))?;
    // 抓到的合法首段原样重发，nonce 必然相同
    if !super::fresh_nonce(&nonce) {
        return Err(End::Bad("首段重放"));
    }
    let plain: &[u8; META_LEN] = found.plain[..].try_into().map_err(|_| End::Io)?;
    let meta = Meta::parse(plain, keys::unix_now()).ok_or(End::Bad("元数据不合规"))?;
    if !matches!(meta, Meta::Session(m) if m.proto == OPEN_REQ && m.sid != 0) {
        return Err(End::Bad("首段不是开会话"));
    }
    let cipher = Cipher::opened(found.aead, nonce, found.user.name.clone());
    Ok((found.user, cipher, meta))
}

async fn handle(c: tokio::net::TcpStream, peer: SocketAddr, sh: Arc<Shared>) {
    let closed = sh.closed.subscribe();
    if *closed.borrow() {
        return;
    }
    let (mut rd, wr) = c.into_split();
    let (user, cipher, meta) = match tokio::time::timeout(FIRST_TIMEOUT, first(&mut rd, &sh)).await
    {
        Ok(Ok(v)) => v,
        Ok(Err(End::Io)) => return,
        Ok(Err(End::Bad(why))) => {
            tracing::debug!(%peer, reason = why, users = sh.user_count(), "mieru 首段不过，读一阵再断");
            return drain(&mut rd).await;
        }
        Err(_) => {
            tracing::debug!(%peer, "mieru 读首段超时，读一阵再断");
            return drain(&mut rd).await;
        }
    };
    let kick = user.kick.subscribe();
    let conn = Arc::new(Conn {
        strategy: Strategy::of(&user.name),
        writer: tokio::sync::Mutex::new(Writer {
            w: wr,
            cipher: cipher.sender(),
            buf: Vec::with_capacity(MAX_PDU + 1024),
        }),
        sh,
        user,
        peer,
        sessions: Mutex::default(),
        last: Mutex::new(Instant::now()),
    });
    // 会话任务挂在这里：连接结束时一并中止
    let mut tasks = JoinSet::new();
    let end = {
        let reading = read_loop(&conn, Reader { r: &mut rd, cipher }, meta, &mut tasks);
        let watchdog = async {
            loop {
                tokio::time::sleep(IDLE_NO_SESSION / 4).await;
                if lock(&conn.sessions).is_empty() && lock(&conn.last).elapsed() >= IDLE_NO_SESSION
                {
                    break;
                }
            }
        };
        tokio::select! {
            e = reading => e,
            () = wait_true(kick) => End::Io,
            () = wait_true(closed) => End::Io,
            () = watchdog => End::Io,
        }
    };
    tasks.shutdown().await;
    if let End::Bad(why) = end {
        tracing::debug!(peer = %conn.peer, id = conn.user.id, reason = why, "mieru 段不合规，读一阵再断");
        drain(&mut rd).await;
    }
}

/// 逐段读并分发，直到连接结束。这个 future 只在连接收尾时被丢弃。
async fn read_loop<R: AsyncRead + Unpin>(
    conn: &Arc<Conn>,
    mut reader: Reader<'_, R>,
    first: Meta,
    tasks: &mut JoinSet<()>,
) -> End {
    let mut pending = Some(first);
    loop {
        let meta = match pending.take() {
            Some(m) => m,
            None => match reader.meta().await {
                Ok(m) => m,
                Err(e) => return e,
            },
        };
        let seg = match reader.body(meta).await {
            Ok(s) => s,
            Err(e) => return e,
        };
        *lock(&conn.last) = Instant::now();
        let r = match seg {
            Segment::Session(m, payload) => on_session(conn, m, payload, tasks).await,
            Segment::Data(m, payload) => on_data(conn, m, payload).await,
        };
        if let Err(e) = r {
            return e;
        }
    }
}

async fn on_session(
    conn: &Arc<Conn>,
    m: SessionMeta,
    payload: Vec<u8>,
    tasks: &mut JoinSet<()>,
) -> Result<(), End> {
    match m.proto {
        OPEN_REQ => {
            while tasks.try_join_next().is_some() {}
            if m.sid == 0 {
                return Err(End::Bad("会话号为 0"));
            }
            let (tx, rx) = mpsc::channel(QUEUE);
            let st = Arc::new(Session {
                tx,
                close: watch::Sender::new(false),
                // 0 号给开会话应答
                next_send: AtomicU32::new(1),
            });
            {
                let mut g = lock(&conn.sessions);
                if g.contains_key(&m.sid) {
                    // 重复的开会话：不理
                    return Ok(());
                }
                if g.len() >= MAX_SESSIONS {
                    return Err(End::Bad("会话太多"));
                }
                g.insert(m.sid, st.clone());
            }
            if !payload.is_empty() {
                let _ = st.tx.try_send(payload);
            }
            conn.send_session(OPEN_RESP, m.sid, 0, &[]).await?;
            tasks.spawn(run_session(conn.clone(), m.sid, st, rx));
        }
        CLOSE_REQ => {
            if let Some(st) = conn.remove(m.sid) {
                let seq = st.next_send.fetch_add(1, Ordering::Relaxed);
                st.close.send_replace(true);
                conn.send_session(CLOSE_RESP, m.sid, seq, &[]).await?;
            }
        }
        CLOSE_RESP => {
            if let Some(st) = conn.remove(m.sid) {
                st.close.send_replace(true);
            }
        }
        _ => return Err(End::Bad("客户端发来服务端方向的会话段")),
    }
    Ok(())
}

async fn on_data(conn: &Arc<Conn>, m: DataMeta, payload: Vec<u8>) -> Result<(), End> {
    match m.proto {
        DATA_C2S | DATA_C2S_LE => {}
        // 流模式不重传，确认段没有用
        ACK_C2S => return Ok(()),
        _ => return Err(End::Bad("客户端发来服务端方向的数据段")),
    }
    let Some(st) = conn.session(m.sid) else {
        // 不认识的会话：让对端关掉它（序号用对端等着的那个）
        conn.send_session(CLOSE_REQ, m.sid, m.unack, &[]).await?;
        return Ok(());
    };
    if payload.is_empty() {
        return Ok(());
    }
    // 队列满时停在这里（整条连接停读）；会话关了就丢掉
    tokio::select! {
        _ = st.tx.send(payload) => {}
        () = wait_true(st.close.subscribe()) => {}
    }
    Ok(())
}

/// 一个会话：明文流经内存管道接到 socks5 处理；管道另一头由两个泵接到连接上。
async fn run_session(conn: Arc<Conn>, sid: u32, st: Arc<Session>, mut rx: mpsc::Receiver<Vec<u8>>) {
    let (app, pump) = tokio::io::duplex(2 * MAX_PDU);
    let (mut pr, mut pw) = tokio::io::split(pump);
    let app = async {
        tokio::select! {
            () = socks::serve(app, &conn.sh, &conn.user, conn.peer) => {}
            () = wait_true(st.close.subscribe()) => {}
        }
    };
    // 客户端 → 应用
    let inbound = async {
        let close = st.close.subscribe();
        loop {
            tokio::select! {
                m = rx.recv() => {
                    let Some(data) = m else { break };
                    if pw.write_all(&data).await.is_err() {
                        break;
                    }
                }
                () = wait_true(close.clone()) => break,
            }
        }
        let _ = pw.shutdown().await;
    };
    // 应用 → 客户端；应用那头关了（转发结束或会话被关）就收尾
    let outbound = async {
        let mut buf = vec![0u8; MAX_PDU];
        loop {
            let n = match pr.read(&mut buf).await {
                Ok(0) | Err(_) => break,
                Ok(n) => n,
            };
            if *st.close.borrow() {
                break;
            }
            let seq = st.next_send.fetch_add(1, Ordering::Relaxed);
            if conn.send_data(sid, seq, &buf[..n]).await.is_err() {
                break;
            }
        }
        // 还登记着说明是我方先结束：通知对端关会话
        if conn.remove(sid).is_some() {
            let seq = st.next_send.fetch_add(1, Ordering::Relaxed);
            let _ = conn.send_session(CLOSE_REQ, sid, seq, &[]).await;
        }
        st.close.send_replace(true);
    };
    tokio::join!(app, inbound, outbound);
}
