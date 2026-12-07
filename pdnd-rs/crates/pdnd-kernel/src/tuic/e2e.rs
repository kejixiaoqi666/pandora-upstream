//! TUIC 端到端用例：quinn 写的最小客户端经 QUIC 连节点，认证后跑 TCP 流与两种模式的 UDP。

use std::net::SocketAddr;
use std::sync::Arc;
use std::time::Duration;

use pdnd_node::{InboundConfig, Kernel, User};
use pdnd_reality::rustls::{self, ClientConfig};
use serde_json::json;

use super::wire;
use crate::NativeKernel;
use crate::connerr::tests::{Cap, kernel, wait_lines};
use crate::connerr::{Category, Stage};
use crate::target::Target;
use crate::tests_transport::{T, U1, echo};

fn raw(extra: serde_json::Value) -> serde_json::Value {
    let c = rcgen::generate_simple_self_signed(vec!["example.test".into()]).unwrap();
    let mut raw = json!({"cert_mode": "self", "cert_pem": c.cert.pem(), "key_pem": c.signing_key.serialize_pem()});
    raw.as_object_mut()
        .unwrap()
        .extend(extra.as_object().unwrap().clone());
    raw
}

fn cfg(port: u16, raw: &serde_json::Value) -> InboundConfig {
    InboundConfig {
        tag: "tu".into(),
        listen: "127.0.0.1".into(),
        protocol: "tuic".into(),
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

fn start(extra: serde_json::Value) -> (NativeKernel, SocketAddr) {
    let port = crate::free_test_port();
    let mut k = NativeKernel::new();
    k.apply_inbound_with_users(&cfg(port, &raw(extra)), &[user()])
        .unwrap();
    (k, SocketAddr::from(([127, 0, 0, 1], port)))
}

struct Client {
    conn: quinn::Connection,
    _ep: quinn::Endpoint,
}

/// QUIC 握手（不验证书）。
async fn dial(a: SocketAddr, alpn: &str) -> Option<Client> {
    let mut tls =
        ClientConfig::builder_with_provider(Arc::new(rustls::crypto::ring::default_provider()))
            .with_protocol_versions(&[&rustls::version::TLS13])
            .unwrap()
            .dangerous()
            .with_custom_certificate_verifier(Arc::new(crate::tests_tls::AnyCert))
            .with_no_client_auth();
    tls.alpn_protocols = vec![alpn.as_bytes().to_vec()];
    let qc = quinn::crypto::rustls::QuicClientConfig::try_from(tls).unwrap();
    let mut ep = quinn::Endpoint::client("127.0.0.1:0".parse().unwrap()).unwrap();
    ep.set_default_client_config(quinn::ClientConfig::new(Arc::new(qc)));
    let conn = tokio::time::timeout(T, ep.connect(a, "example.test").unwrap())
        .await
        .ok()?
        .ok()?;
    Some(Client { conn, _ep: ep })
}

impl Client {
    /// 发认证流；`good` 为 false 时把 token 改坏一位。
    async fn auth_as(&self, uuid: &str, good: bool) {
        let id = crate::vless::parse_uuid(uuid).unwrap();
        let mut token = [0u8; 32];
        self.conn
            .export_keying_material(&mut token, &id, wire::uuid_str(&id).as_bytes())
            .unwrap();
        if !good {
            token[31] ^= 1;
        }
        let mut msg = vec![wire::VERSION, wire::CMD_AUTHENTICATE];
        msg.extend_from_slice(&id);
        msg.extend_from_slice(&token);
        self.uni(&msg).await;
    }

    async fn auth(&self) {
        self.auth_as(U1, true).await;
    }

    /// 开一条单向流写完就收尾。
    async fn uni(&self, msg: &[u8]) {
        let mut s = self.conn.open_uni().await.unwrap();
        s.write_all(msg).await.unwrap();
        s.finish().unwrap();
    }

    /// 等节点关连接，返回它给的原因。
    async fn close_reason(&self) -> String {
        match tokio::time::timeout(T, self.conn.closed())
            .await
            .expect("等关连接超时")
        {
            quinn::ConnectionError::ApplicationClosed(c) => {
                String::from_utf8_lossy(&c.reason).into_owned()
            }
            other => panic!("不是应用层关闭: {other}"),
        }
    }

    async fn connect(&self, addr: &[u8]) -> (quinn::SendStream, quinn::RecvStream) {
        let (mut s, r) = self.conn.open_bi().await.unwrap();
        let mut req = vec![wire::VERSION, wire::CMD_CONNECT];
        req.extend_from_slice(addr);
        s.write_all(&req).await.unwrap();
        (s, r)
    }

    async fn echo_once(&self, addr: &[u8], data: &[u8]) {
        let (mut s, mut r) = self.connect(addr).await;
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

    fn udp_send(&self, assoc: u16, pkt: u16, to: SocketAddr, data: &[u8], max: usize) {
        assert!(wire::frag_packet(assoc, pkt, to, data, max, |b| {
            self.conn.send_datagram(b).unwrap();
        }));
    }

    /// 收一个 DATAGRAM 模式的回程包（心跳跳过），返回（会话号，来源，负载）。
    async fn udp_recv(&self) -> (u16, Target, Vec<u8>) {
        let mut defrag = wire::Defrag::default();
        loop {
            let d = tokio::time::timeout(T, self.conn.read_datagram())
                .await
                .expect("等 UDP 回包超时")
                .unwrap();
            if d[..] == [wire::VERSION, wire::CMD_HEARTBEAT] {
                continue;
            }
            assert_eq!(d[..2], [wire::VERSION, wire::CMD_PACKET]);
            let p = wire::decode_packet(&d[2..], true).unwrap();
            let assoc = p.assoc;
            if let Some((from, data)) = defrag.feed(p) {
                return (assoc, from, data);
            }
        }
    }

    /// 收一个单向流模式的回程包。
    async fn udp_recv_stream(&self) -> wire::Packet {
        let mut r = tokio::time::timeout(T, self.conn.accept_uni())
            .await
            .expect("等回程流超时")
            .unwrap();
        let b = r.read_to_end(wire::STREAM_PACKET_MAX).await.unwrap();
        assert_eq!(b[..2], [wire::VERSION, wire::CMD_PACKET]);
        wire::decode_packet(&b[2..], false).unwrap()
    }
}

fn addr(a: SocketAddr) -> Vec<u8> {
    let mut out = Vec::new();
    wire::put_addr(&mut out, a);
    out
}

async fn echo_udp() -> SocketAddr {
    let s = tokio::net::UdpSocket::bind("127.0.0.1:0").await.unwrap();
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
    let (mut k, a) = start(json!({}));
    let c = dial(a, "h3").await.unwrap();
    c.auth().await;
    c.echo_once(&addr(e), b"hello tuic").await;
    // 域名目标
    let mut d = vec![0, 9];
    d.extend_from_slice(b"localhost");
    d.extend_from_slice(&e.port().to_be_bytes());
    c.echo_once(&d, b"by name").await;
    let big: Vec<u8> = (0..600_000u32).map(|i| (i % 251) as u8).collect();
    c.echo_once(&addr(e), &big).await;
    let t = k.get_traffic("tu").unwrap();
    let want = (big.len() + 10 + 7) as i64;
    assert_eq!(t.len(), 1);
    assert_eq!((t[0].id, t[0].upload, t[0].download), (1, want, want));
    assert!(k.online_ips("tu").is_empty(), "流结束后不再在线");

    // 连不上的目标、无地址、不是 Connect：只关这条流，连接还在
    let dead = std::net::TcpListener::bind("127.0.0.1:0")
        .unwrap()
        .local_addr()
        .unwrap();
    for bad in [addr(dead), vec![0xff]] {
        let (_s, mut r) = c.connect(&bad).await;
        let got = tokio::time::timeout(T * 2, r.read_to_end(16))
            .await
            .unwrap();
        assert!(got.is_err(), "流应当被重置");
    }
    let (mut s, mut r) = c.conn.open_bi().await.unwrap();
    s.write_all(&[wire::VERSION, wire::CMD_PACKET, 0, 0])
        .await
        .unwrap();
    assert!(
        tokio::time::timeout(T, r.read_to_end(16))
            .await
            .unwrap()
            .is_err()
    );
    c.echo_once(&addr(e), b"still alive").await;

    // 删人：连接被关，再来认不出
    k.del_users("tu", &[U1.into()]).unwrap();
    assert_eq!(c.close_reason().await, "user removed");
    let c = dial(a, "h3").await.unwrap();
    c.auth().await;
    assert_eq!(c.close_reason().await, "authentication: unknown user");
}

#[tokio::test(flavor = "multi_thread")]
async fn auth_failures() {
    let (_k, a) = start(json!({"auth_timeout": 1}));
    // token 不对
    let c = dial(a, "h3").await.unwrap();
    c.auth_as(U1, false).await;
    assert_eq!(c.close_reason().await, "authentication: token mismatch");
    // 不认识的用户
    let c = dial(a, "h3").await.unwrap();
    c.auth_as("00000000-0000-4000-8000-00000000dead", true)
        .await;
    assert_eq!(c.close_reason().await, "authentication: unknown user");
    // 一直不认证
    let c = dial(a, "h3").await.unwrap();
    let t0 = std::time::Instant::now();
    assert_eq!(c.close_reason().await, "authentication timeout");
    assert!(t0.elapsed() >= Duration::from_millis(900));
    // 认证两次
    let c = dial(a, "h3").await.unwrap();
    c.auth().await;
    c.auth().await;
    assert_eq!(
        c.close_reason().await,
        "authentication: multiple authentication requests"
    );
    // 认证前发不认识的命令、版本不对
    for (head, want) in [
        ([wire::VERSION, 9], "unknown command"),
        ([4, wire::CMD_AUTHENTICATE], "unsupported version"),
    ] {
        let c = dial(a, "h3").await.unwrap();
        c.uni(&head).await;
        assert_eq!(c.close_reason().await, want);
    }
    // 认证前暂存的流超过 64 条
    let c = dial(a, "h3").await.unwrap();
    for _ in 0..65 {
        c.uni(&[wire::VERSION, wire::CMD_DISSOCIATE, 0, 1]).await;
    }
    assert_eq!(
        c.close_reason().await,
        "too many streams before authentication"
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn udp_datagram_mode() {
    crate::set_block_private_destinations(false);
    let e = echo_udp().await;
    let (mut k, a) = start(json!({"udp_timeout": 1, "heartbeat": 1}));
    let c = dial(a, "h3").await.unwrap();
    c.auth().await;
    let max = c.conn.max_datagram_size().expect("节点开了 DATAGRAM");
    c.udp_send(7, 1, e, b"ping", max);
    assert_eq!(c.udp_recv().await, (7, Target::Ip(e), b"ping".to_vec()));
    // 上行分片，回程也按上限分片
    let big: Vec<u8> = (0..5000u32).map(|i| (i % 249) as u8).collect();
    c.udp_send(8, 2, e, &big, 400);
    let (id, from, data) = c.udp_recv().await;
    assert!(id == 8 && from == Target::Ip(e) && data == big);
    assert_eq!(k.online_ips("tu").len(), 1);
    let t = k.get_traffic("tu").unwrap();
    let want = (big.len() + 4) as i64;
    assert_eq!((t[0].upload, t[0].download), (want, want));
    // Dissociate 关掉一个会话；另一个空闲超时后回收
    c.uni(&[wire::VERSION, wire::CMD_DISSOCIATE, 0, 7]).await;
    tokio::time::sleep(Duration::from_millis(1500)).await;
    assert!(k.online_ips("tu").is_empty());
    c.udp_send(7, 3, e, b"again", max);
    assert_eq!(c.udp_recv().await.2, b"again");
    // 节点按间隔发心跳
    let beat = async {
        loop {
            let d = c.conn.read_datagram().await.unwrap();
            if d[..] == [wire::VERSION, wire::CMD_HEARTBEAT] {
                break;
            }
        }
    };
    tokio::time::timeout(T, beat).await.expect("没等到心跳");
    // 解不开的 DATAGRAM：关连接
    c.conn
        .send_datagram(vec![wire::VERSION, wire::CMD_PACKET, 0].into())
        .unwrap();
    assert_eq!(c.close_reason().await, "bad datagram");
}

#[tokio::test(flavor = "multi_thread")]
async fn udp_stream_mode() {
    crate::set_block_private_destinations(false);
    let e = echo_udp().await;
    let (mut k, a) = start(json!({}));
    let c = dial(a, "h3").await.unwrap();
    // 认证前先到的包暂存，认证后照常处理
    c.uni(&wire::encode_whole(5, 1, e, b"early").unwrap()).await;
    tokio::time::sleep(Duration::from_millis(200)).await;
    c.auth().await;
    let p = c.udp_recv_stream().await;
    assert_eq!(
        (p.assoc, p.total, p.frag, p.addr, &p.data[..]),
        (5, 1, 0, Some(Target::Ip(e)), &b"early"[..])
    );
    // 首包走流的会话，回程一直走流；包号递增
    let big: Vec<u8> = (0..20_000u32).map(|i| (i % 247) as u8).collect();
    c.uni(&wire::encode_whole(5, 2, e, &big).unwrap()).await;
    let q = c.udp_recv_stream().await;
    assert!(q.data == big && q.pkt == p.pkt.wrapping_add(1));
    let t = k.get_traffic("tu").unwrap();
    let want = (big.len() + 5) as i64;
    assert_eq!((t[0].upload, t[0].download), (want, want));
    // 同一条连接上另一个会话走 DATAGRAM，互不影响
    let max = c.conn.max_datagram_size().unwrap();
    c.udp_send(6, 1, e, b"dgram", max);
    assert_eq!(c.udp_recv().await, (6, Target::Ip(e), b"dgram".to_vec()));
    // 关掉会话 5 后同号重开，按新首包的方式回程
    c.uni(&[wire::VERSION, wire::CMD_DISSOCIATE, 0, 5]).await;
    tokio::time::sleep(Duration::from_millis(200)).await;
    c.udp_send(5, 9, e, b"reopened", max);
    assert_eq!(c.udp_recv().await, (5, Target::Ip(e), b"reopened".to_vec()));
}

#[tokio::test(flavor = "multi_thread")]
async fn congestion_alpn_and_reconfigure() {
    let e = echo().await;
    let big: Vec<u8> = (0..1_000_000u32).map(|i| (i % 253) as u8).collect();
    for cc in ["cubic", "new_reno", "bbr"] {
        let (_k, a) = start(json!({"congestion_control": cc, "zero_rtt": true}));
        let c = dial(a, "h3").await.unwrap();
        c.auth().await;
        c.echo_once(&addr(e), &big).await;
    }
    // 自定义 ALPN：不在列表里的握不上
    let port = crate::free_test_port();
    let a = SocketAddr::from(([127, 0, 0, 1], port));
    let mut k = NativeKernel::new();
    k.apply_inbound_with_users(&cfg(port, &raw(json!({"alpn": ["tuic"]}))), &[user()])
        .unwrap();
    assert!(dial(a, "h3").await.is_none());
    let c = dial(a, "tuic").await.unwrap();
    c.auth().await;
    c.echo_once(&addr(e), b"custom alpn").await;
    // 同端口换配置：原地换代，旧连接被关，新连接按新配置握手
    k.apply_inbound_with_users(&cfg(port, &raw(json!({}))), &[user()])
        .unwrap();
    tokio::time::timeout(T, c.conn.closed()).await.unwrap();
    assert!(dial(a, "tuic").await.is_none());
    let c = dial(a, "h3").await.unwrap();
    c.auth().await;
    c.echo_once(&addr(e), b"after swap").await;
}

/// 同 Go 的说法上报，对端打码：认证凭据错归 auth、关连接的坏流与流上的坏请求归 protocol。
#[tokio::test(flavor = "multi_thread")]
async fn reports_failures() {
    let cap = Cap::default();
    let (_k, a) = kernel(&cap, "tuic", raw(json!({})), U1);
    let c = dial(a, "h3").await.unwrap();
    c.auth_as(U1, false).await;
    c.close_reason().await;
    let c = dial(a, "h3").await.unwrap();
    c.uni(&[4, wire::CMD_AUTHENTICATE]).await;
    c.close_reason().await;
    // 认证后流上的命令不对：只关这条流
    let c = dial(a, "h3").await.unwrap();
    c.auth().await;
    let (mut s, _r) = c.conn.open_bi().await.unwrap();
    s.write_all(&[wire::VERSION, 9]).await.unwrap();
    let lines = wait_lines(&cap, 3).await;
    let got: Vec<_> = lines
        .iter()
        .map(|l| (l.stage, l.category, l.reason.as_str(), l.remote.as_str()))
        .collect();
    let m = "127.0.0.0/24";
    assert_eq!(
        got[..3],
        [
            (
                Stage::Session,
                Category::Auth,
                "connection failed: handle uni stream: authentication: token mismatch",
                m
            ),
            (
                Stage::Session,
                Category::Protocol,
                "connection failed: handle uni stream: unknown version 4",
                m
            ),
            (
                Stage::Session,
                Category::Protocol,
                "handle stream request: unsupported stream command 9",
                m
            ),
        ],
        "{lines:?}"
    );
}
