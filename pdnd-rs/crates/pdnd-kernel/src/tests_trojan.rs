//! trojan 入站接线用例：裸 TCP / TLS / ws 上的 TCP 转发、UDP ASSOCIATE 每帧自带地址、
//! 认证失败交回落（格式不像口令时不等凑满 58 字节），配置口径同 Go 版 `trojan.go` Validate。

use std::net::SocketAddr;

use futures_util::StreamExt;
use serde_json::json;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::{TcpListener, TcpStream, UdpSocket};

use super::tests_transport::{T, U1, WsLike, echo, self_tls, start_proto};
use super::*;

/// 口令行 + 请求头（cmd 1 TCP / 3 UDP，IPv4 目标）+ 首包。
fn trojan_req(password: &str, cmd: u8, to: SocketAddr, data: &[u8]) -> Vec<u8> {
    let mut r = hex_sha224(password);
    r.extend_from_slice(b"\r\n");
    r.push(cmd);
    r.extend_from_slice(&udp_addr(to));
    r.extend_from_slice(b"\r\n");
    r.extend_from_slice(data);
    r
}

fn hex_sha224(p: &str) -> Vec<u8> {
    use sha2::Digest;
    sha2::Sha224::digest(p.as_bytes())
        .iter()
        .flat_map(|b| format!("{b:02x}").into_bytes())
        .collect()
}

fn udp_addr(a: SocketAddr) -> Vec<u8> {
    let SocketAddr::V4(v4) = a else {
        panic!("测试只用 IPv4")
    };
    let mut out = vec![1];
    out.extend_from_slice(&v4.ip().octets());
    out.extend_from_slice(&v4.port().to_be_bytes());
    out
}

fn udp_frame(to: SocketAddr, data: &[u8]) -> Vec<u8> {
    let mut f = udp_addr(to);
    f.extend_from_slice(&u16::try_from(data.len()).unwrap().to_be_bytes());
    f.extend_from_slice(b"\r\n");
    f.extend_from_slice(data);
    f
}

async fn read_n<S: tokio::io::AsyncRead + Unpin>(s: &mut S, n: usize) -> Vec<u8> {
    let mut b = vec![0u8; n];
    tokio::time::timeout(T, s.read_exact(&mut b))
        .await
        .expect("读超时")
        .unwrap();
    b
}

