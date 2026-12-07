//! vless 的 ws / httpupgrade / grpc 传输接线用例：标准 WebSocket 客户端（tungstenite）、
//! 裸 HTTP Upgrade、HTTP/2 prior knowledge 与 TLS（ALPN h2）上的 gun 客户端，
//! 都经节点转到本机回显服务；路径、Host 不对回 404，Vision 与错 UUID 不通。

use std::convert::Infallible;
use std::net::SocketAddr;
use std::time::Duration;

use bytes::Bytes;
use futures_util::{SinkExt, StreamExt};
use http_body_util::{BodyExt, StreamBody};
use hyper::body::Frame;
use hyper_util::rt::{TokioExecutor, TokioIo};
use pdnd_node::{InboundConfig, Kernel, User};
use serde_json::json;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::net::{TcpListener, TcpStream};
use tokio_tungstenite::tungstenite::Message;

use super::*;
use crate::transport::{decode_gun, encode_gun};

pub(super) const T: Duration = Duration::from_secs(5);
pub(super) const U1: &str = "5f8c6a2e-3b1d-4c7a-9e2f-0a1b2c3d4e5f";

pub(super) fn start(raw: serde_json::Value) -> (NativeKernel, SocketAddr) {
    start_proto("vless", raw)
}

/// 起一个入站（用户 1，凭据 U1）。
pub(super) fn start_proto(protocol: &str, raw: serde_json::Value) -> (NativeKernel, SocketAddr) {
    // 有的入站还要绑同号 UDP：端口取 TCP、UDP 都空着的
    let port = crate::free_test_port();
    let mut k = NativeKernel::new();
    let cfg = InboundConfig {
        tag: "tr".into(),
        listen: "127.0.0.1".into(),
        protocol: protocol.into(),
        port,
        raw: raw.as_object().unwrap().clone(),
    };
    let u = User {
        id: 1,
        uuid: U1.into(),
        ..User::default()
    };
    k.apply_inbound_with_users(&cfg, &[u]).unwrap();
    (k, SocketAddr::from(([127, 0, 0, 1], port)))
}

pub(super) fn self_tls(extra: serde_json::Value) -> serde_json::Value {
    let c = rcgen::generate_simple_self_signed(vec!["example.test".into()]).unwrap();
    let mut raw = json!({"tls": true, "cert_mode": "self", "cert_pem": c.cert.pem(), "key_pem": c.signing_key.serialize_pem()});
    raw.as_object_mut()
        .unwrap()
        .extend(extra.as_object().unwrap().clone());
    raw
}

pub(super) async fn echo() -> SocketAddr {
    set_block_private_destinations(false);
    let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let a = l.local_addr().unwrap();
    tokio::spawn(async move {
        while let Ok((mut s, _)) = l.accept().await {
            tokio::spawn(async move {
                let (mut r, mut w) = s.split();
                let _ = tokio::io::copy(&mut r, &mut w).await;
            });
        }
    });
    a
}

/// VLESS TCP 请求头 + 首包。
pub(super) fn vless_req(uuid: &str, flow: Option<&str>, to: SocketAddr, data: &[u8]) -> Vec<u8> {
    let mut r = vec![0u8];
    r.extend_from_slice(&vless::parse_uuid(uuid).unwrap());
    match flow {
        None => r.push(0),
        Some(f) => {
            // addons：protobuf 字段 1（flow）
            r.push(u8::try_from(2 + f.len()).unwrap());
            r.push(0x0a);
            r.push(u8::try_from(f.len()).unwrap());
            r.extend_from_slice(f.as_bytes());
        }
    }
    r.push(1);
    r.extend_from_slice(&to.port().to_be_bytes());
    r.extend_from_slice(&[1, 127, 0, 0, 1]);
    r.extend_from_slice(data);
    r
}

