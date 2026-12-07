//! HY3 masque 模式的端到端用例：h3 客户端发扩展 CONNECT（connect-udp），UDP 载荷走 HTTP Datagram。

use std::net::SocketAddr;
use std::sync::Arc;

use bytes::Bytes;
use pdnd_node::Kernel;
use serde_json::json;

use super::e2e::{Client, dial_h3, dial_quic, echo_udp, start};
use super::{h3peer, socket, wire};
use crate::tests_transport::{T, U1};

type Stream = h3::client::RequestStream<h3_quinn::BidiStream<Bytes>, Bytes>;

/// 普通 UDP 上的 QUIC 连接；`datagram` 见 `dial_h3`。
async fn dial(a: SocketAddr, datagram: bool) -> Client {
    let udp = std::net::UdpSocket::bind("127.0.0.1:0").unwrap();
    udp.set_nonblocking(true).unwrap();
    let sock = Arc::new(socket::Socket::new(vec![udp], None).unwrap());
    dial_h3(a, sock, datagram).await.unwrap()
}

/// 发一个 CONNECT-UDP；请求流不结束（结束等于关会话）。
async fn connect_udp(c: &mut Client, path: &str, auth: &str) -> (http::StatusCode, Stream) {
    let mut b = http::Request::builder()
        .method(http::Method::CONNECT)
        .uri(format!("https://example.test{path}"))
        .extension(h3::ext::Protocol::CONNECT_UDP);
    if !auth.is_empty() {
        b = b.header("proxy-authorization", auth);
    }
    let mut s = c.send.send_request(b.body(()).unwrap()).await.unwrap();
    let resp = tokio::time::timeout(T * 2, s.recv_response())
        .await
        .expect("等 CONNECT-UDP 响应超时")
        .unwrap();
    if resp.status() == http::StatusCode::OK {
        assert_eq!(resp.headers()["capsule-protocol"], "?1");
    }
    (resp.status(), s)
}

fn path(e: SocketAddr) -> String {
    format!("/.well-known/masque/udp/{}/{}/", e.ip(), e.port())
}

fn bearer() -> String {
    format!("Bearer {U1}")
}

fn send(c: &Client, s: &Stream, context: u64, data: &[u8]) {
    let mut out = Vec::new();
    wire::put_varint(&mut out, s.id().into_inner() / 4);
    wire::put_varint(&mut out, context);
    out.extend_from_slice(data);
    c.conn.send_datagram(out.into()).unwrap();
}

/// 收一个数据报，返回（四分之一流号、Context ID、载荷）。
async fn recv(c: &Client) -> (u64, u64, Vec<u8>) {
    let d = tokio::time::timeout(T, c.conn.read_datagram())
        .await
        .expect("等数据报超时")
        .unwrap();
    let (q, n) = wire::get_varint(&d).unwrap();
    let (ctx, m) = wire::get_varint(&d[n..]).unwrap();
    (q, ctx, d[n + m..].to_vec())
}

#[tokio::test(flavor = "multi_thread")]
async fn masque_only() {
    crate::set_block_private_destinations(false);
    let (mut k, a) = start(json!({"hy3_mode": "masque"}));
    let (e1, e2) = (echo_udp().await, echo_udp().await);
    let mut c = dial(a, true).await;

    // 认不出的口令、没带口令、路径不对：404，连接仍未认证
    for (p, auth) in [
        (path(e1), "Bearer nope".to_owned()),
        (path(e1), String::new()),
        ("/.well-known/masque/udp/127.0.0.1/0/".to_owned(), bearer()),
        ("/other".to_owned(), bearer()),
    ] {
        let (st, _) = connect_udp(&mut c, &p, &auth).await;
        assert_eq!(st, http::StatusCode::NOT_FOUND, "{p} {auth}");
    }

    let (st, s1) = connect_udp(&mut c, &path(e1), &bearer()).await;
    assert_eq!(st, http::StatusCode::OK);
    let q1 = s1.id().into_inner() / 4;
    // 不认识的 Context ID 被丢，不断会话
    send(&c, &s1, 1, b"ignored");
    send(&c, &s1, 0, b"hello masque");
    assert_eq!(recv(&c).await, (q1, 0, b"hello masque".to_vec()));
    let big = vec![7u8; 1000];
    send(&c, &s1, 0, &big);
    assert_eq!(recv(&c).await, (q1, 0, big.clone()));

    // 同一连接上第二个会话：Basic 的口令部分；数据报按流分开
    let basic = {
        use base64::Engine;
        let b = base64::engine::general_purpose::STANDARD.encode(format!("u:{U1}"));
        format!("Basic {b}")
    };
    let (st, s2) = connect_udp(&mut c, &path(e2), &basic).await;
    assert_eq!(st, http::StatusCode::OK);
    let q2 = s2.id().into_inner() / 4;
    assert_ne!(q1, q2);
    send(&c, &s2, 0, b"second");
    assert_eq!(recv(&c).await, (q2, 0, b"second".to_vec()));
    send(&c, &s1, 0, b"first");
    assert_eq!(recv(&c).await, (q1, 0, b"first".to_vec()));
    assert_eq!(k.online_ips("hy").len(), 1);

    // 已是 masque 的连接：别的口令、普通请求回 404，原会话照常
    let (st, _) = connect_udp(&mut c, &path(e1), "Bearer nope").await;
    assert_eq!(st, http::StatusCode::NOT_FOUND);
    let r = c
        .request(http::Method::GET, "https://example.test/", &[])
        .await;
    assert_eq!(r.status(), http::StatusCode::NOT_FOUND);
    send(&c, &s1, 0, b"still");
    assert_eq!(recv(&c).await, (q1, 0, b"still".to_vec()));

    // 目标端口没人听：会话不断，之后照常
    let dead = std::net::UdpSocket::bind("127.0.0.1:0")
        .unwrap()
        .local_addr()
        .unwrap();
    let (st, s3) = connect_udp(&mut c, &path(dead), &bearer()).await;
    assert_eq!(st, http::StatusCode::OK);
    send(&c, &s3, 0, b"void");
    send(&c, &s1, 0, b"alive");
    assert_eq!(recv(&c).await, (q1, 0, b"alive".to_vec()));

    // 请求流结束：会话收尾
    drop((s1, s2, s3));
    let mut left = 50;
    while !k.online_ips("hy").is_empty() {
        left -= 1;
        assert!(left > 0, "会话没有收尾");
        tokio::time::sleep(T / 50).await;
    }
    // 流量记在用户名下
    let want = (12 + 1000 + 6 + 5 + 5 + 5) as i64;
    let t = k.get_traffic("hy").unwrap();
    assert_eq!(t.len(), 1);
    // 发往没人听的端口的 4 字节只有上行
    assert_eq!((t[0].id, t[0].upload, t[0].download), (1, want + 4, want));

    // masque 专用节点不接 hy2 认证
    let mut c = dial(a, true).await;
    assert_eq!(c.auth(U1, "0").await.status(), http::StatusCode::NOT_FOUND);
}

