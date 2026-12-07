//! 停机排空（Go 版 `kernel/shutdown.go`）。
//!
//! 1. 停止 TCP 类入站接新连接（在途连接照常）；
//! 2. 等在途会话自然结束，最多 `runtime.shutdown_drain_seconds`（缺省 5 秒，0 = 不等）；
//! 3. 强制关闭剩下的全部连接。
//!
//! 流量随搬随计，强制关闭之后各面板再取最后一轮流量上报，不丢在途连接已搬过的字节。
//! 与 Go 的差别：Rust 的强制关闭是发信号、不阻塞等待，所以没有 Go 每个适配器最多等 3 秒那一步。

use std::sync::{Arc, Mutex, MutexGuard};
use std::time::Duration;

use pdnd_kernel::NativeKernel;
use tokio::time::Instant;

/// 轮询在途会话的间隔（同 Go）。
const POLL: Duration = Duration::from_millis(50);

fn lock(k: &Mutex<NativeKernel>) -> MutexGuard<'_, NativeKernel> {
    k.lock().unwrap_or_else(|e| e.into_inner())
}

/// 排空内核里的在途连接；返回被强制断开时仍在线的设备数。
pub async fn drain_kernel(kernel: &Arc<Mutex<NativeKernel>>, limit: Duration) -> usize {
    lock(kernel).stop_accepting();
    let deadline = Instant::now() + limit;
    let live = loop {
        let live = lock(kernel).live_sessions();
        if live == 0 || Instant::now() >= deadline {
            break live;
        }
        tokio::time::sleep(POLL).await;
    };
    if live > 0 {
        tracing::warn!(在线设备 = live, 等待 = ?limit, "排空到时，强制断开剩余连接");
    } else {
        tracing::info!("在途连接已全部结束");
    }
    lock(kernel).force_close();
    live
}

#[cfg(test)]
mod tests {
    use super::*;

    /// 没有入站时立刻返回；时限为 0 也不卡。
    #[tokio::test]
    async fn empty_kernel_returns_immediately() {
        let k = Arc::new(Mutex::new(NativeKernel::new()));
        let t = std::time::Instant::now();
        assert_eq!(drain_kernel(&k, Duration::from_secs(5)).await, 0);
        assert_eq!(drain_kernel(&k, Duration::ZERO).await, 0);
        assert!(t.elapsed() < Duration::from_secs(1));
    }
}
