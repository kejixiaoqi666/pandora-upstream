//! 按用户限速（Go 版 `core/ratelimit.go` 同口径）与入站总带宽（D9，Go 版 `kernel/node_bandwidth.go`）。
//!
//! 限的是「这个用户」：同一用户的所有连接、TCP 与 UDP、上下行共用一个令牌桶，
//! 同一面板作用域的多个入站也共用（[`Limiters`] 按作用域一份）。面板值单位 kbps（1 kbps = 1000 bit/s），
//! 节点配置文档的 `speed_limit_kbps` 是本入站每用户的上限：生效速度 = min(用户值, 节点上限)，用户不限速取节点上限。
//!
//! 配置文档顶层 `bandwidth_limit_mbps`（Mbps，1–100000，没给 = 不限）是这个入站全部用户合计的速度上限，
//! 上下行合计，与按用户限速叠加生效（[`NodeBandwidth`]）。
//!
//! 与 Go 的差别：Go 把总带宽套在统一出口拨出的上游连接 / UDP 会话上；这里串在按用户限速的同一个收发点上
//! （[`with_node`]），各协议零改动。计的仍是同一批载荷字节；UDP 上行同按用户限速，欠账超过
//! [`UDP_UPLINK_MAX_DEBT`] 丢包而不是等（Go 等令牌）。

use std::collections::HashMap;
use std::sync::{Arc, Mutex};
use std::time::Duration;

use tokio::time::Instant;

use crate::lock;

/// 同一用户同时保留的不同速度的桶数上限，超过丢最旧的（在途连接手里的照用）。
const MAX_ENTRIES_PER_USER: usize = 8;
/// 桶容量下限：装得下一次常见读缓冲。
const MIN_BURST: f64 = 64.0 * 1024.0;
/// 节点上限的取值范围上界（kbps）。
const MAX_NODE_CAP_KBPS: i64 = 10_000_000;
/// 总带宽上限的最大取值（100 Gbps），与面板 `protocol.BandwidthLimitMax` 同值。
const MAX_NODE_BANDWIDTH_MBPS: i64 = 100_000;
/// 总带宽桶容量下限（同 Go：取 20 ms 的量与 256 KiB 的大者）。
const NODE_MIN_BURST: f64 = 256.0 * 1024.0;
/// UDP 上行最多预支多久的令牌（读循环不能睡，超过就丢包），与 Go 版 `udpUplinkMaxDebt` 同值。
pub(crate) const UDP_UPLINK_MAX_DEBT: Duration = Duration::from_millis(50);

/// kbps → 字节每秒。
fn bytes_per_sec(kbps: u32) -> f64 {
    f64::from(kbps) * 1000.0 / 8.0
}

/// 令牌桶，语义同 golang.org/x/time/rate：先预支（可以欠成负数），再按欠的量睡。
struct Tokens {
    rate: f64,
    burst: f64,
    state: Mutex<(f64, Instant)>,
}

impl Tokens {
    fn new(rate: f64, burst: f64) -> Self {
        Self {
            rate,
            burst,
            state: Mutex::new((burst, Instant::now())),
        }
    }

    /// 预支 n 字节，返回要等多久才算付清。
    fn reserve(&self, n: f64, now: Instant) -> Duration {
        let mut s = lock(&self.state);
        let elapsed = now.saturating_duration_since(s.1).as_secs_f64();
        s.0 = (s.0 + elapsed * self.rate).min(self.burst) - n;
        s.1 = now.max(s.1);
        if s.0 >= 0.0 {
            Duration::ZERO
        } else {
            Duration::from_secs_f64(-s.0 / self.rate)
        }
    }

    fn refund(&self, n: f64) {
        let mut s = lock(&self.state);
        s.0 = (s.0 + n).min(self.burst);
    }

    /// 等 n 字节的令牌；超过桶容量时分段等。
    async fn wait(&self, n: usize) {
        let mut left = n as f64;
        while left > 0.0 {
            let take = left.min(self.burst);
            left -= take;
            let d = self.reserve(take, Instant::now());
            if !d.is_zero() {
                tokio::time::sleep(d).await;
            }
        }
    }

    /// 不阻塞：要等不超过 max_debt 就记账放行，否则退回令牌并拒绝。
    fn try_within(&self, n: usize, max_debt: Duration) -> bool {
        let n = n as f64;
        if n > self.burst {
            return false;
        }
        if self.reserve(n, Instant::now()) > max_debt {
            self.refund(n);
            return false;
        }
        true
    }
}

