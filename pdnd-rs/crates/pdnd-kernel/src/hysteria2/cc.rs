//! hysteria2 的拥塞控制：每条连接一个可切换的控制器，速率为 0 时用 BBR，大于 0 时用 Brutal（按声明速率硬发）。
//! 另有每用户带宽预算（`bandwidth_cap_mbps` 按该用户的连接数平分）与自适应降速（`adaptive_brutal`），
//! 口径同 Go 版 `brutal_budget.go`、`adaptive_brutal.go` 与 sing-quic 的 `BrutalSender`。
//!
//! 与 Go 版的差别：quinn 的发包节奏由窗口推出（约 `窗口 × 1.25 / RTT`），所以 Brutal 窗口取 `速率 × RTT / 确认率`
//! （Go 版窗口是 2 倍、另按 `速率 / 确认率` 定节奏）。

use std::any::Any;
use std::collections::HashMap;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use quinn::congestion::{BbrConfig, Controller, ControllerFactory};
use quinn_proto::RttEstimator;

use crate::lock;

/// Brutal 统计确认率的秒槽数。
const SLOTS: usize = 5;
/// 样本不足这个数时确认率按 1 算。
const MIN_SAMPLES: u64 = 50;
/// 确认率下限。
const MIN_ACK_RATE: f64 = 0.8;
/// 还没有 RTT 样本时的窗口。
const INITIAL_WINDOW: u64 = 10240;

/// 每用户预算平分后的下限，也是自适应降速的下限（1 Mbps）。
pub(crate) const MIN_SHARE_BPS: u64 = 125_000;
/// 自适应：连接建立后只采样不调整的时长。
const ADAPT_WARMUP: Duration = Duration::from_secs(2);
/// 自适应：两次调整之间的间隔。
const ADAPT_PROBE: Duration = Duration::from_secs(30);
/// 自适应：RTT 比基线高出这么多才算拥塞。
const ADAPT_RTT_SLACK: Duration = Duration::from_millis(20);

/// 一条连接的目标发送速率（字节每秒）；0 表示用 BBR。
#[derive(Default)]
pub(crate) struct Rate(AtomicU64);

impl Rate {
    pub(crate) fn set(&self, bps: u64) {
        self.0.store(bps, Ordering::Relaxed);
    }

    pub(crate) fn get(&self) -> u64 {
        self.0.load(Ordering::Relaxed)
    }
}

/// 建控制器的工厂：每条连接一份，握住这条连接自己的 [`Rate`]。
pub(crate) struct Factory {
    pub(crate) rate: Arc<Rate>,
}

impl ControllerFactory for Factory {
    fn build(self: Arc<Self>, now: Instant, mtu: u16) -> Box<dyn Controller> {
        Box::new(Switch {
            bbr: Arc::new(BbrConfig::default()).build(now, mtu),
            rate: self.rate.clone(),
            mtu: u64::from(mtu),
            srtt: Duration::ZERO,
            epoch: now,
            slots: [Slot::default(); SLOTS],
        })
    }
}

#[derive(Default, Clone, Copy)]
struct Slot {
    /// 这一格记的是第几秒。
    sec: u64,
    ack: u64,
    loss: u64,
    used: bool,
}

/// BBR 与 Brutal 二选一的控制器。两边都一直喂数据，切换时不用重建。
struct Switch {
    bbr: Box<dyn Controller>,
    rate: Arc<Rate>,
    mtu: u64,
    srtt: Duration,
    epoch: Instant,
    slots: [Slot; SLOTS],
}

impl Switch {
    fn slot(&mut self, now: Instant) -> &mut Slot {
        let sec = now.saturating_duration_since(self.epoch).as_secs();
        let s = &mut self.slots[(sec % SLOTS as u64) as usize];
        if !s.used || s.sec != sec {
            *s = Slot {
                sec,
                ack: 0,
                loss: 0,
                used: true,
            };
        }
        s
    }
}

/// 最近几秒的确认率：样本少于 [`MIN_SAMPLES`] 按 1，最低 [`MIN_ACK_RATE`]。
fn ack_rate(ack: u64, loss: u64) -> f64 {
    if ack + loss < MIN_SAMPLES {
        return 1.0;
    }
    (ack as f64 / (ack + loss) as f64).max(MIN_ACK_RATE)
}

/// Brutal 窗口。
fn brutal_window(bps: u64, srtt: Duration, rate: f64, mtu: u64) -> u64 {
    if srtt.is_zero() {
        return INITIAL_WINDOW.max(mtu);
    }
    ((bps as f64 * srtt.as_secs_f64() / rate) as u64).max(mtu)
}

