//! NaiveProxy 入站，与 Go 版 `kernel/naive.go` 同约定：TLS（ALPN h2 / http/1.1）上跑 HTTP 服务，
//! 带 `Padding` 头的 CONNECT + `Proxy-Authorization: Basic 用户UUID:用户UUID` 建隧道；
//! 隧道两个方向的前 8 次数据各带 `长度(2) | 填充长(1) | 数据 | 填充` 记录，之后是裸流。
//!
//! 不是带填充的 CONNECT（探测、浏览器）或认证失败一律交给回落（配了 `fallback` 反代过去，否则中性 404），
//! 不回 407：407 加 Proxy-Authenticate 就是告诉探测方「这里是代理」。

use std::convert::Infallible;
use std::io;
use std::net::{IpAddr, SocketAddr};
use std::pin::Pin;
use std::sync::Arc;
use std::task::{Context, Poll, ready};
use std::time::Duration;

use base64::Engine;
use http::header::{self, HeaderValue};
use http::{Method, Request, Response, StatusCode};
use http_body_util::BodyExt;
use hyper::body::Incoming;
use hyper_util::rt::{TokioExecutor, TokioIo, TokioTimer};
use rand::{Rng, RngCore};
use tokio::io::{AsyncRead, AsyncWrite, ReadBuf};
use tokio::sync::watch;

use super::request::{CMD_TCP, Request as VRequest};
use super::{Shared, conn};
use crate::connerr::{self, Category, Stage};
use crate::fallback_h2::{self, Body};
use crate::target::Target;
use crate::transport::idle::{IDLE_TIMEOUT, Idle, IdleGuard, TrackedBody};
use crate::wait_true;

/// 读请求头上限，同 Go 版 `ReadHeaderTimeout: inboundHandshakeTimeout`。
const HEADER_TIMEOUT: Duration = Duration::from_secs(10);
/// 请求头总长上限，同 Go 版 `newInboundHTTPServer(…, 64<<10)`。
const MAX_HEADER: usize = 64 << 10;
/// 带填充的记录数（每个方向）。
const PADDED_FRAMES: u8 = 8;
/// 单条记录数据上限。
const MAX_CHUNK: usize = 65535;
/// 请求 Padding 头长度上限，同 Go 版。
const MAX_PADDING_HEADER: usize = 1024;
/// 响应 Padding 头：长度 [30, 62)，前 16 个字符取自不会被 HPACK Huffman 压缩的符号，其余补 '~'。
const PADDING_MIN: usize = 30;
const PADDING_SPAN: usize = 32;
const PADDING_SYMBOLS: &[u8; 16] = b"!#$()+<>?@[]^`{}";

/// 在 TLS 连接上跑 HTTP/1.1 + h2 服务，阻塞到连接结束或换代。
pub(super) async fn serve<S>(s: S, peer: SocketAddr, sh: Arc<Shared>, closed: watch::Receiver<bool>)
where
    S: AsyncRead + AsyncWrite + Unpin + Send + 'static,
{
    serve_with(s, peer, sh, closed, IDLE_TIMEOUT).await;
}

/// 同 Go 版（naive 与各 HTTP 传输共用 `newInboundHTTPServer`，IdleTimeout 75 秒）：没有在途请求满 `idle`
/// 就优雅关闭（h2 发 GOAWAY）。h2 上的 CONNECT 隧道算在途请求，直到隧道结束（同 Go http2 按打开的流计）；
/// HTTP/1.1 的 CONNECT 升级后连接交给隧道，不再受这里管。
async fn serve_with<S>(
    s: S,
    peer: SocketAddr,
    sh: Arc<Shared>,
    closed: watch::Receiver<bool>,
    idle: Duration,
) where
    S: AsyncRead + AsyncWrite + Unpin + Send + 'static,
{
    let busy = Arc::new(Idle::default());
    let svc = {
        let (sh, closed, busy) = (sh.clone(), closed.clone(), busy.clone());
        hyper::service::service_fn(move |req| {
            let (sh, closed) = (sh.clone(), closed.clone());
            let guard = Idle::enter(&busy);
            async move { Ok::<_, Infallible>(handle(req, peer, sh, closed, guard).await) }
        })
    };
    let mut b = hyper_util::server::conn::auto::Builder::new(TokioExecutor::new());
    b.http1()
        .timer(TokioTimer::new())
        .header_read_timeout(HEADER_TIMEOUT)
        .max_buf_size(MAX_HEADER);
    b.http2().max_header_list_size(MAX_HEADER as u32);
    let conn = b.serve_connection_with_upgrades(TokioIo::new(s), svc);
    let stop = wait_true(closed);
    tokio::pin!(conn, stop);
    let r = tokio::select! {
        r = conn.as_mut() => r,
        () = busy.wait_idle(idle) => {
            conn.as_mut().graceful_shutdown();
            tokio::select! {
                r = conn => r,
                () = &mut stop => Ok(()),
            }
        }
        () = &mut stop => Ok(()),
    };
    if let Err(e) = r {
        tracing::debug!(%peer, err = %e, "naive HTTP 连接结束");
    }
}

