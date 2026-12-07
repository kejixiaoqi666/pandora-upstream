//! vless xhttp-h3 接线用例：标准 HTTP/3 客户端（quinn + h3）经 QUIC 连节点，
//! stream-one 与 packet-up（下行 GET + 分包 POST）都转到本机回显；配置口径同 Go 版。

use std::net::SocketAddr;
use std::sync::Arc;

use bytes::{Buf, Bytes};
use pdnd_node::{InboundConfig, Kernel, User};
use pdnd_reality::rustls::{self, ClientConfig};
use serde_json::json;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::TcpStream;

use super::tests_transport::{T, U1, echo, start, vless_req};
use super::*;

type Req = h3::client::RequestStream<h3_quinn::BidiStream<Bytes>, Bytes>;
type Sender = h3::client::SendRequest<h3_quinn::OpenStreams, Bytes>;

fn h3_raw(extra: serde_json::Value) -> serde_json::Value {
    let c = rcgen::generate_simple_self_signed(vec!["example.test".into()]).unwrap();
    let mut raw = json!({"network": "xhttp-h3", "cert_mode": "self", "cert_pem": c.cert.pem(), "key_pem": c.signing_key.serialize_pem()});
    raw.as_object_mut()
        .unwrap()
        .extend(extra.as_object().unwrap().clone());
    raw
}

/// 测试用 HTTP/3 客户端（不验证书，ALPN h3）。
async fn client(a: SocketAddr) -> Sender {
    let mut tls =
        ClientConfig::builder_with_provider(Arc::new(rustls::crypto::ring::default_provider()))
            .with_protocol_versions(&[&rustls::version::TLS13])
            .unwrap()
            .dangerous()
            .with_custom_certificate_verifier(Arc::new(super::tests_tls::AnyCert))
            .with_no_client_auth();
    tls.alpn_protocols = vec![b"h3".to_vec()];
    let qc = quinn::crypto::rustls::QuicClientConfig::try_from(tls).unwrap();
    let mut ep = quinn::Endpoint::client("127.0.0.1:0".parse().unwrap()).unwrap();
    ep.set_default_client_config(quinn::ClientConfig::new(Arc::new(qc)));
    let conn = tokio::time::timeout(T, ep.connect(a, "example.test").unwrap())
        .await
        .unwrap()
        .unwrap();
    let (mut driver, send) = h3::client::new(h3_quinn::Connection::new(conn))
        .await
        .unwrap();
    tokio::spawn(async move {
        let _ep = ep;
        let _ = std::future::poll_fn(|cx| driver.poll_close(cx)).await;
    });
    send
}

async fn open(s: &mut Sender, method: http::Method, path: &str) -> Req {
    let req = http::Request::builder()
        .method(method)
        .uri(format!("https://example.test{path}"))
        .body(())
        .unwrap();
    s.send_request(req).await.unwrap()
}

/// 读满 n 字节响应体。
async fn read_n(r: &mut Req, n: usize) -> Vec<u8> {
    let mut out = Vec::new();
    while out.len() < n {
        let mut b = tokio::time::timeout(T, r.recv_data())
            .await
            .unwrap()
            .unwrap()
            .expect("响应体提前结束");
        out.extend_from_slice(&b.copy_to_bytes(b.remaining()));
    }
    out
}

#[tokio::test(flavor = "multi_thread")]
async fn xhttp_h3_stream_one() {
    let e = echo().await;
    let (_k, a) = start(h3_raw(json!({"path": "/h3", "mode": "stream-one"})));
    let mut s = client(a).await;
    let mut r = open(&mut s, http::Method::POST, "/h3").await;
    r.send_data(Bytes::from(vless_req(U1, None, e, b"one")))
        .await
        .unwrap();
    let resp = tokio::time::timeout(T, r.recv_response())
        .await
        .unwrap()
        .unwrap();
    assert_eq!(resp.status(), 200);
    assert_eq!(read_n(&mut r, 5).await, b"\0\0one");
    let big = vec![9u8; 300_000];
    r.send_data(Bytes::from(big.clone())).await.unwrap();
    assert!(read_n(&mut r, big.len()).await == big);
    // 路径不对 404
    let mut bad = open(&mut s, http::Method::POST, "/nope").await;
    bad.finish().await.unwrap();
    let resp = tokio::time::timeout(T, bad.recv_response())
        .await
        .unwrap()
        .unwrap();
    assert_eq!(resp.status(), 404);
}

