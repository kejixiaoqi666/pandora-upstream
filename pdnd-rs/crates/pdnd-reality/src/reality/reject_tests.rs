//! REALITY 拒绝子原因（pdnd 新增）：用 rustls 生成真实 ClientHello，按 REALITY 客户端的做法加密会话 ID，
//! 逐项核对认证各步失败时挂的子原因与 kind（同 Go 版 `RejectDetail`）。

use std::collections::HashSet;
use std::io;
use std::sync::Arc;

use rustls::pki_types::ServerName;
use tokio::io::AsyncWriteExt;

use super::reality_auth::{derive_auth_key, encrypt_session_id, perform_ecdh};
use super::reality_server_connection::{RealityServerConfig, RealityServerConnection};
use super::reality_util::{extract_client_public_key, extract_client_random};
use super::{RealityAccept, RealityServerTarget};
use crate::reject::{RejectDetail, reject_detail};

const PRIV: [u8; 32] = [7; 32];
const SID: [u8; 8] = [1, 2, 3, 4, 5, 6, 7, 8];
const HS: usize = 5;

/// rustls 客户端发出的第一条记录（ClientHello，含 5 字节记录头）。
fn client_hello(sni: &str, tls12_only: bool, x25519: bool) -> Vec<u8> {
    let mut p = rustls::crypto::ring::default_provider();
    if !x25519 {
        p.kx_groups = vec![rustls::crypto::ring::kx_group::SECP256R1];
    }
    let b = rustls::ClientConfig::builder_with_provider(Arc::new(p));
    let b = if tls12_only {
        b.with_protocol_versions(&[&rustls::version::TLS12])
    } else {
        b.with_safe_default_protocol_versions()
    }
    .unwrap();
    let cfg = b
        .with_root_certificates(rustls::RootCertStore::empty())
        .with_no_client_auth();
    let name = ServerName::try_from(sni.to_owned()).unwrap();
    let mut c = rustls::ClientConnection::new(Arc::new(cfg), name).unwrap();
    let mut out = Vec::new();
    c.write_tls(&mut out).unwrap();
    out
}

/// 按 REALITY 客户端的做法把 (版本, 时间, shortId) 加密进会话 ID。
fn seal(frame: &mut [u8], server_priv: &[u8; 32], ver: [u8; 3], ts: u32, sid: [u8; 8]) {
    let random = extract_client_random(frame).unwrap();
    let pubkey = extract_client_public_key(frame).unwrap();
    // 客户端用自己的私钥算 ECDH；这里没有客户端私钥，借用对称性：服务端私钥 × 客户端公钥 = 同一个共享密钥
    let shared = perform_ecdh(server_priv, &pubkey).unwrap();
    let key = derive_auth_key(&shared, &random[..20], b"REALITY").unwrap();
    let mut plain = [0u8; 16];
    plain[..3].copy_from_slice(&ver);
    plain[4..8].copy_from_slice(&ts.to_be_bytes());
    plain[8..16].copy_from_slice(&sid);
    let mut aad = frame[HS..].to_vec();
    aad[39..71].fill(0);
    let sealed = encrypt_session_id(&plain, &key, &random[20..32], &aad).unwrap();
    frame[HS + 39..HS + 71].copy_from_slice(&sealed);
}

fn now() -> u32 {
    u32::try_from(
        std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .unwrap()
            .as_secs(),
    )
    .unwrap()
}

fn config() -> RealityServerConfig {
    RealityServerConfig {
        private_key: PRIV,
        short_ids: vec![SID],
        cert_name: "a.example".into(),
        max_time_diff: Some(60_000),
        min_client_version: None,
        max_client_version: None,
        cipher_suites: Vec::new(),
    }
}

fn validate(cfg: RealityServerConfig, frame: &[u8]) -> io::Result<()> {
    RealityServerConnection::new(cfg)
        .unwrap()
        .validate_client_hello(frame)
}

fn detail_of(r: io::Result<()>) -> (io::ErrorKind, Option<RejectDetail>) {
    let e = r.unwrap_err();
    (e.kind(), reject_detail(&e))
}

