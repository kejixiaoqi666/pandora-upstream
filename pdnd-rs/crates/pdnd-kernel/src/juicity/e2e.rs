//! juicity 端到端用例：quinn 写的最小客户端经 QUIC 连节点，认证后跑 TCP 流与 UDP 流。

use std::net::SocketAddr;
use std::sync::Arc;

use pdnd_node::{InboundConfig, Kernel, User};
use pdnd_reality::rustls::{self, ClientConfig};
use serde_json::json;
use tokio::io::AsyncReadExt;

use super::conn::read_addr;
use crate::NativeKernel;
use crate::connerr::tests::{Cap, kernel, wait_lines};
use crate::connerr::{Category, Stage};
use crate::target::Target;
use crate::tests_transport::{T, U1, echo};

fn raw() -> serde_json::Value {
    let c = rcgen::generate_simple_self_signed(vec!["example.test".into()]).unwrap();
    json!({"cert_mode": "self", "cert_pem": c.cert.pem(), "key_pem": c.signing_key.serialize_pem()})
}

fn cfg(port: u16, raw: &serde_json::Value) -> InboundConfig {
    InboundConfig {
        tag: "ju".into(),
        listen: "127.0.0.1".into(),
        protocol: "juicity".into(),
        port,
        raw: raw.as_object().unwrap().clone(),
    }
}

fn user() -> User {
    User {
        id: 1,
        uuid: U1.into(),
        ..User::default()
    }
}

fn start() -> (NativeKernel, SocketAddr) {
    let port = crate::free_test_port();
    let mut k = NativeKernel::new();
    k.apply_inbound_with_users(&cfg(port, &raw()), &[user()])
        .unwrap();
    (k, SocketAddr::from(([127, 0, 0, 1], port)))
}

struct Client {
    conn: quinn::Connection,
    _ep: quinn::Endpoint,
}

/// QUIC 握手（不验证书）。
async fn dial(a: SocketAddr) -> Client {
    let mut tls =
        ClientConfig::builder_with_provider(Arc::new(rustls::crypto::ring::default_provider()))
            .with_protocol_versions(&[&rustls::version::TLS13])
            .unwrap()
            .dangerous()
            .with_custom_certificate_verifier(Arc::new(crate::tests_tls::AnyCert))
            .with_no_client_auth();
    tls.alpn_protocols = vec![b"h3".to_vec()];
    let qc = quinn::crypto::rustls::QuicClientConfig::try_from(tls).unwrap();
    let mut ep = quinn::Endpoint::client("127.0.0.1:0".parse().unwrap()).unwrap();
    ep.set_default_client_config(quinn::ClientConfig::new(Arc::new(qc)));
    let conn = tokio::time::timeout(T, ep.connect(a, "example.test").unwrap())
        .await
        .expect("握手超时")
        .unwrap();
    Client { conn, _ep: ep }
}

impl Client {
    /// 发认证流；`good` 为 false 时把 token 改坏一位。
    async fn auth_as(&self, uuid: &str, good: bool) {
        let id = crate::vless::parse_uuid(uuid).unwrap();
        let mut token = [0u8; 32];
        self.conn
            .export_keying_material(&mut token, &id, crate::tuic::uuid_str(&id).as_bytes())
            .unwrap();
        if !good {
            token[31] ^= 1;
        }
        let mut msg = vec![0, 0];
        msg.extend_from_slice(&id);
        msg.extend_from_slice(&token);
        self.uni(&msg).await;
    }

    async fn auth(&self) {
        self.auth_as(U1, true).await;
    }

    async fn uni(&self, msg: &[u8]) {
        let mut s = self.conn.open_uni().await.unwrap();
        s.write_all(msg).await.unwrap();
        s.finish().unwrap();
    }

    /// 等节点关连接，返回关闭码与原因。
    async fn close_reason(&self) -> (u64, String) {
        match tokio::time::timeout(T * 3, self.conn.closed())
            .await
            .expect("等关连接超时")
        {
            quinn::ConnectionError::ApplicationClosed(c) => (
                c.error_code.into_inner(),
                String::from_utf8_lossy(&c.reason).into_owned(),
            ),
            other => panic!("不是应用层关闭: {other}"),
        }
    }

    /// 开一条双向流并写请求头（网络类型 + 地址）。
    async fn open(&self, network: u8, addr: &[u8]) -> (quinn::SendStream, quinn::RecvStream) {
        let (mut s, r) = self.conn.open_bi().await.unwrap();
        let mut req = vec![network];
        req.extend_from_slice(addr);
        s.write_all(&req).await.unwrap();
        (s, r)
    }

