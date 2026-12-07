//! 连接错误上报用例：认证被拒、非认证请求、tcp-fallback 前言不对（同 Go 的上报口径）。

use serde_json::json;
use tokio::io::{AsyncReadExt, AsyncWriteExt};

use super::{dial, raw};
use crate::connerr::tests::{Cap, kernel, wait_lines};
use crate::connerr::{Category, Stage};
use crate::tests_transport::{T, U1};

/// 同 Go hysteria2RejectHandler：错口令报 auth、不带认证的请求报 protocol，对端打码；两次都照旧回 404。
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn reports_rejected_auth_and_probe() {
    let cap = Cap::default();
    let (_k, a) = kernel(&cap, "hysteria2", raw(json!({})), U1);
    let mut c = dial(a, None).await.unwrap();
    assert_eq!(c.auth("wrong-pass", "0").await.status(), 404);
    let r = c
        .request(http::Method::GET, "https://example.test/", &[])
        .await;
    assert_eq!(r.status(), 404);
    let lines = wait_lines(&cap, 2).await;
    let got: Vec<_> = lines
        .iter()
        .map(|l| (l.stage, l.category, l.reason.as_str(), l.remote.as_str()))
        .collect();
    assert_eq!(
        got[..2],
        [
            (
                Stage::Session,
                Category::Auth,
                "hysteria2 auth rejected",
                "127.0.0.0/24"
            ),
            (
                Stage::Session,
                Category::Protocol,
                "hysteria2 non-auth HTTP/3 request",
                "127.0.0.0/24"
            ),
        ],
        "{lines:?}"
    );
}

/// tcp-fallback 前言不对（浏览器、扫描器）：照旧交给中性站点，同 Go 报一条 protocol。
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn tcp_fallback_reports_bad_preface() {
    let cap = Cap::default();
    let (_k, a) = kernel(
        &cap,
        "hysteria2",
        raw(json!({"hy3_caps": "tcp-fallback"})),
        U1,
    );
    let mut s = crate::tests_tls::connect(a, &[b"http/1.1"]).await;
    s.write_all(b"GET / HTTP/1.1\r\nHost: example.test\r\nConnection: close\r\n\r\n")
        .await
        .unwrap();
    let mut resp = Vec::new();
    tokio::time::timeout(T, s.read_to_end(&mut resp))
        .await
        .unwrap()
        .unwrap();
    assert!(
        resp.starts_with(b"HTTP/1.1 404"),
        "{}",
        String::from_utf8_lossy(&resp)
    );
    let l = &wait_lines(&cap, 1).await[0];
    assert_eq!(
        (l.stage, l.category, l.reason.as_str(), l.remote.as_str()),
        (
            Stage::Session,
            Category::Protocol,
            "hysteria2 tcp-fallback: not an hy3 client",
            "127.0.0.0/24"
        ),
        "{l:?}"
    );
}