#[test]
fn auth_steps_carry_their_detail() {
    use io::ErrorKind::PermissionDenied as Denied;
    let base = client_hello("a.example", false, true);
    let sealed = |ver, ts, sid| {
        let mut f = base.clone();
        seal(&mut f, &PRIV, ver, ts, sid);
        f
    };
    // 全对：通过
    validate(config(), &sealed([1, 8, 0], now(), SID)).unwrap();
    // 会话 ID 解不开（普通浏览器或公钥不对）
    assert_eq!(
        detail_of(validate(config(), &base)),
        (Denied, Some(RejectDetail::Auth))
    );
    // shortId 不在名单
    let f = sealed([1, 8, 0], now(), [9; 8]);
    assert_eq!(
        detail_of(validate(config(), &f)),
        (Denied, Some(RejectDetail::ShortId))
    );
    // 时间偏差超限
    let f = sealed([1, 8, 0], now() - 600, SID);
    assert_eq!(
        detail_of(validate(config(), &f)),
        (Denied, Some(RejectDetail::TimeSkew))
    );
    // 客户端版本越界（低于下限、高于上限）
    let f = sealed([1, 8, 0], now(), SID);
    let mut c = config();
    c.min_client_version = Some([1, 9, 0]);
    assert_eq!(
        detail_of(validate(c, &f)),
        (Denied, Some(RejectDetail::ClientVer))
    );
    let mut c = config();
    c.max_client_version = Some([1, 7, 0]);
    assert_eq!(
        detail_of(validate(c, &f)),
        (Denied, Some(RejectDetail::ClientVer))
    );
}

#[test]
fn missing_x25519_share_is_forwarded_as_no_key_share() {
    let f = client_hello("a.example", false, false);
    // 改成 PermissionDenied：握手处理据此转给 dest（同 Go），而不是直接断开
    assert_eq!(
        detail_of(validate(config(), &f)),
        (
            io::ErrorKind::PermissionDenied,
            Some(RejectDetail::NoKeyShare)
        )
    );
}

fn target(dest: String) -> RealityServerTarget {
    RealityServerTarget {
        private_key: PRIV,
        short_ids: vec![SID],
        server_names: HashSet::from(["a.example".to_owned()]),
        dest,
        max_time_diff: None,
        cipher_suites: Vec::new(),
        xver: 0,
    }
}

async fn run(bytes: &[u8], dest: String) -> io::Result<RealityAccept<tokio::io::DuplexStream>> {
    let (mut cli, srv) = tokio::io::duplex(1 << 16);
    cli.write_all(bytes).await.unwrap();
    cli.shutdown().await.unwrap();
    let a = "127.0.0.1:1".parse().unwrap();
    let mut seen = 0usize;
    let r =
        super::setup_reality_server_stream_observed(srv, &target(dest), a, a, |h| seen = h.len())
            .await;
    if r.is_ok() {
        assert_eq!(seen, bytes.len(), "observe 拿到的是整条 ClientHello 记录");
    }
    r
}

fn forwarded_detail(r: io::Result<RealityAccept<tokio::io::DuplexStream>>) -> Option<RejectDetail> {
    match r {
        Ok(RealityAccept::Forwarded(_, why)) => reject_detail(&why),
        Ok(RealityAccept::Authenticated(_)) => panic!("不该认证通过"),
        Err(e) => panic!("不该直接失败: {e}"),
    }
}

#[tokio::test]
async fn handler_tags_not_tls_version_and_sni() {
    let l = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let dest = l.local_addr().unwrap().to_string();
    tokio::spawn(async move {
        let mut keep = Vec::new();
        while let Ok((c, _)) = l.accept().await {
            keep.push(c);
        }
    });
    // 读不出 ClientHello：直接失败，挂 NotTls
    let e = run(b"GET / HTTP/1.1\r\nHost: a\r\n\r\n", dest.clone())
        .await
        .err()
        .unwrap();
    assert_eq!(reject_detail(&e), Some(RejectDetail::NotTls));
    // 一个字节没收到就关：仍能认出是正常关闭（连接错误日志据此跳过）
    let e = run(b"", dest.clone()).await.err().unwrap();
    assert_eq!(reject_detail(&e), Some(RejectDetail::NotTls));
    let inner = e
        .get_ref()
        .and_then(|r| r.source())
        .and_then(|s| s.downcast_ref::<io::Error>())
        .unwrap();
    assert!(crate::is_clean_eof(inner));
    // 不支持 TLS 1.3、SNI 不在名单：转给 dest，分别记 Version、Sni
    let r = run(&client_hello("a.example", true, true), dest.clone()).await;
    assert_eq!(forwarded_detail(r), Some(RejectDetail::Version));
    let r = run(&client_hello("b.example", false, true), dest.clone()).await;
    assert_eq!(forwarded_detail(r), Some(RejectDetail::Sni));
}
