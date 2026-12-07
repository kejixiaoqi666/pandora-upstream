//! ShadowTLS v3 入站：手写客户端 + 假诱饵站点，测认证切换、HMAC 链、内层经典 ss 回显、
//! 认证失败整条转诱饵、strict 下诱饵非 TLS1.3 转诱饵、切换后篡改回 alert；配置口径同 Go Validate。

use std::net::SocketAddr;

use hmac::Mac;
use serde_json::json;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::{TcpListener, TcpStream};
use tokio::sync::mpsc;

use super::shadowtls::hello::{
    self, ALERT, APP_DATA, HEADER, HMAC_HEADER, HmacSha1, client, kdf, mac, read_frame, sum4,
};
use super::ssaead::Method;
use super::ssaead::tcp::client as ss;
use super::tests_transport::{T, U1, echo, start_proto};
use super::*;

const PW: &str = "outer-secret";
const SR: [u8; 32] = [0x5a; 32];
const DECOY_DATA: &[u8] = b"decoy-finished";

/// 假诱饵：收一条 ClientHello（转给测试看），回 ServerHello + 一条应用数据，之后收到的记录也转给测试。
async fn decoy(tls13: bool) -> (SocketAddr, mpsc::UnboundedReceiver<Vec<u8>>) {
    set_block_private_destinations(false);
    let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let a = l.local_addr().unwrap();
    let (tx, rx) = mpsc::unbounded_channel();
    tokio::spawn(async move {
        while let Ok((mut s, _)) = l.accept().await {
            let tx = tx.clone();
            tokio::spawn(async move {
                let Ok(ch) = read_frame(&mut s).await else {
                    return;
                };
                let _ = tx.send(ch);
                let mut out = client::server_hello(SR, tls13);
                out.extend_from_slice(&[APP_DATA, 3, 3, 0, 14]);
                out.extend_from_slice(DECOY_DATA);
                let _ = s.write_all(&out).await;
                while let Ok(f) = read_frame(&mut s).await {
                    let _ = tx.send(f);
                }
            });
        }
    });
    (a, rx)
}

fn chain(tag: &[u8]) -> HmacSha1 {
    let mut m = mac(PW);
    m.update(&SR);
    m.update(tag);
    m
}

/// 链上加签一条应用数据记录（HMAC 并入链）。
fn signed(m: &mut HmacSha1, data: &[u8]) -> Vec<u8> {
    m.update(data);
    let h = sum4(m);
    m.update(&h);
    let mut f = vec![APP_DATA, 3, 3];
    f.extend_from_slice(&u16::try_from(data.len() + 4).unwrap().to_be_bytes());
    f.extend_from_slice(&h);
    f.extend_from_slice(data);
    f
}

fn addr(a: SocketAddr) -> Vec<u8> {
    let mut v = Vec::new();
    target::Target::write_addr(a, &mut v);
    v
}

/// 走完外层握手：返回连接、客户端写链（"C"）与服务端读链（"S"）。
async fn handshake(port: u16, first: &[u8]) -> (TcpStream, HmacSha1, HmacSha1) {
    let mut s = TcpStream::connect(("127.0.0.1", port)).await.unwrap();
    s.write_all(&client::client_hello(PW, "decoy.test"))
        .await
        .unwrap();
    let sh = tokio::time::timeout(T, read_frame(&mut s))
        .await
        .unwrap()
        .unwrap();
    assert_eq!(hello::server_random(&sh), Some(SR));
    // 握手期诱饵的应用数据：异或 kdf 并带 ServerRandom 链的 HMAC
    let f = tokio::time::timeout(T, read_frame(&mut s))
        .await
        .unwrap()
        .unwrap();
    assert_eq!(f[0], APP_DATA);
    let mut w = mac(PW);
    w.update(&SR);
    w.update(&f[HMAC_HEADER..]);
    assert_eq!(sum4(&w), f[HEADER..HMAC_HEADER]);
    let key = kdf(PW, &SR);
    let plain: Vec<u8> = f[HMAC_HEADER..]
        .iter()
        .enumerate()
        .map(|(i, b)| b ^ key[i % 32])
        .collect();
    assert_eq!(plain, DECOY_DATA);
    let mut c = chain(b"C");
    s.write_all(&signed(&mut c, first)).await.unwrap();
    (s, c, chain(b"S"))
}

/// 读服务端记录，验链、去头，喂给 ss 解码器，直到攒够 want 字节。
async fn read_inner(
    s: &mut TcpStream,
    rd: &mut HmacSha1,
    r: &mut ss::Reader,
    want: usize,
) -> Vec<u8> {
    let mut got = Vec::new();
    let mut pending = Vec::new();
    while got.len() < want {
        let f = tokio::time::timeout(T, read_frame(s))
            .await
            .unwrap()
            .unwrap();
        assert_eq!(f[0], APP_DATA);
        rd.update(&f[HMAC_HEADER..]);
        let h = sum4(rd);
        rd.update(&h);
        assert_eq!(h, f[HEADER..HMAC_HEADER], "服务端链 HMAC 不对");
        pending.extend_from_slice(&f[HMAC_HEADER..]);
        // ss 解码器要整块喂：攒到能解为止
        let out = r.feed(&std::mem::take(&mut pending));
        got.extend(out);
    }
    got
}

