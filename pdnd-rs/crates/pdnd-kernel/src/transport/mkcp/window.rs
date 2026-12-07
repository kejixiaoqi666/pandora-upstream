//! 收发窗口、ACK 列表、RTT 估算、拥塞窗口与打包写入，同 Go 版
//! `sending.go`、`receiving.go`、`congestion.go`、`transport.go` 的 packetWriter。
//! 都不加锁，由连接持锁调用。时间戳与序号都是 u32 回绕，比较一律用差值。

use std::collections::{HashMap, VecDeque};

use super::segment::{ACK_LIMIT, Ack, Data, Segment};

/// a 是否在 b 之后（回绕安全）。
pub(super) fn after(a: u32, b: u32) -> bool {
    a != b && a.wrapping_sub(b) < 0x7FFF_FFFF
}

/// 段的去处。返回 false 表示这一包发不出去（UDP 上就是丢包，交给重传）。
pub(super) trait Sink {
    fn write(&mut self, seg: &Segment) -> bool;
}

/// 把段攒进一个 MTU 大小的包，满了或 `flush` 时交出去。
/// 一轮 flush 的 ACK、数据、心跳尽量合成一个 UDP 包，ACK 段只有十几字节。
pub(super) struct PacketWriter {
    mtu: usize,
    buf: Vec<u8>,
    /// 攒好待发的包，连接放锁后统一发出。
    pub(super) ready: Vec<Vec<u8>>,
}

impl PacketWriter {
    pub(super) fn new(mtu: usize) -> Self {
        Self {
            mtu,
            buf: Vec::with_capacity(mtu),
            ready: Vec::new(),
        }
    }

    pub(super) fn flush(&mut self) {
        if !self.buf.is_empty() {
            let b = std::mem::replace(&mut self.buf, Vec::with_capacity(self.mtu));
            self.ready.push(b);
        }
    }
}

impl Sink for PacketWriter {
    fn write(&mut self, seg: &Segment) -> bool {
        let size = seg.byte_size();
        if size > self.mtu {
            return false;
        }
        if self.buf.len() + size > self.mtu {
            self.flush();
        }
        seg.write_to(&mut self.buf)
    }
}

// ---------------------------------------------------------------------------
// RTT 与拥塞
// ---------------------------------------------------------------------------

const RTO_MAX: u32 = 10_000;
const RTO_MIN: u32 = 100;

/// 按 RFC 6298 估算 RTT 与重传超时（同 Go 版 RoundTripInfo）。
#[derive(Default)]
pub(super) struct RoundTrip {
    srtt: u32,
    variation: u32,
    rto: u32,
    min_rtt: u32,
    updated_at: u32,
}

impl RoundTrip {
    pub(super) fn update(&mut self, rtt: u32, now: u32) {
        if rtt > 0x7FFF_FFFF {
            return;
        }
        if self.min_rtt == 0 || rtt < self.min_rtt {
            self.min_rtt = rtt;
        }
        if self.srtt == 0 {
            self.srtt = rtt;
            self.variation = rtt / 2;
        } else {
            let delta = self.srtt.abs_diff(rtt);
            self.variation = (3 * self.variation + delta) / 4;
            self.srtt = ((7 * u64::from(self.srtt) + u64::from(rtt)) / 8) as u32;
            self.srtt = self.srtt.max(self.min_rtt);
        }
        let mut rto = self.srtt.saturating_add(self.variation.saturating_mul(4));
        if self.min_rtt >= self.variation.saturating_mul(4) {
            rto = self.srtt + self.variation;
        }
        self.rto = (rto.saturating_mul(5) / 4).clamp(RTO_MIN, RTO_MAX);
        self.updated_at = now;
    }

    /// 采纳对端 Ping 里的 RTO，三秒内只认一次。
    pub(super) fn update_peer(&mut self, rto: u32, now: u32) {
        if self.updated_at != 0 && now.wrapping_sub(self.updated_at) < 3000 {
            return;
        }
        self.updated_at = now;
        self.rto = rto.clamp(RTO_MIN, RTO_MAX);
    }

    pub(super) fn timeout(&self) -> u32 {
        if self.rto == 0 { RTO_MIN } else { self.rto }
    }
}

const LOSS_HIGH: u32 = 15;
const LOSS_LOW: u32 = 5;
const WINDOW_FLOOR: u32 = 16;

