//! HTTP 承载的传输：ws、httpupgrade、grpc（gun），同 Go 版 `native_transport_server.go`、
//! `websocket_netconn.go`、`httpupgrade_netconn.go` 与 `transport/httpstream/grpc.go`。
//!
//! 安全层（裸 TCP、普通 TLS、REALITY）握完之后，在这条流上起一个 HTTP 服务（HTTP/1.1，
//! 明文与 REALITY 下另认 HTTP/2 前言、TLS 按 ALPN 走 h2）；路径、Host 对得上的请求升级或开流，
//! 得到的字节流交给协议层（`OnConn`）。对不上的请求回同 Go 标准库的 404。
//!
//! - ws：每次写是一条二进制消息，读按顺序消费二进制消息，文本帧直接报错（不悄悄改协议字节）。
//! - httpupgrade：回 101 后就是裸流。
//! - h2：对 path 发一个 HTTP/2 请求（方法不限），请求体是上行、响应体是下行，字节原样进出；
//!   HTTP/1.1 的请求一律 404（TLS 下同时宣告 http/1.1，像普通网站）。
//! - grpc：每条 gRPC 消息是 gun 的 Hunk / MultiHunk（`0x0a + varint 长度 + 数据` 若干），
//!   认 identity 与 gzip 两种 grpc-encoding；单条消息上限 16MB；流结束时带 `grpc-status: 0` 尾部。
//! - xhttp：见 [`xhttp`] 模块；xhttp-h3 是同一套处理跑在 HTTP/3（QUIC，UDP 端口）上，见 [`h3`]。

use std::convert::Infallible;
use std::io;
use std::pin::Pin;
use std::sync::Arc;
use std::task::{Context, Poll, ready};
use std::time::Duration;

use bytes::{Bytes, BytesMut};
use futures_channel::mpsc;
use futures_util::{Sink, StreamExt as _};
use http::header::{self, HeaderMap, HeaderValue};
use http::{Method, Request, Response, StatusCode};
use http_body_util::BodyExt;
use hyper::body::{Frame, Incoming};
use hyper_util::rt::{TokioExecutor, TokioIo, TokioTimer};
use tokio::io::{AsyncRead, AsyncWrite, ReadBuf};
use tokio_tungstenite::WebSocketStream;
use tokio_tungstenite::tungstenite::protocol::Role;
use tokio_tungstenite::tungstenite::{self, Message};

use crate::fallback_h2::{Body, BoxError, empty, full, not_found};

mod grpc;
pub(crate) mod h3;
pub(crate) mod idle;
pub(crate) mod mkcp;
mod xhttp;

use grpc::GrpcIo;
#[cfg(test)]
pub(crate) use grpc::{decode_gun, encode_gun};

type Raw = serde_json::Map<String, serde_json::Value>;

/// 请求头读取上限，同 Go 版 `inboundHandshakeTimeout`。
const HEADER_TIMEOUT: Duration = Duration::from_secs(10);
/// 请求头大小上限，同 Go 版 `64<<10`。
const MAX_HEADER_BYTES: usize = 64 << 10;

/// 入站的传输方式。
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) enum Network {
    Tcp,
    Ws {
        path: String,
        host: String,
    },
    HttpUpgrade {
        path: String,
        host: String,
    },
    /// `hosts` 里任一匹配即可（含空串表示不检查）；REALITY 下另加 server_names（同 Go 版）。
    Grpc {
        path: String,
        hosts: Vec<String>,
    },
    /// `hosts` 为空表示不检查 :authority；REALITY 下配了 host 时另加 server_names（同 Go 版）。
    H2 {
        path: String,
        hosts: Vec<String>,
    },
    /// xhttp：配置 + 本入站共用的会话中转。
    Xhttp(Arc<xhttp::Xhttp>),
    /// xhttp-h3：同 xhttp，但听 UDP 跑 HTTP/3。
    XhttpH3(Arc<xhttp::Xhttp>),
    /// mKCP：UDP 上的可靠流，连接之上与 tcp 相同（直接读 VLESS 头）。
    Mkcp(Arc<mkcp::Config>),
}