/// `guard` 是这条请求的在途计数：隧道期间由隧道任务持有，其余响应发完即撤销。
async fn handle(
    req: Request<Incoming>,
    peer: SocketAddr,
    sh: Arc<Shared>,
    closed: watch::Receiver<bool>,
    guard: IdleGuard,
) -> Response<Body> {
    let track = |r: Response<Body>, g| r.map(|b| TrackedBody::new(b, g).boxed());
    let padding = req
        .headers()
        .get("padding")
        .map(HeaderValue::as_bytes)
        .unwrap_or_default();
    if req.method() != Method::CONNECT
        || padding.trim_ascii().is_empty()
        || padding.len() > MAX_PADDING_HEADER
    {
        let e = io::Error::other("naive request is not a padded CONNECT");
        sh.stats.report(Stage::Session, peer, &e);
        return track(fallback(req, peer, &sh).await, guard);
    }
    let user = basic_auth(req.headers().get(header::PROXY_AUTHORIZATION))
        .filter(|(name, pw)| name == pw)
        .and_then(|(name, _)| sh.lookup(name.as_bytes()));
    let Some(user) = user else {
        let e = connerr::mark(Category::Auth, "naive credentials rejected");
        sh.stats.report(Stage::Session, peer, &e);
        return track(fallback(req, peer, &sh).await, guard);
    };
    let Some(target) = destination(&req) else {
        let e = io::Error::other("naive CONNECT authority invalid");
        sh.stats.report(Stage::Session, peer, &e);
        let mut r = Response::new(fallback_h2::empty());
        *r.status_mut() = StatusCode::BAD_REQUEST;
        return track(r, guard);
    };
    tokio::spawn(async move {
        let _guard = guard;
        let up = match hyper::upgrade::on(req).await {
            Ok(u) => u,
            Err(e) => return tracing::debug!(%peer, err = %e, "naive 隧道建立失败"),
        };
        let vreq = VRequest {
            uuid: [0; 16],
            vision: false,
            cmd: CMD_TCP,
            target: Some(target),
            vmess: None,
            reply: Vec::new(),
        };
        let s = Padded::new(TokioIo::new(up));
        conn::dispatch(s, Vec::new(), false, vreq, user, peer, &sh, closed).await;
    });
    let mut r = Response::new(fallback_h2::empty());
    if let Ok(v) = HeaderValue::from_str(&padding_header()) {
        r.headers_mut().insert("padding", v);
    }
    r
}

async fn fallback(req: Request<Incoming>, peer: SocketAddr, sh: &Shared) -> Response<Body> {
    match sh.spec.fallback.as_deref() {
        Some(a) => fallback_h2::proxy(req, a, &crate::defense::Source::of(&sh.stats, peer)).await,
        None => fallback_h2::not_found(),
    }
}

/// `Basic base64(用户:口令)`，用户不能为空。
fn basic_auth(v: Option<&HeaderValue>) -> Option<(String, String)> {
    let v = v?.to_str().ok()?;
    let mut it = v.split_ascii_whitespace();
    let (scheme, b64) = (it.next()?, it.next()?);
    if it.next().is_some() || !scheme.eq_ignore_ascii_case("basic") {
        return None;
    }
    let raw = base64::engine::general_purpose::STANDARD.decode(b64).ok()?;
    let s = String::from_utf8(raw).ok()?;
    let (name, pw) = s.split_once(':')?;
    (!name.is_empty()).then(|| (name.to_owned(), pw.to_owned()))
}

