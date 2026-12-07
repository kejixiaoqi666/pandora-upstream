//! ECH：`ech_keys` 解析（错误文案同 Go），以及用 rustls 自带的 ECH 客户端对补丁后的服务端做闭环握手：
//! 接受（内层 SNI 生效）、HelloRetryRequest 后仍接受、密钥不对时拒绝并收到 retry_configs、
//! 不带 ECH 的客户端照常握手、VLESS over TLS 入站端到端。

use std::net::SocketAddr;
use std::sync::Arc;
use std::time::Duration;

use base64::Engine;
use pdnd_node::{InboundConfig, Kernel, User};
use pdnd_reality::rustls::client::{EchConfig, EchMode, EchStatus};
use pdnd_reality::rustls::crypto::aws_lc_rs::hpke::{
    ALL_SUPPORTED_SUITES, DH_KEM_X25519_HKDF_SHA256_AES_128,
};
use pdnd_reality::rustls::crypto::hpke::Hpke;
use pdnd_reality::rustls::pki_types::{EchConfigListBytes, ServerName};
use pdnd_reality::rustls::{self, ClientConfig, PeerIncompatible};
use serde_json::json;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::{TcpListener, TcpStream};
use tokio_rustls::{LazyConfigAcceptor, TlsConnector};

use super::*;
use crate::NativeKernel;
use crate::tests_tls::AnyCert;

const T: Duration = Duration::from_secs(5);
const INNER: &str = "inner.test";
const PUBLIC: &str = "public.test";
const U1: &str = "5f8c6a2e-3b1d-4c7a-9e2f-0a1b2c3d4e5f";

fn raw(v: serde_json::Value) -> Raw {
    v.as_object().unwrap().clone()
}

fn b64(b: &[u8]) -> String {
    base64::engine::general_purpose::STANDARD.encode(b)
}

/// 一把 X25519 ECH 密钥：返回 (ECHConfig 编码, 私钥)。
fn ech_key(config_id: u8) -> (Vec<u8>, Vec<u8>) {
    let (pk, sk) = DH_KEM_X25519_HKDF_SHA256_AES_128
        .generate_key_pair()
        .unwrap();
    let mut c = vec![config_id];
    c.extend_from_slice(&0x0020u16.to_be_bytes()); // DHKEM(X25519, HKDF-SHA256)
    c.extend_from_slice(&(pk.0.len() as u16).to_be_bytes());
    c.extend_from_slice(&pk.0);
    c.extend_from_slice(&4u16.to_be_bytes());
    c.extend_from_slice(&[0, 1, 0, 1]); // HKDF-SHA256 + AES-128-GCM
    c.push(0); // maximum_name_length
    c.push(PUBLIC.len() as u8);
    c.extend_from_slice(PUBLIC.as_bytes());
    c.extend_from_slice(&0u16.to_be_bytes()); // extensions
    let mut cfg = 0xfe0du16.to_be_bytes().to_vec();
    cfg.extend_from_slice(&(c.len() as u16).to_be_bytes());
    cfg.extend_from_slice(&c);
    (cfg, sk.secret_bytes().to_vec())
}

fn key_json(cfg: &[u8], sk: &[u8], retry: bool) -> serde_json::Value {
    json!({"config": b64(cfg), "private_key": b64(sk), "send_as_retry": retry})
}

fn tls_raw(keys: serde_json::Value) -> Raw {
    let c = rcgen::generate_simple_self_signed(vec![INNER.into(), PUBLIC.into()]).unwrap();
    raw(
        json!({"tls": true, "cert_mode": "self", "cert_pem": c.cert.pem(),
        "key_pem": c.signing_key.serialize_pem(), "ech_keys": keys}),
    )
}