impl Network {
    /// 流上直接跑协议头（tcp 与 mKCP），不经 HTTP 承载。
    pub(crate) fn is_tcp(&self) -> bool {
        matches!(self, Self::Tcp | Self::Mkcp(_))
    }

    pub(crate) fn is_grpc(&self) -> bool {
        matches!(self, Self::Grpc { .. })
    }
}

/// JSON 整数或整数串（同 Go 版 `base.RawInt`）。
pub(crate) fn raw_int(v: &serde_json::Value) -> Option<i64> {
    match v {
        serde_json::Value::Number(n) => n.as_i64().or_else(|| {
            n.as_f64()
                .filter(|f| f.fract() == 0.0 && f.abs() < 1e15)
                .map(|f| f as i64)
        }),
        serde_json::Value::String(s) => s.trim().parse().ok(),
        _ => None,
    }
}

fn raw_str(raw: &Raw, k: &str) -> String {
    raw.get(k)
        .and_then(serde_json::Value::as_str)
        .unwrap_or_default()
        .trim()
        .to_owned()
}

/// 按 Go 版键名解析 `network` 与传输块；`allowed` 是该协议认的传输（小写）。
pub(crate) fn parse(raw: &Raw, protocol: &str, allowed: &[&str]) -> Result<Network, String> {
    let mut network = raw_str(raw, "network").to_ascii_lowercase();
    if mkcp::is_network(&network) {
        network = "mkcp".into();
    }
    if !network.is_empty() && network != "tcp" && !allowed.contains(&network.as_str()) {
        return Err(format!(
            "Rust 版 pdnd 的 {protocol} 暂不支持 {network} 传输"
        ));
    }
    match network.as_str() {
        "mkcp" => Ok(Network::Mkcp(Arc::new(mkcp::parse(raw)?))),
        "ws" | "httpupgrade" => {
            let mut path = raw_str(raw, "ws_path");
            if path.is_empty() {
                path = raw_str(raw, "path");
            }
            if path.is_empty() {
                path = "/".into();
            }
            if !path.starts_with('/') || path.contains(['\r', '\n']) {
                return Err(
                    "websocket path must begin with / and contain no control characters".into(),
                );
            }
            let mut host = raw_str(raw, "host");
            if host.is_empty() {
                host = raw_str(raw, "server_name");
            }
            if host.contains(['\r', '\n']) {
                return Err("websocket host contains control characters".into());
            }
            Ok(if network == "ws" {
                Network::Ws { path, host }
            } else {
                Network::HttpUpgrade { path, host }
            })
        }
        "grpc" => {
            let mut path = raw_str(raw, "grpc_path");
            if path.is_empty() {
                let mut service = raw_str(raw, "grpc_service_name");
                if service.is_empty() {
                    service = "GunService".into();
                }
                path = format!("/{}/Tun", service.trim_matches('/'));
            }
            if !path.starts_with('/') || path.contains(['\r', '\n']) || path.len() > 512 {
                return Err("grpc path is invalid".into());
            }
            let host = raw_str(raw, "host");
            if host.contains(['\r', '\n']) {
                return Err("grpc host contains control characters".into());
            }
            Ok(Network::Grpc {
                path,
                hosts: vec![host],
            })
        }
        "h2" => {
            // 同 Go 版 ParseH2Transport：path 缺省 "/"；host 可逗号分隔多个，不退回 server_name
            let mut path = raw_str(raw, "path");
            if path.is_empty() {
                path = "/".into();
            }
            if !path.starts_with('/') || path.contains(['\r', '\n']) || path.len() > 512 {
                return Err(
                    "h2 path must begin with / , contain no control characters and be at most 512 bytes"
                        .into(),
                );
            }
            let mut hosts = Vec::new();
            for h in raw_str(raw, "host").split(',') {
                let h = h.trim();
                if h.is_empty() {
                    continue;
                }
                if h.contains(['\r', '\n']) {
                    return Err("h2 host contains control characters".into());
                }
                hosts.push(h.to_owned());
            }
            if hosts.len() > 16 {
                return Err("h2 host list is limited to 16 names".into());
            }
            Ok(Network::H2 { path, hosts })
        }
        "xhttp" => Ok(Network::Xhttp(Arc::new(xhttp::Xhttp::parse(raw)?))),
        "xhttp-h3" => Ok(Network::XhttpH3(Arc::new(xhttp::Xhttp::parse(raw)?))),
        _ => Ok(Network::Tcp),
    }
}

