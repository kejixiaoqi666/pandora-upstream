//! 断线重连退避：全抖动，1 秒到 30 秒；拿到过 Welcome 的流结束后复位（与 Go 版同口径）。

use std::time::Duration;

use rand::Rng;

const MIN: Duration = Duration::from_secs(1);
const MAX: Duration = Duration::from_secs(30);

#[derive(Default)]
pub(crate) struct Backoff {
    attempt: u32,
}

impl Backoff {
    pub(crate) fn reset(&mut self) {
        self.attempt = 0;
    }

    /// 下一次等待：上限按 1s·2^n 增长到 30s，在 [1s, 上限] 里均匀取。
    pub(crate) fn next_delay(&mut self) -> Duration {
        let cap = MIN.saturating_mul(1u32 << self.attempt.min(5)).min(MAX);
        self.attempt = self.attempt.saturating_add(1);
        let ms = rand::rng().random_range(MIN.as_millis() as u64..=cap.as_millis() as u64);
        Duration::from_millis(ms)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn stays_within_bounds_and_resets() {
        let mut b = Backoff::default();
        for _ in 0..20 {
            let d = b.next_delay();
            assert!(d >= MIN && d <= MAX, "{d:?}");
        }
        b.reset();
        assert!(b.next_delay() <= Duration::from_secs(1));
    }
}
