//! naive 入站：h2 / HTTP/1.1 CONNECT + Padding 头 + Basic 认证建隧道，前 8 次填充记录后转裸流；
//! 不带填充的 CONNECT、GET、错口令都交给回落（中性 404）；配置口径同 Go Validate。

use std::net::SocketAddr;

use base64::Engine;
use bytes::Bytes;
use http_body_util::Empty;
use hyper_util::rt::{TokioExecutor, TokioIo};
use serde_json::json;
use tokio::io::{AsyncReadExt, AsyncWriteExt};

use super::tests_tls::connect;
use super::tests_transport::{T, U1, echo, self_tls, start_proto};
use super::vless::naive_padded as Padded;
use super::*;

fn auth(user: &str, pw: &str) -> String {
    format!(
        "Basic {}",
        base64::engine::general_purpose::STANDARD.encode(format!("{user}:{pw}"))
    )
}

/// 经 TLS（ALPN h2）发 CONNECT，返回状态、响应 Padding 头长度与（成功时的）隧道。
async fn h2_connect(
    a: SocketAddr,
    to: &str,
    hdrs: &[(&str, String)],
) -> (u16, usize, Option<hyper::upgrade::Upgraded>) {
    let tls = connect(a, &[b"h2"]).await;
    let (mut tx, conn) =
        hyper::client::conn::http2::handshake(TokioExecutor::new(), TokioIo::new(tls))
            .await
            .unwrap();
    tokio::spawn(conn);
    let mut req = http::Request::builder()
        .method(http::Method::CONNECT)
        .uri(to);
    for (k, v) in hdrs {
        req = req.header(*k, v);
    }
    let resp = tokio::time::timeout(T, tx.send_request(req.body(Empty::<Bytes>::new()).unwrap()))
        .await
        .unwrap()
        .unwrap();
    std::mem::forget(tx);
    let status = resp.status().as_u16();
    let pad = resp.headers().get("padding").map_or(0, |v| v.len());
    let up = if status == 200 {
        Some(hyper::upgrade::on(resp).await.unwrap())
    } else {
        None
    };
    (status, pad, up)
}

async fn roundtrip<S: tokio::io::AsyncRead + tokio::io::AsyncWrite + Unpin>(s: S) {
    let mut s = Padded::new(s);
    // 12 条：前 8 条带填充，之后裸流；回显服务原样回来（服务端写侧同样前 8 次填充）
    for i in 0..12u8 {
        let m = vec![i; 50 + usize::from(i) * 7];
        s.write_all(&m).await.unwrap();
        s.flush().await.unwrap();
        let mut got = vec![0u8; m.len()];
        tokio::time::timeout(T, s.read_exact(&mut got))
            .await
            .unwrap()
            .unwrap();
        assert_eq!(got, m);
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn naive_h2_connect_roundtrip() {
    let e = echo().await;
    let (_k, a) = start_proto("naive", self_tls(json!({})));
    let (status, pad, up) = h2_connect(
        a,
        &e.to_string(),
        &[
            ("padding", "!!!!!!!!!!!!!!!!".into()),
            ("proxy-authorization", auth(U1, U1)),
        ],
    )
    .await;
    assert_eq!(status, 200);
    assert!((30..62).contains(&pad), "{pad}");
    roundtrip(TokioIo::new(up.unwrap())).await;
}

#[tokio::test(flavor = "multi_thread")]
async fn naive_http1_connect_roundtrip() {
    let e = echo().await;
    let (_k, a) = start_proto("naive", self_tls(json!({})));
    let mut tls = connect(a, &[b"http/1.1"]).await;
    let head = format!(
        "CONNECT {e} HTTP/1.1\r\nHost: {e}\r\nPadding: ~~~~~~~~\r\nProxy-Authorization: {}\r\n\r\n",
        auth(U1, U1)
    );
    tls.write_all(head.as_bytes()).await.unwrap();
    let mut got = Vec::new();
    let mut b = [0u8; 1];
    while !got.ends_with(b"\r\n\r\n") {
        tokio::time::timeout(T, tls.read_exact(&mut b))
            .await
            .unwrap()
            .unwrap();
        got.push(b[0]);
    }
    assert!(
        got.starts_with(b"HTTP/1.1 200"),
        "{}",
        String::from_utf8_lossy(&got)
    );
    roundtrip(tls).await;
}

#[tokio::test(flavor = "multi_thread")]
async fn naive_rejects_go_to_fallback() {
    let e = echo().await.to_string();
    let (_k, a) = start_proto("naive", self_tls(json!({})));
    let pad = || ("padding", "!!!!!!!!".to_owned());
    // 错口令、用户名口令不一致、没有 Padding、没有认证：都是中性 404，不回 407
    for hdrs in [
        vec![pad(), ("proxy-authorization", auth(U1, "nope"))],
        vec![pad(), ("proxy-authorization", auth("other", "other"))],
        vec![("proxy-authorization", auth(U1, U1))],
        vec![pad()],
    ] {
        let (status, _, _) = h2_connect(a, &e, &hdrs).await;
        assert_eq!(status, 404);
    }
}

#[test]
fn naive_config_rules() {
    let e = |raw: serde_json::Value| {
        vless::parse_naive_spec(raw.as_object().unwrap())
            .err()
            .unwrap_or_default()
    };
    assert!(e(json!({})).contains("requires TLS"));
    assert!(e(json!({"tls": "true"})).contains("requires TLS"));
    assert!(e(self_tls(json!({"network": "udp"}))).contains("tcp only"));
    assert!(e(self_tls(json!({"security": "reality"}))).contains("security"));
    assert!(e(self_tls(json!({"fallback": "http://x"}))).contains("fallback"));
    let ok = vless::parse_naive_spec(
        self_tls(json!({"fallback": "127.0.0.1:80"}))
            .as_object()
            .unwrap(),
    )
    .unwrap();
    assert_eq!(ok.fallback.as_deref(), Some("127.0.0.1:80"));
}