#[tokio::test(flavor = "multi_thread")]
async fn ws_plain_and_tls() {
    let e = echo().await;
    for raw in [
        json!({"network": "ws", "path": "/ws", "host": "x.test"}),
        self_tls(json!({"network": "ws", "path": "/ws", "host": "x.test"})),
    ] {
        let tls = raw.get("tls").is_some();
        let (_k, a) = start(raw);
        let tcp = TcpStream::connect(a).await.unwrap();
        let req = "ws://x.test/ws";
        let mut ws: Box<dyn WsLike> = if tls {
            let s = super::tests_tls::connect(a, &[b"http/1.1"]).await;
            Box::new(tokio_tungstenite::client_async(req, s).await.unwrap().0)
        } else {
            Box::new(tokio_tungstenite::client_async(req, tcp).await.unwrap().0)
        };
        ws.send_bin(vless_req(U1, None, e, b"hello")).await;
        let mut got = Vec::new();
        while got.len() < 7 {
            got.extend_from_slice(&ws.recv_bin().await);
        }
        assert_eq!(got, b"\0\0hello", "tls={tls}");
        ws.send_bin(b"again".to_vec()).await;
        assert_eq!(ws.recv_bin().await, b"again");
    }
}

/// 让明文与 TLS 上的 WebSocketStream 共用一段测试代码。
pub(super) trait WsLike: Send {
    fn send_bin(&mut self, b: Vec<u8>) -> std::pin::Pin<Box<dyn Future<Output = ()> + Send + '_>>;
    fn recv_bin(&mut self) -> std::pin::Pin<Box<dyn Future<Output = Vec<u8>> + Send + '_>>;
}

impl<S: AsyncRead + AsyncWrite + Unpin + Send> WsLike for tokio_tungstenite::WebSocketStream<S> {
    fn send_bin(&mut self, b: Vec<u8>) -> std::pin::Pin<Box<dyn Future<Output = ()> + Send + '_>> {
        Box::pin(async move { self.send(Message::Binary(b.into())).await.unwrap() })
    }
    fn recv_bin(&mut self) -> std::pin::Pin<Box<dyn Future<Output = Vec<u8>> + Send + '_>> {
        Box::pin(async move {
            match tokio::time::timeout(T, self.next()).await.unwrap() {
                Some(Ok(Message::Binary(b))) => b.to_vec(),
                other => panic!("意外的消息 {other:?}"),
            }
        })
    }
}

/// 发一个 HTTP/1.1 请求，读到响应头结束为止；返回（响应头，连接）。
async fn http1(a: SocketAddr, req: &str) -> (String, TcpStream) {
    let mut s = TcpStream::connect(a).await.unwrap();
    s.write_all(req.as_bytes()).await.unwrap();
    let mut head = Vec::new();
    let mut b = [0u8; 1];
    while !head.ends_with(b"\r\n\r\n") {
        let n = tokio::time::timeout(T, s.read(&mut b))
            .await
            .unwrap()
            .unwrap();
        assert!(n > 0, "连接提前关闭：{}", String::from_utf8_lossy(&head));
        head.push(b[0]);
    }
    (String::from_utf8(head).unwrap(), s)
}

