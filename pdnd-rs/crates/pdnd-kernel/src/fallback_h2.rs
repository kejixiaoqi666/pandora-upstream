//! 回落的 HTTP/2 分支，同 Go 版 `probeFallback.serveConn` 的 h2 路径：普通 TLS 协商出 h2 时认证失败，
//! 由本地 HTTP/2 服务接住——配了回落就把每个请求按 HTTP/1.1 反代过去（回落站点不必支持 h2c，
//! 原始 Host 照带），没配就回同 Go 标准库的 404。
//!
//! CONNECT 只转请求头、不带请求体，回落站点即使回 2xx 也只转这一个响应、不建隧道（同 Go 版
//! `probeFallbackConnect`）。每个请求单独拨一条连接、用完即关。上行 4MB、下行 32MB 按请求截断；
//! 没有在途请求超过 75 秒即优雅关闭；整条会话的 5 分钟上限与并发名额由调用方（`fallback::serve`）管。

use std::convert::Infallible;
use std::io;
use std::pin::Pin;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::task::{Context, Poll};
use std::time::{Duration, Instant, SystemTime};

use bytes::Bytes;
use http::header::{self, HeaderMap, HeaderValue};
use http::{Method, Request, Response, StatusCode, Version};
use http_body_util::combinators::BoxBody;
use http_body_util::{BodyExt, Empty, Full, LengthLimitError, Limited};
use hyper::body::Incoming;
use hyper_util::rt::{TokioExecutor, TokioIo};
use tokio::io::{AsyncRead, AsyncWrite, ReadBuf};
use tokio::net::TcpStream;

use crate::defense::Source;

use crate::fallback::{
    DIAL_TIMEOUT, IDLE_TIMEOUT, MAX_DOWNLOAD, MAX_UPLOAD, NOT_FOUND_BODY, http_date,
};

pub(crate) type BoxError = Box<dyn std::error::Error + Send + Sync>;
pub(crate) type Body = BoxBody<Bytes, BoxError>;

/// 回落站点的响应头上限，同 Go 版 `ResponseHeaderTimeout`。
const RESPONSE_HEADER_TIMEOUT: Duration = Duration::from_secs(30);

/// 逐跳头：不转给回落站点，也不带回 h2 响应（h2 禁止这些头）。
const HOP: [&str; 8] = [
    "connection",
    "keep-alive",
    "proxy-connection",
    "proxy-authenticate",
    "proxy-authorization",
    "te",
    "trailer",
    "upgrade",
];

/// 按 HTTP/2 服务一条连接，阻塞到会话结束。
pub(crate) async fn serve<S>(s: S, prefix: Vec<u8>, addr: Option<&str>, src: &Source)
where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let addr: Option<Arc<str>> = addr.map(Arc::from);
    let idle = Arc::new(Idle {
        active: AtomicUsize::new(0),
        last: Mutex::new(Instant::now()),
    });
    let svc_idle = idle.clone();
    let src = src.clone();
    let svc = hyper::service::service_fn(move |req| {
        let (addr, guard) = (addr.clone(), Busy::new(svc_idle.clone()));
        let src = src.clone();
        async move {
            let r = match addr.as_deref() {
                Some(a) => proxy(req, a, &src).await,
                None => not_found(),
            };
            drop(guard);
            Ok::<_, Infallible>(r)
        }
    });
    let io = TokioIo::new(PrefixIo {
        prefix,
        pos: 0,
        inner: s,
    });
    let conn =
        hyper::server::conn::http2::Builder::new(TokioExecutor::new()).serve_connection(io, svc);
    tokio::pin!(conn);
    let mut closing = false;
    loop {
        tokio::select! {
            _ = conn.as_mut() => return,
            () = tokio::time::sleep(Duration::from_secs(1)), if !closing => {
                if idle.expired() {
                    closing = true;
                    conn.as_mut().graceful_shutdown();
                }
            }
        }
    }
}

/// 在途请求数与最后活动时刻，用于空闲回收。
struct Idle {
    active: AtomicUsize,
    last: Mutex<Instant>,
}

impl Idle {
    fn touch(&self) {
        *self.last.lock().unwrap_or_else(|e| e.into_inner()) = Instant::now();
    }

    fn expired(&self) -> bool {
        self.active.load(Ordering::Acquire) == 0
            && self
                .last
                .lock()
                .unwrap_or_else(|e| e.into_inner())
                .elapsed()
                >= IDLE_TIMEOUT
    }
}

struct Busy(Arc<Idle>);

impl Busy {
    fn new(i: Arc<Idle>) -> Self {
        i.active.fetch_add(1, Ordering::AcqRel);
        i.touch();
        Self(i)
    }
}

impl Drop for Busy {
    fn drop(&mut self) {
        self.0.touch();
        self.0.active.fetch_sub(1, Ordering::AcqRel);
    }
}

pub(crate) fn full(b: Bytes) -> Body {
    Full::new(b).map_err(|never| match never {}).boxed()
}

pub(crate) fn empty() -> Body {
    Empty::new().map_err(|never| match never {}).boxed()
}