    async fn echo_once(&self, addr: &[u8], data: &[u8]) {
        let (mut s, mut r) = self.open(1, addr).await;
        s.write_all(data).await.unwrap();
        let mut back = vec![0u8; data.len()];
        tokio::time::timeout(T * 4, r.read_exact(&mut back))
            .await
            .expect("回显超时")
            .unwrap();
        assert!(back == data);
        s.finish().unwrap();
        // 任何一个方向结束，节点把两端都收尾
        let rest = tokio::time::timeout(T, r.read_to_end(16))
            .await
            .unwrap()
            .unwrap();
        assert!(rest.is_empty());
    }

    /// 流被节点收掉（没有数据）。
    async fn expect_closed(&self, network: u8, addr: &[u8]) {
        let (_s, mut r) = self.open(network, addr).await;
        let got = tokio::time::timeout(T * 2, r.read_to_end(16))
            .await
            .expect("等流关闭超时");
        assert!(got.map_or(true, |b| b.is_empty()));
    }
}

fn addr(a: SocketAddr) -> Vec<u8> {
    let mut out = Vec::new();
    Target::write_addr(a, &mut out);
    out
}

fn domain(host: &str, port: u16) -> Vec<u8> {
    let mut d = vec![3, host.len() as u8];
    d.extend_from_slice(host.as_bytes());
    d.extend_from_slice(&port.to_be_bytes());
    d
}

/// 一帧 UDP：地址 + 长度 + 负载。
fn frame(to: &[u8], data: &[u8]) -> Vec<u8> {
    let mut f = to.to_vec();
    f.extend_from_slice(&(data.len() as u16).to_be_bytes());
    f.extend_from_slice(data);
    f
}

async fn read_frame(r: &mut quinn::RecvStream) -> (Target, Vec<u8>) {
    let one = async {
        let from = read_addr(r).await.unwrap();
        let n = usize::from(r.read_u16().await.unwrap());
        let mut data = vec![0u8; n];
        r.read_exact(&mut data).await.unwrap();
        (from, data)
    };
    tokio::time::timeout(T, one).await.expect("等 UDP 回包超时")
}

async fn echo_udp() -> SocketAddr {
    echo_udp_on("127.0.0.1".parse().unwrap()).await
}

async fn echo_udp_on(ip: std::net::IpAddr) -> SocketAddr {
    let s = tokio::net::UdpSocket::bind((ip, 0)).await.unwrap();
    let a = s.local_addr().unwrap();
    tokio::spawn(async move {
        let mut buf = vec![0u8; 65536];
        while let Ok((n, from)) = s.recv_from(&mut buf).await {
            let _ = s.send_to(&buf[..n], from).await;
        }
    });
    a
}

#[tokio::test(flavor = "multi_thread")]
async fn auth_then_tcp() {
    let e = echo().await;
    let (mut k, a) = start();
    let c = dial(a).await;
    c.auth().await;
    c.echo_once(&addr(e), b"hello juicity").await;
    c.echo_once(&domain("LocalHost", e.port()), b"by name")
        .await;
    let big: Vec<u8> = (0..600_000u32).map(|i| (i % 251) as u8).collect();
    c.echo_once(&addr(e), &big).await;
    let t = k.get_traffic("ju").unwrap();
    let want = (big.len() + 13 + 7) as i64;
    assert_eq!(t.len(), 1);
    assert_eq!((t[0].id, t[0].upload, t[0].download), (1, want, want));
    // 设备数按连接占：连接在就在线
    assert_eq!(k.online_ips("ju").len(), 1);

    // 连不上的目标、网络类型不认识、地址类型不认识、端口 0：只关这条流，连接还在
    let dead = std::net::TcpListener::bind("127.0.0.1:0")
        .unwrap()
        .local_addr()
        .unwrap();
    c.expect_closed(1, &addr(dead)).await;
    c.expect_closed(2, &addr(e)).await;
    c.expect_closed(1, &[9, 0, 0]).await;
    c.expect_closed(1, &domain("localhost", 0)).await;
    c.echo_once(&addr(e), b"still alive").await;

    // 删人：连接被关，再来认不出
    k.del_users("ju", &[U1.into()]).unwrap();
    assert_eq!(c.close_reason().await, (0x103, "user removed".into()));
    let c = dial(a).await;
    c.auth().await;
    assert_eq!(
        c.close_reason().await,
        (0x101, "authentication failed".into())
    );
    assert!(k.online_ips("ju").is_empty());
}