impl Controller for Switch {
    fn on_sent(&mut self, now: Instant, bytes: u64, last_packet_number: u64) {
        self.bbr.on_sent(now, bytes, last_packet_number);
    }

    fn on_ack(
        &mut self,
        now: Instant,
        sent: Instant,
        bytes: u64,
        app_limited: bool,
        rtt: &RttEstimator,
    ) {
        self.srtt = rtt.get();
        self.slot(now).ack += 1;
        self.bbr.on_ack(now, sent, bytes, app_limited, rtt);
    }

    fn on_end_acks(
        &mut self,
        now: Instant,
        in_flight: u64,
        app_limited: bool,
        largest_packet_num_acked: Option<u64>,
    ) {
        self.bbr
            .on_end_acks(now, in_flight, app_limited, largest_packet_num_acked);
    }

    fn on_congestion_event(
        &mut self,
        now: Instant,
        sent: Instant,
        is_persistent_congestion: bool,
        lost_bytes: u64,
    ) {
        let mtu = self.mtu.max(1);
        self.slot(now).loss += lost_bytes.div_ceil(mtu);
        self.bbr
            .on_congestion_event(now, sent, is_persistent_congestion, lost_bytes);
    }

    fn on_mtu_update(&mut self, new_mtu: u16) {
        self.mtu = u64::from(new_mtu);
        self.bbr.on_mtu_update(new_mtu);
    }

    fn window(&self) -> u64 {
        let bps = self.rate.get();
        if bps == 0 {
            return self.bbr.window();
        }
        // 只看最近 SLOTS 秒的格子（以最新一格为准，省得在这里取时钟）
        let newest = self.slots.iter().filter(|s| s.used).map(|s| s.sec).max();
        let (ack, loss) = newest.map_or((0, 0), |n| {
            self.slots
                .iter()
                .filter(|s| s.used && s.sec + SLOTS as u64 > n)
                .fold((0, 0), |(a, l), s| (a + s.ack, l + s.loss))
        });
        brutal_window(bps, self.srtt, ack_rate(ack, loss), self.mtu)
    }

    fn clone_box(&self) -> Box<dyn Controller> {
        Box::new(Self {
            bbr: self.bbr.clone_box(),
            rate: self.rate.clone(),
            mtu: self.mtu,
            srtt: self.srtt,
            epoch: self.epoch,
            slots: self.slots,
        })
    }

    fn initial_window(&self) -> u64 {
        self.bbr.initial_window()
    }

    fn into_any(self: Box<Self>) -> Box<dyn Any> {
        self
    }
}

/// 自适应降速的一步决定（纯函数，同 Go `decideBrutal`）：返回（当前速率，稳定速率，是否生效）。
pub(crate) fn decide(
    cur: u64,
    declared: u64,
    min_bps: u64,
    mut stable: u64,
    rtt: Duration,
    base_rtt: Duration,
    can_probe: bool,
) -> (u64, u64, bool) {
    let floor = min_bps.max(1);
    if stable == 0 || stable > declared {
        stable = cur;
    }
    if rtt > base_rtt * 3 && rtt > base_rtt + ADAPT_RTT_SLACK {
        if cur > stable {
            // 试探上去就拥塞：退回上一个稳定值
            return (stable, stable, true);
        }
        let target = ((cur as f64 * 0.7) as u64).max(floor);
        if target < cur {
            return (target, target, true);
        }
        return (cur, stable, false);
    }
    if can_probe && cur < declared {
        let target = ((cur as f64 * 1.1) as u64).min(declared);
        if target > cur {
            return (target, stable, true);
        }
    }
    (cur, stable, false)
}

struct Adaptive {
    cur: u64,
    declared: u64,
    stable: u64,
    base_rtt: Duration,
    started: Instant,
    next_probe: Instant,
}

/// 一条 Brutal 连接的速率控制：直接设速率，或经自适应状态。
pub(crate) struct Ctl {
    rate: Arc<Rate>,
    /// min(客户端声明, 节点上行, cap)：这条连接自己的上限。
    base: u64,
    adaptive: Option<Mutex<Adaptive>>,
}

impl Ctl {
    pub(crate) fn new(
        rate: Arc<Rate>,
        base: u64,
        allot: u64,
        adaptive: bool,
        now: Instant,
    ) -> Self {
        rate.set(allot);
        Self {
            rate,
            base,
            adaptive: adaptive.then(|| {
                Mutex::new(Adaptive {
                    cur: allot,
                    declared: allot,
                    stable: allot,
                    base_rtt: Duration::ZERO,
                    started: now,
                    next_probe: now + ADAPT_PROBE,
                })
            }),
        }
    }

