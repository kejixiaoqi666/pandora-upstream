//! hysteria2 端到端用例：quinn + h3 写的最小客户端经 QUIC 连节点，认证后跑 TCP 流与 UDP 数据报。

use std::net::SocketAddr;
use std::sync::Arc;
use std::time::Duration;

use bytes::Bytes;
use pdnd_node::{InboundConfig, Kernel, User};
use pdnd_reality::rustls::{self, ClientConfig};
use serde_json::json;
use tokio::io::{AsyncReadExt, AsyncWriteExt};

use super::{socket, tcpmux, wire};
use crate::NativeKernel;
use crate::tests_transport::{T, U1, echo};

type Sender = h3::client::SendRequest<h3_quinn::OpenStreams, Bytes>;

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
        tag: "hy".into(),
        listen: "127.0.0.1".into(),
        protocol: "hysteria2".into(),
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

fn local(port: u16) -> SocketAddr {
    SocketAddr::from(([127, 0, 0, 1], port))
}

pub(super) fn start(extra: serde_json::Value) -> (NativeKernel, SocketAddr) {
    let port = crate::free_test_port();
    let mut k = NativeKernel::new();
    k.apply_inbound_with_users(&cfg(port, &raw(extra)), &[user()])
        .unwrap();
    (k, local(port))
}

/// 一条客户端连接；`_send` 留着是因为 h3 在最后一个请求句柄丢掉时会关连接。
pub(super) struct Client {
    pub(super) conn: quinn::Connection,
    pub(super) send: Sender,
    _ep: quinn::Endpoint,
}

/// QUIC 握手（不验证书，ALPN h3）；`obfs` 是 salamander 口令。
async fn dial(a: SocketAddr, obfs: Option<&str>) -> Option<Client> {
    dial_with(
        a,
        obfs.map(|pw| socket::Obfs::Salamander(socket::Salamander::new(pw))),
    )
    .await
}

async fn dial_with(a: SocketAddr, obfs: Option<socket::Obfs>) -> Option<Client> {
    let udp = std::net::UdpSocket::bind("127.0.0.1:0").unwrap();
    udp.set_nonblocking(true).unwrap();
    let obfs = obfs.map(|o| (o, Arc::new(socket::ResetKey::new())));
    dial_on(a, Arc::new(socket::Socket::new(vec![udp], obfs).unwrap())).await
}

/// 经 HY3 tcp-fallback 连：TCP + TLS + 前言，之后 QUIC 包装在帧里走这条流。
async fn dial_tcp(a: SocketAddr) -> Option<Client> {
    let mut s = crate::tests_tls::connect(a, &[]).await;
    s.write_all(tcpmux::PREFACE).await.unwrap();
    let mux = tcpmux::Mux::new(local(0), Arc::new(socket::ResetKey::new()));
    let m = mux.clone();
    tokio::spawn(async move { m.serve(s, a).await });
    dial_on(a, mux).await
}

async fn dial_on(a: SocketAddr, sock: Arc<dyn quinn::AsyncUdpSocket>) -> Option<Client> {
    dial_h3(a, sock, false).await
}

/// `datagram`：HTTP/3 SETTINGS 里是否声明 H3_DATAGRAM（标准 MASQUE 客户端会声明）。
pub(super) async fn dial_h3(
    a: SocketAddr,
    sock: Arc<dyn quinn::AsyncUdpSocket>,
    datagram: bool,
) -> Option<Client> {
    let (conn, ep) = dial_quic(a, sock).await?;
    let (mut driver, send) = h3::client::builder()
        .enable_datagram(datagram)
        .enable_extended_connect(datagram)
        .build(h3_quinn::Connection::new(conn.clone()))
        .await
        .unwrap();
    tokio::spawn(async move {
        let _ = std::future::poll_fn(|cx| driver.poll_close(cx)).await;
    });
    Some(Client {
        conn,
        send,
        _ep: ep,
    })
}