/// 按丢包率增减在途额度：乘性减、加性增；不跟 xray 的 ×20 放大（同 Go 版）。
pub(super) struct Congestion {
    window: u32,
    base: u32,
    enabled: bool,
}

impl Congestion {
    pub(super) fn new(base: u32, enabled: bool) -> Self {
        let base = base.max(WINDOW_FLOOR);
        Self {
            window: base,
            base,
            enabled,
        }
    }

    pub(super) fn size(&self) -> u32 {
        if self.enabled { self.window } else { self.base }
    }

    pub(super) fn on_loss(&mut self, rate: u32) {
        if !self.enabled {
            return;
        }
        if rate >= LOSS_HIGH {
            self.window = 3 * self.window / 4;
        } else if rate <= LOSS_LOW {
            self.window += self.window / 4;
        } else {
            return;
        }
        self.window = self.window.clamp(WINDOW_FLOOR, 2 * self.base);
    }
}

// ---------------------------------------------------------------------------
// 发送窗口
// ---------------------------------------------------------------------------

struct Entry {
    seg: Data,
    timeout: u32,
    /// 已发送次数；0 表示还没发过（首发不算丢包）。
    transmit: u32,
}

/// 已发出未确认的段，按序号递增。
#[derive(Default)]
pub(super) struct Sending {
    entries: VecDeque<Entry>,
    /// 首发过、尚未确认的段数，丢包率的分母。
    in_flight: u32,
}

impl Sending {
    pub(super) fn len(&self) -> usize {
        self.entries.len()
    }

    pub(super) fn is_empty(&self) -> bool {
        self.entries.is_empty()
    }

    /// 窗口里最小的序号；空窗口返回 0（同 Go 版）。
    pub(super) fn first(&self) -> u32 {
        self.entries.front().map_or(0, |e| e.seg.number)
    }

    pub(super) fn push(&mut self, seg: Data) {
        self.entries.push_back(Entry {
            seg,
            timeout: 0,
            transmit: 0,
        });
    }

    fn forget(&mut self, e: &Entry) {
        if e.transmit > 0 && self.in_flight > 0 {
            self.in_flight -= 1;
        }
    }

    /// 累积确认：丢掉序号小于 una 的段。
    pub(super) fn clear(&mut self, una: u32) {
        while let Some(e) = self.entries.front() {
            if after(e.seg.number, una) || e.seg.number == una {
                break;
            }
            let e = self.entries.pop_front().expect("非空");
            self.forget(&e);
        }
    }

    /// 选择确认：丢掉指定序号，返回是否真的删掉了。
    pub(super) fn remove(&mut self, number: u32) -> bool {
        for i in 0..self.entries.len() {
            let n = self.entries[i].seg.number;
            if after(n, number) {
                return false;
            }
            if n == number {
                let e = self.entries.remove(i).expect("下标有效");
                self.forget(&e);
                return true;
            }
        }
        false
    }

    /// 快速重传：确认了 number，比它小且发过的段把超时提前 rto/3。
    pub(super) fn fast_ack(&mut self, number: u32, rto: u32) {
        for e in &mut self.entries {
            if e.seg.number == number || after(e.seg.number, number) {
                break;
            }
            if e.transmit > 0 && e.timeout > rto / 3 {
                e.timeout -= rto / 3;
            }
        }
    }

    /// 发到期的段，最多 `max` 个；返回丢包率（0–100，没发东西返回 None）。
    pub(super) fn flush(
        &mut self,
        out: &mut impl Sink,
        now: u32,
        rto: u32,
        max: u32,
    ) -> Option<u32> {
        if self.entries.is_empty() || max == 0 {
            return None;
        }
        let first = self.first();
        let (mut lost, mut sent) = (0u32, 0u32);
        for i in 0..self.entries.len() {
            if sent >= max {
                break;
            }
            let e = &mut self.entries[i];
            if e.transmit > 0 && !after(now, e.timeout) {
                continue;
            }
            let fresh = e.transmit == 0;
            e.timeout = now.wrapping_add(rto);
            e.transmit += 1;
            e.seg.ts = now;
            e.seg.sending_next = first;
            // 段要克隆出去编码：窗口里留着原件等确认
            let seg = Segment::Data(e.seg.clone());
            if fresh {
                self.in_flight += 1;
            } else {
                lost += 1;
            }
            if !out.write(&seg) {
                break;
            }
            sent += 1;
        }
        (sent > 0 && self.in_flight > 0).then(|| lost * 100 / self.in_flight)
    }
}