#[test]
fn parse_ech_keys() {
    assert!(parse(&raw(json!({}))).unwrap().is_none());
    assert!(parse(&raw(json!({"ech_keys": null}))).unwrap().is_none());
    assert!(parse(&raw(json!({"ech_keys": []}))).unwrap().is_none());
    let (cfg, sk) = ech_key(1);
    assert!(
        parse(&raw(json!({"ech_keys": [key_json(&cfg, &sk, true)]})))
            .unwrap()
            .is_some()
    );
    let mut bad_ver = cfg.clone();
    bad_ver[0] = 0xfe;
    bad_ver[1] = 0x0a;
    let mut bad_len = cfg.clone();
    bad_len.push(0);
    let nine: Vec<_> = (0..9).map(|_| key_json(&cfg, &sk, false)).collect();
    let cases = [
        (json!("x"), "ech_keys must be an array"),
        (json!(nine), "ech_keys exceeds maximum count of 8"),
        (json!([1]), "ech_keys[0]: must be an object"),
        (
            json!([{"private_key": b64(&sk)}]),
            "ech_keys[0]: config must be a non-empty string",
        ),
        (
            json!([{"config": "!!", "private_key": b64(&sk)}]),
            "ech_keys[0]: config base64 decode",
        ),
        (
            json!([{"config": b64(&[0xfe, 0x0d]), "private_key": b64(&sk)}]),
            "ech_keys[0]: config is too short",
        ),
        (
            json!([{"config": b64(&bad_ver), "private_key": b64(&sk)}]),
            "ech_keys[0]: config version must be 0xfe0d",
        ),
        (
            json!([{"config": b64(&bad_len), "private_key": b64(&sk)}]),
            "ech_keys[0]: config length mismatch",
        ),
        (
            json!([{"config": b64(&cfg)}]),
            "ech_keys[0]: private_key must be a non-empty string",
        ),
        (
            json!([{"config": b64(&cfg), "private_key": b64(&sk[..16])}]),
            "ech_keys[0]: private_key must be 32 bytes, got 16",
        ),
        (
            json!([{"config": b64(&cfg), "private_key": b64(&sk), "send_as_retry": "yes"}]),
            "ech_keys[0]: send_as_retry must be a boolean",
        ),
    ];
    for (v, want) in cases {
        let err = parse(&raw(json!({ "ech_keys": v }))).unwrap_err();
        assert!(err.starts_with(want), "{err} 应以 {want} 开头");
    }
    // TLS 配置接上 ECH
    let spec = crate::tls::build(&tls_raw(json!([key_json(&cfg, &sk, true)])), false).unwrap();
    assert!(spec.pick_h2().ech.is_some());
}

/// 起一个只握手的 TLS 服务端（同内核的 Acceptor + `pick` 路径），握手成功后回报服务端看到的 SNI 并回显一次。
async fn serve(
    spec: Arc<crate::tls::TlsSpec>,
) -> (SocketAddr, tokio::sync::mpsc::Receiver<Option<String>>) {
    let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let a = l.local_addr().unwrap();
    let (tx, rx) = tokio::sync::mpsc::channel(4);
    tokio::spawn(async move {
        while let Ok((s, _)) = l.accept().await {
            let (spec, tx) = (spec.clone(), tx.clone());
            tokio::spawn(async move {
                let Ok(start) =
                    LazyConfigAcceptor::new(rustls::server::Acceptor::default(), s).await
                else {
                    return;
                };
                let cfg = spec.pick(&start.client_hello());
                let Ok(mut tls) = start.into_stream(cfg).await else {
                    return;
                };
                let _ = tx
                    .send(tls.get_ref().1.server_name().map(str::to_owned))
                    .await;
                let mut b = [0u8; 2];
                if tls.read_exact(&mut b).await.is_ok() {
                    let _ = tls.write_all(&b).await;
                    let _ = tls.flush().await;
                }
            });
        }
    });
    (a, rx)
}

fn ech_client(cfg: &[u8], provider: rustls::crypto::CryptoProvider) -> Arc<ClientConfig> {
    let mut list = (cfg.len() as u16).to_be_bytes().to_vec();
    list.extend_from_slice(cfg);
    let ech = EchConfig::new(EchConfigListBytes::from(list), ALL_SUPPORTED_SUITES).unwrap();
    Arc::new(
        ClientConfig::builder_with_provider(Arc::new(provider))
            .with_ech(EchMode::from(ech))
            .unwrap()
            .dangerous()
            .with_custom_certificate_verifier(Arc::new(AnyCert))
            .with_no_client_auth(),
    )
}