/// 只建 QUIC 连接（ALPN h3、不校验证书），HTTP/3 由调用方自己来。
pub(super) async fn dial_quic(
    a: SocketAddr,
    sock: Arc<dyn quinn::AsyncUdpSocket>,
) -> Option<(quinn::Connection, quinn::Endpoint)> {
    let mut tls =
        ClientConfig::builder_with_provider(Arc::new(rustls::crypto::ring::default_provider()))
            .with_protocol_versions(&[&rustls::version::TLS13])
            .unwrap()
            .dangerous()
            .with_custom_certificate_verifier(Arc::new(crate::tests_tls::AnyCert))
            .with_no_client_auth();
    tls.alpn_protocols = vec![b"h3".to_vec()];
    let qc = quinn::crypto::rustls::QuicClientConfig::try_from(tls).unwrap();
    let mut ep = quinn::Endpoint::new_with_abstract_socket(
        quinn::EndpointConfig::default(),
        None,
        sock,
        Arc::new(quinn::TokioRuntime),
    )
    .unwrap();
    ep.set_default_client_config(quinn::ClientConfig::new(Arc::new(qc)));
    let conn = tokio::time::timeout(T, ep.connect(a, "example.test").unwrap())
        .await
        .ok()?
        .ok()?;
    Some((conn, ep))
}

impl Client {
    /// 发一个 HTTP/3 请求，返回响应头。
    pub(super) async fn request(
        &mut self,
        method: http::Method,
        uri: &str,
        headers: &[(&str, &str)],
    ) -> http::Response<()> {
        let mut b = http::Request::builder().method(method).uri(uri);
        for (k, v) in headers {
            b = b.header(*k, *v);
        }
        let mut r = self.send.send_request(b.body(()).unwrap()).await.unwrap();
        r.finish().await.unwrap();
        tokio::time::timeout(T, r.recv_response())
            .await
            .unwrap()
            .unwrap()
    }

    pub(super) async fn auth(&mut self, password: &str, rx: &str) -> http::Response<()> {
        self.request(
            http::Method::POST,
            "https://hysteria/auth",
            &[
                ("hysteria-auth", password),
                ("hysteria-cc-rx", rx),
                ("hysteria-padding", "xx"),
            ],
        )
        .await
    }

    /// 开一条 TCP 代理流，返回（发、收、是否成功、消息）。
    async fn tcp(
        &self,
        frame: u64,
        addr: &str,
    ) -> (quinn::SendStream, quinn::RecvStream, bool, String) {
        let (mut s, mut r) = self.conn.open_bi().await.unwrap();
        let mut req = Vec::new();
        wire::put_varint(&mut req, frame);
        wire::put_varint(&mut req, addr.len() as u64);
        req.extend_from_slice(addr.as_bytes());
        wire::put_varint(&mut req, 3);
        req.extend_from_slice(b"pad");
        s.write_all(&req).await.unwrap();
        let Ok(Ok(status)) = tokio::time::timeout(T, r.read_u8()).await else {
            return (s, r, false, "流被重置".into());
        };
        let n = wire::read_varint(&mut r).await.unwrap() as usize;
        let mut msg = vec![0u8; n];
        r.read_exact(&mut msg).await.unwrap();
        let n = wire::read_varint(&mut r).await.unwrap() as usize;
        r.read_exact(&mut vec![0u8; n]).await.unwrap();
        (s, r, status == 0, String::from_utf8(msg).unwrap())
    }

    /// 发一个 UDP 包（按 `max` 分片）。
    pub(super) fn udp_send(&self, session: u32, addr: &str, data: &[u8], max: usize) {
        assert!(wire::frag_udp(session, addr, data, max, |b| {
            self.conn.send_datagram(b).unwrap();
        }));
    }

