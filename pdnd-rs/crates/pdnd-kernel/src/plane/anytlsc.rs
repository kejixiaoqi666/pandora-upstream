//! AnyTLS 客户端会话池（fless 出站用），同 Go 版 `nativewire/anytls/session` 的客户端一侧。
//!
//! - 新会话：先原样发认证头（SHA-256(口令) | 填充长度 | 零填充，长度取填充方案第 0 包），
//!   再发 settings（`v=2`、客户端名、方案 md5）——settings 先攒着，和第一条子流的 SYN、PSH 一次发出；
//! - 帧头 7 字节：命令、子流号（u32）、长度（u16）；
//! - 一个会话同一时间只跑一条子流：子流结束且会话还活着就回空闲池，下次优先用最新建的会话；
//!   空闲超过 30 秒的每 30 秒清一次；
//! - 对端声明 v≥2 时，复用会话开第二条及以后的子流，3 秒内收不到 SYNACK 就关会话；SYNACK 带数据表示子流失败；
//! - 前 `stop` 个写包按填充方案切分 / 补 WASTE 帧，之后原样写；服务端下发的新方案（UPDATE_PADDING）整个池共用。

use std::collections::HashMap;
use std::future::Future;
use std::io;
use std::net::SocketAddr;
use std::pin::Pin;
use std::sync::atomic::{AtomicBool, AtomicU8, AtomicU32, AtomicU64, Ordering};
use std::sync::{Arc, Mutex, Weak};
use std::time::{Duration, Instant};

use md5::{Digest as _, Md5};
use sha2::Sha256;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt, ReadHalf, WriteHalf};
use tokio::sync::{mpsc, oneshot};
use tokio::task::AbortHandle;

use crate::lock;
use crate::vless::anytls::{
    CMD_ALERT, CMD_FIN, CMD_HEART_REQUEST, CMD_HEART_RESPONSE, CMD_PSH, CMD_SERVER_SETTINGS,
    CMD_SETTINGS, CMD_SYN, CMD_SYNACK, CMD_UPDATE_PADDING, CMD_WASTE, DEFAULT_PADDING, frame,
};

/// 空闲会话保留时长与清理间隔（同 Go 版 fless 传给池的 30 秒）。
const IDLE: Duration = Duration::from_secs(30);
/// 复用会话开子流后等 SYNACK 的时限。
const SYNACK_WAIT: Duration = Duration::from_secs(3);
/// 控制帧写入时限。
const CONTROL_WRITE: Duration = Duration::from_secs(5);
/// 每个 PSH 帧最多带的数据。
const MAX_FRAME: usize = 0xFFFF;
/// 客户端名（同 Go 版 `util.Version`）。
const CLIENT: &str = "sing-anytls/0.0.13";
/// 子流收包队列：满了读循环等（背压）。
const STREAM_QUEUE: usize = 8;

/// 会话底下的连接（已过 REALITY 与外壳）。
pub(super) trait Wire: AsyncRead + AsyncWrite + Unpin + Send + Sync {}
impl<T: AsyncRead + AsyncWrite + Unpin + Send + Sync> Wire for T {}
pub(super) type Io = Box<dyn Wire>;

/// 拨号结果：连接、外壳握手多读到的字节、本地地址。
pub(super) type Dialed = (Io, Vec<u8>, SocketAddr);
pub(super) type DialFuture = Pin<Box<dyn Future<Output = io::Result<Dialed>> + Send>>;
pub(super) type Dial = Box<dyn Fn() -> DialFuture + Send + Sync>;

/// 填充方案里一个包的一段：固定长度，或「负载写完就停」的检查点。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Size {
    Len(usize),
    Check,
}

/// 客户端用的填充方案（同 Go 版 `PaddingFactory`）。
#[derive(Debug)]
struct Scheme {
    md5: String,
    stop: u32,
    map: HashMap<String, String>,
}

impl Scheme {
    /// 行是 `key=value`；必须有整数 `stop`，否则方案无效。
    fn new(raw: &[u8]) -> Option<Self> {
        let map: HashMap<String, String> = String::from_utf8_lossy(raw)
            .split('\n')
            .filter_map(|l| l.split_once('='))
            .map(|(k, v)| (k.to_owned(), v.to_owned()))
            .collect();
        let stop = map.get("stop")?.parse::<i64>().ok()?;
        let md5 = Md5::digest(raw)
            .iter()
            .map(|b| format!("{b:02x}"))
            .collect();
        Some(Self {
            md5,
            // 负数当 0（不填充）；Go 转 uint32 会变成极大值、一直填充
            stop: u32::try_from(stop).unwrap_or(0),
            map,
        })
    }