async fn hello(
    a: SocketAddr,
    c: Arc<ClientConfig>,
) -> Result<tokio_rustls::client::TlsStream<TcpStream>, std::io::Error> {
    let s = TcpStream::connect(a).await.unwrap();
    tokio::time::timeout(
        T,
        TlsConnector::from(c).connect(ServerName::try_from(INNER).unwrap(), s),
    )
    .await
    .unwrap()
}

async fn ping(tls: &mut tokio_rustls::client::TlsStream<TcpStream>) {
    tls.write_all(b"hi").await.unwrap();
    let mut b = [0u8; 2];
    tokio::time::timeout(T, tls.read_exact(&mut b))
        .await
        .unwrap()
        .unwrap();
    assert_eq!(&b, b"hi");
}

#[tokio::test]
async fn ech_accepted() {
    let (cfg, sk) = ech_key(7);
    let (other, _) = ech_key(9);
    // 两把密钥：客户端用的是第一把
    let spec = crate::tls::build(
        &tls_raw(json!([
            key_json(&cfg, &sk, true),
            key_json(&other, &ech_key(9).1, false)
        ])),
        false,
    )
    .unwrap();
    let (a, mut rx) = serve(spec).await;
    let mut tls = hello(
        a,
        ech_client(&cfg, rustls::crypto::ring::default_provider()),
    )
    .await
    .unwrap();
    assert_eq!(tls.get_ref().1.ech_status(), EchStatus::Accepted);
    assert_eq!(
        rx.recv().await.unwrap().as_deref(),
        Some(INNER),
        "服务端看到内层 SNI"
    );
    ping(&mut tls).await;
}

/// 只用来逼出 HRR 的假密钥交换组：服务端（ring）不支持 secp521r1，不会真的走到 complete。
#[derive(Debug)]
struct FakeP521;

impl rustls::crypto::SupportedKxGroup for FakeP521 {
    fn start(&self) -> Result<Box<dyn rustls::crypto::ActiveKeyExchange>, rustls::Error> {
        Ok(Box::new(FakeP521))
    }
    fn name(&self) -> rustls::NamedGroup {
        rustls::NamedGroup::secp521r1
    }
}

impl rustls::crypto::ActiveKeyExchange for FakeP521 {
    fn complete(
        self: Box<Self>,
        _peer: &[u8],
    ) -> Result<rustls::crypto::SharedSecret, rustls::Error> {
        Err(rustls::Error::General("fake group".into()))
    }
    fn pub_key(&self) -> &[u8] {
        &[4u8; 133]
    }
    fn group(&self) -> rustls::NamedGroup {
        rustls::NamedGroup::secp521r1
    }
}

#[tokio::test]
async fn ech_accepted_after_hello_retry() {
    let (cfg, sk) = ech_key(3);
    let spec = crate::tls::build(&tls_raw(json!([key_json(&cfg, &sk, false)])), false).unwrap();
    let (a, mut rx) = serve(spec).await;
    // 客户端首选服务端不支持的 secp521r1（假组，只发它的 key share），服务端只能要 HRR 换 X25519
    let mut p = rustls::crypto::ring::default_provider();
    p.kx_groups = vec![&FakeP521, rustls::crypto::ring::kx_group::X25519];
    let mut tls = hello(a, ech_client(&cfg, p)).await.unwrap();
    assert_eq!(
        tls.get_ref().1.handshake_kind(),
        Some(rustls::HandshakeKind::FullWithHelloRetryRequest),
        "确实走了 HRR"
    );
    assert_eq!(tls.get_ref().1.ech_status(), EchStatus::Accepted);
    assert_eq!(rx.recv().await.unwrap().as_deref(), Some(INNER));
    ping(&mut tls).await;
}

