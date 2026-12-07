//! 经典 Shadowsocks AEAD：与 shadowsocks-rust 客户端互通（aes-128/256-gcm、chacha20），
//! aes-192-gcm 与 xchacha20 用手写客户端；另测重放、排空、UoT。

use std::net::SocketAddr;
use std::time::Duration;

use pdnd_node::{InboundConfig, Kernel, User};
use serde_json::json;
use shadowsocks::ProxyClientStream;
use shadowsocks::config::{ServerConfig, ServerType};
use shadowsocks::context::Context;
use shadowsocks::crypto::CipherKind;
use shadowsocks::relay::socks5::Address;
use shadowsocks::relay::udprelay::ProxySocket;
use shadowsocks::relay::udprelay::options::UdpSocketControlData;
use shadowsocks::relay::udprelay::proxy_socket::UdpSocketType;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::{TcpListener, TcpStream, UdpSocket};

use super::*;
use crate::ssaead::Method;
use crate::ssaead::tcp::client;

const T: Duration = Duration::from_secs(5);
const U1: &str = "5f8c6a2e-3b1d-4c7a-9e2f-0a1b2c3d4e5f";
const U2: &str = "0e6e2c86-9f6b-4c43-8d1a-6c5bd1b8e6aa";

fn free_port() -> u16 {
    crate::free_test_port()
}

fn inbound(tag: &str, port: u16, method: &str) -> InboundConfig {
    InboundConfig {
        tag: tag.into(),
        listen: "127.0.0.1".into(),
        protocol: "shadowsocks".into(),
        port,
        raw: json!({ "method": method }).as_object().unwrap().clone(),
    }
}

fn user(id: i64, uuid: &str) -> User {
    User {
        id,
        uuid: uuid.into(),
        ..User::default()
    }
}

fn cfg(port: u16, pw: &str, kind: CipherKind) -> ServerConfig {
    ServerConfig::new(SocketAddr::from(([127, 0, 0, 1], port)), pw, kind).unwrap()
}

