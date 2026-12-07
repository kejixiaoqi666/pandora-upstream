//! xhttp-h3：在 QUIC 上跑 HTTP/3，每个请求交给与 TCP 承载相同的 xhttp 处理，同 Go 版 `xhttp.Server.ServeH3`。
//!
//! - 端点参数同 quic-go 缺省（Go 版 http3.Server 未改）：空闲 30 秒断开、每连接最多 100 条并发双向流。
//! - 证书在每个新连接握手时取入站当前那一代的配置（`Incoming::accept_with`），换证书不必重绑端口。
//! - REALITY 下 Go 版用自研 REALITY-QUIC 握手，Rust 版暂不支持，在配置校验时明确报错。

use std::io;
use std::pin::Pin;
use std::sync::Arc;
use std::task::{Context, Poll, ready};
use std::time::Duration;

use bytes::{Buf, Bytes};
use http::Request;
use http_body_util::BodyExt as _;
use hyper::body::{Frame, SizeHint};
use pdnd_reality::rustls::ServerConfig as TlsConfig;

use super::{OnConn, xhttp::Xhttp};

/// 同 quic-go 缺省 MaxIdleTimeout。
const IDLE_TIMEOUT: Duration = Duration::from_secs(30);
/// 同 quic-go 缺省 MaxIncomingStreams。
const MAX_STREAMS: u32 = 100;

type ReqStream = h3::server::RequestStream<h3_quinn::RecvStream, Bytes>;
type RespStream = h3::server::RequestStream<h3_quinn::SendStream<Bytes>, Bytes>;

/// rustls 配置 → quinn 服务端配置（TLS 1.3、ALPN h3 由调用方给好）。
pub(crate) fn server_config(tls: TlsConfig) -> Result<Arc<quinn::ServerConfig>, String> {
    let crypto = quinn::crypto::rustls::QuicServerConfig::try_from(tls)
        .map_err(|e| format!("xhttp-h3 QUIC TLS 配置: {e}"))?;
    let mut c = quinn::ServerConfig::with_crypto(Arc::new(crypto));
    let mut t = quinn::TransportConfig::default();
    t.max_idle_timeout(Some(
        quinn::IdleTimeout::try_from(IDLE_TIMEOUT).expect("30 秒在 QUIC 空闲上限内"),
    ))
    .max_concurrent_bidi_streams(MAX_STREAMS.into())
    // 客户端开的单向流只用于 HTTP/3 控制流与 QPACK
    .max_concurrent_uni_streams(8u32.into());
    c.transport_config(Arc::new(t));
    Ok(Arc::new(c))
}

/// 在已绑好的 UDP 上起 QUIC 端点（须在 tokio 运行时内调用）。
pub(crate) fn endpoint(
    udp: std::net::UdpSocket,
    initial: Arc<quinn::ServerConfig>,
) -> io::Result<quinn::Endpoint> {
    quinn::Endpoint::new(
        quinn::EndpointConfig::default(),
        Some((*initial).clone()),
        udp,
        Arc::new(quinn::TokioRuntime),
    )
}

/// 一条 QUIC 连接上的 HTTP/3：每个请求流各跑一次 xhttp 处理，直到连接结束。
pub(crate) async fn serve_conn(conn: quinn::Connection, x: Arc<Xhttp>, on: OnConn) {
    let built = h3::server::builder()
        .max_field_section_size(x.cfg.max_header_bytes as u64)
        .build::<_, Bytes>(h3_quinn::Connection::new(conn))
        .await;
    let mut h = match built {
        Ok(h) => h,
        Err(e) => return tracing::debug!(err = %e, "HTTP/3 连接建立失败"),
    };
    loop {
        match h.accept().await {
            Ok(Some(resolver)) => {
                let (x, on) = (x.clone(), on.clone());
                tokio::spawn(async move {
                    match resolver.resolve_request().await {
                        Ok((req, stream)) => request(req, stream, x, on).await,
                        Err(e) => tracing::debug!(err = %e, "HTTP/3 请求头读取失败"),
                    }
                });
            }
            Ok(None) => return,
            Err(e) => return tracing::debug!(err = %e, "HTTP/3 连接结束"),
        }
    }
}

/// 一个请求：请求体适配成 [`H3Body`] 交给 xhttp，响应头与响应体写回请求流。
async fn request(
    req: Request<()>,
    stream: h3::server::RequestStream<h3_quinn::BidiStream<Bytes>, Bytes>,
    x: Arc<Xhttp>,
    on: OnConn,
) {
    let (mut send, recv) = stream.split();
    let hint = req
        .headers()
        .get(http::header::CONTENT_LENGTH)
        .and_then(|v| v.to_str().ok())
        .and_then(|v| v.trim().parse::<u64>().ok())
        .map_or_else(SizeHint::default, SizeHint::with_exact);
    let resp = x.handle(req.map(|()| H3Body { recv, hint }), &on).await;
    let (parts, mut body) = resp.into_parts();
    if send
        .send_response(http::Response::from_parts(parts, ()))
        .await
        .is_err()
    {
        return;
    }
    if let Err(code) = pump(&mut send, &mut body).await {
        send.stop_stream(code);
        return;
    }
    let _ = send.finish().await;
}

/// 响应体逐块写出；对端停读或响应体出错时返回要用的流错误码。
async fn pump(send: &mut RespStream, body: &mut super::Body) -> Result<(), h3::error::Code> {
    while let Some(f) = body.frame().await {
        let Ok(f) = f else {
            return Err(h3::error::Code::H3_INTERNAL_ERROR);
        };
        if let Ok(d) = f.into_data()
            && !d.is_empty()
            && send.send_data(d).await.is_err()
        {
            return Err(h3::error::Code::H3_REQUEST_CANCELLED);
        }
    }
    Ok(())
}

/// HTTP/3 请求体（只取 DATA，trailers 不用）。
pub(crate) struct H3Body {
    recv: ReqStream,
    hint: SizeHint,
}

impl hyper::body::Body for H3Body {
    type Data = Bytes;
    type Error = io::Error;

    fn poll_frame(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
    ) -> Poll<Option<Result<Frame<Bytes>, io::Error>>> {
        Poll::Ready(match ready!(self.recv.poll_recv_data(cx)) {
            Ok(Some(mut b)) => Some(Ok(Frame::data(b.copy_to_bytes(b.remaining())))),
            Ok(None) => None,
            Err(e) => Some(Err(io::Error::other(e.to_string()))),
        })
    }

    fn size_hint(&self) -> SizeHint {
        self.hint
    }
}