/// 交给协议层的字节流。
pub(crate) trait Duplex: AsyncRead + AsyncWrite + Unpin + Send {}
impl<T: AsyncRead + AsyncWrite + Unpin + Send> Duplex for T {}
pub(crate) type Stream = Box<dyn Duplex>;
/// 请求体：hyper 的 Incoming 或 HTTP/3 请求流（xhttp 两者共用一套处理）。
pub(crate) trait InBody:
    hyper::body::Body<Data = Bytes, Error: Into<BoxError> + Send> + Send + Unpin + 'static
{
}
impl<B> InBody for B where
    B: hyper::body::Body<Data = Bytes, Error: Into<BoxError> + Send> + Send + Unpin + 'static
{
}
/// 协议层认证通过时调用（xhttp 用它把会话移出未认证名额与字节预算）。
pub(crate) type AuthHook = Box<dyn FnOnce() + Send>;
/// 每拿到一条传输流调用一次；由它自己 spawn 协议会话。
pub(crate) type OnConn = Arc<dyn Fn(Stream, Option<AuthHook>) + Send + Sync>;

/// 在一条已过安全层的连接上跑 HTTP 承载，直到连接结束（h2 下所有流结束）。
pub(crate) async fn serve<S>(io: S, net: Arc<Network>, on: OnConn)
where
    S: AsyncRead + AsyncWrite + Unpin + Send + 'static,
{
    // xhttp 的请求头上限可配（server_max_header_bytes），其余传输同 Go 版 64KiB
    let max_header = match &*net {
        Network::Xhttp(x) => x.cfg.max_header_bytes,
        _ => MAX_HEADER_BYTES,
    };
    let idle = Arc::new(idle::Idle::default());
    let svc = {
        let idle = idle.clone();
        hyper::service::service_fn(move |req| {
            let (net, on) = (net.clone(), on.clone());
            // 在途计数：从收到请求到响应体发完（长流期间不算空闲）
            let guard = idle::Idle::enter(&idle);
            async move {
                let r = match &*net {
                    Network::Xhttp(x) => x.clone().handle(req, &on).await,
                    n => route(req, n, &on),
                };
                Ok::<_, Infallible>(r.map(|b| idle::TrackedBody::new(b, guard).boxed()))
            }
        })
    };
    let mut b = hyper_util::server::conn::auto::Builder::new(TokioExecutor::new());
    b.http1()
        .timer(TokioTimer::new())
        .header_read_timeout(HEADER_TIMEOUT)
        .max_buf_size(max_header.max(8192));
    b.http2().max_header_list_size(max_header as u32);
    let conn = b.serve_connection_with_upgrades(TokioIo::new(io), svc);
    tokio::pin!(conn);
    // 同 Go 版 IdleTimeout：没有在途请求满 75 秒就优雅关闭（h2 发 GOAWAY）；升级后的会话不受影响
    let r = tokio::select! {
        r = conn.as_mut() => r,
        () = idle.wait_idle(idle::IDLE_TIMEOUT) => {
            conn.as_mut().graceful_shutdown();
            conn.await
        }
    };
    if let Err(e) = r {
        tracing::debug!(err = %e, "传输 HTTP 连接结束");
    }
}