/// 一条连接 / 会话用的限速：自己的桶（用户桶或入站总带宽桶），可再串一个入站总带宽桶。
pub(crate) struct Bucket {
    own: Arc<Tokens>,
    node: Option<Arc<Tokens>>,
}

impl Bucket {
    pub(crate) fn new(kbps: u32) -> Self {
        let rate = bytes_per_sec(kbps);
        Self {
            own: Arc::new(Tokens::new(rate, rate.max(MIN_BURST))),
            node: None,
        }
    }

    /// 等 n 字节的令牌（先用户桶、再总带宽桶）。
    pub(crate) async fn wait(&self, n: usize) {
        self.own.wait(n).await;
        if let Some(node) = &self.node {
            node.wait(n).await;
        }
    }

    /// 不阻塞：两个桶都在 max_debt 内才放行；后一个拒绝时退回前一个的令牌。
    pub(crate) fn try_within(&self, n: usize, max_debt: Duration) -> bool {
        if !self.own.try_within(n, max_debt) {
            return false;
        }
        if let Some(node) = &self.node
            && !node.try_within(n, max_debt)
        {
            self.own.refund(n as f64);
            return false;
        }
        true
    }
}

/// 一个入站的总带宽桶（全部用户合计、上下行合计）。
pub(crate) struct NodeBandwidth {
    mbps: u32,
    /// 只有总带宽、用户不限速时直接用的那份（免得每条连接新建）。
    alone: Arc<Bucket>,
}

impl NodeBandwidth {
    /// 按 Mbps 建桶；0 = 不限，返回 None。
    pub(crate) fn new(mbps: u32) -> Option<Self> {
        if mbps == 0 {
            return None;
        }
        let rate = f64::from(mbps) * 1_000_000.0 / 8.0;
        let tokens = Tokens::new(rate, (rate / 50.0).max(NODE_MIN_BURST));
        Some(Self {
            mbps,
            alone: Arc::new(Bucket {
                own: Arc::new(tokens),
                node: None,
            }),
        })
    }

    pub(crate) fn mbps(&self) -> u32 {
        self.mbps
    }
}

/// 把用户桶与入站总带宽桶合成一条连接用的限速；两个都没有时为 None（不限速、零开销）。
pub(crate) fn with_node(
    user: Option<Arc<Bucket>>,
    node: Option<&NodeBandwidth>,
) -> Option<Arc<Bucket>> {
    match (user, node) {
        (user, None) => user,
        (None, Some(n)) => Some(n.alone.clone()),
        (Some(u), Some(n)) => Some(Arc::new(Bucket {
            own: u.own.clone(),
            node: Some(n.alone.own.clone()),
        })),
    }
}

/// 用户号 → [(生效速度 kbps, 桶)]。
type UserBuckets = HashMap<i64, Vec<(u32, Arc<Bucket>)>>;

/// 一个面板作用域的全部用户桶与连接数名额。
#[derive(Default)]
pub(crate) struct Limiters {
    buckets: Mutex<UserBuckets>,
    pub(crate) conns: Arc<crate::quota::ConnQuota>,
}

impl Limiters {
    /// 取该用户在本入站的桶；不限速返回 None。速度变了换新桶（旧桶留给在途连接）。
    pub(crate) fn get(&self, id: i64, user_kbps: u32, node_cap: u32) -> Option<Arc<Bucket>> {
        let kbps = effective_kbps(user_kbps, node_cap);
        let mut m = lock(&self.buckets);
        if kbps == 0 {
            // 曾限过速、现在改成不限：丢掉旧桶
            m.remove(&id);
            return None;
        }
        let entries = m.entry(id).or_default();
        if let Some((_, b)) = entries.iter().find(|(k, _)| *k == kbps) {
            return Some(b.clone());
        }
        if entries.len() >= MAX_ENTRIES_PER_USER {
            entries.remove(0);
        }
        let b = Arc::new(Bucket::new(kbps));
        entries.push((kbps, b.clone()));
        Some(b)
    }

    /// 用户被删时清掉，免得表只增不减。
    pub(crate) fn remove(&self, id: i64) {
        lock(&self.buckets).remove(&id);
    }
}

fn effective_kbps(user_kbps: u32, node_cap: u32) -> u32 {
    if node_cap > 0 && (user_kbps == 0 || user_kbps > node_cap) {
        node_cap
    } else {
        user_kbps
    }
}

/// 配置文档的节点级限速 `speed_limit_kbps`：不是 1 到 10000000 的整数（含字符串形态）都当不限。
pub(crate) fn node_cap_kbps(raw: &serde_json::Map<String, serde_json::Value>) -> u32 {
    envelope_limit(raw, "speed_limit_kbps", MAX_NODE_CAP_KBPS)
}