#[tokio::test(flavor = "multi_thread")]
async fn trojan_tcp_plain_and_tls() {
    let e = echo().await;
    for raw in [json!({}), self_tls(json!({}))] {
        let tls = raw.get("tls").is_some();
        let (_k, a) = start_proto("trojan", raw);
        let req = trojan_req(U1, 1, e, b"hello");
        // 服务端不回响应头：回来的直接是回显
        if tls {
            let mut s = super::tests_tls::connect(a, &[b"http/1.1"]).await;
            s.write_all(&req).await.unwrap();
            assert_eq!(read_n(&mut s, 5).await, b"hello");
        } else {
            let mut s = TcpStream::connect(a).await.unwrap();
            s.write_all(&req[..30]).await.unwrap();
            s.write_all(&req[30..]).await.unwrap();
            assert_eq!(read_n(&mut s, 5).await, b"hello");
            s.write_all(b"again").await.unwrap();
            assert_eq!(read_n(&mut s, 5).await, b"again");
        }
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn trojan_udp_frames_carry_address() {
    set_block_private_destinations(false);
    let mut echos = Vec::new();
    for _ in 0..2 {
        let u = UdpSocket::bind("127.0.0.1:0").await.unwrap();
        echos.push(u.local_addr().unwrap());
        tokio::spawn(async move {
            let mut b = [0u8; 2048];
            while let Ok((n, from)) = u.recv_from(&mut b).await {
                let _ = u.send_to(&b[..n], from).await;
            }
        });
    }
    let (_k, a) = start_proto("trojan", json!({}));
    let mut s = TcpStream::connect(a).await.unwrap();
    // 请求头里的目标不参与转发；首帧跟在头后同一次写出
    let mut first = trojan_req(U1, 3, echos[0], &[]);
    first.extend_from_slice(&udp_frame(echos[0], b"one"));
    s.write_all(&first).await.unwrap();
    let want = udp_frame(echos[0], b"one");
    assert_eq!(read_n(&mut s, want.len()).await, want);
    s.write_all(&udp_frame(echos[1], b"two")).await.unwrap();
    let want = udp_frame(echos[1], b"two");
    assert_eq!(read_n(&mut s, want.len()).await, want);
}

/// 回落站点：回 `site:` 加收到的字节（读到对端半关为止）。
async fn site() -> SocketAddr {
    let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let a = l.local_addr().unwrap();
    tokio::spawn(async move {
        while let Ok((mut s, _)) = l.accept().await {
            tokio::spawn(async move {
                let mut got = Vec::new();
                let _ = s.read_to_end(&mut got).await;
                let _ = s.write_all(b"site:").await;
                let _ = s.write_all(&got).await;
            });
        }
    });
    a
}

#[tokio::test(flavor = "multi_thread")]
async fn trojan_rejects_go_to_fallback() {
    set_block_private_destinations(false);
    // 没配回落：短 HTTP 请求（不足 58 字节）立刻由中性页面接住，不等 10 秒读超时
    let (_k, a) = start_proto("trojan", json!({}));
    let mut c = TcpStream::connect(a).await.unwrap();
    c.write_all(b"GET / HTTP/1.1\r\nHost: x\r\n\r\n")
        .await
        .unwrap();
    let mut head = [0u8; 12];
    tokio::time::timeout(std::time::Duration::from_secs(2), c.read_exact(&mut head))
        .await
        .expect("中性页面应立刻应答")
        .unwrap();
    assert_eq!(&head, b"HTTP/1.1 404");

    // 配了回落：格式对但不在册的口令，已读字节原样交给回落站点
    let st = site().await;
    let (_k2, a) = start_proto("trojan", json!({"fallback": st.to_string()}));
    let probe = trojan_req("not-a-user", 1, st, b"tail");
    let mut c = TcpStream::connect(a).await.unwrap();
    c.write_all(&probe).await.unwrap();
    c.shutdown().await.unwrap();
    let mut out = Vec::new();
    tokio::time::timeout(T, c.read_to_end(&mut out))
        .await
        .unwrap()
        .unwrap();
    let mut want = b"site:".to_vec();
    want.extend_from_slice(&probe);
    assert_eq!(out, want);
}

#[tokio::test(flavor = "multi_thread")]
async fn trojan_over_ws() {
    let e = echo().await;
    let (_k, a) = start_proto("trojan", json!({"network": "ws", "path": "/tj"}));
    let tcp = TcpStream::connect(a).await.unwrap();
    let mut ws = tokio_tungstenite::client_async("ws://x.test/tj", tcp)
        .await
        .unwrap()
        .0;
    WsLike::send_bin(&mut ws, trojan_req(U1, 1, e, b"over-ws")).await;
    let mut got = Vec::new();
    while got.len() < 7 {
        got.extend_from_slice(&WsLike::recv_bin(&mut ws).await);
    }
    assert_eq!(got, b"over-ws");
    // 错口令：ws 承载上直接断开（回落只在 tcp 直连类承载上）
    let tcp = TcpStream::connect(a).await.unwrap();
    let mut ws = tokio_tungstenite::client_async("ws://x.test/tj", tcp)
        .await
        .unwrap()
        .0;
    WsLike::send_bin(&mut ws, trojan_req("nobody", 1, e, b"x")).await;
    let end = tokio::time::timeout(T, ws.next()).await.unwrap();
    assert!(
        !matches!(
            end,
            Some(Ok(tokio_tungstenite::tungstenite::Message::Binary(_)))
        ),
        "{end:?}"
    );
}

#[test]
fn trojan_config_rules() {
    let e = |raw: serde_json::Value| {
        vless::parse_trojan_spec(raw.as_object().unwrap())
            .err()
            .unwrap_or_default()
    };
    let key = base64::Engine::encode(&base64::engine::general_purpose::URL_SAFE_NO_PAD, [7u8; 32]);
    let reality = json!({"security": "reality", "dest": "a.com:443", "server_names": ["a.com"], "private_key": key});
    let with = |extra: serde_json::Value| {
        let mut r = reality.clone();
        r.as_object_mut()
            .unwrap()
            .extend(extra.as_object().unwrap().clone());
        r
    };
    assert!(e(json!({"network": "xhttp"})).contains("xhttp"));
    assert!(e(with(json!({"network": "ws"}))).contains("cannot stack REALITY"));
    assert!(e(with(json!({"network": "httpupgrade"}))).contains("cannot stack REALITY"));
    assert!(e(json!({"security": "tls"})).contains("security"));
    assert!(e(json!({"fallback": "http://x"})).contains("fallback"));
    let ok =
        vless::parse_trojan_spec(with(json!({"network": "grpc"})).as_object().unwrap()).unwrap();
    assert!(ok.reality.is_some() && ok.proto == vless::Proto::Trojan);
}