fn route(req: Request<Incoming>, net: &Network, on: &OnConn) -> Response<Body> {
    match net {
        Network::Tcp | Network::Mkcp(_) | Network::Xhttp(_) | Network::XhttpH3(_) => not_found(),
        Network::Ws { path, host } => {
            if req.uri().path() != path || !host_matches(request_host(&req), host) {
                return not_found();
            }
            ws_upgrade(req, on.clone())
        }
        Network::HttpUpgrade { path, host } => {
            let ok = req.method() == Method::GET
                && req.uri().path() == path
                && host_matches(request_host(&req), host)
                && header_is(&req, header::UPGRADE, "websocket")
                && header_has_token(&req, header::CONNECTION, "upgrade");
            if !ok {
                return not_found();
            }
            let on = on.clone();
            tokio::spawn(async move {
                if let Ok(up) = hyper::upgrade::on(req).await {
                    on(Box::new(TokioIo::new(up)), None);
                }
            });
            let mut r = Response::new(empty());
            *r.status_mut() = StatusCode::SWITCHING_PROTOCOLS;
            let h = r.headers_mut();
            h.insert(header::UPGRADE, HeaderValue::from_static("websocket"));
            h.insert(header::CONNECTION, HeaderValue::from_static("Upgrade"));
            r
        }
        Network::Grpc { path, hosts } => {
            let ct = req
                .headers()
                .get(header::CONTENT_TYPE)
                .and_then(|v| v.to_str().ok())
                .unwrap_or_default()
                .to_ascii_lowercase();
            let host = request_host(&req);
            let host_ok = hosts.is_empty() || hosts.iter().any(|w| host_matches(host, w));
            if req.method() != Method::POST
                || req.uri().path() != path
                || !host_ok
                || !ct.starts_with("application/grpc")
            {
                return not_found();
            }
            let enc = req
                .headers()
                .get("grpc-encoding")
                .and_then(|v| v.to_str().ok())
                .unwrap_or_default()
                .trim()
                .to_ascii_lowercase();
            if !matches!(enc.as_str(), "" | "identity" | "gzip") {
                let mut r = Response::new(full(Bytes::from_static(b"unsupported grpc encoding\n")));
                *r.status_mut() = StatusCode::UNSUPPORTED_MEDIA_TYPE;
                return r;
            }
            let (tx, rx) = mpsc::channel(8);
            on(
                Box::new(GrpcIo {
                    body: req.into_body(),
                    raw: BytesMut::new(),
                    pending: Bytes::new(),
                    gzip: enc == "gzip",
                    eof: false,
                    tx,
                }),
                None,
            );
            let mut r = Response::new(
                OutBody {
                    rx,
                    done: false,
                    grpc: true,
                }
                .boxed(),
            );
            r.headers_mut().insert(
                header::CONTENT_TYPE,
                HeaderValue::from_static("application/grpc"),
            );
            r
        }
        Network::H2 { path, hosts } => {
            let host = request_host(&req);
            if req.version() < http::Version::HTTP_2
                || req.uri().path() != path
                || !(hosts.is_empty() || hosts.iter().any(|w| host_matches(host, w)))
            {
                return not_found();
            }
            let (tx, rx) = mpsc::channel(8);
            on(
                Box::new(H2Io {
                    body: req.into_body(),
                    pending: Bytes::new(),
                    tx,
                }),
                None,
            );
            // 响应头随即发出：客户端见到响应头才开始读下行
            Response::new(
                OutBody {
                    rx,
                    done: false,
                    grpc: false,
                }
                .boxed(),
            )
        }
    }
}

