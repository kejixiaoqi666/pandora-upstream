//! 连接空闲计时：两个方向任一有数据就刷新，超过 [`IDLE_TIMEOUT`] 没动静就断。

use std::sync::atomic::{AtomicU64, Ordering};
use std::time::{Duration, Instant};

pub(crate) const IDLE_TIMEOUT: Duration = Duration::from_secs(300);

pub(crate) struct Activity {
    start: Instant,
    last_ms: AtomicU64,
}

impl Activity {
    pub(crate) fn new() -> Self {
        Self {
            start: Instant::now(),
            last_ms: AtomicU64::new(0),
        }
    }

    pub(crate) fn touch(&self) {
        let ms = u64::try_from(self.start.elapsed().as_millis()).unwrap_or(u64::MAX);
        self.last_ms.store(ms, Ordering::Relaxed);
    }

    /// 空闲满 [`IDLE_TIMEOUT`] 时返回。
    pub(crate) async fn idle(&self) {
        loop {
            let last = Duration::from_millis(self.last_ms.load(Ordering::Relaxed));
            let idle_for = self.start.elapsed().saturating_sub(last);
            if idle_for >= IDLE_TIMEOUT {
                return;
            }
            tokio::time::sleep(IDLE_TIMEOUT - idle_for).await;
        }
    }
}