#[tokio::test(flavor = "multi_thread")]
async fn shadowtls_v3_roundtrip_and_tamper() {
    let e = echo().await;
    let (d, mut seen) = decoy(true).await;
    let m = Method::parse("aes-256-gcm").unwrap();
    let (_k, a) = start_proto(
        "shadowtls",
        json!({"password": PW, "server": d.to_string()}),
    );
    let mut first = addr(e);
    first.extend_from_slice(b"hello");
    let (req, mut wc) = ss::request(m, U1, &first);
    let (mut s, mut c, mut rd) = handshake(a.port(), &req).await;
    // 诱饵只见到 ClientHello 原文
    assert_eq!(
        seen.recv().await.unwrap(),
        client::client_hello(PW, "decoy.test")
    );
    let mut r = ss::Reader::new(m, U1);
    assert_eq!(read_inner(&mut s, &mut rd, &mut r, 5).await, b"hello");
    // 链接着往下走：第二条内层数据
    let mut more = Vec::new();
    wc.seal_into(&5u16.to_be_bytes(), &mut more);
    wc.seal_into(b"again", &mut more);
    s.write_all(&signed(&mut c, &more)).await.unwrap();
    assert_eq!(read_inner(&mut s, &mut rd, &mut r, 5).await, b"again");
    // HMAC 对不上：回 alert 并断
    let mut bad = signed(&mut c, b"xxxx");
    bad[HEADER] ^= 1;
    s.write_all(&bad).await.unwrap();
    let f = tokio::time::timeout(T, read_frame(&mut s))
        .await
        .unwrap()
        .unwrap();
    assert_eq!(f[0], ALERT);
    let mut rest = Vec::new();
    assert!(
        tokio::time::timeout(T, s.read_to_end(&mut rest))
            .await
            .is_ok()
    );
}

/// 不经认证切换：客户端收到的诱饵记录原样不改。
async fn expect_passthrough(port: u16, hello_bytes: &[u8]) {
    let mut s = TcpStream::connect(("127.0.0.1", port)).await.unwrap();
    s.write_all(hello_bytes).await.unwrap();
    let sh = tokio::time::timeout(T, read_frame(&mut s))
        .await
        .unwrap()
        .unwrap();
    assert_eq!(hello::server_random(&sh), Some(SR));
    let f = tokio::time::timeout(T, read_frame(&mut s))
        .await
        .unwrap()
        .unwrap();
    assert_eq!(&f[HEADER..], DECOY_DATA, "应原样转诱饵");
    // 之后客户端发的也原样到诱饵
    s.write_all(&[APP_DATA, 3, 3, 0, 3, 1, 2, 3]).await.unwrap();
}

#[tokio::test(flavor = "multi_thread")]
async fn shadowtls_wrong_password_and_strict_go_to_decoy() {
    let (d, mut seen) = decoy(true).await;
    let (_k, a) = start_proto(
        "shadowtls",
        json!({"password": PW, "server": d.to_string()}),
    );
    let wrong = client::client_hello("other", "decoy.test");
    expect_passthrough(a.port(), &wrong).await;
    assert_eq!(seen.recv().await.unwrap(), wrong);
    assert_eq!(
        seen.recv().await.unwrap(),
        vec![APP_DATA, 3, 3, 0, 3, 1, 2, 3]
    );
    // strict：诱饵不报 TLS1.3，认证过也整条转诱饵
    let (d2, _seen2) = decoy(false).await;
    let (_k2, a2) = start_proto(
        "shadowtls",
        json!({"password": PW, "server": d2.to_string(), "strict": true}),
    );
    expect_passthrough(a2.port(), &client::client_hello(PW, "decoy.test")).await;
}

#[test]
fn shadowtls_config_rules() {
    let e = |raw: serde_json::Value| {
        shadowtls::parse_spec(raw.as_object().unwrap())
            .err()
            .unwrap_or_default()
    };
    assert!(e(json!({"network": "udp", "password": "p", "server": "a.com"})).contains("tcp only"));
    assert!(e(json!({"version": 2, "password": "p", "server": "a.com"})).contains("version 3"));
    assert!(e(json!({"password": "  ", "server": "a.com"})).contains("password"));
    assert!(e(json!({"password": "p"})).contains("handshake server"));
    assert!(
        e(json!({"password": "p", "server": "a.com", "method": "2022-blake3-aes-128-gcm"}))
            .contains("经典 AEAD")
    );
    let ok = shadowtls::parse_spec(
        json!({"password": "p", "handshake_server": "a.com", "version": 3.0})
            .as_object()
            .unwrap(),
    )
    .unwrap();
    assert_eq!(ok.method, Method::parse("aes-256-gcm").unwrap());
    assert!(format!("{:?}", ok.shadowtls.unwrap()).contains("Domain(\"a.com\", 443)"));
}
