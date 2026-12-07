//! 记录器（Go `recorder.go`）：转发路径只做非阻塞入队；聚合线程按窗口边界封存并落盘。
//! 写盘慢只会让队列积压（有上限，满了记缺口），不会反压到转发路径。

use std::collections::HashMap;
use std::path::PathBuf;
use std::sync::Arc;
use std::sync::atomic::{AtomicI64, AtomicU64, Ordering};
use std::sync::mpsc::{Receiver, RecvTimeoutError, SyncSender, TrySendError, sync_channel};
use std::thread::JoinHandle;
use std::time::Duration;

use super::store::Store;
use super::{
    Config, Cursor, GAP_DISK_ERROR, GAP_DISK_FULL, GAP_QUEUE_FULL, Gap, Key, Pending, Record,
    Stats, now_ms, panel_of,
};

/// 读时钟（unix 毫秒）；测试里换成假时钟。
pub type Clock = Arc<dyn Fn() -> i64 + Send + Sync>;

pub(super) struct Event {
    pub(super) key: Key,
    pub(super) at: i64,
    pub(super) failed: bool,
}

pub(super) enum Msg {
    Ev(Event),
    Stop,
}

#[derive(Debug)]
pub(super) struct Bucket {
    first: i64,
    last: i64,
    conns: u32,
    fail: u32,
}

/// 封存的一个时间窗；可以因内存阈值提前封存，起止就是实际起止（unix 毫秒）。
#[derive(Clone, Debug, Default)]
pub(super) struct Window {
    pub(super) start: i64,
    pub(super) end: i64,
    pub(super) records: Vec<Record>,
    pub(super) gaps: Vec<Gap>,
}

/// 转发路径与聚合线程共用的计数。
#[derive(Default)]
pub(super) struct Counters {
    queued: AtomicU64,
    /// 自上次封存以来的队列满次数（封存时写成缺口）。
    lost: AtomicU64,
    lost_total: AtomicU64,
    pub(super) lost_disk: AtomicU64,
    pub(super) pending: AtomicI64,
}

/// 访问记录器：转发路径经 [`Recorder::record`] 入队，上报经 [`Recorder::pending`] / [`Recorder::ack`] 读文件。
pub struct Recorder {
    tx: SyncSender<Msg>,
    clock: Clock,
    counters: Arc<Counters>,
    pub(super) store: Arc<Store>,
}

/// 聚合线程的把手：[`Runner::stop`] 通知收尾，等最后一个窗口写完。
pub struct Runner {
    tx: SyncSender<Msg>,
    thread: Option<JoinHandle<()>>,
}

/// 聚合线程的全部状态（只在这个线程里读写；测试里直接单线程调用，确定性）。
pub(super) struct Agg {
    pub(super) cfg: Config,
    pub(super) store: Arc<Store>,
    counters: Arc<Counters>,
    clock: Clock,
    rx: Receiver<Msg>,
    pub(super) buckets: HashMap<Key, Bucket>,
    pub(super) win_start: i64,
    pub(super) backlog: Vec<Window>,
    stopping: bool,
}

/// 按配置起记录器与聚合线程；`root` 是留证根目录，建不起来报错。
pub fn start(cfg: Config, root: PathBuf) -> Result<(Arc<Recorder>, Runner), String> {
    start_with_clock(cfg, root, Arc::new(now_ms))
}

/// 同 [`start`]，时钟可换（测试用）。
pub fn start_with_clock(
    cfg: Config,
    root: PathBuf,
    clock: Clock,
) -> Result<(Arc<Recorder>, Runner), String> {
    let (rec, agg) = new_parts(cfg, root, clock)?;
    let tx = rec.tx.clone();
    let thread = std::thread::Builder::new()
        .name("access-agg".into())
        .spawn(move || agg.run())
        .map_err(|e| format!("access: 起聚合线程: {e}"))?;
    Ok((
        rec,
        Runner {
            tx,
            thread: Some(thread),
        },
    ))
}

pub(super) fn new_parts(
    cfg: Config,
    root: PathBuf,
    clock: Clock,
) -> Result<(Arc<Recorder>, Agg), String> {
    let cfg = cfg.normalized()?;
    let store = Arc::new(Store::new(root, cfg.clone())?);
    let (tx, rx) = sync_channel(cfg.queue_size as usize);
    let counters = Arc::new(Counters::default());
    let win_start = clock();
    let rec = Arc::new(Recorder {
        tx,
        clock: clock.clone(),
        counters: counters.clone(),
        store: store.clone(),
    });
    let agg = Agg {
        cfg,
        store,
        counters,
        clock,
        rx,
        buckets: HashMap::new(),
        win_start,
        backlog: Vec::new(),
        stopping: false,
    };
    Ok((rec, agg))
}

