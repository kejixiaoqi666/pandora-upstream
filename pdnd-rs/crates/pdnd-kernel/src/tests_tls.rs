//! vless 普通 TLS 的接线用例：自签证书（cert_mode self）、ALPN 选择、已认证用户转发，
//! 以及协商出 h2 时认证失败的回落（中性 404 与反代到回落站点）。

use std::net::SocketAddr;
use std::sync::Arc;
use std::time::Duration;

use bytes::Bytes;
use http_body_util::{BodyExt, Empty};
use hyper_util::rt::{TokioExecutor, TokioIo};
use pdnd_node::{InboundConfig, Kernel, User};
use pdnd_reality::rustls::client::danger::{
    HandshakeSignatureValid, ServerCertVerified, ServerCertVerifier,
};
use pdnd_reality::rustls::pki_types::{CertificateDer, ServerName, UnixTime};
use pdnd_reality::rustls::{self, ClientConfig, DigitallySignedStruct, SignatureScheme};
use serde_json::json;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::{TcpListener, TcpStream};
use tokio_rustls::TlsConnector;
use tokio_rustls::client::TlsStream;

use super::*;

const T: Duration = Duration::from_secs(5);
const U1: &str = "5f8c6a2e-3b1d-4c7a-9e2f-0a1b2c3d4e5f";