#[tokio::test(flavor = "multi_thread")]
async fn ws_rejects_wrong_path_host_and_vision() {
    let e = echo().await;
    let (_k, a) = start(json!({"network": "ws", "path": "/ws", "host": "x.test"}));
    let up = "Upgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n"; // gitleaks:allow（RFC 6455 示例 key）
    let (h, _) = http1(a, &format!("GET /other HTTP/1.1\r\nHost: x.test\r\n{up}")).await;
    assert!(h.starts_with("HTTP/1.1 404"), "{h}");
    let (h, _) = http1(a, &format!("GET /ws HTTP/1.1\r\nHost: y.test\r\n{up}")).await;
    assert!(h.starts_with("HTTP/1.1 404"), "{h}");
    let (h, _) = http1(a, "GET /ws HTTP/1.1\r\nHost: x.test\r\n\r\n").await;
    assert!(h.starts_with("HTTP/1.1 400"), "{h}");
    let (h, _) = http1(a, &format!("GET /ws HTTP/1.1\r\nHost: x.test:80\r\n{up}")).await;
    assert!(h.contains("s3pPLMBiTxaQ9kYGzzhZRbK+xOo="), "{h}");
    // Vision 与错 UUID：节点直接断开，不回 VLESS 响应
    for req in [
        vless_req(U1, Some("xtls-rprx-vision"), e, b"x"),
        vless_req("00000000-0000-4000-8000-000000000000", None, e, b"x"),
    ] {
        let tcp = TcpStream::connect(a).await.unwrap();
        let (mut ws, _) = tokio_tungstenite::client_async("ws://x.test/ws", tcp)
            .await
            .unwrap();
        ws.send(Message::Binary(req.into())).await.unwrap();
        let r = tokio::time::timeout(T, ws.next()).await.unwrap();
        assert!(!matches!(r, Some(Ok(Message::Binary(_)))), "{r:?}");
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn httpupgrade_plain() {
    let e = echo().await;
    let (_k, a) = start(json!({"network": "httpupgrade", "path": "/up"}));
    let (h, _) = http1(a, "GET /up HTTP/1.1\r\nHost: any\r\n\r\n").await;
    assert!(h.starts_with("HTTP/1.1 404"), "{h}");
    let (h, mut s) = http1(
        a,
        "GET /up HTTP/1.1\r\nHost: any\r\nUpgrade: websocket\r\nConnection: keep-alive, Upgrade\r\n\r\n",
    )
    .await;
    assert!(h.starts_with("HTTP/1.1 101"), "{h}");
    s.write_all(&vless_req(U1, None, e, b"raw")).await.unwrap();
    let mut b = [0u8; 5];
    tokio::time::timeout(T, s.read_exact(&mut b))
        .await
        .unwrap()
        .unwrap();
    assert_eq!(&b, b"\0\0raw");
}

type ReqBody = StreamBody<futures_channel::mpsc::Receiver<Result<Frame<Bytes>, Infallible>>>;

/// 在一条（已过安全层的）连接上开 HTTP/2，发一个 gun 流；返回（状态，发送端，响应体）。
async fn gun<S>(
    io: S,
    path: &str,
    authority: &str,
    ct: &str,
) -> (
    u16,
    futures_channel::mpsc::Sender<Result<Frame<Bytes>, Infallible>>,
    hyper::body::Incoming,
)
where
    S: AsyncRead + AsyncWrite + Unpin + Send + 'static,
{
    h2_open(io, http::Method::POST, path, authority, Some(ct)).await
}

/// 在一条连接上开 HTTP/2 发一个流式请求；返回（状态，发送端，响应体）。
async fn h2_open<S>(
    io: S,
    method: http::Method,
    path: &str,
    authority: &str,
    ct: Option<&str>,
) -> (
    u16,
    futures_channel::mpsc::Sender<Result<Frame<Bytes>, Infallible>>,
    hyper::body::Incoming,
)
where
    S: AsyncRead + AsyncWrite + Unpin + Send + 'static,
{
    let (mut tx, conn) = hyper::client::conn::http2::handshake::<_, _, ReqBody>(
        TokioExecutor::new(),
        TokioIo::new(io),
    )
    .await
    .unwrap();
    tokio::spawn(conn);
    let (btx, brx) = futures_channel::mpsc::channel(8);
    let mut req = http::Request::builder()
        .method(method)
        .uri(format!("http://{authority}{path}"));
    if let Some(ct) = ct {
        req = req.header("content-type", ct).header("te", "trailers");
    }
    let req = req.body(StreamBody::new(brx)).unwrap();
    let resp = tokio::time::timeout(T, tx.send_request(req))
        .await
        .unwrap()
        .unwrap();
    // 连接的发送端留着，免得 h2 连接随它关掉
    std::mem::forget(tx);
    (resp.status().as_u16(), btx, resp.into_body())
}

/// 从 gun 响应体里读，直到凑够 n 字节。
async fn gun_read(body: &mut hyper::body::Incoming, n: usize) -> Vec<u8> {
    let mut raw = Vec::new();
    let mut out = Vec::new();
    while out.len() < n {
        let f = tokio::time::timeout(T, body.frame())
            .await
            .unwrap()
            .unwrap()
            .unwrap();
        if let Ok(d) = f.into_data() {
            raw.extend_from_slice(&d);
        }
        while raw.len() >= 5 {
            let len = u32::from_be_bytes([raw[1], raw[2], raw[3], raw[4]]) as usize;
            if raw.len() < 5 + len {
                break;
            }
            let m: Vec<u8> = raw.drain(..5 + len).collect();
            out.extend_from_slice(&decode_gun(Bytes::copy_from_slice(&m[5..])).unwrap());
        }
    }
    out
}

#[tokio::test(flavor = "multi_thread")]
async fn grpc_plain_and_tls() {
    let e = echo().await;
    for raw in [
        json!({"network": "grpc", "grpc_service_name": "svc", "host": "g.test"}),
        self_tls(json!({"network": "grpc"})),
    ] {
        let tls = raw.get("tls").is_some();
        let (_k, a) = start(raw);
        let (status, mut tx, mut body) = if tls {
            let s = super::tests_tls::connect(a, &[b"h2"]).await;
            assert_eq!(s.get_ref().1.alpn_protocol(), Some(&b"h2"[..]));
            gun(s, "/GunService/Tun", "example.test", "application/grpc").await
        } else {
            let s = TcpStream::connect(a).await.unwrap();
            gun(s, "/svc/Tun", "g.test:443", "application/grpc+proto").await
        };
        assert_eq!(status, 200, "tls={tls}");
        let req = vless_req(U1, None, e, b"gun!");
        // 拆成两条消息发：头的前半与后半
        tx.send(Ok(Frame::data(encode_gun(&req[..10]))))
            .await
            .unwrap();
        tx.send(Ok(Frame::data(encode_gun(&req[10..]))))
            .await
            .unwrap();
        assert_eq!(gun_read(&mut body, 6).await, b"\0\0gun!");
        tx.send(Ok(Frame::data(encode_gun(b"more")))).await.unwrap();
        assert_eq!(gun_read(&mut body, 4).await, b"more");
        // 关上行：节点半关目标，回显结束后会话收尾并带 grpc-status 0 尾部
        drop(tx);
        let mut status = None;
        while let Some(f) = tokio::time::timeout(T, body.frame()).await.unwrap() {
            if let Ok(t) = f.unwrap().into_trailers() {
                status = t.get("grpc-status").cloned();
            }
        }
        assert_eq!(
            status.as_ref().map(|v| v.as_bytes()),
            Some(&b"0"[..]),
            "tls={tls}"
        );
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn grpc_rejects_wrong_path_host_type() {
    let (_k, a) = start(json!({"network": "grpc", "host": "g.test"}));
    for (path, auth, ct) in [
        ("/Other/Tun", "g.test", "application/grpc"),
        ("/GunService/Tun", "h.test", "application/grpc"),
        ("/GunService/Tun", "g.test", "text/plain"),
    ] {
        let s = TcpStream::connect(a).await.unwrap();
        let (status, _tx, _b) = gun(s, path, auth, ct).await;
        assert_eq!(status, 404, "{path} {auth} {ct}");
    }
}

/// 从 h2 响应体里读裸字节，直到凑够 n 字节。
async fn h2_read(body: &mut hyper::body::Incoming, n: usize) -> Vec<u8> {
    let mut out = Vec::new();
    while out.len() < n {
        let f = tokio::time::timeout(T, body.frame())
            .await
            .unwrap()
            .unwrap()
            .unwrap();
        if let Ok(d) = f.into_data() {
            out.extend_from_slice(&d);
        }
    }
    out
}

#[tokio::test(flavor = "multi_thread")]
async fn h2_plain_and_tls() {
    let e = echo().await;
    for raw in [
        json!({"network": "h2", "path": "/h2t", "host": "a.test,b.test"}),
        self_tls(json!({"network": "h2"})),
    ] {
        let tls = raw.get("tls").is_some();
        let (_k, a) = start(raw);
        let (status, mut tx, mut body) = if tls {
            // TLS 下宣告 h2 + http/1.1（同 Go 版 Web ALPN），客户端选 h2
            let s = super::tests_tls::connect(a, &[b"h2", b"http/1.1"]).await;
            assert_eq!(s.get_ref().1.alpn_protocol(), Some(&b"h2"[..]));
            h2_open(s, http::Method::PUT, "/", "example.test", None).await
        } else {
            let s = TcpStream::connect(a).await.unwrap();
            h2_open(s, http::Method::POST, "/h2t", "b.test:443", None).await
        };
        assert_eq!(status, 200, "tls={tls}");
        let req = vless_req(U1, None, e, b"h2!");
        tx.send(Ok(Frame::data(Bytes::copy_from_slice(&req[..7]))))
            .await
            .unwrap();
        tx.send(Ok(Frame::data(Bytes::copy_from_slice(&req[7..]))))
            .await
            .unwrap();
        assert_eq!(h2_read(&mut body, 5).await, b"\0\0h2!");
        tx.send(Ok(Frame::data(Bytes::from_static(b"more"))))
            .await
            .unwrap();
        assert_eq!(h2_read(&mut body, 4).await, b"more");
        // 关上行后会话收尾，响应体结束（无尾部）
        drop(tx);
        while let Some(f) = tokio::time::timeout(T, body.frame()).await.unwrap() {
            assert!(f.unwrap().is_data(), "tls={tls}");
        }
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn h2_rejects_wrong_path_host_and_http1() {
    let (_k, a) = start(json!({"network": "h2", "path": "/h2t", "host": "a.test"}));
    for (path, auth) in [("/other", "a.test"), ("/h2t", "c.test")] {
        let s = TcpStream::connect(a).await.unwrap();
        let (status, _tx, _b) = h2_open(s, http::Method::PUT, path, auth, None).await;
        assert_eq!(status, 404, "{path} {auth}");
    }
    // HTTP/1.1 对的路径也 404
    let (h, _) = http1(
        a,
        "PUT /h2t HTTP/1.1\r\nHost: a.test\r\nContent-Length: 0\r\n\r\n",
    )
    .await;
    assert!(h.starts_with("HTTP/1.1 404"), "{h}");
}

/// 读 HTTP/1.1 分块响应体，直到凑够 n 字节。
async fn chunked_read(s: &mut TcpStream, n: usize) -> Vec<u8> {
    async fn line(s: &mut TcpStream) -> String {
        let mut l = Vec::new();
        let mut b = [0u8; 1];
        while !l.ends_with(b"\r\n") {
            let k = tokio::time::timeout(T, s.read(&mut b))
                .await
                .unwrap()
                .unwrap();
            assert!(k > 0, "分块响应提前结束");
            l.push(b[0]);
        }
        String::from_utf8(l).unwrap().trim().to_owned()
    }
    let mut out = Vec::new();
    while out.len() < n {
        let size = usize::from_str_radix(&line(s).await, 16).unwrap();
        assert!(size > 0, "响应体提前结束");
        let mut d = vec![0u8; size + 2];
        tokio::time::timeout(T, s.read_exact(&mut d))
            .await
            .unwrap()
            .unwrap();
        out.extend_from_slice(&d[..size]);
    }
    out
}

#[tokio::test(flavor = "multi_thread")]
async fn xhttp_stream_one_h2_and_tls() {
    let e = echo().await;
    for raw in [
        json!({"network": "xhttp", "path": "/xh", "mode": "stream-one", "host": "x.test"}),
        self_tls(json!({"network": "xhttp", "path": "/xh"})),
    ] {
        let tls = raw.get("tls").is_some();
        let (_k, a) = start(raw);
        let (status, mut tx, mut body) = if tls {
            let s = super::tests_tls::connect(a, &[b"h2", b"http/1.1"]).await;
            h2_open(s, http::Method::POST, "/xh/", "example.test", None).await
        } else {
            let s = TcpStream::connect(a).await.unwrap();
            h2_open(s, http::Method::POST, "/xh", "x.test", None).await
        };
        assert_eq!(status, 200, "tls={tls}");
        tx.send(Ok(Frame::data(Bytes::from(vless_req(U1, None, e, b"one")))))
            .await
            .unwrap();
        assert_eq!(h2_read(&mut body, 5).await, b"\0\0one");
        tx.send(Ok(Frame::data(Bytes::from_static(b"more"))))
            .await
            .unwrap();
        assert_eq!(h2_read(&mut body, 4).await, b"more");
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn xhttp_auto_stream_up_with_downlink_get() {
    let e = echo().await;
    let (_k, a) = start(json!({"network": "xhttp", "path": "/xh"}));
    // 下行 GET 与上行 stream-up 走两条不同的 h2 连接，靠会话号接上
    let s = TcpStream::connect(a).await.unwrap();
    let (st, _gtx, mut down) = h2_open(s, http::Method::GET, "/xh/sess-a", "x.test", None).await;
    assert_eq!(st, 200);
    let s = TcpStream::connect(a).await.unwrap();
    let (st, mut up, _ub) = h2_open(s, http::Method::POST, "/xh/sess-a", "x.test", None).await;
    assert_eq!(st, 200);
    up.send(Ok(Frame::data(Bytes::from(vless_req(U1, None, e, b"up!")))))
        .await
        .unwrap();
    assert_eq!(h2_read(&mut down, 5).await, b"\0\0up!");
    up.send(Ok(Frame::data(Bytes::from_static(b"again"))))
        .await
        .unwrap();
    assert_eq!(h2_read(&mut down, 5).await, b"again");
    // 同一会话第二条 stream-up 冲突
    let s = TcpStream::connect(a).await.unwrap();
    let (st, _t, _b) = h2_open(s, http::Method::POST, "/xh/sess-a", "x.test", None).await;
    assert_eq!(st, 409);
}

#[tokio::test(flavor = "multi_thread")]
async fn xhttp_packet_up_http1() {
    let e = echo().await;
    let (_k, a) = start(json!({
        "network": "xhttp", "path": "/pk", "mode": "packet-up",
        "sc_max_each_post_bytes": {"from": 100, "to": 100}
    }));
    let (h, mut down) = http1(a, "GET /pk/s1 HTTP/1.1\r\nHost: x\r\n\r\n").await;
    assert!(h.starts_with("HTTP/1.1 200"), "{h}");
    let hl = h.to_ascii_lowercase();
    assert!(
        hl.contains("content-type: text/event-stream") && hl.contains("x-padding: xxx"),
        "{h}"
    );
    let post = |seq: u32, body: Vec<u8>| async move {
        let mut s = TcpStream::connect(a).await.unwrap();
        let head = format!(
            "POST /pk/s1/{seq} HTTP/1.1\r\nHost: x\r\nContent-Length: {}\r\n\r\n",
            body.len()
        );
        s.write_all(head.as_bytes()).await.unwrap();
        s.write_all(&body).await.unwrap();
        let mut r = [0u8; 12];
        tokio::time::timeout(T, s.read_exact(&mut r))
            .await
            .unwrap()
            .unwrap();
        String::from_utf8_lossy(&r).into_owned()
    };
    // 序号乱序到达，按序交给会话
    let req = vless_req(U1, None, e, b"pk");
    assert_eq!(post(1, req[10..].to_vec()).await, "HTTP/1.1 200");
    assert_eq!(post(0, req[..10].to_vec()).await, "HTTP/1.1 200");
    assert_eq!(chunked_read(&mut down, 4).await, b"\0\0pk");
    assert_eq!(post(2, b"next".to_vec()).await, "HTTP/1.1 200");
    assert_eq!(chunked_read(&mut down, 4).await, b"next");
    // 超过单包上限 413；路径不对 404；方法不对 405；OPTIONS 200
    assert_eq!(post(3, vec![0; 101]).await, "HTTP/1.1 413");
    let (h, _) = http1(a, "GET /other/s1 HTTP/1.1\r\nHost: x\r\n\r\n").await;
    assert!(h.starts_with("HTTP/1.1 404"), "{h}");
    let (h, _) = http1(
        a,
        "PUT /pk/s1/4 HTTP/1.1\r\nHost: x\r\nContent-Length: 0\r\n\r\n",
    )
    .await;
    assert!(h.starts_with("HTTP/1.1 405"), "{h}");
    let (h, _) = http1(
        a,
        "OPTIONS /pk/s1 HTTP/1.1\r\nHost: x\r\nOrigin: https://o.test\r\n\r\n",
    )
    .await;
    assert!(
        h.starts_with("HTTP/1.1 200")
            && h.to_ascii_lowercase()
                .contains("access-control-allow-origin: https://o.test"),
        "{h}"
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn xhttp_wrong_uuid_closes_downlink() {
    let e = echo().await;
    let (_k, a) = start(json!({"network": "xhttp", "path": "/pk", "mode": "packet-up"}));
    let (_h, mut down) = http1(a, "GET /pk/bad HTTP/1.1\r\nHost: x\r\n\r\n").await;
    let body = vless_req("00000000-0000-0000-0000-000000000000", None, e, b"x");
    let mut s = TcpStream::connect(a).await.unwrap();
    let head = format!(
        "POST /pk/bad/0 HTTP/1.1\r\nHost: x\r\nContent-Length: {}\r\n\r\n",
        body.len()
    );
    s.write_all(head.as_bytes()).await.unwrap();
    s.write_all(&body).await.unwrap();
    // 认证失败：会话结束，下行响应以零长度块收尾
    let mut rest = Vec::new();
    let mut buf = [0u8; 256];
    while !rest.ends_with(b"0\r\n\r\n") {
        let n = tokio::time::timeout(T, down.read(&mut buf))
            .await
            .unwrap()
            .unwrap();
        assert!(n > 0, "连接被关而不是正常收尾");
        rest.extend_from_slice(&buf[..n]);
    }
    assert_eq!(rest, b"0\r\n\r\n");
}

/// vless over mKCP：明文与 TLS；REALITY + mkcp 时同 Go 版仍听 TCP。
#[tokio::test(flavor = "multi_thread")]
async fn vless_over_mkcp() {
    use crate::transport::mkcp::tests::{dial, test_config};
    let e = echo().await;
    for raw in [
        json!({"network": "mkcp", "tti": 10}),
        self_tls(json!({"network": "kcp", "tti": 10})),
    ] {
        let tls = raw.get("tls").is_some();
        let (_k, a) = start(raw);
        let c = dial(a, test_config(json!({})), 0x2468);
        let mut s: Box<dyn Duplex> = if tls {
            Box::new(super::tests_tls::wrap(c, &[]).await)
        } else {
            Box::new(c)
        };
        s.write_all(&vless_req(U1, None, e, b"hello"))
            .await
            .unwrap();
        let mut got = [0u8; 7];
        tokio::time::timeout(T, s.read_exact(&mut got))
            .await
            .unwrap()
            .unwrap();
        assert_eq!(&got, b"\0\0hello", "tls={tls}");
        let big = vec![7u8; 300_000];
        s.write_all(&big).await.unwrap();
        let mut back = vec![0u8; big.len()];
        tokio::time::timeout(T, s.read_exact(&mut back))
            .await
            .unwrap()
            .unwrap();
        assert!(back == big, "tls={tls}");
    }
}

trait Duplex: AsyncRead + AsyncWrite + Unpin + Send {}
impl<S: AsyncRead + AsyncWrite + Unpin + Send> Duplex for S {}

/// 测试用：取某个 fraw 入站当前一代的状态（不是 fraw 入站为 None）。
pub(super) fn fraw_state(k: &NativeKernel, tag: &str) -> Option<Arc<crate::fraw::State>> {
    match &k.inbounds.get(tag)?.current {
        crate::Gen::Vless(c) => crate::load(c).spec.fraw.clone(),
        _ => None,
    }
}