// ---------------------------------------------------------------------------
// 接收窗口与 ACK
// ---------------------------------------------------------------------------

/// 缓存乱序到达的段，按序交付。
pub(super) struct Receiving {
    cache: HashMap<u32, Data>,
    /// 下一个要交付的序号，也是回给对端的 ReceivingNext。
    pub(super) next: u32,
    capacity: u32,
}

impl Receiving {
    pub(super) fn new(capacity: u32) -> Self {
        Self {
            cache: HashMap::new(),
            next: 0,
            capacity: if capacity == 0 { 128 } else { capacity },
        }
    }

    /// 早于窗口：已交付过的重传，仍要回 ACK。
    pub(super) fn is_stale(&self, n: u32) -> bool {
        !after(n, self.next) && n != self.next
    }

    /// 收下一个窗口内的新段；重复或超窗返回 false。
    pub(super) fn accept(&mut self, seg: Data) -> bool {
        if self.is_stale(seg.number) || seg.number.wrapping_sub(self.next) >= self.capacity {
            return false;
        }
        if self.cache.contains_key(&seg.number) {
            return false;
        }
        self.cache.insert(seg.number, seg);
        true
    }

    /// 取出所有连续可交付的数据，追加到 `out`。
    pub(super) fn drain_into(&mut self, out: &mut bytes::BytesMut) {
        while let Some(s) = self.cache.remove(&self.next) {
            out.extend_from_slice(&s.data);
            self.next = self.next.wrapping_add(1);
        }
    }

    /// 还能容纳多少乱序段，如实告诉对端（报 0 会让对端一个段都发不出）。
    pub(super) fn remaining(&self) -> u32 {
        self.capacity.saturating_sub(self.cache.len() as u32)
    }
}

/// 待回复的 ACK，按 MSS 打包发出；每个 ACK 隔 rto/2（下限 20ms）重发，直到对端推进后清掉。
pub(super) struct AckList {
    items: Vec<(u32, u32, u32)>, // (序号, 对端时间戳, 下次重发时刻；0 = 没发过)
    dirty: bool,
    per_segment: usize,
}

impl AckList {
    pub(super) fn new(mss: usize) -> Self {
        Self {
            items: Vec::new(),
            dirty: false,
            per_segment: (mss.saturating_sub(17) / 4).clamp(1, ACK_LIMIT),
        }
    }

    /// 标记需要发一个 ACK（哪怕没有新序号），把最新的接收窗口告诉对端。
    pub(super) fn touch(&mut self) {
        self.dirty = true;
    }

    pub(super) fn add(&mut self, number: u32, ts: u32) {
        self.items.push((number, ts, 0));
        self.dirty = true;
    }

    /// 丢掉序号小于 una 的 ACK（对端已知道我们收到了）。
    pub(super) fn clear(&mut self, una: u32) {
        let before = self.items.len();
        self.items.retain(|&(n, _, _)| after(n, una) || n == una);
        if self.items.len() < before {
            self.dirty = true;
        }
    }

    pub(super) fn flush(
        &mut self,
        out: &mut impl Sink,
        now: u32,
        rto: u32,
        conv: u16,
        rnext: u32,
        rwnd: u32,
    ) {
        if self.items.is_empty() && !self.dirty {
            return;
        }
        let wait = (rto / 2).max(20);
        let fresh = || Ack {
            conv,
            receiving_next: rnext,
            receiving_window: rwnd,
            ..Ack::default()
        };
        let mut seg = fresh();
        let mut emit = |seg: &mut Ack, dirty: &mut bool| {
            if seg.numbers.is_empty() && !*dirty {
                return;
            }
            out.write(&Segment::Ack(std::mem::replace(seg, fresh())));
            *dirty = false;
        };
        for item in &mut self.items {
            if item.2 != 0 && !after(now, item.2) {
                continue;
            }
            seg.numbers.push(item.0);
            // 时间戳取这批里最新的，对端只用它算一个 RTT 样本
            if after(item.1, seg.ts) {
                seg.ts = item.1;
            }
            item.2 = now.wrapping_add(wait);
            if seg.numbers.len() >= self.per_segment {
                emit(&mut seg, &mut self.dirty);
            }
        }
        emit(&mut seg, &mut self.dirty);
    }
}