fn start(extra: serde_json::Value) -> (NativeKernel, SocketAddr) {
    let c = rcgen::generate_simple_self_signed(vec!["example.test".into()]).unwrap();
    let mut raw = json!({"tls": true, "cert_mode": "self", "cert_pem": c.cert.pem(), "key_pem": c.signing_key.serialize_pem()});
    raw.as_object_mut()
        .unwrap()
        .extend(extra.as_object().unwrap().clone());
    let port = std::net::TcpListener::bind("127.0.0.1:0")
        .unwrap()
        .local_addr()
        .unwrap()
        .port();
    let mut k = NativeKernel::new();
    let cfg = InboundConfig {
        tag: "tls".into(),
        listen: "127.0.0.1".into(),
        protocol: "vless".into(),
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

#[derive(Debug)]
pub(super) struct AnyCert;

impl ServerCertVerifier for AnyCert {
    fn verify_server_cert(
        &self,
        _: &CertificateDer<'_>,
        _: &[CertificateDer<'_>],
        _: &ServerName<'_>,
        _: &[u8],
        _: UnixTime,
    ) -> Result<ServerCertVerified, rustls::Error> {
        Ok(ServerCertVerified::assertion())
    }

    fn verify_tls12_signature(
        &self,
        _: &[u8],
        _: &CertificateDer<'_>,
        _: &DigitallySignedStruct,
    ) -> Result<HandshakeSignatureValid, rustls::Error> {
        Ok(HandshakeSignatureValid::assertion())
    }

    fn verify_tls13_signature(
        &self,
        _: &[u8],
        _: &CertificateDer<'_>,
        _: &DigitallySignedStruct,
    ) -> Result<HandshakeSignatureValid, rustls::Error> {
        Ok(HandshakeSignatureValid::assertion())
    }

    fn supported_verify_schemes(&self) -> Vec<SignatureScheme> {
        rustls::crypto::ring::default_provider()
            .signature_verification_algorithms
            .supported_schemes()
    }
}

pub(super) async fn connect(a: SocketAddr, alpn: &[&[u8]]) -> TlsStream<TcpStream> {
    wrap(TcpStream::connect(a).await.unwrap(), alpn).await
}

/// 在任意流上做测试用 TLS 握手（不验证书，SNI 固定 example.test）。
pub(super) async fn wrap<S: tokio::io::AsyncRead + tokio::io::AsyncWrite + Unpin>(
    s: S,
    alpn: &[&[u8]],
) -> TlsStream<S> {
    let mut cfg =
        ClientConfig::builder_with_provider(Arc::new(rustls::crypto::ring::default_provider()))
            .with_safe_default_protocol_versions()
            .unwrap()
            .dangerous()
            .with_custom_certificate_verifier(Arc::new(AnyCert))
            .with_no_client_auth();
    cfg.alpn_protocols = alpn.iter().map(|p| p.to_vec()).collect();
    tokio::time::timeout(
        T,
        TlsConnector::from(Arc::new(cfg)).connect(ServerName::try_from("example.test").unwrap(), s),
    )
    .await
    .unwrap()
    .unwrap()
}

#[tokio::test(flavor = "multi_thread")]
async fn vless_over_tls_and_alpn() {
    set_block_private_destinations(false);
    let (_k, a) = start(json!({}));
    let echo = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let e = echo.local_addr().unwrap();
    tokio::spawn(async move {
        while let Ok((mut s, _)) = echo.accept().await {
            tokio::spawn(async move {
                let (mut r, mut w) = s.split();
                let _ = tokio::io::copy(&mut r, &mut w).await;
            });
        }
    });
    // Web ALPN 照常选 h2；只给不重叠的 ALPN 也能握手（不选 ALPN）
    for (alpn, want) in [
        (&[b"h2".as_slice(), b"http/1.1"][..], Some(&b"h2"[..])),
        (&[b"h3".as_slice()][..], None),
        (&[][..], None),
    ] {
        let mut c = connect(a, alpn).await;
        assert_eq!(c.get_ref().1.alpn_protocol(), want);
        let mut req = vec![0u8];
        req.extend_from_slice(&vless::parse_uuid(U1).unwrap());
        req.extend_from_slice(&[0, 1]);
        req.extend_from_slice(&e.port().to_be_bytes());
        req.extend_from_slice(&[1, 127, 0, 0, 1]);
        req.extend_from_slice(b"ok");
        c.write_all(&req).await.unwrap();
        let mut b = [0u8; 4];
        tokio::time::timeout(T, c.read_exact(&mut b))
            .await
            .unwrap()
            .unwrap();
        assert_eq!(&b, b"\0\0ok");
    }
}

/// 经 TLS（ALPN h2）发一个 HTTP/2 GET，返回状态与正文。
async fn h2_get(a: SocketAddr, path: &str) -> (u16, Vec<u8>) {
    let tls = connect(a, &[b"h2"]).await;
    let (mut tx, conn) =
        hyper::client::conn::http2::handshake(TokioExecutor::new(), TokioIo::new(tls))
            .await
            .unwrap();
    tokio::spawn(conn);
    let req = http::Request::get(format!("https://site.test{path}"))
        .body(Empty::<Bytes>::new())
        .unwrap();
    let resp = tokio::time::timeout(T, tx.send_request(req))
        .await
        .unwrap()
        .unwrap();
    let status = resp.status().as_u16();
    let body = resp
        .into_body()
        .collect()
        .await
        .unwrap()
        .to_bytes()
        .to_vec();
    (status, body)
}

#[tokio::test(flavor = "multi_thread")]
async fn h2_fallback_neutral_page() {
    let (_k, a) = start(json!({}));
    let (status, body) = h2_get(a, "/").await;
    assert_eq!(status, 404);
    assert_eq!(body, b"404 page not found\n");
}

#[tokio::test(flavor = "multi_thread")]
async fn h2_fallback_reverse_proxy() {
    // 回落站点：HTTP/1.1，回显请求行与 Host
    let site = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let sa = site.local_addr().unwrap();
    tokio::spawn(async move {
        while let Ok((mut s, _)) = site.accept().await {
            tokio::spawn(async move {
                let mut buf = vec![0u8; 4096];
                let mut got = Vec::new();
                while !got.windows(4).any(|w| w == b"\r\n\r\n") {
                    let n = s.read(&mut buf).await.unwrap_or(0);
                    if n == 0 {
                        return;
                    }
                    got.extend_from_slice(&buf[..n]);
                }
                let head = String::from_utf8_lossy(&got).to_string();
                let line = head.lines().next().unwrap_or_default().to_owned();
                let host = head
                    .lines()
                    .find_map(|l| {
                        l.strip_prefix("host: ")
                            .or_else(|| l.strip_prefix("Host: "))
                    })
                    .unwrap_or_default()
                    .to_owned();
                let body = format!("{line}|{host}");
                let resp = format!(
                    "HTTP/1.1 200 OK\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
                    body.len()
                );
                let _ = s.write_all(resp.as_bytes()).await;
            });
        }
    });
    let (_k, a) = start(json!({"fallback": sa.to_string()}));
    let (status, body) = h2_get(a, "/x?y=1").await;
    assert_eq!(status, 200);
    assert_eq!(
        String::from_utf8_lossy(&body),
        "GET /x?y=1 HTTP/1.1|site.test"
    );
}