    /// 份额变了：没有自适应就直接改；有的话只往低压，回升留给试探周期。
    fn apply(&self, share: u64) {
        let want = self.base.min(share);
        let Some(a) = &self.adaptive else {
            return self.rate.set(want);
        };
        let mut a = lock(a);
        a.declared = want;
        if a.stable > want {
            a.stable = want;
        }
        if a.cur > want {
            a.cur = want;
            self.rate.set(want);
        }
    }

    /// 自适应的一拍（每秒一次，喂平滑 RTT）。没开自适应时什么都不做。
    pub(crate) fn tick(&self, now: Instant, rtt: Duration) {
        let Some(a) = &self.adaptive else { return };
        if rtt.is_zero() {
            return;
        }
        let mut a = lock(a);
        if a.base_rtt.is_zero() || rtt < a.base_rtt {
            a.base_rtt = rtt;
        }
        if now.saturating_duration_since(a.started) < ADAPT_WARMUP {
            return;
        }
        let (cur, stable, apply) = decide(
            a.cur,
            a.declared,
            MIN_SHARE_BPS,
            a.stable,
            rtt,
            a.base_rtt,
            now > a.next_probe,
        );
        a.stable = stable;
        if apply {
            a.cur = cur;
            a.next_probe = now + ADAPT_PROBE;
            self.rate.set(cur);
        }
    }

    pub(crate) fn adaptive(&self) -> bool {
        self.adaptive.is_some()
    }
}

/// 每用户总预算按连接数平分，不低于 [`MIN_SHARE_BPS`]。
pub(crate) fn budget_share(cap: u64, n: usize) -> u64 {
    (cap / n.max(1) as u64).max(MIN_SHARE_BPS)
}

/// 一个用户名下的 Brutal 连接：（席位号，速率控制）。
type Seats = Vec<(u64, Arc<Ctl>)>;

/// 按用户汇总 Brutal 连接的带宽预算。
#[derive(Default)]
pub(crate) struct Budgets {
    users: Mutex<HashMap<i64, Seats>>,
    next: AtomicU64,
}

/// 预算里的一个席位；丢掉时退出，剩下的连接重分。
pub(crate) struct Seat {
    budgets: Arc<Budgets>,
    user: i64,
    key: u64,
    cap: u64,
    pub(crate) ctl: Arc<Ctl>,
}

impl Budgets {
    /// 登记一条新连接：别的连接按新人数重分，返回新连接的席位（速率已按份额设好）。
    pub(crate) fn join(
        self: &Arc<Self>,
        user: i64,
        cap: u64,
        base: u64,
        rate: Arc<Rate>,
        adaptive: bool,
    ) -> Seat {
        let key = self.next.fetch_add(1, Ordering::Relaxed);
        let mut g = lock(&self.users);
        let set = g.entry(user).or_default();
        let share = budget_share(cap, set.len() + 1);
        for (_, other) in set.iter() {
            other.apply(share);
        }
        let ctl = Arc::new(Ctl::new(
            rate,
            base,
            base.min(share),
            adaptive,
            Instant::now(),
        ));
        set.push((key, ctl.clone()));
        Seat {
            budgets: self.clone(),
            user,
            key,
            cap,
            ctl,
        }
    }
}