/// CONNECT 目标：`-connect-authority` 头（同 Go 版）、请求 authority、Host 依次取。
fn destination(req: &Request<Incoming>) -> Option<Target> {
    let hdr = |n: &str| {
        req.headers()
            .get(n)
            .and_then(|v| v.to_str().ok())
            .map(str::trim)
            .filter(|s| !s.is_empty())
    };
    let auth = hdr("-connect-authority")
        .map(str::to_owned)
        .or_else(|| req.uri().authority().map(|a| a.as_str().to_owned()))
        .or_else(|| hdr("host").map(str::to_owned))?;
    let (host, port) = auth.rsplit_once(':')?;
    let port: u16 = port.parse().ok().filter(|p| *p != 0)?;
    let host = host
        .strip_prefix('[')
        .and_then(|h| h.strip_suffix(']'))
        .unwrap_or(host);
    if host.is_empty() || host.contains(['\r', '\n']) {
        return None;
    }
    Some(match host.parse::<IpAddr>() {
        Ok(ip) => Target::Ip(SocketAddr::new(ip, port)),
        Err(_) => Target::Domain(host.to_owned(), port),
    })
}

/// 响应 Padding 头（同 NaiveProxy 服务端 forwardproxy 的做法），避免长度、内容成为固定特征。
fn padding_header() -> String {
    let mut rng = rand::rng();
    let len = PADDING_MIN + rng.random_range(0..PADDING_SPAN);
    let mut bits = rng.next_u64();
    let mut out = vec![b'~'; len];
    for b in out.iter_mut().take(16) {
        *b = PADDING_SYMBOLS[(bits & 15) as usize];
        bits >>= 4;
    }
    String::from_utf8(out).expect("全是 ASCII")
}

/// 隧道流：两个方向前 8 次数据带填充记录，之后透传。客户端与服务端格式相同。
pub(crate) struct Padded<S> {
    io: S,
    read_frames: u8,
    read_remaining: usize,
    pad_remaining: usize,
    head: [u8; 3],
    head_len: usize,
    scratch: Vec<u8>,
    write_frames: u8,
    wbuf: Vec<u8>,
    wpos: usize,
}

impl<S> Padded<S> {
    pub(crate) fn new(io: S) -> Self {
        Self {
            io,
            read_frames: 0,
            read_remaining: 0,
            pad_remaining: 0,
            head: [0; 3],
            head_len: 0,
            scratch: Vec::new(),
            write_frames: 0,
            wbuf: Vec::new(),
            wpos: 0,
        }
    }
}

impl<S: AsyncRead + AsyncWrite + Unpin> Padded<S> {
    /// 读到 scratch（至多 n 字节），返回读到的字节数（0 为 EOF）。
    fn poll_scratch(&mut self, cx: &mut Context<'_>, n: usize) -> Poll<io::Result<usize>> {
        self.scratch.resize(n.min(16 * 1024), 0);
        let mut rb = ReadBuf::new(&mut self.scratch);
        ready!(Pin::new(&mut self.io).poll_read(cx, &mut rb))?;
        Poll::Ready(Ok(rb.filled().len()))
    }

    fn poll_drain(&mut self, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        while self.wpos < self.wbuf.len() {
            let n = ready!(Pin::new(&mut self.io).poll_write(cx, &self.wbuf[self.wpos..]))?;
            if n == 0 {
                return Poll::Ready(Err(io::ErrorKind::WriteZero.into()));
            }
            self.wpos += n;
        }
        Poll::Ready(Ok(()))
    }
}

impl<S: AsyncRead + AsyncWrite + Unpin> AsyncRead for Padded<S> {
    fn poll_read(
        self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        let this = self.get_mut();
        loop {
            if this.read_remaining > 0 {
                let want = this.read_remaining.min(buf.remaining());
                let n = ready!(this.poll_scratch(cx, want))?;
                buf.put_slice(&this.scratch[..n]);
                this.read_remaining -= n;
                return Poll::Ready(Ok(()));
            }
            if this.pad_remaining > 0 {
                let n = ready!(this.poll_scratch(cx, this.pad_remaining))?;
                if n == 0 {
                    return Poll::Ready(Err(io::ErrorKind::UnexpectedEof.into()));
                }
                this.pad_remaining -= n;
                continue;
            }
            if this.read_frames >= PADDED_FRAMES {
                return Pin::new(&mut this.io).poll_read(cx, buf);
            }
            while this.head_len < 3 {
                let mut rb = ReadBuf::new(&mut this.head[this.head_len..]);
                ready!(Pin::new(&mut this.io).poll_read(cx, &mut rb))?;
                let n = rb.filled().len();
                if n == 0 {
                    return Poll::Ready(if this.head_len == 0 {
                        Ok(())
                    } else {
                        Err(io::ErrorKind::UnexpectedEof.into())
                    });
                }
                this.head_len += n;
            }
            this.head_len = 0;
            let size = usize::from(u16::from_be_bytes([this.head[0], this.head[1]]));
            if size == 0 {
                return Poll::Ready(Err(io::Error::new(
                    io::ErrorKind::InvalidData,
                    "naive 数据记录长度无效",
                )));
            }
            this.read_frames += 1;
            this.read_remaining = size;
            this.pad_remaining = usize::from(this.head[2]);
        }
    }
}