async fn echo_tcp() -> SocketAddr {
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

async fn echo_udp() -> SocketAddr {
    let s = UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let a = s.local_addr().unwrap();
    tokio::spawn(async move {
        let mut buf = vec![0u8; 65536];
        while let Ok((n, from)) = s.recv_from(&mut buf).await {
            let _ = s.send_to(&buf[..n], from).await;
        }
    });
    a
}

async fn roundtrip(
    c: &ServerConfig,
    target: SocketAddr,
    payload: &[u8],
) -> std::io::Result<Vec<u8>> {
    let ctx = Context::new_shared(ServerType::Local);
    let mut s = ProxyClientStream::connect(ctx, c, Address::SocketAddress(target)).await?;
    // 客户端库首包超过一块会触发它自己的断言：先写一小段
    let first = payload.len().min(1000);
    s.write_all(&payload[..first]).await?;
    s.write_all(&payload[first..]).await?;
    let mut back = vec![0u8; payload.len()];
    tokio::time::timeout(T, s.read_exact(&mut back)).await??;
    Ok(back)
}

fn socks_addr(a: SocketAddr) -> Vec<u8> {
    let mut v = Vec::new();
    crate::target::Target::write_addr(a, &mut v);
    v
}

/// 手写客户端：发请求（首块 = 地址 + 数据），读回 want 字节。
async fn raw_roundtrip(
    port: u16,
    m: Method,
    pw: &str,
    first: &[u8],
    want: usize,
) -> Option<Vec<u8>> {
    let (req, _) = client::request(m, pw, first);
    raw_send(port, m, pw, &req, want).await
}

async fn raw_send(port: u16, m: Method, pw: &str, req: &[u8], want: usize) -> Option<Vec<u8>> {
    let mut s = TcpStream::connect(("127.0.0.1", port)).await.unwrap();
    s.write_all(req).await.unwrap();
    let mut r = client::Reader::new(m, pw);
    let mut got = Vec::new();
    let mut buf = vec![0u8; 65536];
    while got.len() < want {
        match tokio::time::timeout(Duration::from_millis(800), s.read(&mut buf)).await {
            Ok(Ok(n)) if n > 0 => got.extend(r.feed(&buf[..n])),
            _ => return None,
        }
    }
    Some(got)
}

fn setup() -> NativeKernel {
    set_block_private_destinations(false);
    NativeKernel::new()
}

#[tokio::test(flavor = "multi_thread")]
async fn tcp_interop_all_methods() {
    let mut k = setup();
    let echo = echo_tcp().await;
    let big: Vec<u8> = (0..200_000u32).map(|i| i as u8).collect();
    for (method, kind) in [
        ("aes-128-gcm", CipherKind::AES_128_GCM),
        ("aes-256-gcm", CipherKind::AES_256_GCM),
        ("chacha20-ietf-poly1305", CipherKind::CHACHA20_POLY1305),
    ] {
        let port = free_port();
        let tag = format!("n{port}");
        k.apply_inbound_with_users(&inbound(&tag, port, method), &[user(1, U1), user(2, U2)])
            .unwrap();
        k.inbound_ready(&tag).unwrap();
        assert_eq!(
            roundtrip(&cfg(port, U1, kind), echo, b"hello")
                .await
                .unwrap(),
            b"hello"
        );
        assert_eq!(
            roundtrip(&cfg(port, U2, kind), echo, &big).await.unwrap(),
            big,
            "{method}"
        );
        tokio::time::sleep(Duration::from_millis(100)).await;
        let tr = k.get_traffic(&tag).unwrap();
        assert_eq!(
            tr.iter()
                .map(|t| (t.id, t.upload, t.download))
                .collect::<Vec<_>>(),
            vec![(1, 5, 5), (2, 200_000, 200_000)],
            "{method}"
        );
        // 口令区分大小写：大写 UUID 不是同一个用户，连接被排空
        assert!(
            roundtrip(&cfg(port, &U1.to_uppercase(), kind), echo, b"x")
                .await
                .is_err()
        );
    }
    // 手写客户端覆盖 aes-192-gcm 与 xchacha20
    for method in ["aes-192-gcm", "xchacha20-ietf-poly1305"] {
        let port = free_port();
        k.apply_inbound_with_users(&inbound(&format!("r{port}"), port, method), &[user(1, U1)])
            .unwrap();
        let m = Method::parse(method).unwrap();
        let mut first = socks_addr(echo);
        first.extend_from_slice(b"abc");
        assert_eq!(
            raw_roundtrip(port, m, U1, &first, 3).await.unwrap(),
            b"abc",
            "{method}"
        );
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn tcp_replay_and_bad_port_drained() {
    let mut k = setup();
    let echo = echo_tcp().await;
    let port = free_port();
    k.apply_inbound_with_users(&inbound("n", port, "aes-128-gcm"), &[user(1, U1)])
        .unwrap();
    let m = Method::parse("aes-128-gcm").unwrap();
    let mut first = socks_addr(echo);
    first.extend_from_slice(b"once");
    let (req, _) = client::request(m, U1, &first);
    assert_eq!(raw_send(port, m, U1, &req, 4).await.unwrap(), b"once");
    // 原样重放：salt 已记，读不到任何回包
    assert!(raw_send(port, m, U1, &req, 1).await.is_none());
    // 端口 0 的普通目标：拒绝
    let zero = socks_addr(SocketAddr::from(([127, 0, 0, 1], 0)));
    assert!(raw_roundtrip(port, m, U1, &zero, 1).await.is_none());
    // 删人后连不上，还在的用户照常
    k.add_users("n", &[user(2, U2)]).unwrap();
    k.del_users("n", &[U1.to_owned()]).unwrap();
    let kind = CipherKind::AES_128_GCM;
    assert!(roundtrip(&cfg(port, U1, kind), echo, b"x").await.is_err());
    assert_eq!(
        roundtrip(&cfg(port, U2, kind), echo, b"ok").await.unwrap(),
        b"ok"
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn udp_interop_and_replay() {
    let mut k = setup();
    let port = free_port();
    k.apply_inbound_with_users(
        &inbound("n", port, "aes-256-gcm"),
        &[user(1, U1), user(2, U2)],
    )
    .unwrap();
    let echo = echo_udp().await;
    let server: SocketAddr = ([127, 0, 0, 1], port).into();
    for (id, u) in [(1u8, U1), (2, U2)] {
        let c = cfg(port, u, CipherKind::AES_256_GCM);
        let raw = UdpSocket::bind("127.0.0.1:0").await.unwrap();
        let sock = ProxySocket::from_socket(
            UdpSocketType::Client,
            Context::new_shared(ServerType::Local),
            &c,
            shadowsocks::net::UdpSocket::from(raw),
        );
        let target = Address::SocketAddress(echo);
        for i in 0..3u8 {
            let msg = [id, i, 7, 7];
            sock.send_to_with_ctrl(server, &target, &UdpSocketControlData::default(), &msg)
                .await
                .unwrap();
            let mut buf = vec![0u8; 2048];
            let (n, _, from, _) = tokio::time::timeout(T, sock.recv_from(&mut buf))
                .await
                .unwrap()
                .unwrap();
            assert_eq!(&buf[..n], &msg);
            assert_eq!(from, target);
        }
    }
    // 手写包原样发两次：第二次 salt 重放，没有回包
    let m = Method::parse("aes-256-gcm").unwrap();
    let mut pkt = Vec::new();
    crate::ssaead::udp::encode(m, &m.master_key(U1), echo, b"dup!", &mut pkt);
    let s = UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let mut buf = vec![0u8; 2048];
    s.send_to(&pkt, server).await.unwrap();
    let (n, _) = tokio::time::timeout(T, s.recv_from(&mut buf))
        .await
        .unwrap()
        .unwrap();
    let mut body = buf[m.salt_len()..n].to_vec();
    let sub = m.subkey(&m.master_key(U1), &buf[..m.salt_len()]);
    assert!(m.aead(&sub).open(0, &mut body));
    assert!(body[..body.len() - 16].ends_with(b"dup!"));
    s.send_to(&pkt, server).await.unwrap();
    assert!(
        tokio::time::timeout(Duration::from_millis(300), s.recv_from(&mut buf))
            .await
            .is_err()
    );
    tokio::time::sleep(Duration::from_millis(100)).await;
    let tr = k.get_traffic("n").unwrap();
    assert_eq!(
        tr.iter()
            .map(|t| (t.id, t.upload, t.download))
            .collect::<Vec<_>>(),
        vec![(1, 16, 16), (2, 12, 12)]
    );
    assert_eq!(k.online_ips("n").len(), 2);
    k.del_inbound("n").unwrap();
}

/// UDP 按 QUIC SNI 分流：头两个 Initial 攒在闸门里，SNI 命中 block 一起丢，否则按原顺序发出。
#[tokio::test(flavor = "multi_thread")]
async fn udp_quic_sni_routing() {
    let mut k = setup();
    let port = free_port();
    let mut ib = inbound("n", port, "aes-256-gcm");
    ib.raw.insert(
        "routes".into(),
        json!([{"matcher": {"domain_suffix": "blocked.test"}, "outbound": "block"}]),
    );
    k.apply_inbound_with_users(&ib, &[user(1, U1)]).unwrap();
    let echo = echo_udp().await;
    let server: SocketAddr = ([127, 0, 0, 1], port).into();
    let target = Address::SocketAddress(echo);
    let c = cfg(port, U1, CipherKind::AES_256_GCM);
    for (sni, pass) in [("x.blocked.test", false), ("video.example.com", true)] {
        // 每轮换客户端端口：新会话
        let raw = UdpSocket::bind("127.0.0.1:0").await.unwrap();
        let sock = ProxySocket::from_socket(
            UdpSocketType::Client,
            Context::new_shared(ServerType::Local),
            &c,
            shadowsocks::net::UdpSocket::from(raw),
        );
        let pkts = crate::sniff::tests::two_initials(1, sni);
        for p in &pkts {
            sock.send_to_with_ctrl(server, &target, &UdpSocketControlData::default(), p)
                .await
                .unwrap();
        }
        let mut buf = vec![0u8; 4096];
        if !pass {
            let r = tokio::time::timeout(Duration::from_millis(500), sock.recv_from(&mut buf));
            assert!(r.await.is_err(), "{sni} 应被拦");
            continue;
        }
        let mut got = Vec::new();
        for _ in &pkts {
            let (n, ..) = tokio::time::timeout(T, sock.recv_from(&mut buf))
                .await
                .unwrap()
                .unwrap();
            got.push(buf[..n].to_vec());
        }
        // 新会话的头几个包走慢路径（多线程试解），到闸门的先后可能互换；放行顺序由闸门单测管
        got.sort();
        let mut want = pkts.to_vec();
        want.sort();
        assert_eq!(got, want, "{sni}");
    }
    tokio::time::sleep(Duration::from_millis(100)).await;
    let tr = k.get_traffic("n").unwrap();
    assert_eq!(tr[0].upload, 2400, "被拦的包不计上行");
}

/// UoT v2（connect 与非 connect）与 v1。
#[tokio::test(flavor = "multi_thread")]
async fn uot_over_tcp() {
    let mut k = setup();
    let port = free_port();
    k.apply_inbound_with_users(
        &inbound("n", port, "chacha20-ietf-poly1305"),
        &[user(1, U1)],
    )
    .unwrap();
    let echo = echo_udp().await;
    let m = Method::parse("chacha20-ietf-poly1305").unwrap();
    let magic = |host: &str| {
        let mut v = vec![3, u8::try_from(host.len()).unwrap()];
        v.extend_from_slice(host.as_bytes());
        v.extend_from_slice(&[0, 0]);
        v
    };
    let uot_addr = |a: SocketAddr| {
        let SocketAddr::V4(v4) = a else {
            unreachable!()
        };
        let mut v = vec![0];
        v.extend_from_slice(&v4.ip().octets());
        v.extend_from_slice(&v4.port().to_be_bytes());
        v
    };
    let frame = |data: &[u8]| {
        let mut v = u16::try_from(data.len()).unwrap().to_be_bytes().to_vec();
        v.extend_from_slice(data);
        v
    };

    // v2 connect：头 isConnect=1 + SOCKS 目标，之后每包 u16 长度 | 数据
    let mut first = magic(crate::uot::MAGIC_V2);
    first.push(1);
    first.extend(socks_addr(echo));
    first.extend(frame(b"ping"));
    let got = raw_roundtrip(port, m, U1, &first, 6).await.unwrap();
    assert_eq!(got, frame(b"ping"));

    // v2 非 connect：每包带 UoT 地址，回包也带
    let mut first = magic(crate::uot::MAGIC_V2);
    first.push(0);
    first.extend(socks_addr(echo));
    first.extend(uot_addr(echo));
    first.extend(frame(b"pong"));
    let want: Vec<u8> = [uot_addr(echo), frame(b"pong")].concat();
    assert_eq!(
        raw_roundtrip(port, m, U1, &first, want.len())
            .await
            .unwrap(),
        want
    );

    // v1：没有请求头
    let mut first = magic(crate::uot::MAGIC_V1);
    first.extend(uot_addr(echo));
    first.extend(frame(b"v1"));
    let want: Vec<u8> = [uot_addr(echo), frame(b"v1")].concat();
    assert_eq!(
        raw_roundtrip(port, m, U1, &first, want.len())
            .await
            .unwrap(),
        want
    );

    tokio::time::sleep(Duration::from_millis(100)).await;
    let tr = k.get_traffic("n").unwrap();
    assert_eq!((tr[0].upload, tr[0].download), (10, 10));
}