/// 配置文档的入站总带宽 `bandwidth_limit_mbps`：不是 1 到 100000 的整数（含字符串形态）都当不限。
pub(crate) fn node_bandwidth_mbps(raw: &serde_json::Map<String, serde_json::Value>) -> u32 {
    envelope_limit(raw, "bandwidth_limit_mbps", MAX_NODE_BANDWIDTH_MBPS)
}

/// 读配置文档顶层的限速类整数（1 到 max），其余一律当不限（0）；同 Go `envelopeLimit`：
/// 数字可以是整数或整值浮点（落盘缓存），字符串不认，免得把写错的配置当成生效。
fn envelope_limit(raw: &serde_json::Map<String, serde_json::Value>, key: &str, max: i64) -> u32 {
    let Some(v) = raw.get(key) else {
        return 0;
    };
    let n = v.as_i64().or_else(|| {
        v.as_f64()
            .filter(|f| f.fract() == 0.0 && f.abs() < 1e15)
            .map(|f| f as i64)
    });
    match n {
        Some(n) if (1..=max).contains(&n) => u32::try_from(n).unwrap_or(0),
        _ => 0,
    }
}

/// 入站 tag 的面板作用域（Go 版 `tagScope`）：多面板时 tag 带「8 位小写十六进制 + /」前缀，单面板为空串。
pub(crate) fn tag_scope(tag: &str) -> &str {
    let b = tag.as_bytes();
    if b.len() >= 9
        && b[8] == b'/'
        && b[..8]
            .iter()
            .all(|c| matches!(c, b'0'..=b'9' | b'a'..=b'f'))
    {
        &tag[..9]
    } else {
        ""
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn bucket_math() {
        // 800 kbps = 100000 B/s，容量 100000
        let b = Bucket::new(800);
        let t0 = Instant::now();
        assert_eq!(b.own.reserve(100_000.0, t0), Duration::ZERO);
        // 欠 50000 → 0.5 秒
        assert_eq!(b.own.reserve(50_000.0, t0), Duration::from_millis(500));
        // 1 秒后补回 100000，余 50000
        assert_eq!(
            b.own.reserve(50_000.0, t0 + Duration::from_secs(1)),
            Duration::ZERO
        );
        // 低速时容量取 64KiB
        assert!((Bucket::new(8).own.burst - MIN_BURST).abs() < f64::EPSILON);
    }

    #[test]
    fn udp_uplink_debt() {
        let b = Bucket::new(800);
        assert!(b.try_within(100_000, UDP_UPLINK_MAX_DEBT));
        // 欠 4000 字节 = 40ms，放行
        assert!(b.try_within(4_000, UDP_UPLINK_MAX_DEBT));
        // 再欠 2000 → 60ms，超过 50ms 拒绝且退回令牌
        assert!(!b.try_within(2_000, UDP_UPLINK_MAX_DEBT));
        assert!(b.try_within(500, UDP_UPLINK_MAX_DEBT));
    }

    #[test]
    fn limiters_share_and_cap() {
        let l = Limiters::default();
        assert!(l.get(1, 0, 0).is_none());
        let a = l.get(1, 800, 0).unwrap();
        assert!(Arc::ptr_eq(&a, &l.get(1, 800, 0).unwrap()));
        // 节点上限压低速度、不限速的用户取节点上限
        assert_eq!(effective_kbps(800, 400), 400);
        assert_eq!(effective_kbps(0, 400), 400);
        assert_eq!(effective_kbps(200, 400), 200);
        // 不同速度各一个桶；改成不限后丢桶
        let c = l.get(1, 400, 0).unwrap();
        assert!(!Arc::ptr_eq(&a, &c));
        assert!(l.get(1, 0, 0).is_none());
        assert!(lock(&l.buckets).get(&1).is_none());
        for k in 1..=10 {
            l.get(2, k, 0);
        }
        assert_eq!(lock(&l.buckets)[&2].len(), MAX_ENTRIES_PER_USER);
    }

    #[test]
    fn node_cap_parse() {
        let cap = |v| node_cap_kbps(json!({ "speed_limit_kbps": v }).as_object().unwrap());
        assert_eq!(cap(json!(1000)), 1000);
        assert_eq!(cap(json!(1000.0)), 1000);
        assert_eq!(cap(json!("1000")), 0);
        assert_eq!(cap(json!(0)), 0);
        assert_eq!(cap(json!(1.5)), 0);
        assert_eq!(cap(json!(10_000_001)), 0);
        assert_eq!(node_cap_kbps(json!({}).as_object().unwrap()), 0);
    }

    #[test]
    fn node_bandwidth_parse() {
        let bw = |v| node_bandwidth_mbps(json!({ "bandwidth_limit_mbps": v }).as_object().unwrap());
        assert_eq!(bw(json!(100)), 100);
        assert_eq!(bw(json!(100.0)), 100);
        assert_eq!(bw(json!(100_000)), 100_000);
        assert_eq!(bw(json!(100_001)), 0);
        assert_eq!(bw(json!("100")), 0);
        assert_eq!(bw(json!(0)), 0);
        assert_eq!(bw(json!(-5)), 0);
        assert_eq!(bw(json!(1.5)), 0);
        assert_eq!(bw(json!(true)), 0);
        assert_eq!(node_bandwidth_mbps(json!({}).as_object().unwrap()), 0);
    }

    #[test]
    fn node_bandwidth_bucket() {
        assert!(NodeBandwidth::new(0).is_none());
        // 8 Mbps = 1e6 B/s：容量取 20ms 的量（20000）与 256KiB 的大者
        let n = NodeBandwidth::new(8).unwrap();
        assert_eq!(n.mbps(), 8);
        assert!((n.alone.own.burst - NODE_MIN_BURST).abs() < f64::EPSILON);
        assert!((n.alone.own.rate - 1_000_000.0).abs() < f64::EPSILON);
        // 100 Gbps：20ms 的量大于 256KiB
        let big = NodeBandwidth::new(100_000).unwrap();
        assert!((big.alone.own.burst - 12_500_000_000.0 / 50.0).abs() < 1.0);
    }

    #[test]
    fn with_node_combines() {
        let l = Limiters::default();
        let n = NodeBandwidth::new(8).unwrap();
        // 都没有：不限速
        assert!(with_node(None, None).is_none());
        // 只有用户桶：原样返回
        let u = l.get(1, 800, 0).unwrap();
        assert!(Arc::ptr_eq(&with_node(Some(u.clone()), None).unwrap(), &u));
        // 只有总带宽：所有连接共用同一个桶
        let a = with_node(None, Some(&n)).unwrap();
        assert!(Arc::ptr_eq(&a, &with_node(None, Some(&n)).unwrap()));
        // 两个都有：共用用户桶与总带宽桶的令牌
        let both = with_node(Some(u.clone()), Some(&n)).unwrap();
        assert!(Arc::ptr_eq(&both.own, &u.own));
        assert!(Arc::ptr_eq(both.node.as_ref().unwrap(), &n.alone.own));
    }

    #[test]
    fn chained_try_within_refunds() {
        let l = Limiters::default();
        let n = NodeBandwidth::new(8).unwrap();
        let u = l.get(1, 800, 0).unwrap(); // 用户桶 100000、总带宽桶 262144
        let both = with_node(Some(u.clone()), Some(&n)).unwrap();
        // 先把总带宽桶耗空（别的用户在用）
        assert!(n.alone.try_within(262_144, UDP_UPLINK_MAX_DEBT));
        assert!(n.alone.try_within(40_000, UDP_UPLINK_MAX_DEBT)); // 欠 40ms
        // 总带宽拒绝：用户桶的令牌要退回
        assert!(!both.try_within(20_000, UDP_UPLINK_MAX_DEBT));
        assert!(u.try_within(100_000, Duration::ZERO), "用户桶应是满的");
        // 用户桶拒绝时不碰总带宽桶
        assert!(!both.try_within(50_000, Duration::ZERO));
    }

    #[tokio::test(start_paused = true)]
    async fn chained_wait_takes_both() {
        let n = NodeBandwidth::new(8).unwrap(); // 1e6 B/s，容量 262144
        let both = with_node(Some(Arc::new(Bucket::new(80_000))), Some(&n)).unwrap(); // 用户 1e7 B/s
        let t0 = Instant::now();
        both.wait(262_144).await;
        assert_eq!(t0.elapsed(), Duration::ZERO);
        // 再要 500000：用户桶有余，总带宽要等 0.5 秒
        both.wait(500_000).await;
        let d = t0.elapsed();
        assert!(
            d >= Duration::from_millis(499) && d <= Duration::from_millis(510),
            "{d:?}"
        );
    }

    #[test]
    fn scopes() {
        assert_eq!(tag_scope("0123abcd/n1"), "0123abcd/");
        assert_eq!(tag_scope("n1"), "");
        assert_eq!(tag_scope("0123ABCD/n1"), "");
    }
}
