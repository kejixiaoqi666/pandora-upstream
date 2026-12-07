//! h2mux 会话：外层流上直接跑 HTTP/2，客户端每开一条子流发一个 CONNECT，回 200 后流上就是子流数据。
//!
//! 同 sing-mux：最大帧 32 KiB，没有活动的流满 30 秒就关会话。
//! 与 Go 版的差别：只收 CONNECT（sing-box / mihomo 的客户端只发它），别的方法回 405。

use std::convert::Infallible;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use bytes::Bytes;
use http_body_util::Empty;
use hyper::body::Incoming;
use hyper::{Method, Request, Response, StatusCode};
use hyper_util::rt::{TokioExecutor, TokioIo};
use tokio::io::{AsyncRead, AsyncWrite};
use tokio::task::JoinSet;

use super::{Ctx, MAX_STREAMS};
use crate::lock;

const IDLE: Duration = Duration::from_secs(30);
const MAX_FRAME: u32 = 32 * 1024;

/// 在途子流计数，子流结束（或被取消）时减回去。
struct Active(Arc<AtomicUsize>);

impl Drop for Active {
    fn drop(&mut self) {
        self.0.fetch_sub(1, Ordering::Relaxed);
    }
}

pub(super) async fn serve<S>(s: S, ctx: Arc<Ctx>)
where
    S: AsyncRead + AsyncWrite + Unpin,
{
    // 子流任务挂在会话上：会话结束（本函数返回）时一并取消
    let tasks = Arc::new(Mutex::new(JoinSet::new()));
    let active = Arc::new(AtomicUsize::new(0));
    let svc = {
        let (tasks, active) = (tasks.clone(), active.clone());
        hyper::service::service_fn(move |req: Request<Incoming>| {
            let (tasks, active, ctx) = (tasks.clone(), active.clone(), ctx.clone());
            async move {
                let mut resp = Response::new(Empty::<Bytes>::new());
                if req.method() != Method::CONNECT {
                    *resp.status_mut() = StatusCode::METHOD_NOT_ALLOWED;
                    return Ok::<_, Infallible>(resp);
                }
                let mut set = lock(&tasks);
                while set.try_join_next().is_some() {}
                if set.len() >= MAX_STREAMS {
                    *resp.status_mut() = StatusCode::SERVICE_UNAVAILABLE;
                    return Ok(resp);
                }
                active.fetch_add(1, Ordering::Relaxed);
                let guard = Active(active);
                set.spawn(async move {
                    let _guard = guard;
                    if let Ok(up) = hyper::upgrade::on(req).await {
                        super::stream(TokioIo::new(up), &ctx).await;
                    }
                });
                Ok(resp)
            }
        })
    };
    let mut b = hyper::server::conn::http2::Builder::new(TokioExecutor::new());
    b.max_frame_size(MAX_FRAME);
    let conn = b.serve_connection(TokioIo::new(s), svc);
    let idle = async {
        let mut since = Instant::now();
        loop {
            tokio::time::sleep(Duration::from_secs(1)).await;
            if active.load(Ordering::Relaxed) > 0 {
                since = Instant::now();
            } else if since.elapsed() >= IDLE {
                return;
            }
        }
    };
    tokio::select! {
        r = conn => if let Err(e) = r {
            tracing::debug!(err = %e, "h2mux 会话结束");
        },
        () = idle => {}
    }
}
