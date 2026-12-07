//! fraw 信令的 HTTP 层（TLS 之后的 HTTP/1.1），同 Go `frawwire.SignalHandler` / `PresharedHandler` 与 `kernel/fraw.go` 的挂载：
//!
//! - `POST /challenge`、`POST /offer`：HTTPS 轮询；
//! - `GET /signal`：WebSocket（子协议 `pandora-fraw-signal/1`），同一挑战 / 完整 SDP 契约，15 秒内走完；
//! - `POST /preshared/{challenge,prepare,start,watch}`：预共享，挑战表与并发名额独立于前两种（同 Go 各自一份）。
//!
//! 任何失败一律 404（同 Go `http.NotFound`），响应都带 `Cache-Control: no-store`；JSON 响应同 Go `json.Encoder` 带结尾换行。
//! 会话怎么建交给 [`Host`]（宿主带着本连接的 socket 来源地址）。

use std::convert::Infallible;
use std::future::Future;
use std::sync::Arc;
use std::time::Duration;

use bytes::Bytes;
use futures_util::{SinkExt, StreamExt};
use http_body_util::{BodyExt, Limited};
use hyper::body::Incoming;
use hyper::header::{self, HeaderValue};
use hyper::{Method, Request, Response, StatusCode};
use hyper_util::rt::{TokioIo, TokioTimer};
use tokio::io::{AsyncRead, AsyncWrite};
use tokio::sync::{OwnedSemaphorePermit, watch};
use tokio_tungstenite::WebSocketStream;
use tokio_tungstenite::tungstenite::protocol::{Role, WebSocketConfig};
use tokio_tungstenite::tungstenite::{self, Message};

use super::preshared::{self, Request as PresharedRequest};
use super::signal::{self, Auth, Credential, Hello, MAX_BODY, MAX_SDP, Offer};
use crate::fallback_h2::{Body, empty, full, not_found};

/// 读写超时（同 Go `server.ReadTimeout/WriteTimeout`）。
const IO_TIMEOUT: Duration = Duration::from_secs(20);
/// 请求头上限（同 Go `newInboundHTTPServer(handler, 16<<10)`）。
const MAX_HEADER: usize = 16 << 10;
/// 建会话（answer）上限（同 Go `answerOffer` 的 15 秒）。
const ANSWER_TIMEOUT: Duration = Duration::from_secs(15);
/// WebSocket 整段交换上限。
const WS_TIMEOUT: Duration = Duration::from_secs(15);
pub(crate) const WS_PROTOCOL: &str = "pandora-fraw-signal/1";

/// 宿主：用户口令查询与会话建立。每条 TLS 连接一份（带 socket 来源）。
pub(crate) trait Host: Send + Sync + 'static {
    /// 用户当前凭据（UUID）；不存在、停用或入站已关为 None。
    fn password(&self, user: &str) -> Option<String>;
    /// 收 offer 回 answer SDP。
    fn accept(
        &self,
        user: String,
        sdp: String,
        cred: Credential,
    ) -> impl Future<Output = Option<String>> + Send;
    /// 预共享 prepare：回本端签好的描述。
    fn prepare(
        &self,
        user: String,
        session: String,
        cred: Credential,
    ) -> impl Future<Output = Option<String>> + Send;
    /// 预共享 start：收对端描述并开始握手。
    fn start(
        &self,
        user: String,
        session: String,
        description: String,
        cred: Credential,
    ) -> impl Future<Output = bool> + Send;
    /// 预共享 watch：会话是否已结束。
    fn watch(
        &self,
        user: String,
        session: String,
        cred: Credential,
    ) -> impl Future<Output = Option<bool>> + Send;
}

/// 一个入站的两份认证器（信令、预共享各一份，同 Go）。
#[derive(Default)]
pub(crate) struct Auths {
    pub(crate) signal: Auth,
    pub(crate) preshared: Auth,
}

/// 在一条已完成 TLS 的连接上跑 HTTP/1.1 信令服务；`closed` 置位即断开。
pub(crate) async fn serve<S, H>(
    s: S,
    auths: Arc<Auths>,
    host: Arc<H>,
    mut closed: watch::Receiver<bool>,
) where
    S: AsyncRead + AsyncWrite + Unpin + Send + 'static,
    H: Host,
{
    let svc = hyper::service::service_fn(move |req| {
        let (auths, host) = (auths.clone(), host.clone());
        async move { Ok::<_, Infallible>(no_store(route(req, auths, host).await)) }
    });
    let mut b = hyper::server::conn::http1::Builder::new();
    b.timer(TokioTimer::new())
        .header_read_timeout(IO_TIMEOUT)
        .max_buf_size(MAX_HEADER.max(8192))
        .keep_alive(true);
    let conn = b.serve_connection(TokioIo::new(s), svc).with_upgrades();
    tokio::select! {
        r = conn => if let Err(e) = r {
            tracing::debug!(err = %e, "fraw 信令连接结束");
        },
        _ = closed.wait_for(|c| *c) => {}
    }
}