impl Drop for Seat {
    fn drop(&mut self) {
        let mut g = lock(&self.budgets.users);
        let Some(set) = g.get_mut(&self.user) else {
            return;
        };
        set.retain(|(k, _)| *k != self.key);
        if set.is_empty() {
            g.remove(&self.user);
            return;
        }
        let share = budget_share(self.cap, set.len());
        for (_, m) in set.iter() {
            m.apply(share);
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const MS: Duration = Duration::from_millis(1);

    #[test]
    fn ack_rate_and_window() {
        assert_eq!(ack_rate(10, 30), 1.0);
        assert_eq!(ack_rate(90, 10), 0.9);
        assert_eq!(ack_rate(10, 90), 0.8);
        assert_eq!(brutal_window(1_000_000, Duration::ZERO, 1.0, 1200), 10240);
        assert_eq!(brutal_window(1_000_000, 100 * MS, 1.0, 1200), 100_000);
        assert_eq!(brutal_window(1_000_000, 100 * MS, 0.8, 1200), 125_000);
        assert_eq!(brutal_window(1000, MS, 1.0, 1200), 1200);
    }

    #[test]
    fn switch_follows_rate() {
        let rate = Arc::new(Rate::default());
        let now = Instant::now();
        let mut c = Arc::new(Factory { rate: rate.clone() }).build(now, 1200);
        let bbr = c.window();
        assert!(bbr > 0);
        rate.set(2_000_000);
        assert_eq!(c.window(), 10240);
        // 丢包记进当前秒槽；样本够了确认率才生效
        for _ in 0..80 {
            c.on_congestion_event(now, now, false, 1200);
        }
        c.on_congestion_event(now, now, false, 1200 * 20);
        let cloned = c.clone_box();
        rate.set(0);
        assert_eq!(cloned.window(), c.window());
    }

    #[test]
    fn decide_steps() {
        let d = decide;
        // 不拥塞、不到试探时间：不动
        assert_eq!(
            d(1000, 2000, 100, 1000, 30 * MS, 20 * MS, false),
            (1000, 1000, false)
        );
        // 到了试探时间：涨一成，稳定值不变；到顶不再涨
        assert_eq!(
            d(1000, 2000, 100, 1000, 30 * MS, 20 * MS, true),
            (1100, 1000, true)
        );
        assert_eq!(
            d(1950, 2000, 100, 1000, 30 * MS, 20 * MS, true),
            (2000, 1000, true)
        );
        assert_eq!(
            d(2000, 2000, 100, 2000, 30 * MS, 20 * MS, true),
            (2000, 2000, false)
        );
        // 拥塞要同时满足 3 倍与多 20ms：基线 5ms 时 16ms 不算
        assert_eq!(
            d(1000, 2000, 100, 1000, 16 * MS, 5 * MS, false),
            (1000, 1000, false)
        );
        // 拥塞：试探上去的退回稳定值；否则降到七成，不低于下限
        assert_eq!(
            d(1100, 2000, 100, 1000, 90 * MS, 20 * MS, false),
            (1000, 1000, true)
        );
        assert_eq!(
            d(1000, 2000, 100, 1000, 90 * MS, 20 * MS, false),
            (700, 700, true)
        );
        assert_eq!(
            d(120, 2000, 100, 120, 90 * MS, 20 * MS, false),
            (100, 100, true)
        );
        assert_eq!(
            d(100, 2000, 100, 100, 90 * MS, 20 * MS, false),
            (100, 100, false)
        );
        // 稳定值为 0 或高过上限：以当前值为准
        assert_eq!(
            d(1000, 2000, 100, 0, 30 * MS, 20 * MS, false),
            (1000, 1000, false)
        );
        assert_eq!(
            d(1000, 2000, 100, 5000, 30 * MS, 20 * MS, false),
            (1000, 1000, false)
        );
    }

    #[test]
    fn budget_splits_per_user() {
        assert_eq!(budget_share(1_000_000, 0), 1_000_000);
        assert_eq!(budget_share(1_000_000, 3), 333_333);
        assert_eq!(budget_share(1_000_000, 100), MIN_SHARE_BPS);
        let b = Arc::new(Budgets::default());
        let cap = 6_250_000; // 50 Mbps
        let (r1, r2, r3) = (
            Arc::<Rate>::default(),
            Arc::<Rate>::default(),
            Arc::<Rate>::default(),
        );
        let s1 = b.join(1, cap, cap, r1.clone(), false);
        assert_eq!(r1.get(), cap);
        // 第二条：两条各一半；自己声明更小的按自己的
        let s2 = b.join(1, cap, 1_000_000, r2.clone(), false);
        assert_eq!((r1.get(), r2.get()), (cap / 2, 1_000_000));
        // 别的用户不受影响
        let _s3 = b.join(2, cap, cap, r3.clone(), false);
        assert_eq!((r1.get(), r3.get()), (cap / 2, cap));
        drop(s2);
        assert_eq!(r1.get(), cap);
        drop(s1);
        assert!(!lock(&b.users).contains_key(&1));
    }

    #[test]
    fn adaptive_only_lowers_on_share_change() {
        let b = Arc::new(Budgets::default());
        let cap = 4_000_000;
        let r1 = Arc::<Rate>::default();
        let s1 = b.join(1, cap, cap, r1.clone(), true);
        assert!(s1.ctl.adaptive());
        let s2 = b.join(1, cap, cap, Arc::default(), true);
        assert_eq!(r1.get(), cap / 2);
        // 别人走了份额变大：不直接回升
        drop(s2);
        assert_eq!(r1.get(), cap / 2);
        // 热身期只采样；之后拥塞降到七成，过了试探间隔再涨一成
        let t0 = Instant::now();
        s1.ctl.tick(t0, 20 * MS);
        s1.ctl.tick(t0 + Duration::from_secs(3), 90 * MS);
        assert_eq!(r1.get(), 1_400_000);
        s1.ctl.tick(t0 + Duration::from_secs(4), 20 * MS);
        assert_eq!(r1.get(), 1_400_000);
        s1.ctl.tick(t0 + Duration::from_secs(40), 20 * MS);
        assert_eq!(r1.get(), 1_540_000);
    }
}
