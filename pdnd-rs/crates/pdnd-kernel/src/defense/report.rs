//! 上报用的窗口聚合（同 Go 版 `kernel/defense_report.go`、`defense_port.go`）。
//!
//! 引擎每记一条信号，就按 (来源键, 场景, 入站标签, 细分原因) 累加进每个已登记取数方（面板）的窗口；
//! 取数方周期性取走并开始下一个窗口。每个窗口的桶数有上限，满了新的桶被丢弃并计数，已有的桶照常累加；
//! 取数方数量也有上限。没有取数方登记时记录是一次原子读，什么都不做。

use std::collections::HashMap;
use std::net::IpAddr;
use std::sync::Mutex;
use std::sync::atomic::{AtomicUsize, Ordering};

use pdnd_node::{DefenseBucket, DefenseWindow};

use super::signal::Scenario;

/// 单个取数方窗口里桶数的上限。
pub(crate) const MAX_BUCKETS: usize = 4096;
/// 同时登记的取数方上限（一个进程接几个面板）。
pub(crate) const MAX_CONSUMERS: usize = 16;
/// 一个桶里记的不同凭据哈希上限。
const CRED_SET_MAX: usize = 32;
/// 「顺序递增」允许的最大步长。
const PORT_SEQ_MAX_STEP: i32 = 4;

/// 信号的附加信息（Go `signalExtra`）：REALITY 拒绝的细分原因、认证失败的凭据哈希。
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub(crate) struct Extra {
    pub(crate) detail: u8,
    pub(crate) cred: Option<u16>,
}

/// 一次记录的内容。
pub(crate) struct Rec<'a> {
    pub(crate) src: IpAddr,
    pub(crate) sc: Scenario,
    pub(crate) tag: &'a str,
    pub(crate) level: u8,
    pub(crate) authenticated: bool,
    pub(crate) observe_only: bool,
    pub(crate) port: u16,
    pub(crate) x: Extra,
    pub(crate) infrastructure: bool,
}

/// 源端口规律摘要（Go `portTrack`）：只数相邻两次失败连接的源端口是同一个、还是只大了一点点。
#[derive(Debug, Clone, Copy, Default)]
pub(crate) struct PortTrack {
    last: u16,
    pub(crate) pairs: u32,
    pub(crate) same: u32,
    pub(crate) seq: u32,
}

impl PortTrack {
    /// 记一次连接的源端口。端口 0 表示没有端口，不采样，也不打断上一个端口的比较链。
    pub(crate) fn observe(&mut self, port: u16) {
        if port == 0 {
            return;
        }
        if self.last != 0 && self.pairs < u32::MAX {
            self.pairs += 1;
            let d = i32::from(port) - i32::from(self.last);
            if d == 0 {
                self.same += 1;
            } else if (1..=PORT_SEQ_MAX_STEP).contains(&d) {
                self.seq += 1;
            }
        }
        self.last = port;
    }
}

#[derive(Hash, PartialEq, Eq)]
struct Key {
    src: IpAddr,
    sc: u8,
    tag: String,
    detail: u8,
}

struct Val {
    count: u32,
    first: i64,
    last: i64,
    level: u8,
    authenticated: bool,
    observe_only: bool,
    infrastructure: bool,
    ports: PortTrack,
    creds: Vec<u16>,
}

struct Window {
    start: i64,
    buckets: HashMap<Key, Val>,
    dropped: u64,
}

impl Window {
    fn new(now: i64) -> Self {
        Self {
            start: now,
            buckets: HashMap::new(),
            dropped: 0,
        }
    }
}

/// 各取数方的窗口（Go `defenseAgg`）。
#[derive(Default)]
pub(crate) struct Agg {
    n: AtomicUsize,
    consumers: Mutex<HashMap<String, Window>>,
}

impl Agg {
    /// 记一条（Go `record`）；`now` 是 Unix 毫秒。
    pub(crate) fn record(&self, r: &Rec<'_>, now: i64) {
        if self.n.load(Ordering::Relaxed) == 0 {
            return;
        }
        let mut cs = crate::lock(&self.consumers);
        for w in cs.values_mut() {
            let k = Key {
                src: r.src,
                sc: r.sc as u8,
                tag: r.tag.to_owned(),
                detail: r.x.detail,
            };
            if !w.buckets.contains_key(&k) && w.buckets.len() >= MAX_BUCKETS {
                w.dropped += 1;
                continue;
            }
            let b = w.buckets.entry(k).or_insert_with(|| Val {
                count: 0,
                first: now,
                last: now,
                level: 0,
                authenticated: false,
                observe_only: false,
                infrastructure: r.infrastructure,
                ports: PortTrack::default(),
                creds: Vec::new(),
            });
            b.count = b.count.saturating_add(1);
            b.last = now;
            b.level = b.level.max(r.level);
            b.authenticated |= r.authenticated;
            b.observe_only = r.observe_only;
            b.ports.observe(r.port);
            if let Some(h) = r.x.cred
                && !b.creds.contains(&h)
                && b.creds.len() < CRED_SET_MAX
            {
                b.creds.push(h);
            }
        }
    }

    /// 取走 consumer 的窗口（Go `drain`）。第一次出现的 consumer 只登记，返回空窗口（从此刻开始记）；
    /// 取数方已满时同样返回空窗口、不登记。`stats` 由调用方填。
    pub(crate) fn drain(&self, consumer: &str, now: i64) -> DefenseWindow {
        let mut cs = crate::lock(&self.consumers);
        let empty = DefenseWindow {
            start_ms: now,
            end_ms: now,
            ..DefenseWindow::default()
        };
        let Some(w) = cs.get_mut(consumer) else {
            if cs.len() < MAX_CONSUMERS {
                cs.insert(consumer.to_owned(), Window::new(now));
                self.n.store(cs.len(), Ordering::Relaxed);
            }
            return empty;
        };
        let old = std::mem::replace(w, Window::new(now));
        let mut buckets: Vec<DefenseBucket> = old
            .buckets
            .into_iter()
            .map(|(k, v)| DefenseBucket {
                source: k.src.to_string(),
                scenario: k.sc,
                count: v.count,
                first_ms: v.first,
                last_ms: v.last,
                inbound: k.tag,
                level: v.level,
                authenticated: v.authenticated,
                observe_only: v.observe_only,
                port_pairs: v.ports.pairs,
                port_same: v.ports.same,
                port_seq: v.ports.seq,
                detail: k.detail,
                distinct_credentials: u8::try_from(v.creds.len()).unwrap_or(u8::MAX),
                infrastructure: v.infrastructure,
            })
            .collect();
        buckets.sort_by(|x, y| {
            y.count
                .cmp(&x.count)
                .then_with(|| x.source.cmp(&y.source))
                .then_with(|| x.scenario.cmp(&y.scenario))
                .then_with(|| x.inbound.cmp(&y.inbound))
                .then_with(|| x.detail.cmp(&y.detail))
        });
        DefenseWindow {
            start_ms: old.start,
            end_ms: now,
            buckets,
            dropped: old.dropped,
            ..DefenseWindow::default()
        }
    }
}

/// 此刻的 Unix 毫秒。
pub(crate) fn wall_ms() -> i64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map_or(0, |d| i64::try_from(d.as_millis()).unwrap_or(i64::MAX))
}