/// WebSocket 握手（RFC 6455）：校验通过回 101 并在升级后交出消息流。
fn ws_upgrade(req: Request<Incoming>, on: OnConn) -> Response<Body> {
    let key = req
        .headers()
        .get(header::SEC_WEBSOCKET_KEY)
        .map(|k| tungstenite::handshake::derive_accept_key(k.as_bytes()));
    let valid = req.method() == Method::GET
        && header_is(&req, header::UPGRADE, "websocket")
        && header_has_token(&req, header::CONNECTION, "upgrade")
        && header_is(&req, header::SEC_WEBSOCKET_VERSION, "13");
    let Some(accept) = key.filter(|_| valid) else {
        // 同 gorilla/websocket：不是 WebSocket 握手回 400
        let mut r = Response::new(full(Bytes::from_static(b"Bad Request\n")));
        *r.status_mut() = StatusCode::BAD_REQUEST;
        return r;
    };
    tokio::spawn(async move {
        if let Ok(up) = hyper::upgrade::on(req).await {
            let ws = WebSocketStream::from_raw_socket(TokioIo::new(up), Role::Server, None).await;
            on(
                Box::new(WsIo {
                    ws,
                    pending: Bytes::new(),
                }),
                None,
            );
        }
    });
    let mut r = Response::new(empty());
    *r.status_mut() = StatusCode::SWITCHING_PROTOCOLS;
    let h = r.headers_mut();
    h.insert(header::UPGRADE, HeaderValue::from_static("websocket"));
    h.insert(header::CONNECTION, HeaderValue::from_static("Upgrade"));
    if let Ok(v) = HeaderValue::from_str(&accept) {
        h.insert(header::SEC_WEBSOCKET_ACCEPT, v);
    }
    r
}

/// HTTP/2 取 :authority，HTTP/1.1 取 Host 头。
fn request_host<B>(req: &Request<B>) -> &str {
    req.uri()
        .authority()
        .map(http::uri::Authority::as_str)
        .or_else(|| {
            req.headers()
                .get(header::HOST)
                .and_then(|v| v.to_str().ok())
        })
        .unwrap_or_default()
}

/// 同 Go 版 `base.RequestHostMatches`：去端口与方括号后不分大小写比较；want 为空不检查。
fn host_matches(got: &str, want: &str) -> bool {
    let want = normalize_host(want);
    want.is_empty() || normalize_host(got).eq_ignore_ascii_case(want)
}

fn normalize_host(v: &str) -> &str {
    let v = v.trim();
    if let Some(rest) = v.strip_prefix('[') {
        // [v6] 或 [v6]:port
        if let Some((h, tail)) = rest.split_once(']') {
            if tail.is_empty() || tail.strip_prefix(':').is_some_and(is_port) {
                return h;
            }
        }
        return v;
    }
    match v.rsplit_once(':') {
        Some((h, p)) if !h.contains(':') && is_port(p) => h,
        _ => v,
    }
}

fn is_port(p: &str) -> bool {
    !p.is_empty() && p.bytes().all(|b| b.is_ascii_digit())
}

fn header_is<B>(req: &Request<B>, name: header::HeaderName, want: &str) -> bool {
    req.headers()
        .get(name)
        .and_then(|v| v.to_str().ok())
        .is_some_and(|v| v.trim().eq_ignore_ascii_case(want))
}

fn header_has_token<B>(req: &Request<B>, name: header::HeaderName, want: &str) -> bool {
    req.headers().get_all(name).iter().any(|v| {
        v.to_str()
            .is_ok_and(|v| v.split(',').any(|t| t.trim().eq_ignore_ascii_case(want)))
    })
}

/// WebSocket 消息流 → 字节流。
struct WsIo<S> {
    ws: WebSocketStream<S>,
    pending: Bytes,
}

fn ws_err(e: tungstenite::Error) -> io::Error {
    match e {
        tungstenite::Error::Io(e) => e,
        e => io::Error::other(e),
    }
}

impl<S: AsyncRead + AsyncWrite + Unpin> AsyncRead for WsIo<S> {
    fn poll_read(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        loop {
            if !self.pending.is_empty() {
                let n = self.pending.len().min(buf.remaining());
                buf.put_slice(&self.pending.split_to(n));
                return Poll::Ready(Ok(()));
            }
            match ready!(self.ws.poll_next_unpin(cx)) {
                None
                | Some(Ok(Message::Close(_)))
                | Some(Err(
                    tungstenite::Error::ConnectionClosed | tungstenite::Error::AlreadyClosed,
                )) => return Poll::Ready(Ok(())),
                Some(Err(e)) => return Poll::Ready(Err(ws_err(e))),
                Some(Ok(Message::Binary(b))) => self.pending = b,
                Some(Ok(Message::Text(_))) => {
                    return Poll::Ready(Err(io::Error::new(
                        io::ErrorKind::InvalidData,
                        "websocket text frames are not allowed",
                    )));
                }
                // Ping 由 tungstenite 自动回 Pong
                Some(Ok(_)) => {}
            }
        }
    }
}