impl Recorder {
    /// 记一次访问（一条转发连接或一个 UDP 会话的建立）；failed 为真表示上游没拨通。
    ///
    /// 转发路径上唯一的入口：一次读时钟加一次非阻塞入队，绝不等待；队列满就放弃这一条并计数（落盘时写成缺口）。
    pub fn record(&self, key: Key, failed: bool) {
        if key.user_id <= 0 {
            return;
        }
        let ev = Event {
            key,
            at: (self.clock)(),
            failed,
        };
        match self.tx.try_send(Msg::Ev(ev)) {
            Ok(()) => {
                self.counters.queued.fetch_add(1, Ordering::Relaxed);
            }
            Err(TrySendError::Full(_) | TrySendError::Disconnected(_)) => {
                self.counters.lost.fetch_add(1, Ordering::Relaxed);
                self.counters.lost_total.fetch_add(1, Ordering::Relaxed);
            }
        }
    }

    /// 累计计数与健康状态。
    pub fn stats(&self) -> Stats {
        stats_of(&self.counters, &self.store)
    }

    /// 取 `panel` 目录里游标之后的窗口：累计桶数不超过 `max_buckets`、窗口数不超过 `max_windows`
    /// （至少取一个窗口；窗口不拆）。正在写的文件尾部不完整时停在上一个完整窗口。
    pub fn pending(&self, panel: &str, max_buckets: usize, max_windows: usize) -> Pending {
        self.store.pending(panel, max_buckets, max_windows)
    }

    /// 记下 `c` 之前的窗口已交付（面板已入库）。游标只前进。
    pub fn ack(&self, panel: &str, c: &Cursor) -> std::io::Result<()> {
        self.store.ack(panel, c)
    }
}

impl Runner {
    /// 通知聚合线程收尾并等它把最后一个窗口写完（在内核停止接新连接之后调）。
    pub fn stop(mut self) {
        self.finish();
    }

    fn finish(&mut self) {
        if let Some(t) = self.thread.take() {
            // 阻塞发送：队列满时等聚合线程腾出位置；线程已经没了就直接收尸
            let _ = self.tx.send(Msg::Stop);
            let _ = t.join();
        }
    }
}

impl Drop for Runner {
    fn drop(&mut self) {
        self.finish();
    }
}

/// Go 零时刻（公元 1 年 1 月 1 日 UTC）的 unix 毫秒：Go 的 `Time.Truncate` 以它为基准，窗口边界与 Go 版一致。
const GO_ZERO_MS: i64 = -62_135_596_800_000;

/// 下一个窗口边界。
pub(super) fn next_boundary(now: i64, window: i64) -> i64 {
    (now - GO_ZERO_MS).div_euclid(window) * window + GO_ZERO_MS + window
}

impl Agg {
    /// 聚合线程主体：消费队列、按窗口边界封存并落盘，收到停止就把没封存的桶最后写一次。
    fn run(mut self) {
        let window = self.cfg.window_ms();
        let mut next = next_boundary((self.clock)(), window);
        while !self.stopping {
            let now = (self.clock)();
            if now >= next {
                self.drain();
                self.seal((self.clock)());
                next = next_boundary((self.clock)(), window);
                continue;
            }
            match self
                .rx
                .recv_timeout(Duration::from_millis((next - now) as u64))
            {
                Ok(Msg::Ev(ev)) => self.ingest(ev),
                Ok(Msg::Stop) | Err(RecvTimeoutError::Disconnected) => self.stopping = true,
                Err(RecvTimeoutError::Timeout) => {}
            }
        }
        self.drain();
        self.seal((self.clock)());
        let st = stats_of(&self.counters, &self.store);
        tracing::info!(
            queued = st.queued,
            lost_queue_full = st.lost_queue_full,
            lost_disk = st.lost_disk,
            windows_written = st.windows_written,
            write_errors = st.write_errors,
            pending_buckets = st.pending_buckets,
            "访问留证已停止"
        );
    }

    fn add(&mut self, ev: Event) {
        let b = self.buckets.entry(ev.key).or_insert(Bucket {
            first: ev.at,
            last: ev.at,
            conns: 0,
            fail: 0,
        });
        b.last = ev.at;
        b.conns = b.conns.saturating_add(1);
        if ev.failed {
            b.fail = b.fail.saturating_add(1);
        }
    }

    /// 把一个事件并进桶；桶数到阈值就提前封存（不丢不合并）。
    pub(super) fn ingest(&mut self, ev: Event) {
        self.add(ev);
        if self.buckets.len() as i64 >= self.cfg.seal_buckets {
            self.seal((self.clock)());
        }
    }