#[tokio::test(flavor = "multi_thread")]
async fn masque_auto_and_off() {
    crate::set_block_private_destinations(false);
    let e = echo_udp().await;

    // auto：两种都接，按连接分
    let (_k, a) = start(json!({"hy3_mode": "auto"}));
    let mut c = dial(a, true).await;
    assert_eq!(c.auth(U1, "0").await.status().as_u16(), 233);
    // hy2 认证的连接上，数据报仍是 hy2 的 UDP 格式
    c.udp_send(7, &e.to_string(), b"hy2 udp", 1200);
    assert_eq!(c.udp_recv().await, (7, e.to_string(), b"hy2 udp".to_vec()));
    let mut c = dial(a, true).await;
    let (st, s) = connect_udp(&mut c, &path(e), &bearer()).await;
    assert_eq!(st, http::StatusCode::OK);
    send(&c, &s, 0, b"auto");
    assert_eq!(recv(&c).await.2, b"auto");

    // 缺省（turbo）：CONNECT-UDP 按伪装站回 404
    let (_k, a) = start(json!({}));
    let mut c = dial(a, true).await;
    let (st, _) = connect_udp(&mut c, &path(e), &bearer()).await;
    assert_eq!(st, http::StatusCode::NOT_FOUND);
}

/// 对端 SETTINGS 没声明 H3_DATAGRAM：等够 3 秒后按伪装站回 404。
#[tokio::test(flavor = "multi_thread")]
async fn masque_needs_peer_datagrams() {
    crate::set_block_private_destinations(false);
    let (_k, a) = start(json!({"hy3_mode": "masque"}));
    let e = echo_udp().await;
    let mut c = dial(a, false).await;
    let begin = std::time::Instant::now();
    let (st, _) = connect_udp(&mut c, &path(e), &bearer()).await;
    assert_eq!(st, http::StatusCode::NOT_FOUND);
    assert!(begin.elapsed() >= std::time::Duration::from_millis(2900));
}