    /// 第 `pkt` 个包的切分：`a-b` 在 [a, b) 里随机（a = b 取 a），`c` 是检查点，不合法的段跳过。
    fn sizes(&self, pkt: u32) -> Vec<Size> {
        let Some(s) = self.map.get(&pkt.to_string()) else {
            return Vec::new();
        };
        let mut out = Vec::new();
        for part in s.split(',') {
            if part == "c" {
                out.push(Size::Check);
                continue;
            }
            let Some((a, b)) = part.split_once('-') else {
                continue;
            };
            let (Ok(a), Ok(b)) = (a.parse::<i64>(), b.parse::<i64>()) else {
                continue;
            };
            let (lo, hi) = if a > b { (b, a) } else { (a, b) };
            if lo <= 0 {
                continue;
            }
            let n = if lo == hi {
                lo
            } else {
                rand::random_range(lo..hi)
            };
            out.push(Size::Len(usize::try_from(n).unwrap_or(0)));
        }
        out
    }
}

type Shared = Arc<Mutex<Arc<Scheme>>>;

/// 写一侧：settings 攒包、前几个包按方案填充。
struct Writer {
    w: Option<WriteHalf<Io>>,
    buffering: bool,
    buf: Vec<u8>,
    pkt: u32,
    padding: bool,
}

impl Writer {
    fn conn(&mut self) -> io::Result<&mut WriteHalf<Io>> {
        self.w
            .as_mut()
            .ok_or_else(|| io::Error::new(io::ErrorKind::BrokenPipe, "AnyTLS 会话已关闭"))
    }

    /// 写一段并立即送出：每段各自成一个 TLS 记录（填充就是按记录长度来的）。
    async fn put(&mut self, b: &[u8]) -> io::Result<()> {
        let w = self.conn()?;
        w.write_all(b).await?;
        w.flush().await
    }

    /// 同 Go 版 `writeConnLocked`。
    async fn write(&mut self, scheme: &Scheme, b: &[u8]) -> io::Result<()> {
        if self.buffering {
            self.buf.extend_from_slice(b);
            return Ok(());
        }
        let joined;
        let mut rest: &[u8] = if self.buf.is_empty() {
            b
        } else {
            self.buf.extend_from_slice(b);
            joined = std::mem::take(&mut self.buf);
            &joined
        };
        if self.padding {
            self.pkt += 1;
            if self.pkt < scheme.stop {
                for size in scheme.sizes(self.pkt) {
                    let l = match size {
                        Size::Check if rest.is_empty() => break,
                        Size::Check => continue,
                        Size::Len(l) => l,
                    };
                    if rest.len() > l {
                        // 整包都是负载
                        self.put(&rest[..l]).await?;
                        rest = &rest[l..];
                    } else if !rest.is_empty() {
                        // 负载的最后一段，不足的用 WASTE 帧补齐
                        let mut out = rest.to_vec();
                        if let Some(pad) = l.checked_sub(rest.len() + 7).filter(|p| *p > 0) {
                            out.extend_from_slice(&frame(CMD_WASTE, 0, &vec![0; pad]));
                        }
                        self.put(&out).await?;
                        rest = &[];
                    } else {
                        // 纯填充包
                        self.put(&frame(CMD_WASTE, 0, &vec![0; l])).await?;
                    }
                }
                if !rest.is_empty() {
                    self.put(rest).await?;
                }
                return Ok(());
            }
            self.padding = false;
        }
        self.put(rest).await
    }
}

/// 子流收到的事件。
#[derive(Debug)]
pub(super) enum Ev {
    Data(Vec<u8>),
    /// SYNACK 带了错误文字
    Refused,
}

/// 当前子流的登记。
#[derive(Default)]
struct Cur {
    sid: u32,
    tx: Option<mpsc::Sender<Ev>>,
    synack: Option<oneshot::Sender<()>>,
}

struct Inner {
    w: tokio::sync::Mutex<Writer>,
    scheme: Shared,
    cur: Mutex<Cur>,
    peer_v: AtomicU8,
    dead: AtomicBool,
}

impl Inner {
    fn scheme(&self) -> Arc<Scheme> {
        lock(&self.scheme).clone()
    }