impl<S: AsyncRead + AsyncWrite + Unpin> AsyncWrite for Padded<S> {
    fn poll_write(
        self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &[u8],
    ) -> Poll<io::Result<usize>> {
        let this = self.get_mut();
        ready!(this.poll_drain(cx))?;
        if this.write_frames >= PADDED_FRAMES {
            return Pin::new(&mut this.io).poll_write(cx, buf);
        }
        if buf.is_empty() {
            return Poll::Ready(Ok(0));
        }
        let chunk = &buf[..buf.len().min(MAX_CHUNK)];
        let mut rng = rand::rng();
        let pad: u8 = rng.random();
        this.wbuf.clear();
        this.wpos = 0;
        let len = u16::try_from(chunk.len()).expect("≤65535");
        this.wbuf.extend_from_slice(&len.to_be_bytes());
        this.wbuf.push(pad);
        this.wbuf.extend_from_slice(chunk);
        let start = this.wbuf.len();
        this.wbuf.resize(start + usize::from(pad), 0);
        rng.fill_bytes(&mut this.wbuf[start..]);
        this.write_frames += 1;
        // 已收下这批：先试写一次，没写完的留到下次写或 flush
        if let Poll::Ready(Err(e)) = this.poll_drain(cx) {
            return Poll::Ready(Err(e));
        }
        Poll::Ready(Ok(chunk.len()))
    }

    fn poll_flush(self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        let this = self.get_mut();
        ready!(this.poll_drain(cx))?;
        Pin::new(&mut this.io).poll_flush(cx)
    }