/// 同 Go `http.NotFound` 的 404。
pub(crate) fn not_found() -> Response<Body> {
    let mut r = Response::new(full(Bytes::from_static(NOT_FOUND_BODY)));
    *r.status_mut() = StatusCode::NOT_FOUND;
    let h = r.headers_mut();
    h.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("text/plain; charset=utf-8"),
    );
    h.insert(
        header::X_CONTENT_TYPE_OPTIONS,
        HeaderValue::from_static("nosniff"),
    );
    if let Ok(d) = HeaderValue::from_str(&http_date(SystemTime::now())) {
        h.insert(header::DATE, d);
    }
    h.insert(
        header::CONTENT_LENGTH,
        HeaderValue::from(NOT_FOUND_BODY.len()),
    );
    r
}

fn bad_gateway() -> Response<Body> {
    let mut r = Response::new(empty());
    *r.status_mut() = StatusCode::BAD_GATEWAY;
    r
}

fn strip_hop(h: &mut HeaderMap) {
    // Connection 里点名的头也是逐跳的
    let named: Vec<String> = h
        .get_all(header::CONNECTION)
        .iter()
        .filter_map(|v| v.to_str().ok())
        .flat_map(|v| v.split(',').map(|x| x.trim().to_ascii_lowercase()))
        .filter(|x| !x.is_empty())
        .collect();
    for n in named.iter().map(String::as_str).chain(HOP) {
        h.remove(n);
    }
    h.remove(header::TRANSFER_ENCODING);
}

/// 反代一个请求到回落站点（HTTP/1.1，一请求一连接）。
pub(crate) async fn proxy(req: Request<Incoming>, addr: &str, src: &Source) -> Response<Body> {
    let (parts, body) = req.into_parts();
    let host = parts.headers.get(header::HOST).cloned().or_else(|| {
        parts
            .uri
            .authority()
            .and_then(|a| HeaderValue::from_str(a.as_str()).ok())
    });
    let connect = parts.method == Method::CONNECT;
    let uri = if connect {
        parts
            .uri
            .authority()
            .map(|a| a.to_string())
            .unwrap_or_default()
    } else {
        parts
            .uri
            .path_and_query()
            .map_or_else(|| "/".to_owned(), |p| p.as_str().to_owned())
    };
    let mut headers = parts.headers;
    strip_hop(&mut headers);
    match host {
        Some(h) => {
            headers.insert(header::HOST, h);
        }
        None => {
            headers.remove(header::HOST);
        }
    }
    let out_body = if connect {
        // 只转请求头：CONNECT 流上的字节一个也不进回落站点，请求以 Content-Length: 0 收尾
        headers.insert(header::CONTENT_LENGTH, HeaderValue::from(0));
        empty()
    } else {
        capped(body, MAX_UPLOAD, src)
    };
    let Ok(mut out) = Request::builder()
        .method(parts.method)
        .uri(uri)
        .version(Version::HTTP_11)
        .body(out_body)
    else {
        return bad_gateway();
    };
    *out.headers_mut() = headers;
    let resp = tokio::time::timeout(RESPONSE_HEADER_TIMEOUT, async {
        let tcp = tokio::time::timeout(DIAL_TIMEOUT, TcpStream::connect(addr))
            .await
            .map_err(|_| io::Error::from(io::ErrorKind::TimedOut))??;
        let _ = tcp.set_nodelay(true);
        let (mut tx, conn) = hyper::client::conn::http1::handshake(TokioIo::new(tcp))
            .await
            .map_err(io::Error::other)?;
        tokio::spawn(async move {
            let _ = conn.await;
        });
        tx.send_request(out).await.map_err(io::Error::other)
    })
    .await;
    let Ok(Ok(resp)) = resp else {
        return bad_gateway();
    };
    let (mut parts, body) = resp.into_parts();
    strip_hop(&mut parts.headers);
    parts.version = Version::HTTP_2;
    let body = if connect && parts.status.is_success() {
        // 2xx 也不建隧道：只转这一个响应（这里没有正文）
        empty()
    } else {
        capped(body, MAX_DOWNLOAD, src)
    };
    Response::from_parts(parts, body)
}

/// 限制正文字节数；撞上上限时给来源记一次 fallback_abuse（Go `uploadCapNotifier` / `cappedReadCloser.onCap`），
/// 行为不变（照旧以错误结束这条流）。
fn capped(body: Incoming, max: u64, src: &Source) -> Body {
    let src = src.clone();
    Limited::new(body, usize::try_from(max).unwrap_or(usize::MAX))
        .map_err(move |e| {
            if e.is::<LengthLimitError>() {
                src.abuse();
            }
            e
        })
        .boxed()
}

/// 先吐出认证判定前已读走的字节，再读底层连接。
struct PrefixIo<S> {
    prefix: Vec<u8>,
    pos: usize,
    inner: S,
}

impl<S: AsyncRead + Unpin> AsyncRead for PrefixIo<S> {
    fn poll_read(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        let this = &mut *self;
        if this.pos < this.prefix.len() {
            let n = (this.prefix.len() - this.pos).min(buf.remaining());
            buf.put_slice(&this.prefix[this.pos..this.pos + n]);
            this.pos += n;
            return Poll::Ready(Ok(()));
        }
        Pin::new(&mut this.inner).poll_read(cx, buf)
    }
}

impl<S: AsyncWrite + Unpin> AsyncWrite for PrefixIo<S> {
    fn poll_write(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        b: &[u8],
    ) -> Poll<io::Result<usize>> {
        Pin::new(&mut self.inner).poll_write(cx, b)
    }

    fn poll_flush(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        Pin::new(&mut self.inner).poll_flush(cx)
    }

    fn poll_shutdown(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        Pin::new(&mut self.inner).poll_shutdown(cx)
    }
}