    async fn write(&self, b: &[u8]) -> io::Result<()> {
        if self.dead.load(Ordering::Relaxed) {
            return Err(io::Error::new(
                io::ErrorKind::BrokenPipe,
                "AnyTLS 会话已关闭",
            ));
        }
        let scheme = self.scheme();
        let r = self.w.lock().await.write(&scheme, b).await;
        if r.is_err() {
            self.dead.store(true, Ordering::Relaxed);
        }
        r
    }

    /// 控制帧：5 秒写不完算会话坏了。
    async fn control(&self, cmd: u8, sid: u32, data: &[u8]) -> io::Result<()> {
        match tokio::time::timeout(CONTROL_WRITE, self.write(&frame(cmd, sid, data))).await {
            Ok(r) => r,
            Err(_) => {
                self.dead.store(true, Ordering::Relaxed);
                Err(io::Error::new(
                    io::ErrorKind::TimedOut,
                    "AnyTLS 控制帧写超时",
                ))
            }
        }
    }

    /// PSH，按 0xFFFF 切成多帧，一次写出。
    async fn data(&self, sid: u32, data: &[u8]) -> io::Result<()> {
        let mut out = Vec::with_capacity(data.len() + 7 * (data.len() / MAX_FRAME + 1));
        for c in data.chunks(MAX_FRAME) {
            out.extend_from_slice(&frame(CMD_PSH, sid, c));
        }
        self.write(&out).await
    }
}

/// 一个会话（一条底层连接）。丢掉时连接关闭。
pub(super) struct Session {
    seq: u64,
    inner: Arc<Inner>,
    next_sid: AtomicU32,
    reader: AbortHandle,
    idle_since: Mutex<Instant>,
    pub(super) local: SocketAddr,
}

impl Drop for Session {
    fn drop(&mut self) {
        self.reader.abort();
    }
}

impl Session {
    fn dead(&self) -> bool {
        self.inner.dead.load(Ordering::Relaxed) || self.reader.is_finished()
    }

    /// 关掉会话：停读循环，写一侧在下次写时报错。
    fn kill(&self) {
        self.inner.dead.store(true, Ordering::Relaxed);
        self.reader.abort();
        if let Ok(mut w) = self.inner.w.try_lock() {
            w.w = None;
        }
    }

    /// 开一条子流：SYN + PSH(目标 SOCKS 地址)。返回子流号与收包队列。
    pub(super) async fn open(
        self: &Arc<Self>,
        addr: &[u8],
    ) -> io::Result<(u32, mpsc::Receiver<Ev>)> {
        let sid = self.next_sid.fetch_add(1, Ordering::Relaxed) + 1;
        let (tx, rx) = mpsc::channel(STREAM_QUEUE);
        let synack = (sid >= 2 && self.inner.peer_v.load(Ordering::Relaxed) >= 2).then(|| {
            let (t, r) = oneshot::channel();
            let me = Arc::downgrade(self);
            tokio::spawn(async move {
                if tokio::time::timeout(SYNACK_WAIT, r).await.is_err()
                    && let Some(s) = me.upgrade()
                {
                    s.kill();
                }
            });
            t
        });
        *lock(&self.inner.cur) = Cur {
            sid,
            tx: Some(tx),
            synack,
        };
        self.inner.control(CMD_SYN, sid, &[]).await?;
        // settings、SYN 与这个 PSH 一次发出
        self.inner.w.lock().await.buffering = false;
        self.inner.data(sid, addr).await?;
        Ok((sid, rx))
    }

    pub(super) async fn send(&self, sid: u32, data: &[u8]) -> io::Result<()> {
        self.inner.data(sid, data).await
    }

    /// 子流结束：发 FIN，撤登记。
    pub(super) async fn close_stream(&self, sid: u32) {
        {
            let mut c = lock(&self.inner.cur);
            if c.sid == sid {
                *c = Cur::default();
            }
        }
        let _ = self.inner.control(CMD_FIN, sid, &[]).await;
    }
}