/// 真实 Go 客户端（`pdnd/cmd/pandora-hy3-probe`，quic-go http3）：auto 节点当 HY2 用、auto 节点上的 HY3（fec）、
/// turbo 节点，认证、TCP、UDP 都得通。quic-go 看到服务端 SETTINGS 带 H3_DATAGRAM 会抢读数据报（见 h3peer）。
/// `PDND_HY3_GO_PROBE` 指向编好的探针，没设就跳过。
#[tokio::test(flavor = "multi_thread")]
#[ignore = "要 Go 探针，手动跑"]
async fn go_client_on_auto_and_off() {
    let Ok(probe) = std::env::var("PDND_HY3_GO_PROBE") else {
        return;
    };
    crate::set_block_private_destinations(false);
    let (tcp, udp) = (crate::tests_transport::echo().await, echo_udp().await);
    let pw = std::env::temp_dir().join(format!("pdnd-hy3-pw-{}", std::process::id()));
    std::fs::write(&pw, U1).unwrap();
    let cases = [
        (json!({"hy3_mode": "auto"}), ""),
        (
            json!({"protocol": "hy3", "hy3_mode": "auto", "hy3_caps": "fec"}),
            "fec",
        ),
        (json!({}), ""),
    ];
    for (extra, caps) in cases {
        let (_k, a) = start(extra.clone());
        let mut args = vec![
            "-server".to_owned(),
            a.to_string(),
            "-password-file".to_owned(),
            pw.display().to_string(),
            "-sni".to_owned(),
            "example.test".to_owned(),
            "-insecure".to_owned(),
            "-tcp".to_owned(),
            tcp.to_string(),
            "-udp".to_owned(),
            udp.to_string(),
            "-timeout".to_owned(),
            "8s".to_owned(),
        ];
        if !caps.is_empty() {
            args.extend(["-caps".to_owned(), caps.to_owned()]);
        }
        let probe = probe.clone();
        let out = tokio::task::spawn_blocking(move || {
            std::process::Command::new(probe).args(args).output()
        })
        .await
        .unwrap()
        .unwrap();
        let text = format!(
            "{}{}",
            String::from_utf8_lossy(&out.stdout),
            String::from_utf8_lossy(&out.stderr)
        );
        println!("{extra}: {text}");
        assert!(
            out.status.success() && text.contains("udp "),
            "{extra}: {text}"
        );
        assert!(text.contains(&format!("caps={caps:?}")), "{extra}: {text}");
    }
    let _ = std::fs::remove_file(&pw);
}

/// 照 quic-go http3 客户端的线格式手写一条连接：先开控制流发 SETTINGS（`datagram` 决定带不带 H3_DATAGRAM=1），
/// `early` 时在 SETTINGS 之前先开一条请求流；返回服务端 SETTINGS 里有没有声明 H3_DATAGRAM。
async fn server_declares(a: SocketAddr, datagram: bool, early: bool) -> bool {
    let udp = std::net::UdpSocket::bind("127.0.0.1:0").unwrap();
    udp.set_nonblocking(true).unwrap();
    let sock = Arc::new(socket::Socket::new(vec![udp], None).unwrap());
    let (conn, _ep) = dial_quic(a, sock).await.unwrap();
    let mut req = None;
    if early {
        // 只发 HEADERS 帧类型、不发长度：服务端判定只看它先到，h3 也会一直等后文不报错
        let (mut s, r) = conn.open_bi().await.unwrap();
        s.write_all(&[0x01]).await.unwrap();
        req = Some((s, r));
        tokio::time::sleep(T / 20).await;
    }
    // 控制流类型 0；SETTINGS：MAX_FIELD_SECTION_SIZE（0x06），可选 H3_DATAGRAM（0x33）=1
    let mut ctl = vec![0x00, 0x04, 0x00, 0x06, 0x44, 0x00];
    if datagram {
        ctl.extend([0x33, 0x01]);
    }
    ctl[2] = u8::try_from(ctl.len() - 3).unwrap();
    let mut c = conn.open_uni().await.unwrap();
    c.write_all(&ctl).await.unwrap();
    // 服务端还会开 GREASE、QPACK 流：逐条看，认出控制流为止
    let found = async {
        loop {
            let mut s = conn.accept_uni().await.unwrap();
            let mut head = Vec::new();
            loop {
                if let Some(v) = h3peer::parse(&head) {
                    match v {
                        Some(on) => return on,
                        None => break,
                    }
                }
                match s.read_chunk(usize::MAX, true).await.unwrap() {
                    Some(ch) => head.extend_from_slice(&ch.bytes),
                    None => break,
                }
            }
        }
    };
    let on = tokio::time::timeout(T * 2, found)
        .await
        .expect("等服务端 SETTINGS 超时");
    drop((c, req));
    on
}

/// auto 只对自己声明了 H3_DATAGRAM、且等了服务端 SETTINGS 才发请求的连接声明 H3_DATAGRAM：
/// quic-go 客户端看到服务端声明就抢读数据报，hy2 的 UDP 回包被它丢掉。masque 专用节点一律声明，turbo 一律不声明。
#[tokio::test(flavor = "multi_thread")]
async fn auto_declares_datagram_per_connection() {
    let (_k, auto) = start(json!({"hy3_mode": "auto"}));
    assert!(!server_declares(auto, false, false).await, "hy2 客户端");
    assert!(server_declares(auto, true, false).await, "MASQUE 客户端");
    assert!(
        !server_declares(auto, true, true).await,
        "没等 SETTINGS 就发请求"
    );
    let (_k, only) = start(json!({"hy3_mode": "masque"}));
    assert!(server_declares(only, false, false).await);
    let (_k, off) = start(json!({}));
    assert!(!server_declares(off, true, false).await);

    // 不声明的 auto 连接按 turbo：CONNECT-UDP 立刻按伪装站回 404，不等对端 SETTINGS
    crate::set_block_private_destinations(false);
    let e = echo_udp().await;
    let mut c = dial(auto, false).await;
    let begin = std::time::Instant::now();
    let (st, _) = connect_udp(&mut c, &path(e), &bearer()).await;
    assert_eq!(st, http::StatusCode::NOT_FOUND);
    assert!(begin.elapsed() < std::time::Duration::from_secs(2));
}