fn no_store(mut r: Response<Body>) -> Response<Body> {
    r.headers_mut()
        .insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
    r
}

fn json(body: String) -> Response<Body> {
    let mut b = body.into_bytes();
    b.push(b'\n');
    let mut r = Response::new(full(Bytes::from(b)));
    r.headers_mut().insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("application/json"),
    );
    r
}

/// POST + 无查询串（含单独的 `?`）+ `Content-Type` 恰为 `application/json`。
fn plain_post(req: &Request<Incoming>) -> bool {
    req.method() == Method::POST
        && req.uri().query().is_none()
        && req
            .headers()
            .get(header::CONTENT_TYPE)
            .is_some_and(|v| v.as_bytes() == b"application/json")
}

/// 读完整请求体（≤ 128 KiB、20 秒内）。
async fn body(req: Request<Incoming>) -> Option<Bytes> {
    let collect = Limited::new(req.into_body(), MAX_BODY).collect();
    let c = tokio::time::timeout(IO_TIMEOUT, collect).await.ok()?.ok()?;
    Some(c.to_bytes())
}

async fn route<H: Host>(req: Request<Incoming>, auths: Arc<Auths>, host: Arc<H>) -> Response<Body> {
    let path = req.uri().path().to_owned();
    if path.starts_with("/preshared/") {
        return preshared_route(req, &path, &auths.preshared, host)
            .await
            .unwrap_or_else(not_found);
    }
    if req.method() == Method::GET && path == "/signal" {
        return websocket(req, auths, host).unwrap_or_else(not_found);
    }
    signal_route(req, &path, &auths.signal, host)
        .await
        .unwrap_or_else(not_found)
}

async fn signal_route<H: Host>(
    req: Request<Incoming>,
    path: &str,
    auth: &Auth,
    host: Arc<H>,
) -> Option<Response<Body>> {
    if !plain_post(&req) {
        return None;
    }
    let _permit = auth.enter()?;
    match path {
        "/challenge" => {
            let b = body(req).await?;
            let h: Hello = signal::decode(&b).filter(|h: &Hello| h.version == 1)?;
            let _ = h;
            Some(json(signal::challenge_json(&auth.issue()?)))
        }
        "/offer" => {
            let b = body(req).await?;
            let o: Offer = signal::decode(&b)?;
            Some(json(signal::answer_json(&answer(auth, &*host, o).await?)))
        }
        _ => None,
    }
}

/// 同 Go `answerOffer`：验证明 → 15 秒内建会话 → answer 非空且不超长。
async fn answer<H: Host>(auth: &Auth, host: &H, o: Offer) -> Option<String> {
    let cred = auth.verify_offer(&o, |u| host.password(u))?;
    let sdp = tokio::time::timeout(ANSWER_TIMEOUT, host.accept(o.user, o.sdp, cred))
        .await
        .ok()??;
    (!sdp.is_empty() && sdp.len() <= MAX_SDP).then_some(sdp)
}

fn header_has_token(req: &Request<Incoming>, name: header::HeaderName, token: &str) -> bool {
    req.headers().get_all(name).iter().any(|v| {
        v.to_str()
            .is_ok_and(|s| s.split(',').any(|t| t.trim().eq_ignore_ascii_case(token)))
    })
}

/// 同 coder/websocket 缺省：带 Origin 时其主机须与 Host 相同（大小写不敏感）。
fn origin_ok(req: &Request<Incoming>) -> bool {
    let Some(origin) = req.headers().get(header::ORIGIN) else {
        return true;
    };
    let host = req
        .headers()
        .get(header::HOST)
        .and_then(|h| h.to_str().ok());
    let origin_host = origin
        .to_str()
        .ok()
        .and_then(|o| o.parse::<hyper::Uri>().ok())
        .and_then(|u| u.authority().map(|a| a.as_str().to_owned()));
    matches!((host, origin_host), (Some(h), Some(o)) if h.eq_ignore_ascii_case(&o))
}