#[tokio::test]
async fn ech_rejected_sends_retry_configs() {
    let (client_cfg, _) = ech_key(5);
    let (server_cfg, server_sk) = ech_key(5); // 同 config_id、不同密钥：解不开
    let spec = crate::tls::build(
        &tls_raw(json!([key_json(&server_cfg, &server_sk, true)])),
        false,
    )
    .unwrap();
    let (a, mut rx) = serve(spec).await;
    let err = hello(
        a,
        ech_client(&client_cfg, rustls::crypto::ring::default_provider()),
    )
    .await
    .unwrap_err();
    let inner = err
        .get_ref()
        .and_then(|e| e.downcast_ref::<rustls::Error>())
        .cloned();
    let Some(rustls::Error::PeerIncompatible(
        PeerIncompatible::ServerRejectedEncryptedClientHello(Some(retry)),
    )) = inner
    else {
        panic!("应收到带 retry_configs 的拒绝：{err:?}");
    };
    assert_eq!(retry.len(), 1);
    let mut enc = Vec::new();
    rustls::internal::msgs::codec::Codec::encode(&retry[0], &mut enc);
    assert_eq!(
        enc, server_cfg,
        "retry_configs 是服务端 send_as_retry 的配置"
    );
    // 拒绝后客户端按 RFC 9849 6.1.7 用 public_name 验完证书即发 ech_required 中止，服务端握手不会完成
    assert!(
        tokio::time::timeout(Duration::from_millis(300), rx.recv())
            .await
            .is_err(),
        "服务端不应完成握手"
    );
}

#[tokio::test]
async fn plain_client_on_ech_inbound() {
    let (cfg, sk) = ech_key(1);
    let spec = crate::tls::build(&tls_raw(json!([key_json(&cfg, &sk, true)])), false).unwrap();
    let (a, mut rx) = serve(spec).await;
    let c = ClientConfig::builder_with_provider(Arc::new(rustls::crypto::ring::default_provider()))
        .with_safe_default_protocol_versions()
        .unwrap()
        .dangerous()
        .with_custom_certificate_verifier(Arc::new(AnyCert))
        .with_no_client_auth();
    let mut tls = hello(a, Arc::new(c)).await.unwrap();
    assert_eq!(tls.get_ref().1.ech_status(), EchStatus::NotOffered);
    assert_eq!(
        tls.get_ref().1.protocol_version(),
        Some(rustls::ProtocolVersion::TLSv1_3)
    );
    assert_eq!(rx.recv().await.unwrap().as_deref(), Some(INNER));
    ping(&mut tls).await;
    // 开了 ECH 只接受 TLS 1.3：只会 TLS 1.2 的客户端握手失败
    let c12 =
        ClientConfig::builder_with_provider(Arc::new(rustls::crypto::ring::default_provider()))
            .with_protocol_versions(&[&rustls::version::TLS12])
            .unwrap()
            .dangerous()
            .with_custom_certificate_verifier(Arc::new(AnyCert))
            .with_no_client_auth();
    assert!(hello(a, Arc::new(c12)).await.is_err());
}

#[tokio::test(flavor = "multi_thread")]
async fn vless_over_tls_with_ech() {
    crate::set_block_private_destinations(false);
    let (cfg, sk) = ech_key(2);
    let port = std::net::TcpListener::bind("127.0.0.1:0")
        .unwrap()
        .local_addr()
        .unwrap()
        .port();
    let mut k = NativeKernel::new();
    let ic = InboundConfig {
        tag: "ech".into(),
        listen: "127.0.0.1".into(),
        protocol: "vless".into(),
        port,
        raw: tls_raw(json!([key_json(&cfg, &sk, true)])),
    };
    let u = User {
        id: 1,
        uuid: U1.into(),
        ..User::default()
    };
    k.apply_inbound_with_users(&ic, &[u]).unwrap();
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
    let a = SocketAddr::from(([127, 0, 0, 1], port));
    let mut c = hello(
        a,
        ech_client(&cfg, rustls::crypto::ring::default_provider()),
    )
    .await
    .unwrap();
    assert_eq!(c.get_ref().1.ech_status(), EchStatus::Accepted);
    let mut req = vec![0u8];
    req.extend_from_slice(&crate::vless::parse_uuid(U1).unwrap());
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