impl<S: AsyncRead + AsyncWrite + Unpin> AsyncWrite for WsIo<S> {
    fn poll_write(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &[u8],
    ) -> Poll<io::Result<usize>> {
        ready!(Pin::new(&mut self.ws).poll_ready(cx)).map_err(ws_err)?;
        Pin::new(&mut self.ws)
            .start_send(Message::Binary(Bytes::copy_from_slice(buf)))
            .map_err(ws_err)?;
        Poll::Ready(Ok(buf.len()))
    }

    fn poll_flush(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        Pin::new(&mut self.ws).poll_flush(cx).map_err(ws_err)
    }

    fn poll_shutdown(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        match ready!(Pin::new(&mut self.ws).poll_close(cx)) {
            Ok(())
            | Err(tungstenite::Error::ConnectionClosed | tungstenite::Error::AlreadyClosed) => {
                Poll::Ready(Ok(()))
            }
            Err(e) => Poll::Ready(Err(ws_err(e))),
        }
    }
}

/// h2 流 → 字节流：请求体是上行，写进响应体是下行，都不分帧。
struct H2Io<B = Incoming> {
    body: B,
    pending: Bytes,
    tx: mpsc::Sender<Bytes>,
}

impl<B: InBody> AsyncRead for H2Io<B> {
    fn poll_read(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        loop {
            if !self.pending.is_empty() {
                let n = self.pending.len().min(buf.remaining());
                buf.put_slice(&self.pending.split_to(n));
                return Poll::Ready(Ok(()));
            }
            match ready!(Pin::new(&mut self.body).poll_frame(cx)) {
                None => return Poll::Ready(Ok(())),
                Some(Err(e)) => return Poll::Ready(Err(io::Error::other(e))),
                Some(Ok(f)) => {
                    if let Ok(d) = f.into_data() {
                        self.pending = d;
                    }
                }
            }
        }
    }
}

impl<B: InBody> AsyncWrite for H2Io<B> {
    fn poll_write(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &[u8],
    ) -> Poll<io::Result<usize>> {
        ready!(self.tx.poll_ready(cx)).map_err(|_| io::Error::from(io::ErrorKind::BrokenPipe))?;
        self.tx
            .start_send(Bytes::copy_from_slice(buf))
            .map_err(|_| io::Error::from(io::ErrorKind::BrokenPipe))?;
        Poll::Ready(Ok(buf.len()))
    }

    fn poll_flush(self: Pin<&mut Self>, _: &mut Context<'_>) -> Poll<io::Result<()>> {
        Poll::Ready(Ok(()))
    }

    fn poll_shutdown(mut self: Pin<&mut Self>, _: &mut Context<'_>) -> Poll<io::Result<()>> {
        self.tx.close_channel();
        Poll::Ready(Ok(()))
    }
}

/// 下行响应体：会话写的数据；gRPC 结束时带 `grpc-status: 0` 尾部，h2 直接结束。
struct OutBody {
    rx: mpsc::Receiver<Bytes>,
    done: bool,
    grpc: bool,
}

impl hyper::body::Body for OutBody {
    type Data = Bytes;
    type Error = BoxError;

    fn poll_frame(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
    ) -> Poll<Option<Result<Frame<Bytes>, BoxError>>> {
        if self.done {
            return Poll::Ready(None);
        }
        match ready!(self.rx.poll_next_unpin(cx)) {
            Some(b) => Poll::Ready(Some(Ok(Frame::data(b)))),
            None if !self.grpc => {
                self.done = true;
                Poll::Ready(None)
            }
            None => {
                self.done = true;
                let mut h = HeaderMap::new();
                h.insert("grpc-status", HeaderValue::from_static("0"));
                Poll::Ready(Some(Ok(Frame::trailers(h))))
            }
        }
    }