/// WebSocket 握手；校验不过为 None（回 404）。
fn websocket<H: Host>(
    req: Request<Incoming>,
    auths: Arc<Auths>,
    host: Arc<H>,
) -> Option<Response<Body>> {
    let offered = req
        .headers()
        .get_all(header::SEC_WEBSOCKET_PROTOCOL)
        .iter()
        .filter_map(|v| v.to_str().ok())
        .any(|v| v.split(',').any(|t| t.trim() == WS_PROTOCOL));
    let valid = offered
        && req.uri().query().is_none()
        && header_has_token(&req, header::UPGRADE, "websocket")
        && header_has_token(&req, header::CONNECTION, "upgrade")
        && req
            .headers()
            .get(header::SEC_WEBSOCKET_VERSION)
            .is_some_and(|v| v.as_bytes() == b"13")
        && origin_ok(&req);
    let key = req.headers().get(header::SEC_WEBSOCKET_KEY)?;
    if !valid {
        return None;
    }
    let accept = tungstenite::handshake::derive_accept_key(key.as_bytes());
    let permit = auths.signal.enter()?;
    tokio::spawn(async move {
        let Ok(up) = hyper::upgrade::on(req).await else {
            return;
        };
        let cfg = WebSocketConfig::default()
            .max_message_size(Some(MAX_BODY))
            .max_frame_size(Some(MAX_BODY));
        let ws = WebSocketStream::from_raw_socket(TokioIo::new(up), Role::Server, Some(cfg)).await;
        let _ =
            tokio::time::timeout(WS_TIMEOUT, ws_exchange(ws, &auths.signal, &*host, permit)).await;
    });
    let mut r = Response::new(empty());
    *r.status_mut() = StatusCode::SWITCHING_PROTOCOLS;
    let h = r.headers_mut();
    h.insert(header::UPGRADE, HeaderValue::from_static("websocket"));
    h.insert(header::CONNECTION, HeaderValue::from_static("Upgrade"));
    h.insert(
        header::SEC_WEBSOCKET_PROTOCOL,
        HeaderValue::from_static(WS_PROTOCOL),
    );
    h.insert(
        header::SEC_WEBSOCKET_ACCEPT,
        HeaderValue::from_str(&accept).ok()?,
    );
    Some(r)
}

/// 只收文本帧（同 Go `readSignalWebSocket`）。
async fn ws_read<S>(ws: &mut WebSocketStream<S>) -> Option<tungstenite::Utf8Bytes>
where
    S: AsyncRead + AsyncWrite + Unpin,
{
    match ws.next().await? {
        Ok(Message::Text(t)) if t.len() <= MAX_BODY => Some(t),
        _ => None,
    }
}

async fn ws_exchange<S, H>(
    mut ws: WebSocketStream<S>,
    auth: &Auth,
    host: &H,
    _permit: OwnedSemaphorePermit,
) where
    S: AsyncRead + AsyncWrite + Unpin,
    H: Host,
{
    let ok = async {
        let hello = ws_read(&mut ws).await?;
        signal::decode::<Hello>(hello.as_bytes()).filter(|h| h.version == 1)?;
        let token = auth.issue()?;
        ws.send(Message::text(signal::challenge_json(&token)))
            .await
            .ok()?;
        let offer = ws_read(&mut ws).await?;
        let o: Offer = signal::decode(offer.as_bytes())?;
        let sdp = answer(auth, host, o).await?;
        ws.send(Message::text(signal::answer_json(&sdp))).await.ok()
    }
    .await;
    if ok.is_none() {
        tracing::debug!("fraw websocket 信令被拒");
    }
    let _ = ws.close(None).await;
}

async fn preshared_route<H: Host>(
    req: Request<Incoming>,
    path: &str,
    auth: &Auth,
    host: Arc<H>,
) -> Option<Response<Body>> {
    if !plain_post(&req) {
        return None;
    }
    let _permit = auth.enter()?;
    let b = body(req).await?;
    if path == "/preshared/challenge" {
        signal::decode::<Hello>(&b).filter(|h| h.version == 1)?;
        return Some(json(signal::challenge_json(&auth.issue()?)));
    }
    let r: PresharedRequest = signal::decode(&b)?;
    if path.strip_prefix("/preshared/") != Some(r.action.as_str()) {
        return None;
    }
    // 先消费挑战（不管后面成不成都作废），再按当前口令验证明（同 Go `verify`）
    if !auth.take(&r.challenge) {
        return None;
    }
    let password = host.password(&r.user).filter(|p| !p.is_empty())?;
    if !r.verify(&password) {
        return None;
    }
    let cred = signal::credential(&password);
    let body = match r.action.as_str() {
        "prepare" => {
            let wire = host.prepare(r.user, r.session, cred).await?;
            preshared::response_json(Some(&wire), false)
        }
        "start" => {
            let desc = r.description.map(|d| d.get().to_owned())?;
            if !host.start(r.user, r.session, desc, cred).await {
                return None;
            }
            preshared::response_json(None, false)
        }
        "watch" => {
            let closed = host.watch(r.user, r.session, cred).await?;
            preshared::response_json(None, closed)
        }
        _ => return None,
    };
    Some(json(body))
}

#[cfg(test)]
#[path = "http_tests.rs"]
mod tests;
