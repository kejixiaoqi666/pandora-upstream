//! HTTP 承载连接的空闲回收：同 Go 版 `http.Server.IdleTimeout`，没有在途请求满时长才关连接。

use std::pin::Pin;
use std::sync::Arc;
use std::task::{Context, Poll};
use std::time::Duration;

use bytes::Bytes;
use hyper::body::Frame;

use crate::fallback_h2::{Body, BoxError};

/// 没有在途请求的连接保留时长，同 Go 版 `inboundHTTPIdleTimeout`（取 nginx 缺省 keepalive_timeout）。
pub(crate) const IDLE_TIMEOUT: Duration = Duration::from_secs(75);

/// 一条 HTTP 承载连接的在途请求数与最近一次变为空闲的时刻。
#[derive(Default)]
pub(crate) struct Idle {
    st: std::sync::Mutex<(usize, Option<tokio::time::Instant>)>,
    changed: tokio::sync::Notify,
}

pub(crate) struct IdleGuard(Arc<Idle>);

impl Idle {
    pub(crate) fn enter(this: &Arc<Self>) -> IdleGuard {
        let mut st = this.st.lock().unwrap_or_else(|e| e.into_inner());
        st.0 += 1;
        drop(st);
        this.changed.notify_waiters();
        IdleGuard(this.clone())
    }

    /// 等到连续空闲满 `d`。
    pub(crate) async fn wait_idle(&self, d: Duration) {
        loop {
            let notified = self.changed.notified();
            tokio::pin!(notified);
            notified.as_mut().enable();
            let deadline = {
                let mut st = self.st.lock().unwrap_or_else(|e| e.into_inner());
                if st.0 > 0 {
                    None
                } else {
                    Some(*st.1.get_or_insert_with(tokio::time::Instant::now) + d)
                }
            };
            match deadline {
                None => notified.await,
                Some(t) => tokio::select! {
                    () = tokio::time::sleep_until(t) => return,
                    () = notified => {}
                },
            }
        }
    }
}

impl Drop for IdleGuard {
    fn drop(&mut self) {
        let mut st = self.0.st.lock().unwrap_or_else(|e| e.into_inner());
        st.0 -= 1;
        if st.0 == 0 {
            st.1 = Some(tokio::time::Instant::now());
        }
        drop(st);
        self.0.changed.notify_waiters();
    }
}

/// 响应体发完（或连接断开丢弃）时撤销在途计数。
pub(crate) struct TrackedBody {
    b: Body,
    _g: IdleGuard,
}

impl TrackedBody {
    pub(crate) fn new(b: Body, g: IdleGuard) -> Self {
        Self { b, _g: g }
    }
}

impl hyper::body::Body for TrackedBody {
    type Data = Bytes;
    type Error = BoxError;

    fn poll_frame(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
    ) -> Poll<Option<Result<Frame<Bytes>, BoxError>>> {
        Pin::new(&mut self.b).poll_frame(cx)
    }

    fn is_end_stream(&self) -> bool {
        self.b.is_end_stream()
    }

    fn size_hint(&self) -> hyper::body::SizeHint {
        self.b.size_hint()
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use http_body_util::BodyExt;

    #[tokio::test(start_paused = true)]
    async fn idle_fires_only_after_quiet_period() {
        let idle = Arc::new(Idle::default());
        let d = Duration::from_secs(75);
        // 新连接从未有请求：满 75 秒即回收
        let t0 = tokio::time::Instant::now();
        idle.wait_idle(d).await;
        assert_eq!(t0.elapsed(), d);

        // 有在途请求（长流）时一直不回收
        let g = Idle::enter(&idle);
        let w = idle.clone();
        let h = tokio::spawn(async move { w.wait_idle(d).await });
        tokio::time::sleep(Duration::from_secs(600)).await;
        assert!(!h.is_finished());
        // 请求结束后重新计时 75 秒
        drop(g);
        let t1 = tokio::time::Instant::now();
        h.await.unwrap();
        assert_eq!(t1.elapsed(), d);
    }

    #[tokio::test(start_paused = true)]
    async fn tracked_body_holds_guard_until_dropped() {
        let idle = Arc::new(Idle::default());
        let body = TrackedBody::new(
            crate::fallback_h2::full(Bytes::from_static(b"hi")),
            Idle::enter(&idle),
        );
        assert_eq!(idle.st.lock().unwrap().0, 1);
        let got = body.collect().await.unwrap().to_bytes();
        assert_eq!(&got[..], b"hi");
        assert_eq!(idle.st.lock().unwrap().0, 0);
    }
}