#[tokio::test(flavor = "multi_thread")]
async fn auth_failures() {
    let (_k, a) = start();
    let failed = (0x101, "authentication failed".to_owned());
    // token 不对
    let c = dial(a).await;
    c.auth_as(U1, false).await;
    assert_eq!(c.close_reason().await, failed);
    // 不认识的用户
    let c = dial(a).await;
    c.auth_as("00000000-0000-4000-8000-00000000dead", true)
        .await;
    assert_eq!(c.close_reason().await, failed);
    // 版本不对、认证体不够长
    for msg in [vec![1u8; 50], vec![0u8; 10]] {
        let c = dial(a).await;
        c.uni(&msg).await;
        assert_eq!(c.close_reason().await, failed);
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn udp_stream_routes() {
    crate::set_block_private_destinations(false);
    let (e1, e2) = (echo_udp().await, echo_udp().await);
    let (mut k, a) = start();
    let c = dial(a).await;
    c.auth().await;
    // 流头上的地址只是占位，每帧自带目标
    let (mut s, mut r) = c.open(3, &addr(e1)).await;
    s.write_all(&frame(&addr(e1), b"one")).await.unwrap();
    assert_eq!(read_frame(&mut r).await, (Target::Ip(e1), b"one".to_vec()));
    // 同一条流上换目标：各走各的路由，回程带来源
    s.write_all(&frame(&addr(e2), b"two")).await.unwrap();
    assert_eq!(read_frame(&mut r).await, (Target::Ip(e2), b"two".to_vec()));
    // 域名目标：回程来源是解析出的地址
    // （直连缺省先 IPv4：节点发往解析出的第一个 v4 地址，回显服务就开在那个地址上）
    let first = tokio::net::lookup_host(("localhost", 0))
        .await
        .unwrap()
        .find(SocketAddr::is_ipv4)
        .unwrap();
    let e3 = echo_udp_on(first.ip()).await;
    s.write_all(&frame(&domain("LocalHost", e3.port()), b"name"))
        .await
        .unwrap();
    assert_eq!(read_frame(&mut r).await, (Target::Ip(e3), b"name".to_vec()));
    // 大包，连发几帧
    let big: Vec<u8> = (0..1200u32).map(|i| (i % 249) as u8).collect();
    let mut all = Vec::new();
    for _ in 0..5 {
        all.extend_from_slice(&frame(&addr(e1), &big));
    }
    s.write_all(&all).await.unwrap();
    for _ in 0..5 {
        assert!(read_frame(&mut r).await.1 == big);
    }
    let t = k.get_traffic("ju").unwrap();
    let want = (big.len() * 5 + 3 + 3 + 4) as i64;
    assert_eq!((t[0].upload, t[0].download), (want, want));
    // 长度为 0 的帧：关这条流，连接还在
    s.write_all(&frame(&addr(e1), b"")).await.unwrap();
    let rest = tokio::time::timeout(T, r.read_to_end(1 << 16))
        .await
        .expect("等流关闭超时");
    assert!(rest.is_ok());
    let (mut s, mut r) = c.open(3, &addr(e1)).await;
    s.write_all(&frame(&addr(e2), b"again")).await.unwrap();
    assert_eq!(read_frame(&mut r).await.1, b"again");
}

#[tokio::test(flavor = "multi_thread")]
async fn reconfigure_in_place() {
    let e = echo().await;
    let port = crate::free_test_port();
    let a = SocketAddr::from(([127, 0, 0, 1], port));
    let mut k = NativeKernel::new();
    k.apply_inbound_with_users(&cfg(port, &raw()), &[user()])
        .unwrap();
    let c = dial(a).await;
    c.auth().await;
    c.echo_once(&addr(e), b"before").await;
    // 同端口换证书：原地换代，旧连接被关，新连接照常
    k.apply_inbound_with_users(&cfg(port, &raw()), &[user()])
        .unwrap();
    tokio::time::timeout(T, c.conn.closed()).await.unwrap();
    let c = dial(a).await;
    c.auth().await;
    c.echo_once(&addr(e), b"after swap").await;
}

/// 同 Go：token 不对、不认识的用户报 auth，流上网络类型不认识报 protocol（只关这条流）；对端打码。
#[tokio::test(flavor = "multi_thread")]
async fn reports_failures() {
    let cap = Cap::default();
    let (_k, a) = kernel(&cap, "juicity", raw(), U1);
    let c = dial(a).await;
    c.auth_as(U1, false).await;
    assert_eq!(c.close_reason().await.0, 0x101);
    let c = dial(a).await;
    c.auth_as("00000000-0000-4000-8000-00000000dead", true)
        .await;
    assert_eq!(c.close_reason().await.0, 0x101);
    let c = dial(a).await;
    c.auth().await;
    c.expect_closed(2, &[1, 127, 0, 0, 1, 0, 80]).await;
    let lines = wait_lines(&cap, 3).await;
    let got: Vec<_> = lines
        .iter()
        .map(|l| (l.stage, l.category, l.reason.as_str(), l.remote.as_str()))
        .collect();
    let m = "127.0.0.0/24";
    assert_eq!(
        got[..3],
        [
            (Stage::Session, Category::Auth, "invalid juicity token", m),
            (Stage::Session, Category::Auth, "unknown juicity user", m),
            (
                Stage::Session,
                Category::Protocol,
                "juicity network 2 unsupported",
                m
            ),
        ],
        "{lines:?}"
    );
}
