//! mieru UDP 承载用的往返时间估计与 Cubic 拥塞窗口（同上游 `pkg/congestion`，窗口单位是段）。

use std::time::{Duration, Instant};

const BETA: f64 = 0.7;
const C: f64 = 0.4;

/// 往返时间估计。
pub(crate) struct Rtt {
    measured: bool,
    smoothed: Duration,
    deviation: Duration,
    /// 对端攒确认的时间（算进重传超时）。
    ack_delay: Duration,
    multiplier: f64,
}

impl Rtt {
    pub(crate) fn new(ack_delay: Duration, multiplier: f64) -> Self {
        Self {
            measured: false,
            smoothed: Duration::ZERO,
            deviation: Duration::ZERO,
            ack_delay,
            multiplier,
        }
    }

    /// 重传超时：还没有样本时 2 秒。
    pub(crate) fn rto(&self) -> Duration {
        if self.smoothed.is_zero() {
            return Duration::from_secs(2);
        }
        let rto =
            self.smoothed + (4 * self.deviation).max(Duration::from_millis(10)) + self.ack_delay;
        rto.mul_f64(self.multiplier)
    }

    pub(crate) fn smoothed(&self) -> Duration {
        self.smoothed
    }

    pub(crate) fn update(&mut self, sample: Duration) {
        if sample.is_zero() {
            return;
        }
        if self.measured {
            let diff = self.smoothed.abs_diff(sample);
            self.deviation = self.deviation.mul_f64(0.75) + diff.mul_f64(0.25);
            self.smoothed = self.smoothed.mul_f64(0.875) + sample.mul_f64(0.125);
        } else {
            self.measured = true;
            self.smoothed = sample;
            self.deviation = sample / 2;
        }
    }
}

/// Cubic 拥塞窗口。
pub(crate) struct Cubic {
    min: u32,
    max: u32,
    slow_start: bool,
    window: u32,
    before_reduction: u32,
    reduced_at: Option<Instant>,
    acks: u32,
}

impl Cubic {
    pub(crate) fn new(min: u32, max: u32) -> Self {
        Self {
            min,
            max,
            slow_start: true,
            window: min,
            before_reduction: 0,
            reduced_at: None,
            acks: 0,
        }
    }

    pub(crate) fn window(&self) -> u32 {
        self.window
    }

    fn clamp(&mut self) {
        self.window = self.window.clamp(self.min, self.max);
    }

    /// 一个段被确认。
    pub(crate) fn on_ack(&mut self, now: Instant) {
        if self.slow_start {
            self.window = self.window.saturating_add(1);
            return self.clamp();
        }
        self.acks = self.acks.saturating_add(1);
        let k = (f64::from(self.before_reduction) * (1.0 - BETA) / C).cbrt();
        let t = self
            .reduced_at
            .map_or(0.0, |at| now.saturating_duration_since(at).as_secs_f64());
        let w = C * (t - k).powi(3) + f64::from(self.before_reduction);
        // 浮点转整数会饱和，负数成 0
        self.window = (w as u32).saturating_add(self.acks / 16);
        self.clamp();
    }

    /// 靠重复确认判出的丢包：窗口乘 0.7，之后按三次曲线涨回去。
    pub(crate) fn on_loss(&mut self, now: Instant) {
        self.slow_start = false;
        self.reduced_at = Some(now);
        self.before_reduction = self.window;
        self.acks = 0;
        self.window = (f64::from(self.window) * BETA) as u32;
        self.clamp();
    }

    /// 超时：回到最小窗口重新慢启动。
    pub(crate) fn on_timeout(&mut self) {
        self.slow_start = true;
        self.window = self.min;
        self.before_reduction = 0;
        self.reduced_at = None;
        self.acks = 0;
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn rtt() {
        let mut r = Rtt::new(Duration::from_millis(1), 1.5);
        assert_eq!(r.rto(), Duration::from_secs(2));
        r.update(Duration::from_millis(100));
        // (100 + max(4×50, 10) + 1) × 1.5
        assert_eq!(r.rto(), Duration::from_micros(451_500));
        for _ in 0..200 {
            r.update(Duration::from_millis(100));
        }
        // 抖动收敛到 0 后：(100 + 10 + 1) × 1.5
        let rto = r.rto().as_millis();
        assert!((166..=168).contains(&rto), "{rto}");
        r.update(Duration::ZERO);
        assert!((166..=168).contains(&r.rto().as_millis()));
    }

    #[test]
    fn cubic() {
        let now = Instant::now();
        let mut c = Cubic::new(16, 4096);
        assert_eq!(c.window(), 16);
        for _ in 0..100 {
            c.on_ack(now);
        }
        assert_eq!(c.window(), 116);
        for _ in 0..10_000 {
            c.on_ack(now);
        }
        assert_eq!(c.window(), 4096);
        c.on_loss(now);
        assert_eq!(c.window(), 2867);
        // 刚降完：还在凹区，窗口不高于降之前
        c.on_ack(now);
        assert!((16..=4096).contains(&c.window()));
        let later = now + Duration::from_secs(60);
        c.on_ack(later);
        assert_eq!(c.window(), 4096);
        c.on_timeout();
        assert_eq!(c.window(), 16);
        c.on_ack(later);
        assert_eq!(c.window(), 17);
    }
}