/// 读循环：按帧分发给当前子流，处理控制帧。返回即会话结束。
async fn read_loop<R: AsyncRead + Unpin>(mut r: R, inner: Arc<Inner>) {
    let res: io::Result<()> = async {
        let mut hdr = [0u8; 7];
        loop {
            r.read_exact(&mut hdr).await?;
            let cmd = hdr[0];
            let sid = u32::from_be_bytes([hdr[1], hdr[2], hdr[3], hdr[4]]);
            let mut data = vec![0u8; usize::from(u16::from_be_bytes([hdr[5], hdr[6]]))];
            r.read_exact(&mut data).await?;
            match cmd {
                CMD_PSH if !data.is_empty() => {
                    let tx = {
                        let c = lock(&inner.cur);
                        (c.sid == sid).then(|| c.tx.clone()).flatten()
                    };
                    if let Some(tx) = tx {
                        let _ = tx.send(Ev::Data(data)).await;
                    }
                }
                CMD_SYNACK => {
                    let tx = {
                        let mut c = lock(&inner.cur);
                        if let Some(s) = c.synack.take() {
                            let _ = s.send(());
                        }
                        (c.sid == sid && !data.is_empty())
                            .then(|| c.tx.clone())
                            .flatten()
                    };
                    if let Some(tx) = tx {
                        let _ = tx.send(Ev::Refused).await;
                    }
                }
                CMD_FIN => {
                    let mut c = lock(&inner.cur);
                    if c.sid == sid {
                        // 丢掉发送端：子流读到结尾
                        c.tx = None;
                    }
                }
                // 服务端告警：会话结束
                CMD_ALERT if !data.is_empty() => return Ok(()),
                CMD_UPDATE_PADDING if !data.is_empty() => {
                    if let Some(s) = Scheme::new(&data) {
                        *lock(&inner.scheme) = Arc::new(s);
                    }
                }
                CMD_HEART_REQUEST => inner.control(CMD_HEART_RESPONSE, sid, &[]).await?,
                CMD_SERVER_SETTINGS if !data.is_empty() => {
                    let text = String::from_utf8_lossy(&data);
                    if let Some(v) = text
                        .split('\n')
                        .filter_map(|l| l.split_once('='))
                        .find(|(k, _)| *k == "v")
                        .and_then(|(_, v)| v.parse::<u8>().ok())
                    {
                        inner.peer_v.store(v, Ordering::Relaxed);
                    }
                }
                // WASTE、SETTINGS、心跳回应等：数据已读掉，忽略
                _ => {}
            }
        }
    }
    .await;
    if let Err(e) = res {
        tracing::debug!(err = %e, "AnyTLS 会话读结束");
    }
    inner.dead.store(true, Ordering::Relaxed);
    *lock(&inner.cur) = Cur::default();
}

/// 一个出站的会话池。
pub(super) struct Pool {
    dial: Dial,
    proof: [u8; 32],
    scheme: Shared,
    idle: Mutex<Vec<Arc<Session>>>,
    seq: AtomicU64,
    janitor: AtomicBool,
}

impl Drop for Pool {
    fn drop(&mut self) {
        for s in lock(&self.idle).drain(..) {
            s.kill();
        }
    }
}

impl Pool {
    pub(super) fn new(password: &str, dial: Dial) -> Arc<Self> {
        let scheme = Scheme::new(DEFAULT_PADDING.as_bytes()).expect("缺省填充方案");
        Arc::new(Self {
            dial,
            proof: Sha256::digest(password.as_bytes()).into(),
            scheme: Arc::new(Mutex::new(Arc::new(scheme))),
            idle: Mutex::default(),
            seq: AtomicU64::new(0),
            janitor: AtomicBool::new(false),
        })
    }

    /// 取一个空闲会话（最新建的优先），没有就新建。
    pub(super) async fn session(self: &Arc<Self>) -> io::Result<Arc<Session>> {
        let idle = {
            let mut v = lock(&self.idle);
            v.retain(|s| !s.dead());
            let best = (0..v.len()).max_by_key(|&i| v[i].seq);
            best.map(|i| v.swap_remove(i))
        };
        match idle {
            Some(s) => Ok(s),
            None => self.create().await,
        }
    }

    /// 子流用完、会话还好：回空闲池。
    pub(super) fn put_back(&self, s: Arc<Session>) {
        if s.dead() {
            return;
        }
        *lock(&s.idle_since) = Instant::now();
        lock(&self.idle).push(s);
    }