    /// 收一个完整的 UDP 包，返回（会话号、来源地址串、负载）。
    pub(super) async fn udp_recv(&self) -> (u32, String, Vec<u8>) {
        let mut defrag = wire::Defrag::default();
        loop {
            let d = tokio::time::timeout(T, self.conn.read_datagram())
                .await
                .expect("等 UDP 回包超时")
                .unwrap();
            let m = wire::decode_udp(&d).unwrap();
            if let Some(data) = defrag.feed(&m) {
                return (m.session, m.addr.to_owned(), data);
            }
        }
    }
}

pub(super) async fn echo_udp() -> SocketAddr {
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

/// 写入、读回、半关闭后读到结束。
async fn echo_once(c: &Client, e: SocketAddr, data: &[u8]) {
    let (mut s, mut r, ok, msg) = c.tcp(wire::FRAME_TCP, &e.to_string()).await;
    assert!(ok, "{msg}");
    s.write_all(data).await.unwrap();
    let mut back = vec![0u8; data.len()];
    tokio::time::timeout(T * 4, r.read_exact(&mut back))
        .await
        .expect("回显超时")
        .unwrap();
    assert!(back == data);
    // 半关闭：我方发完，目标随之关闭，下行也收到结束
    s.finish().unwrap();
    let rest = tokio::time::timeout(T, r.read_to_end(16))
        .await
        .unwrap()
        .unwrap();
    assert!(rest.is_empty());
}

#[tokio::test(flavor = "multi_thread")]
async fn auth_then_tcp() {
    let e = echo().await;
    let (mut k, a) = start(json!({}));
    let mut c = dial(a, None).await.unwrap();
    // 认不出的口令、别的请求都当伪装站回 404，同一条连接上可以再认证
    assert_eq!(c.auth("nobody", "0").await.status(), 404);
    let r = c
        .request(http::Method::GET, "https://example.test/", &[])
        .await;
    assert_eq!(r.status(), 404);
    let r = c
        .request(
            http::Method::POST,
            "https://example.test/auth",
            &[("hysteria-auth", U1)],
        )
        .await;
    assert_eq!(r.status(), 404);
    let r = c.auth(U1, "0").await;
    assert_eq!(r.status(), 233);
    let h = |k: &str| r.headers().get(k).unwrap().to_str().unwrap().to_owned();
    assert_eq!(
        (h("hysteria-udp"), h("hysteria-cc-rx")),
        ("true".into(), "auto".into())
    );
    let pad = h("hysteria-padding");
    assert!((256..2048).contains(&pad.len()) && pad.bytes().all(|b| b.is_ascii_alphanumeric()));

    echo_once(&c, e, b"hello hysteria").await;
    // 域名目标
    let (_, _, ok, msg) = c
        .tcp(wire::FRAME_TCP, &format!("localhost:{}", e.port()))
        .await;
    assert!(ok, "{msg}");
    let big: Vec<u8> = (0..600_000u32).map(|i| (i % 251) as u8).collect();
    echo_once(&c, e, &big).await;
    // 流量记在用户名下
    let t = k.get_traffic("hy").unwrap();
    let want = (big.len() + 14) as i64;
    assert_eq!(t.len(), 1);
    assert_eq!((t[0].id, t[0].upload, t[0].download), (1, want, want));
    assert!(k.online_ips("hy").is_empty(), "流结束后不再在线");

    // 帧类型不对：流被重置；地址不合法、目标连不上：回失败与原因
    let (_, _, ok, _) = c.tcp(0x402, &e.to_string()).await;
    assert!(!ok);
    let (_, _, ok, msg) = c.tcp(wire::FRAME_TCP, "no-port").await;
    assert!(!ok && msg == "invalid address", "{msg}");
    let dead = std::net::TcpListener::bind("127.0.0.1:0")
        .unwrap()
        .local_addr()
        .unwrap();
    let (_, _, ok, msg) = c.tcp(wire::FRAME_TCP, &dead.to_string()).await;
    assert!(!ok && !msg.is_empty());

    // 删人：连接被关
    k.del_users("hy", &[U1.into()]).unwrap();
    tokio::time::timeout(T, c.conn.closed()).await.unwrap();
    let mut c = dial(a, None).await.unwrap();
    assert_eq!(c.auth(U1, "0").await.status(), 404);
}

/// 声明了接收速率就用 Brutal（响应里回节点的接收上限），节点让忽略则 BBR（回 auto）；两种下大流量都完整。
#[tokio::test(flavor = "multi_thread")]
async fn brutal_and_bbr() {
    let e = echo().await;
    let big: Vec<u8> = (0..2_000_000u32).map(|i| (i % 253) as u8).collect();
    for (extra, rx, want) in [
        (
            json!({"up_mbps": 400, "down_mbps": 50}),
            "25000000",
            "6250000",
        ),
        (
            json!({"bandwidth_cap_mbps": 200, "adaptive_brutal": true}),
            "50000000",
            "0",
        ),
        (json!({"up_mbps": 400, "down_mbps": 50}), "junk", "auto"),
        (json!({"ignore_client_bandwidth": true}), "25000000", "auto"),
    ] {
        let (_k, a) = start(extra);
        let mut c = dial(a, None).await.unwrap();
        let r = c.auth(U1, rx).await;
        assert_eq!(r.status(), 233);
        assert_eq!(r.headers()["hysteria-cc-rx"], want, "rx={rx}");
        echo_once(&c, e, &big).await;
        // 同一用户第二条连接分走一半预算，照样能用
        let mut c2 = dial(a, None).await.unwrap();
        assert_eq!(c2.auth(U1, rx).await.status(), 233);
        echo_once(&c2, e, &big[..100_000]).await;
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn udp_sessions() {
    crate::set_block_private_destinations(false);
    let e = echo_udp().await;
    let (mut k, a) = start(json!({"udp_timeout": 1}));
    let mut c = dial(a, None).await.unwrap();
    assert_eq!(c.auth(U1, "0").await.status(), 233);
    let max = c.conn.max_datagram_size().expect("节点开了 DATAGRAM");
    c.udp_send(7, &e.to_string(), b"ping", max);
    assert_eq!(c.udp_recv().await, (7, e.to_string(), b"ping".to_vec()));
    // 大包：上行按 400 字节分片，下行节点按对端上限分片
    let big: Vec<u8> = (0..5000u32).map(|i| (i % 249) as u8).collect();
    c.udp_send(8, &e.to_string(), &big, 400);
    let (id, from, data) = c.udp_recv().await;
    assert!(id == 8 && from == e.to_string() && data == big);
    assert_eq!(k.online_ips("hy").len(), 1);
    let t = k.get_traffic("hy").unwrap();
    let want = (big.len() + 4) as i64;
    assert_eq!((t[0].upload, t[0].download), (want, want));
    // 会话空闲 1 秒后回收；同一会话号之后照样能用（新建）
    tokio::time::sleep(Duration::from_millis(1500)).await;
    assert!(k.online_ips("hy").is_empty());
    c.udp_send(7, &e.to_string(), b"again", max);
    assert_eq!(c.udp_recv().await.2, b"again");
}

#[tokio::test(flavor = "multi_thread")]
async fn salamander_and_hop_ports() {
    let e = echo().await;
    let (port, hop, hop2) = (
        crate::free_test_port(),
        crate::free_test_port(),
        crate::free_test_port(),
    );
    let mut k = NativeKernel::new();
    let mut r = raw(
        json!({"obfs": {"type": "salamander", "password": "s3cret"}, "hop_ports": hop.to_string()}),
    );
    k.apply_inbound_with_users(&cfg(port, &r), &[user()])
        .unwrap();
    // 主端口与跳跃端口都能进；口令不对或不混淆的客户端握不上手
    for p in [port, hop] {
        let mut c = dial(local(p), Some("s3cret")).await.unwrap();
        assert_eq!(c.auth(U1, "0").await.status(), 233);
        echo_once(&c, e, &vec![5u8; 200_000]).await;
    }
    let quick = |obfs: Option<&'static str>| async move {
        tokio::time::timeout(Duration::from_millis(800), dial(local(port), obfs))
            .await
            .ok()
            .flatten()
            .is_some()
    };
    assert!(!quick(None).await && !quick(Some("wrong")).await);

    // 监听不变的改动原地换代：旧连接断开，新连接照常
    let mut c = dial(local(hop), Some("s3cret")).await.unwrap();
    assert_eq!(c.auth(U1, "0").await.status(), 233);
    r["up_mbps"] = json!(100);
    k.apply_inbound_with_users(&cfg(port, &r), &[user()])
        .unwrap();
    tokio::time::timeout(T, c.conn.closed()).await.unwrap();
    let mut c = dial(local(hop), Some("s3cret")).await.unwrap();
    assert_eq!(c.auth(U1, "0").await.status(), 233);

    // 换跳跃端口、去掉混淆：重绑（旧连接还在收尾时主端口要等一等才绑得上）
    r["hop_ports"] = json!(format!("{hop2}"));
    r.as_object_mut().unwrap().remove("obfs");
    k.apply_inbound_with_users(&cfg(port, &r), &[user()])
        .unwrap();
    tokio::time::timeout(T, c.conn.closed()).await.unwrap();
    for p in [port, hop2] {
        let mut c = dial(local(p), None).await.unwrap();
        assert_eq!(c.auth(U1, "0").await.status(), 233);
        echo_once(&c, e, b"plain").await;
    }
    assert!(
        tokio::time::timeout(Duration::from_millis(800), dial(local(hop), None))
            .await
            .ok()
            .flatten()
            .is_none(),
        "旧跳跃端口已不再听"
    );
    // 跳跃端口被占：整体失败并报出端口
    let busy = std::net::UdpSocket::bind("127.0.0.1:0").unwrap();
    r["hop_ports"] = json!(busy.local_addr().unwrap().port().to_string());
    let err = k
        .apply_inbound_with_users(&cfg(port, &r), &[user()])
        .unwrap_err();
    assert!(
        err.to_string()
            .contains(&busy.local_addr().unwrap().port().to_string()),
        "{err}"
    );
}

/// HY3：协议名 hy3、能力协商头、端口池；没声明能力位的节点一个头都不多。
#[tokio::test(flavor = "multi_thread")]
async fn hy3_caps_and_port_pool() {
    let (port, hops) = (
        crate::free_test_port(),
        [crate::free_test_port(), crate::free_test_port()],
    );
    let mut k = NativeKernel::new();
    let r = raw(json!({"hy3_caps": "adaptive-cc,portpool", "down_mbps": 80,
        "hop_ports": format!("{},{}", hops[0], hops[1]), "hop_interval": "20s"}));
    let mut c = cfg(port, &r);
    c.protocol = "hy3".into();
    k.apply_inbound_with_users(&c, &[user()]).unwrap();
    let head = |r: &http::Response<()>, k: &str| {
        r.headers().get(k).map(|v| v.to_str().unwrap().to_owned())
    };
    let auth = async |caps: Option<&str>| {
        let mut c = dial(local(port), None).await.unwrap();
        let mut h = vec![("hysteria-auth", U1), ("hysteria-cc-rx", "0")];
        h.extend(caps.map(|v| ("hysteria-caps", v)));
        c.request(http::Method::POST, "https://hysteria/auth", &h)
            .await
    };
    // 交集按固定顺序写回；不认识的名字忽略；节点没声明的不给
    let r1 = auth(Some("portpool, fec,warp,adaptive-cc")).await;
    assert_eq!(r1.status(), 233);
    assert_eq!(
        head(&r1, "hysteria-caps").as_deref(),
        Some("adaptive-cc,portpool")
    );
    assert_eq!(head(&r1, "hysteria-bw").as_deref(), Some("10000000"));
    let pool = head(&r1, "hysteria-portpool").unwrap();
    let (ports, interval) = pool.split_once(';').unwrap();
    assert_eq!(interval, "interval=20");
    let mut want = [port, hops[0], hops[1]];
    want.sort_unstable();
    let want: Vec<String> = want.iter().map(u16::to_string).collect();
    assert_eq!(ports, format!("ports={}", want.join(",")));
    // 同一用户再来拿到同一组
    assert_eq!(
        head(&auth(Some("portpool")).await, "hysteria-portpool"),
        Some(pool)
    );
    // 老客户端不发能力头：交集为空，头在但值为空，不给端口池
    let r2 = auth(None).await;
    assert_eq!(r2.status(), 233);
    assert_eq!(head(&r2, "hysteria-caps").as_deref(), Some(""));
    assert_eq!(head(&r2, "hysteria-portpool"), None);
    // 没声明能力位的节点：与 HY2 一样
    let (_k2, a2) = start(json!({"down_mbps": 80}));
    let mut c2 = dial(a2, None).await.unwrap();
    let r3 = c2
        .request(
            http::Method::POST,
            "https://hysteria/auth",
            &[("hysteria-auth", U1), ("hysteria-caps", "portpool,fec")],
        )
        .await;
    assert_eq!(r3.status(), 233);
    assert!(head(&r3, "hysteria-caps").is_none() && head(&r3, "hysteria-bw").is_none());
}

/// HY3 obfs2：口令对的客户端能认证、跑大流量 TCP 与 UDP；口令不对、salamander、不混淆的都握不上手。
#[tokio::test(flavor = "multi_thread")]
async fn hy3_obfs2() {
    let e = echo().await;
    let (_k, a) = start(json!({"obfs": {"type": "obfs2", "password": "s3cret"}}));
    let mut c = dial_with(a, Some(socket::Obfs::obfs2("s3cret").unwrap()))
        .await
        .unwrap();
    let r = c
        .request(
            http::Method::POST,
            "https://hysteria/auth",
            &[("hysteria-auth", U1), ("hysteria-caps", "obfs2,fec")],
        )
        .await;
    assert_eq!(r.status(), 233);
    assert_eq!(r.headers().get("hysteria-caps").unwrap(), "obfs2");
    echo_once(&c, e, &vec![7u8; 2_000_000]).await;
    let ue = echo_udp().await;
    crate::set_block_private_destinations(false);
    let max = c.conn.max_datagram_size().expect("节点开了 DATAGRAM");
    let big: Vec<u8> = (0..5000u32).map(|i| (i % 249) as u8).collect();
    c.udp_send(3, &ue.to_string(), &big, max);
    assert!(c.udp_recv().await.2 == big);
    let quick = |obfs: Option<socket::Obfs>| async move {
        tokio::time::timeout(Duration::from_millis(800), dial_with(a, obfs))
            .await
            .ok()
            .flatten()
            .is_some()
    };
    assert!(!quick(None).await);
    assert!(!quick(Some(socket::Obfs::obfs2("wrong").unwrap())).await);
    assert!(
        !quick(Some(socket::Obfs::Salamander(socket::Salamander::new(
            "s3cret"
        ))))
        .await
    );
}

/// HY3 fec：两个方向各丢一个数据包，靠校验包恢复，4 个 UDP 包一个不少。
#[tokio::test(flavor = "multi_thread")]
async fn hy3_fec() {
    use super::fec;
    use std::sync::atomic::{AtomicUsize, Ordering};
    let (_k, a) = start(json!({"protocol": "hy3", "hy3_caps": "fec"}));
    let mut c = dial(a, None).await.unwrap();
    let r = c
        .request(
            http::Method::POST,
            "https://hysteria/auth",
            &[
                ("hysteria-auth", U1),
                ("hysteria-caps", "fec,mp"),
                ("hysteria-fec", "k=4"),
            ],
        )
        .await;
    assert_eq!(r.status(), 233);
    assert_eq!(r.headers().get("hysteria-caps").unwrap(), "fec");
    assert_eq!(r.headers().get("hysteria-fec").unwrap(), "k=4");
    let ue = echo_udp().await;
    crate::set_block_private_destinations(false);
    // 上行：第 2 个 DATAGRAM（组 0 序号 1）不发
    let (conn, sent) = (c.conn.clone(), AtomicUsize::new(0));
    let enc = fec::Encoder::new(
        4,
        Box::new(move |b| {
            if sent.fetch_add(1, Ordering::Relaxed) != 1 {
                conn.send_datagram(b).unwrap();
            }
            Ok(())
        }),
    );
    let max = c.conn.max_datagram_size().unwrap() - fec::OVERHEAD;
    let pkts: Vec<Vec<u8>> = (0..4u8)
        .map(|i| vec![i + 1; 100 + i as usize * 211])
        .collect();
    for p in &pkts {
        assert!(wire::frag_udp(9, &ue.to_string(), p, max, |b| enc
            .send(&b)
            .unwrap()));
    }
    // 下行：丢掉收到的第 1 个数据包，其余喂给收端
    let mut dec = fec::Decoder::new();
    let (mut got, mut dropped) = (Vec::new(), false);
    while got.len() < 4 {
        let d = tokio::time::timeout(T, c.conn.read_datagram())
            .await
            .expect("等 UDP 回包超时")
            .unwrap();
        if !dropped && d[2] != 0xFF {
            dropped = true;
            continue;
        }
        dec.feed(&d, |p| {
            let m = wire::decode_udp(p).unwrap();
            assert_eq!((m.session, m.frag_count), (9, 1));
            got.push(m.data.to_vec());
        })
        .unwrap();
    }
    got.sort();
    assert_eq!(got, pkts);
    assert_eq!(dec.recovered, 1);
}

/// HY3 mp：第二条连接凭令牌并进会话组；UDP 会话归组，回包跟着最近有上行的成员走，第一条断了会话不断。
/// 冗余模式下行每个成员各一份，上行两份只转发一次。
#[tokio::test(flavor = "multi_thread")]
async fn hy3_multipath() {
    let (_k, a) = start(json!({"protocol": "hy3", "hy3_caps": "mp"}));
    let ue = echo_udp().await.to_string();
    crate::set_block_private_destinations(false);
    let head = |r: &http::Response<()>, k: &str| {
        r.headers().get(k).map(|v| v.to_str().unwrap().to_owned())
    };
    let join = |extra: Vec<(&'static str, String)>| async move {
        let mut c = dial(a, None).await.unwrap();
        let mut h = vec![("hysteria-auth", U1), ("hysteria-caps", "mp")];
        h.extend(extra.iter().map(|(k, v)| (*k, v.as_str())));
        let r = c
            .request(http::Method::POST, "https://hysteria/auth", &h)
            .await;
        assert_eq!(r.status(), 233);
        (c, r)
    };
    // 失效切换（缺省）
    let (c1, r1) = join(vec![]).await;
    let token = head(&r1, "hysteria-session").unwrap();
    assert_eq!(token.len(), 22);
    assert!(head(&r1, "hysteria-mp").is_none());
    let (c2, r2) = join(vec![("hysteria-join", token.clone())]).await;
    assert_eq!(head(&r2, "hysteria-session").unwrap(), token);
    let max = c1.conn.max_datagram_size().unwrap();
    c1.udp_send(5, &ue, b"via-1", max);
    assert_eq!(c1.udp_recv().await.2, b"via-1");
    // 同一个会话改从第二条发：回包跟过来
    c2.udp_send(5, &ue, b"via-2", max);
    assert_eq!(c2.udp_recv().await.2, b"via-2");
    // 第一条断了，会话还在
    c1.conn.close(0u32.into(), b"");
    tokio::time::sleep(Duration::from_millis(200)).await;
    c2.udp_send(5, &ue, b"after-close", max);
    assert_eq!(c2.udp_recv().await.2, b"after-close");
    // 令牌不认识：另开一组
    let (_c3, r3) = join(vec![("hysteria-join", "nope".into())]).await;
    assert_ne!(head(&r3, "hysteria-session").unwrap(), token);

    // 冗余
    let (d1, q1) = join(vec![("hysteria-mp", "Redundant".into())]).await;
    let token = head(&q1, "hysteria-session").unwrap();
    assert_eq!(head(&q1, "hysteria-mp").as_deref(), Some("redundant"));
    let (d2, q2) = join(vec![("hysteria-join", token)]).await;
    assert_eq!(head(&q2, "hysteria-mp").as_deref(), Some("redundant"));
    // 同一个包两条各发一份：只转发一次，回包两条各到一份，之后再没有
    d1.udp_send(8, &ue, b"twice", max);
    d2.udp_send(8, &ue, b"twice", max);
    assert_eq!(d1.udp_recv().await.2, b"twice");
    assert_eq!(d2.udp_recv().await.2, b"twice");
    for d in [&d1, &d2] {
        let more = tokio::time::timeout(Duration::from_millis(300), d.conn.read_datagram()).await;
        assert!(more.is_err(), "重复的上行不该再转发一次");
    }
}

/// HY3 tcp-fallback：同端口的 TCP 上 TLS + 前言 + 帧里跑同一套 QUIC；前言不对按普通站点回 404；UDP 那一路照旧。
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn hy3_tcp_fallback() {
    crate::set_block_private_destinations(false);
    let (e, eu) = (echo().await, echo_udp().await);
    let (mut k, a) = start(json!({"hy3_caps": "tcp-fallback"}));
    let mut c = dial_tcp(a).await.expect("经 TCP 回落握手");
    let r = c
        .request(
            http::Method::POST,
            "https://hysteria/auth",
            &[
                ("hysteria-auth", U1),
                ("hysteria-cc-rx", "0"),
                ("hysteria-caps", "tcp-fallback,fec"),
            ],
        )
        .await;
    assert_eq!(r.status(), 233);
    assert_eq!(r.headers().get("hysteria-caps").unwrap(), "tcp-fallback");
    echo_once(&c, e, b"over tcp").await;
    let big: Vec<u8> = (0..400_000u32).map(|i| (i % 251) as u8).collect();
    echo_once(&c, e, &big).await;
    let max = c.conn.max_datagram_size().expect("节点开了 DATAGRAM");
    c.udp_send(3, &eu.to_string(), b"dgram", max);
    assert_eq!(c.udp_recv().await, (3, eu.to_string(), b"dgram".to_vec()));
    let t = k.get_traffic("hy").unwrap();
    let want = (big.len() + 8 + 5) as i64;
    assert_eq!((t[0].upload, t[0].download), (want, want));
    // 同一个端口的 UDP 照常
    let mut u = dial(a, None).await.unwrap();
    assert_eq!(u.auth(U1, "0").await.status(), 233);
    echo_once(&u, e, b"over udp").await;
    // 浏览器、扫描器：前言不对，回中性 404
    let mut s = crate::tests_tls::connect(a, &[b"http/1.1"]).await;
    s.write_all(
        b"GET / HTTP/1.1
Host: example.test
Connection: close

",
    )
    .await
    .unwrap();
    let mut resp = Vec::new();
    tokio::time::timeout(T, s.read_to_end(&mut resp))
        .await
        .unwrap()
        .unwrap();
    let resp = String::from_utf8_lossy(&resp);
    assert!(
        resp.starts_with("HTTP/1.1 404")
            && resp.ends_with(
                "404 page not found
"
            ),
        "{resp}"
    );
    // 没开回落的节点不听 TCP
    let (_k2, a2) = start(json!({}));
    assert!(tokio::net::TcpStream::connect(a2).await.is_err());
}

/// 连接错误上报用例。
mod reports;
