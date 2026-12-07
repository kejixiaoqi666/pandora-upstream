//! SS2022 的 UoT（sing 魔术地址 v1 / v2）：shadowsocks-rust 客户端连魔术地址，之后按 UoT 帧收发 UDP。
//! 对应面板能力 `ss_uot_v1`（经典 AEAD 的同款用例在 tests_ssaead.rs）。

use std::net::SocketAddr;
use std::time::Duration;

use pdnd_node::{InboundConfig, Kernel, User};
use serde_json::json;
use shadowsocks::ProxyClientStream;
use shadowsocks::config::{ServerConfig, ServerType};
use shadowsocks::context::Context;
use shadowsocks::crypto::CipherKind;
use shadowsocks::relay::socks5::Address;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::UdpSocket;

use crate::{NativeKernel, set_block_private_destinations, uot};

const T: Duration = Duration::from_secs(5);
const IPSK: [u8; 16] = [7u8; 16];
const U1: &str = "6a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d";

fn b64(v: &[u8]) -> String {
    base64::Engine::encode(&base64::engine::general_purpose::STANDARD, v)
}

fn user(conns: u32) -> User {
    User {
        id: 1,
        uuid: U1.into(),
        conn_limit: conns,
        ..User::default()
    }
}

/// 起一个 SS2022 入站（只听 IPv4），返回内核与地址。
fn start(conns: u32) -> (NativeKernel, SocketAddr) {
    set_block_private_destinations(false);
    let port = crate::free_test_port();
    let mut k = NativeKernel::new();
    let cfg = InboundConfig {
        tag: "uot".into(),
        listen: "127.0.0.1".into(),
        protocol: "shadowsocks".into(),
        port,
        raw: json!({"method": "2022-blake3-aes-128-gcm", "password": b64(&IPSK)})
            .as_object()
            .unwrap()
            .clone(),
    };
    k.apply_inbound_with_users(&cfg, &[user(conns)]).unwrap();
    (k, SocketAddr::from(([127, 0, 0, 1], port)))
}

async fn echo_udp() -> SocketAddr {
    let s = UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let a = s.local_addr().unwrap();
    tokio::spawn(async move {
        let mut b = vec![0u8; 2048];
        while let Ok((n, from)) = s.recv_from(&mut b).await {
            let _ = s.send_to(&b[..n], from).await;
        }
    });
    a
}

/// 连上魔术地址（端口 0）。
async fn dial(server: SocketAddr, magic: &str) -> ProxyClientStream<shadowsocks::net::TcpStream> {
    let upsk = super::crypto_user_psk(U1, IPSK.len());
    let cfg = ServerConfig::new(
        server,
        format!("{}:{}", b64(&IPSK), b64(&upsk)),
        CipherKind::AEAD2022_BLAKE3_AES_128_GCM,
    )
    .unwrap();
    ProxyClientStream::connect(
        Context::new_shared(ServerType::Local),
        &cfg,
        Address::DomainNameAddress(magic.into(), 0),
    )
    .await
    .unwrap()
}

/// SOCKS 地址（v2 请求头里的目标）。
fn socks_addr(a: SocketAddr) -> Vec<u8> {
    let mut v = Vec::new();
    crate::target::Target::write_addr(a, &mut v);
    v
}

/// UoT 每包地址（sing 口径：0 = IPv4）。
fn uot_addr(a: SocketAddr) -> Vec<u8> {
    let SocketAddr::V4(v4) = a else {
        unreachable!()
    };
    let mut v = vec![0];
    v.extend_from_slice(&v4.ip().octets());
    v.extend_from_slice(&v4.port().to_be_bytes());
    v
}

fn frame(data: &[u8]) -> Vec<u8> {
    let mut v = u16::try_from(data.len()).unwrap().to_be_bytes().to_vec();
    v.extend_from_slice(data);
    v
}

async fn read_n<S: tokio::io::AsyncRead + Unpin>(s: &mut S, n: usize) -> Vec<u8> {
    let mut b = vec![0u8; n];
    tokio::time::timeout(T, s.read_exact(&mut b))
        .await
        .expect("读超时")
        .expect("读失败");
    b
}

#[tokio::test(flavor = "multi_thread")]
async fn ss2022_uot_v2_connect_and_packet() {
    let (mut k, server) = start(0);
    let echo = echo_udp().await;

    // v2 connect：头 isConnect=1 + 目标，之后每包 u16 长度 | 数据；同一条流来回两次
    let mut s = dial(server, uot::MAGIC_V2).await;
    let mut req = vec![1];
    req.extend(socks_addr(echo));
    req.extend(frame(b"ping"));
    s.write_all(&req).await.unwrap();
    assert_eq!(read_n(&mut s, 6).await, frame(b"ping"));
    s.write_all(&frame(b"again")).await.unwrap();
    assert_eq!(read_n(&mut s, 7).await, frame(b"again"));
    drop(s);

    // v2 非 connect：每包带 UoT 地址，回包也带
    let mut s = dial(server, uot::MAGIC_V2).await;
    let mut req = vec![0];
    req.extend(socks_addr(echo));
    req.extend(uot_addr(echo));
    req.extend(frame(b"pong"));
    s.write_all(&req).await.unwrap();
    let want = [uot_addr(echo), frame(b"pong")].concat();
    assert_eq!(read_n(&mut s, want.len()).await, want);
    drop(s);

    tokio::time::sleep(Duration::from_millis(200)).await;
    let tr = k.get_traffic("uot").unwrap();
    // 只按 UDP 载荷计：ping + again + pong
    assert_eq!((tr[0].upload, tr[0].download), (13, 13));
}

#[tokio::test(flavor = "multi_thread")]
async fn ss2022_uot_v1() {
    let (_k, server) = start(0);
    let echo = echo_udp().await;
    // v1：没有请求头，每包带地址
    let mut s = dial(server, uot::MAGIC_V1).await;
    let mut req = uot_addr(echo);
    req.extend(frame(b"v1"));
    s.write_all(&req).await.unwrap();
    let want = [uot_addr(echo), frame(b"v1")].concat();
    assert_eq!(read_n(&mut s, want.len()).await, want);
}

/// UoT 会话占一个连接数名额（同 Go：每个 UDP 会话算一条）；会话关掉后名额归还。
#[tokio::test(flavor = "multi_thread")]
async fn ss2022_uot_counts_conn_limit() {
    let (_k, server) = start(1);
    let echo = echo_udp().await;
    let open = |tag: &'static [u8]| async move {
        let mut s = dial(server, uot::MAGIC_V2).await;
        let mut req = vec![1];
        req.extend(socks_addr(echo));
        req.extend(frame(tag));
        s.write_all(&req).await.ok()?;
        let mut b = vec![0u8; 2 + tag.len()];
        tokio::time::timeout(Duration::from_millis(800), s.read_exact(&mut b))
            .await
            .ok()?
            .ok()?;
        Some(s)
    };
    let first = open(b"a").await.expect("第一个会话");
    assert!(open(b"b").await.is_none(), "第二个会话应超连接数");
    drop(first);
    tokio::time::sleep(Duration::from_millis(300)).await;
    assert!(open(b"c").await.is_some(), "关掉后名额应归还");
}