    fn is_end_stream(&self) -> bool {
        self.done
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn raw(v: serde_json::Value) -> Raw {
        v.as_object().cloned().unwrap()
    }

    #[test]
    fn parse_keys() {
        let all = ["ws", "httpupgrade", "grpc"];
        assert_eq!(
            parse(&raw(serde_json::json!({})), "vless", &all).unwrap(),
            Network::Tcp
        );
        assert_eq!(
            parse(
                &raw(serde_json::json!({"network":"ws","path":"/a","server_name":"x.test"})),
                "vless",
                &all
            )
            .unwrap(),
            Network::Ws {
                path: "/a".into(),
                host: "x.test".into()
            }
        );
        assert_eq!(
            parse(
                &raw(serde_json::json!({"network":"ws","ws_path":"/b","path":"/a","host":"h"})),
                "vless",
                &all
            )
            .unwrap(),
            Network::Ws {
                path: "/b".into(),
                host: "h".into()
            }
        );
        assert_eq!(
            parse(
                &raw(serde_json::json!({"network":"httpupgrade"})),
                "vless",
                &all
            )
            .unwrap(),
            Network::HttpUpgrade {
                path: "/".into(),
                host: String::new()
            }
        );
        assert_eq!(
            parse(&raw(serde_json::json!({"network":"grpc"})), "vless", &all).unwrap(),
            Network::Grpc {
                path: "/GunService/Tun".into(),
                hosts: vec![String::new()]
            }
        );
        assert_eq!(
            parse(
                &raw(serde_json::json!({"network":"grpc","grpc_service_name":"/svc/"})),
                "vless",
                &all
            )
            .unwrap(),
            Network::Grpc {
                path: "/svc/Tun".into(),
                hosts: vec![String::new()]
            }
        );
        assert!(
            parse(
                &raw(serde_json::json!({"network":"ws","path":"a"})),
                "vless",
                &all
            )
            .is_err()
        );
        assert!(parse(&raw(serde_json::json!({"network":"xhttp"})), "vless", &all).is_err());
        let h2 = ["h2"];
        assert_eq!(
            parse(
                &raw(serde_json::json!({"network":"h2","server_name":"s"})),
                "vless",
                &h2
            )
            .unwrap(),
            Network::H2 {
                path: "/".into(),
                hosts: vec![]
            }
        );
        assert_eq!(
            parse(
                &raw(serde_json::json!({"network":"H2","path":"/t","host":"a.test, b.test,"})),
                "vless",
                &h2
            )
            .unwrap(),
            Network::H2 {
                path: "/t".into(),
                hosts: vec!["a.test".into(), "b.test".into()]
            }
        );
        assert!(
            parse(
                &raw(serde_json::json!({"network":"h2","path":"x"})),
                "vless",
                &h2
            )
            .is_err()
        );
    }

    #[test]
    fn host_match() {
        assert!(host_matches("anything", ""));
        assert!(host_matches("X.test:443", "x.test"));
        assert!(host_matches("[::1]:80", "::1"));
        assert!(!host_matches("y.test", "x.test"));
    }

    #[test]
    fn gun_roundtrip() {
        let data = vec![7u8; 300];
        let m = encode_gun(&data);
        assert_eq!(m[0], 0);
        assert_eq!(decode_gun(m.slice(5..)).unwrap(), Bytes::from(data.clone()));
        // MultiHunk：两段拼起来
        let mut multi = encode_gun(b"ab").slice(5..).to_vec();
        multi.extend_from_slice(&encode_gun(b"cd").slice(5..));
        assert_eq!(
            decode_gun(Bytes::from(multi)).unwrap(),
            Bytes::from_static(b"abcd")
        );
        assert!(decode_gun(Bytes::from_static(b"\x12\x01a")).is_err());
        assert!(decode_gun(Bytes::from_static(b"\x0a\x05a")).is_err());
    }
}