    fn poll_shutdown(self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        let this = self.get_mut();
        ready!(this.poll_drain(cx))?;
        Pin::new(&mut this.io).poll_shutdown(cx)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn padding_header_shape() {
        for _ in 0..50 {
            let p = padding_header();
            assert!((PADDING_MIN..PADDING_MIN + PADDING_SPAN).contains(&p.len()));
            assert!(p[..16].bytes().all(|b| PADDING_SYMBOLS.contains(&b)));
            assert!(p[16..].bytes().all(|b| b == b'~'));
        }
    }

    #[test]
    fn auth() {
        let v = |s: &str| HeaderValue::from_str(s).unwrap();
        let b = base64::engine::general_purpose::STANDARD.encode("u1:u1");
        assert_eq!(
            basic_auth(Some(&v(&format!("basic {b}")))),
            Some(("u1".into(), "u1".into()))
        );
        let e = base64::engine::general_purpose::STANDARD.encode(":p");
        assert!(basic_auth(Some(&v(&format!("Basic {e}")))).is_none());
        assert!(basic_auth(Some(&v("Bearer x"))).is_none());
        assert!(basic_auth(None).is_none());
    }

    fn shared() -> Arc<Shared> {
        let raw = crate::tests_transport::self_tls(serde_json::json!({}));
        let spec = super::super::parse_naive_spec(raw.as_object().unwrap()).unwrap();
        let sh = Arc::new(Shared::new(spec, Arc::default(), Arc::default(), 0));
        sh.add_users(&[pdnd_node::User {
            id: 1,
            uuid: crate::tests_transport::U1.into(),
            ..pdnd_node::User::default()
        }]);
        sh
    }

    fn peer() -> SocketAddr {
        SocketAddr::from(([127, 0, 0, 1], 40000))
    }

    /// 上机问题 7：只发 SETTINGS 不开流的 h2 连接，满 75 秒发 GOAWAY 关掉（同 Go IdleTimeout）。假时钟，不真等。
    #[tokio::test(start_paused = true)]
    async fn idle_h2_conn_closed_after_75s() {
        let (a, b) = tokio::io::duplex(1 << 16);
        let (_tx, closed) = watch::channel(false);
        let srv = tokio::spawn(serve(a, peer(), shared(), closed));
        let t0 = tokio::time::Instant::now();
        let (_req, conn) = hyper::client::conn::http2::handshake::<
            _,
            _,
            http_body_util::Empty<bytes::Bytes>,
        >(TokioExecutor::new(), TokioIo::new(b))
        .await
        .unwrap();
        tokio::time::timeout(IDLE_TIMEOUT * 3, conn)
            .await
            .expect("空闲连接该被回收")
            .unwrap();
        srv.await.unwrap();
        let t = t0.elapsed();
        assert!(
            t >= IDLE_TIMEOUT && t < IDLE_TIMEOUT + Duration::from_secs(1),
            "{t:?}"
        );
    }

    /// h2 上的 CONNECT 隧道算在途：隧道开着时超过空闲时长也不发 GOAWAY（同一连接还能再开隧道），
    /// 隧道都结束后再满空闲时长才关。空闲时长缩到 300ms 走真网络。
    #[tokio::test(flavor = "multi_thread")]
    async fn h2_tunnel_keeps_conn_until_done() {
        use tokio::io::{AsyncReadExt, AsyncWriteExt};
        let idle = Duration::from_millis(300);
        let echo = crate::tests_transport::echo().await;
        let l = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let a = l.local_addr().unwrap();
        let (_tx, closed) = watch::channel(false);
        tokio::spawn(async move {
            let (s, _) = l.accept().await.unwrap();
            serve_with(s, peer(), shared(), closed, idle).await;
        });
        let tcp = tokio::net::TcpStream::connect(a).await.unwrap();
        let (mut tx, conn) =
            hyper::client::conn::http2::handshake(TokioExecutor::new(), TokioIo::new(tcp))
                .await
                .unwrap();
        let conn = tokio::spawn(conn);
        let cred = base64::engine::general_purpose::STANDARD
            .encode(format!("{0}:{0}", crate::tests_transport::U1));
        let mut open = async || {
            let req = Request::builder()
                .method(Method::CONNECT)
                .uri(echo.to_string())
                .header("padding", "!!!!!!!!!!!!!!!!")
                .header(header::PROXY_AUTHORIZATION, format!("Basic {cred}"))
                .body(http_body_util::Empty::<bytes::Bytes>::new())
                .unwrap();
            let resp = tx.send_request(req).await.unwrap();
            assert_eq!(resp.status(), StatusCode::OK);
            Padded::new(TokioIo::new(hyper::upgrade::on(resp).await.unwrap()))
        };
        let mut t1 = open().await;
        let ping = async |s: &mut Padded<TokioIo<hyper::upgrade::Upgraded>>| {
            s.write_all(b"ping").await.unwrap();
            s.flush().await.unwrap();
            let mut got = [0u8; 4];
            s.read_exact(&mut got).await.unwrap();
            assert_eq!(&got, b"ping");
        };
        ping(&mut t1).await;
        tokio::time::sleep(idle * 3).await;
        ping(&mut t1).await;
        // 没被 GOAWAY：同一连接还能开新隧道
        let mut t2 = open().await;
        ping(&mut t2).await;
        assert!(!conn.is_finished());
        drop((t1, t2));
        tokio::time::timeout(Duration::from_secs(3), conn)
            .await
            .expect("隧道都结束后连接该被回收")
            .unwrap()
            .unwrap();
        // 客户端一直留着发请求的句柄：连接是服务端回收的，不是客户端主动关
        drop(tx);
    }

    #[tokio::test]
    async fn padded_roundtrip() {
        let (a, b) = tokio::io::duplex(1 << 20);
        let (mut a, mut b) = (Padded::new(a), Padded::new(b));
        use tokio::io::{AsyncReadExt, AsyncWriteExt};
        // 前 8 次带填充，第 9 次起裸流；对端按同样规则解
        let msgs: Vec<Vec<u8>> = (0..12u8).map(|i| vec![i; 100 + usize::from(i)]).collect();
        for m in &msgs {
            a.write_all(m).await.unwrap();
        }
        a.flush().await.unwrap();
        for m in &msgs {
            let mut got = vec![0u8; m.len()];
            b.read_exact(&mut got).await.unwrap();
            assert_eq!(&got, m);
        }
    }
}