    /// 把队列里已有的事件全部并进桶（封存之前调，让边界前入队的事件进这个窗口）。
    pub(super) fn drain(&mut self) {
        while let Ok(m) = self.rx.try_recv() {
            match m {
                Msg::Ev(ev) => self.ingest(ev),
                Msg::Stop => self.stopping = true,
            }
        }
    }

    /// 把当前桶封成一个窗口交给落盘（写不进去的窗口留在暂存里下次重试）。
    pub(super) fn seal(&mut self, end: i64) {
        let w = self.build(end);
        let w = (!w.records.is_empty() || !w.gaps.is_empty()).then_some(w);
        self.deliver(w);
    }

    /// 取走当前桶（与队列满的计数）封成窗口，窗口从上一次封存的时刻起到 `end`。
    pub(super) fn build(&mut self, end: i64) -> Window {
        let mut w = Window {
            start: self.win_start,
            end,
            ..Window::default()
        };
        let lost = self.counters.lost.swap(0, Ordering::Relaxed);
        if lost > 0 {
            w.gaps.push(Gap {
                reason: GAP_QUEUE_FULL.into(),
                lost,
            });
        }
        self.win_start = end;
        for (k, b) in self.buckets.drain() {
            let (panel, inbound) = panel_of(&k.inbound);
            w.records.push(Record {
                panel: panel.into(),
                kind: "b".into(),
                ws: w.start,
                we: end,
                first: b.first,
                last: b.last,
                uid: k.user_id,
                src: k.src.to_string(),
                inbound: inbound.into(),
                dst: k.host,
                port: k.port,
                network: k.network.into(),
                conns: b.conns,
                fail: b.fail,
                ..Record::default()
            });
        }
        w.records.sort_by(|a, b| {
            (
                &a.panel, a.uid, &a.src, &a.inbound, &a.dst, a.port, &a.network,
            )
                .cmp(&(
                    &b.panel, b.uid, &b.src, &b.inbound, &b.dst, b.port, &b.network,
                ))
        });
        w
    }

    /// 先重试暂存里的旧窗口再写新窗口；写不进去的留着，超过暂存上限时最旧的窗口改记缺口（不静默）。
    fn deliver(&mut self, w: Option<Window>) {
        if let Some(w) = w {
            self.backlog.push(w);
        }
        while let Some(first) = self.backlog.first() {
            if let Err(e) = self.store.write(first) {
                tracing::warn!(err = %e, backlog_windows = self.backlog.len(), "访问留证写盘失败，暂存在内存里等待重试");
                break;
            }
            self.backlog.remove(0);
        }
        self.trim_backlog();
        self.store.housekeep((self.clock)());
        self.counters
            .pending
            .store(backlog_buckets(&self.backlog) as i64, Ordering::Relaxed);
    }

    /// 暂存的桶数超过上限时，把最旧的窗口的桶换成一条缺口（写明少了多少次连接、为什么）。
    fn trim_backlog(&mut self) {
        let reason = if self.store.disk_full.load(Ordering::Relaxed) {
            GAP_DISK_FULL
        } else {
            GAP_DISK_ERROR
        };
        let max = self.cfg.max_pending_buckets as usize;
        let mut i = 0;
        while i < self.backlog.len() && backlog_buckets(&self.backlog) > max {
            let w = &mut self.backlog[i];
            i += 1;
            if w.records.is_empty() {
                continue;
            }
            let lost: u64 = w.records.iter().map(|r| u64::from(r.conns)).sum();
            w.gaps.push(Gap {
                reason: reason.into(),
                lost,
            });
            w.records.clear();
            self.counters.lost_disk.fetch_add(lost, Ordering::Relaxed);
            tracing::error!(
                reason,
                lost,
                window_start = w.start,
                "访问留证暂存溢出，最旧窗口的记录已丢失并记为缺口"
            );
        }
    }
}

fn backlog_buckets(ws: &[Window]) -> usize {
    ws.iter().map(|w| w.records.len()).sum()
}

fn stats_of(c: &Counters, s: &Store) -> Stats {
    Stats {
        queued: c.queued.load(Ordering::Relaxed),
        lost_queue_full: c.lost_total.load(Ordering::Relaxed),
        lost_disk: c.lost_disk.load(Ordering::Relaxed),
        windows_written: s.windows.load(Ordering::Relaxed),
        write_errors: s.write_errors.load(Ordering::Relaxed),
        pending_buckets: c.pending.load(Ordering::Relaxed),
        pruned_files: s.pruned.load(Ordering::Relaxed),
        read_errors: s.read_errors.load(Ordering::Relaxed),
    }
}