    async fn create(self: &Arc<Self>) -> io::Result<Arc<Session>> {
        self.start_janitor();
        let (io, pending, local) = (self.dial)().await?;
        let (rd, mut wr) = tokio::io::split(io);
        let scheme = lock(&self.scheme).clone();
        // 认证头原样写，不计入填充包数
        let pad = match scheme.sizes(0).first() {
            Some(Size::Len(n)) => (*n).min(usize::from(u16::MAX)),
            _ => 0,
        };
        let mut auth = self.proof.to_vec();
        auth.extend_from_slice(&u16::try_from(pad).unwrap_or(0).to_be_bytes());
        auth.resize(auth.len() + pad, 0);
        wr.write_all(&auth).await?;
        wr.flush().await?;
        let inner = Arc::new(Inner {
            w: tokio::sync::Mutex::new(Writer {
                w: Some(wr),
                buffering: true,
                buf: Vec::new(),
                pkt: 0,
                padding: true,
            }),
            scheme: self.scheme.clone(),
            cur: Mutex::default(),
            peer_v: AtomicU8::new(0),
            dead: AtomicBool::new(false),
        });
        let settings = format!("v=2\nclient={CLIENT}\npadding-md5={}", scheme.md5);
        inner.control(CMD_SETTINGS, 0, settings.as_bytes()).await?;
        let r: ReadHalf<Io> = rd;
        let reader = tokio::spawn(read_loop(
            std::io::Cursor::new(pending).chain(r),
            inner.clone(),
        ))
        .abort_handle();
        Ok(Arc::new(Session {
            seq: self.seq.fetch_add(1, Ordering::Relaxed) + 1,
            inner,
            next_sid: AtomicU32::new(0),
            reader,
            idle_since: Mutex::new(Instant::now()),
            local,
        }))
    }

    /// 每 30 秒关掉空闲超过 30 秒的会话；池丢掉后自己退出。
    fn start_janitor(self: &Arc<Self>) {
        if self.janitor.swap(true, Ordering::Relaxed) {
            return;
        }
        let me: Weak<Self> = Arc::downgrade(self);
        tokio::spawn(async move {
            let mut t = tokio::time::interval_at(tokio::time::Instant::now() + IDLE, IDLE);
            loop {
                t.tick().await;
                let Some(p) = me.upgrade() else { return };
                p.sweep(IDLE);
            }
        });
    }

    fn sweep(&self, keep: Duration) {
        let old: Vec<Arc<Session>> = {
            let mut v = lock(&self.idle);
            let (old, live) = v
                .drain(..)
                .partition(|s| s.dead() || lock(&s.idle_since).elapsed() >= keep);
            *v = live;
            old
        };
        for s in old {
            s.kill();
        }
    }

    #[cfg(test)]
    pub(super) fn idle_count(&self) -> usize {
        lock(&self.idle).len()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn scheme_sizes() {
        let s = Scheme::new(DEFAULT_PADDING.as_bytes()).unwrap();
        assert_eq!(s.stop, 8);
        assert_eq!(s.md5.len(), 32);
        assert_eq!(s.sizes(0), vec![Size::Len(30)]);
        let two = s.sizes(2);
        assert_eq!(two.len(), 9);
        assert_eq!(two[1], Size::Check);
        assert!(matches!(two[0], Size::Len(n) if (400..500).contains(&n)));
        assert_eq!(s.sizes(3)[0], Size::Len(9));
        assert!(s.sizes(9).is_empty());
        assert!(Scheme::new(b"0=1-2").is_none());
        assert!(Scheme::new(b"stop=x").is_none());
        // 不合法的段跳过
        let s = Scheme::new(b"stop=3\n1=0-5,x,7-7,c").unwrap();
        assert_eq!(s.sizes(1), vec![Size::Len(7), Size::Check]);
    }

    /// 按方案切出来的包：负载完整、顺序不变，补的是 WASTE 帧。
    #[tokio::test]
    async fn padded_writes_keep_payload() {
        let (a, mut b) = tokio::io::duplex(1 << 20);
        let io: Io = Box::new(a);
        let (r, w) = tokio::io::split(io);
        let mut wr = Writer {
            w: Some(w),
            buffering: false,
            buf: Vec::new(),
            pkt: 0,
            padding: true,
        };
        let s = Scheme::new(b"stop=3\n1=20-20\n2=10-10,c,50-50").unwrap();
        let payload: Vec<u8> = (0..35u8).collect();
        wr.write(&s, &payload).await.unwrap();
        wr.write(&s, b"x").await.unwrap();
        wr.write(&s, b"tail").await.unwrap();
        drop((wr, r));
        let mut got = Vec::new();
        b.read_to_end(&mut got).await.unwrap();
        // 包 1：20 字节负载 + 剩余 15 字节原样跟上；包 2：1 字节 + 2 字节 WASTE（10-1-7）；包 3 起原样
        let mut want = payload.clone();
        want.push(b'x');
        want.extend_from_slice(&frame(CMD_WASTE, 0, &[0, 0]));
        want.extend_from_slice(b"tail");
        assert_eq!(got, want);
    }
}