#[tokio::test(flavor = "multi_thread")]
async fn xhttp_h3_packet_up() {
    let e = echo().await;
    let (_k, a) = start(h3_raw(json!({"path": "/pk", "mode": "packet-up"})));
    let mut s = client(a).await;
    let mut down = open(&mut s, http::Method::GET, "/pk/s1").await;
    down.finish().await.unwrap();
    let resp = tokio::time::timeout(T, down.recv_response())
        .await
        .unwrap()
        .unwrap();
    assert_eq!(resp.status(), 200);
    let mut post = async |seq: u32, body: &[u8]| {
        let mut r = open(&mut s, http::Method::POST, &format!("/pk/s1/{seq}")).await;
        r.send_data(Bytes::copy_from_slice(body)).await.unwrap();
        r.finish().await.unwrap();
        tokio::time::timeout(T, r.recv_response())
            .await
            .unwrap()
            .unwrap()
            .status()
    };
    let req = vless_req(U1, None, e, b"pk");
    assert_eq!(post(1, &req[10..]).await, 200);
    assert_eq!(post(0, &req[..10]).await, 200);
    assert_eq!(read_n(&mut down, 4).await, b"\0\0pk");
    assert_eq!(post(2, b"next").await, 200);
    assert_eq!(read_n(&mut down, 4).await, b"next");
}

#[test]
fn xhttp_h3_config_rules() {
    let e = |raw: serde_json::Value| {
        vless::parse_spec(raw.as_object().unwrap())
            .err()
            .unwrap_or_default()
    };
    // 同 Go 版：tls 开关只给 TCP；没证书不起；REALITY-QUIC 暂不支持
    assert!(e(h3_raw(json!({"tls": true}))).contains("TCP only"));
    assert!(e(json!({"network": "xhttp-h3"})).contains("cert_path"));
    let mut r = h3_raw(json!({}));
    r.as_object_mut().unwrap().extend(
        json!({"security": "reality", "dest": "example.com:443", "server_names": ["example.com"],
               "private_key": base64::Engine::encode(&base64::engine::general_purpose::URL_SAFE_NO_PAD, [7u8; 32]), "short_ids": [""]})
        .as_object()
        .unwrap()
        .clone(),
    );
    assert!(e(r).contains("REALITY"));
    let ok = vless::parse_spec(h3_raw(json!({})).as_object().unwrap()).unwrap();
    assert!(ok.h3.is_some() && ok.tls.is_none());
    assert_eq!(ok.listen(), vless::Listen::H3);
}

/// 同端口从 xhttp-h3 换成 tcp：监听种类不同，必须重绑（不能原地换代留着 UDP 端点）。
#[tokio::test(flavor = "multi_thread")]
async fn xhttp_h3_switch_to_tcp_rebinds() {
    let e = echo().await;
    let (mut k, a) = start(h3_raw(json!({"path": "/h3"})));
    let cfg = InboundConfig {
        tag: "tr".into(),
        listen: "127.0.0.1".into(),
        protocol: "vless".into(),
        port: a.port(),
        raw: json!({}).as_object().unwrap().clone(),
    };
    let u = User {
        id: 1,
        uuid: U1.into(),
        ..User::default()
    };
    k.apply_inbound_with_users(&cfg, &[u]).unwrap();
    let mut c = tokio::time::timeout(T, TcpStream::connect(a))
        .await
        .unwrap()
        .unwrap();
    c.write_all(&vless_req(U1, None, e, b"tcp")).await.unwrap();
    let mut got = [0u8; 5];
    tokio::time::timeout(T, c.read_exact(&mut got))
        .await
        .unwrap()
        .unwrap();
    assert_eq!(&got, b"\0\0tcp");
}
