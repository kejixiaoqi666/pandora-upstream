//! socks / http 入站：SOCKS5 CONNECT 与 UDP ASSOCIATE、SOCKS4a、HTTP CONNECT 与明文 GET 转发、
//! 认证失败的应答、TLS 上的 socks；配置口径同 Go Validate。

use std::net::SocketAddr;

use base64::Engine;
use serde_json::json;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::net::{TcpListener, TcpStream, UdpSocket};

use super::tests_tls::connect;
use super::tests_transport::{T, U1, echo, self_tls, start_proto};
use super::*;

async fn read_n<S: AsyncRead + Unpin>(s: &mut S, n: usize) -> Vec<u8> {
    let mut b = vec![0u8; n];
    tokio::time::timeout(T, s.read_exact(&mut b))
        .await
        .expect("读超时")
        .expect("读失败");
    b
}

/// 读到对端关闭。
async fn read_all<S: AsyncRead + Unpin>(s: &mut S) -> Vec<u8> {
    let mut b = Vec::new();
    tokio::time::timeout(T, s.read_to_end(&mut b))
        .await
        .expect("读超时")
        .ok();
    b
}

async fn ping<S: AsyncRead + AsyncWrite + Unpin>(s: &mut S) {
    s.write_all(b"ping-pong").await.unwrap();
    s.flush().await.unwrap();
    assert_eq!(read_n(s, 9).await, b"ping-pong");
}

/// SOCKS5 方法协商 + 用户名口令认证，返回认证应答。
async fn socks5_auth<S: AsyncRead + AsyncWrite + Unpin>(
    s: &mut S,
    name: &str,
    pw: &str,
) -> Vec<u8> {
    s.write_all(&[5, 2, 0, 2]).await.unwrap();
    s.flush().await.unwrap();
    assert_eq!(read_n(s, 2).await, [5, 2]);
    let mut m = vec![1, name.len() as u8];
    m.extend_from_slice(name.as_bytes());
    m.push(pw.len() as u8);
    m.extend_from_slice(pw.as_bytes());
    s.write_all(&m).await.unwrap();
    s.flush().await.unwrap();
    read_n(s, 2).await
}

fn socks5_req(cmd: u8, to: SocketAddr) -> Vec<u8> {
    let mut m = vec![5, cmd, 0];
    target::Target::write_addr(to, &mut m);
    m
}

async fn socks5_connect<S: AsyncRead + AsyncWrite + Unpin>(s: &mut S, to: SocketAddr) {
    assert_eq!(socks5_auth(s, U1, U1).await, [1, 0]);
    s.write_all(&socks5_req(1, to)).await.unwrap();
    s.flush().await.unwrap();
    assert_eq!(read_n(s, 10).await, [5, 0, 0, 1, 0, 0, 0, 0, 0, 0]);
}

#[tokio::test(flavor = "multi_thread")]
async fn socks5_connect_and_rejects() {
    let e = echo().await;
    let (_k, a) = start_proto("socks", json!({}));
    let mut s = TcpStream::connect(a).await.unwrap();
    socks5_connect(&mut s, e).await;
    ping(&mut s).await;
    // 错口令、用户名与口令不一致：认证应答 [1, 1]
    for (n, p) in [(U1, "nope"), ("other", "other")] {
        let mut s = TcpStream::connect(a).await.unwrap();
        assert_eq!(socks5_auth(&mut s, n, p).await, [1, 1]);
        assert!(read_all(&mut s).await.is_empty());
    }
    // 只报免认证方法：回 [5, 0xff]
    let mut s = TcpStream::connect(a).await.unwrap();
    s.write_all(&[5, 1, 0]).await.unwrap();
    assert_eq!(read_n(&mut s, 2).await, [5, 0xff]);
    assert!(read_all(&mut s).await.is_empty());
}

#[tokio::test(flavor = "multi_thread")]
async fn socks4a_connect() {
    let e = echo().await;
    let (_k, a) = start_proto("socks", json!({}));
    let p = e.port().to_be_bytes();
    let req = |user: &str| {
        let mut m = vec![4, 1, p[0], p[1], 0, 0, 0, 1];
        m.extend_from_slice(user.as_bytes());
        m.push(0);
        m.extend_from_slice(b"localhost\0");
        m
    };
    let mut s = TcpStream::connect(a).await.unwrap();
    s.write_all(&req(U1)).await.unwrap();
    assert_eq!(read_n(&mut s, 8).await, [0, 90, p[0], p[1], 0, 0, 0, 0]);
    ping(&mut s).await;
    let mut s = TcpStream::connect(a).await.unwrap();
    s.write_all(&req("nobody")).await.unwrap();
    assert_eq!(read_n(&mut s, 2).await, [0, 93]);
}

#[tokio::test(flavor = "multi_thread")]
async fn socks5_udp_associate() {
    set_block_private_destinations(false);
    let e = UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let ea = e.local_addr().unwrap();
    tokio::spawn(async move {
        let mut b = [0u8; 2048];
        while let Ok((n, from)) = e.recv_from(&mut b).await {
            let _ = e.send_to(&b[..n], from).await;
        }
    });
    let (_k, a) = start_proto("socks", json!({"network": "udp"}));
    let mut s = TcpStream::connect(a).await.unwrap();
    assert_eq!(socks5_auth(&mut s, U1, U1).await, [1, 0]);
    s.write_all(&socks5_req(3, "0.0.0.0:0".parse().unwrap()))
        .await
        .unwrap();
    let r = read_n(&mut s, 10).await;
    assert_eq!(r[..4], [5, 0, 0, 1]);
    let relay = SocketAddr::new(a.ip(), u16::from_be_bytes([r[8], r[9]]));
    let c = UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let mut b = [0u8; 2048];
    for msg in [&b"one"[..], b"second"] {
        let mut d = vec![0, 0, 0];
        target::Target::write_addr(ea, &mut d);
        d.extend_from_slice(msg);
        c.send_to(&d, relay).await.unwrap();
        let (n, _) = tokio::time::timeout(T, c.recv_from(&mut b))
            .await
            .unwrap()
            .unwrap();
        // 回包带目标的地址头
        let mut want = vec![0, 0, 0];
        target::Target::write_addr(ea, &mut want);
        want.extend_from_slice(msg);
        assert_eq!(&b[..n], want);
    }
    // 控制连接一断，关联收尾：再发不再有回包
    drop(s);
    tokio::time::sleep(std::time::Duration::from_millis(200)).await;
    let mut d = vec![0, 0, 0];
    target::Target::write_addr(ea, &mut d);
    d.extend_from_slice(b"late");
    let _ = c.send_to(&d, relay).await;
    let late =
        tokio::time::timeout(std::time::Duration::from_millis(400), c.recv_from(&mut b)).await;
    assert!(!matches!(late, Ok(Ok(_))), "关联收尾后不应再有回包");
}

fn basic(user: &str, pw: &str) -> String {
    format!(
        "Basic {}",
        base64::engine::general_purpose::STANDARD.encode(format!("{user}:{pw}"))
    )
}

async fn head<S: AsyncRead + Unpin>(s: &mut S) -> String {
    let mut got = Vec::new();
    while !got.ends_with(b"\r\n\r\n") {
        got.extend(read_n(s, 1).await);
    }
    String::from_utf8(got).unwrap()
}

#[tokio::test(flavor = "multi_thread")]
async fn http_connect_and_rejects() {
    let e = echo().await;
    let (_k, a) = start_proto("http", json!({}));
    let mut s = TcpStream::connect(a).await.unwrap();
    let req = format!(
        "CONNECT {e} HTTP/1.1\r\nHost: {e}\r\nProxy-Authorization: {}\r\n\r\n",
        basic(U1, U1)
    );
    s.write_all(req.as_bytes()).await.unwrap();
    let h = head(&mut s).await;
    assert!(
        h.starts_with("HTTP/1.1 200 Connection Established\r\n"),
        "{h}"
    );
    ping(&mut s).await;
    // 没带凭据：407 并给出认证方式；错凭据：407 不给；POST：405
    for (req, want, ask) in [
        (
            format!("CONNECT {e} HTTP/1.1\r\nHost: {e}\r\n\r\n"),
            "407",
            true,
        ),
        (
            format!(
                "CONNECT {e} HTTP/1.1\r\nProxy-Authorization: {}\r\n\r\n",
                basic(U1, "nope")
            ),
            "407",
            false,
        ),
        (
            format!(
                "POST http://{e}/ HTTP/1.1\r\nProxy-Authorization: {}\r\n\r\n",
                basic(U1, U1)
            ),
            "405",
            false,
        ),
    ] {
        let mut s = TcpStream::connect(a).await.unwrap();
        s.write_all(req.as_bytes()).await.unwrap();
        let got = String::from_utf8(read_all(&mut s).await).unwrap();
        assert!(got.starts_with(&format!("HTTP/1.1 {want} ")), "{got}");
        assert_eq!(got.contains("Proxy-Authenticate: Basic"), ask, "{got}");
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn http_get_forward_strips_proxy_headers() {
    set_block_private_destinations(false);
    let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let o = l.local_addr().unwrap();
    let (tx, rx) = tokio::sync::oneshot::channel();
    tokio::spawn(async move {
        let (mut s, _) = l.accept().await.unwrap();
        let h = head(&mut s).await;
        let _ = tx.send(h);
        let _ = s
            .write_all(b"HTTP/1.1 200 OK\r\nContent-Length: 5\r\nConnection: close\r\n\r\nhello")
            .await;
    });
    let (_k, a) = start_proto("http", json!({}));
    let mut s = TcpStream::connect(a).await.unwrap();
    let req = format!(
        "GET http://{o}/a/b?x=1 HTTP/1.1\r\nHost: {o}\r\nUser-Agent: t\r\nProxy-Connection: keep-alive\r\nProxy-Authorization: {}\r\n\r\n",
        basic(U1, U1)
    );
    s.write_all(req.as_bytes()).await.unwrap();
    let got = String::from_utf8(read_all(&mut s).await).unwrap();
    assert!(
        got.starts_with("HTTP/1.1 200 OK") && got.ends_with("hello"),
        "{got}"
    );
    let seen = rx.await.unwrap();
    assert!(seen.starts_with("GET /a/b?x=1 HTTP/1.1\r\n"), "{seen}");
    assert!(seen.contains("User-Agent: t\r\n") && seen.contains("Connection: close\r\n"));
    assert!(!seen.to_ascii_lowercase().contains("proxy-"), "{seen}");
}

#[tokio::test(flavor = "multi_thread")]
async fn socks_and_http_over_tls() {
    let e = echo().await;
    let (_k, a) = start_proto("socks", self_tls(json!({})));
    let mut s = connect(a, &[]).await;
    socks5_connect(&mut s, e).await;
    ping(&mut s).await;
    let (_k2, a2) = start_proto("http", self_tls(json!({})));
    let mut s = connect(a2, &[]).await;
    let req = format!(
        "CONNECT {e} HTTP/1.1\r\nProxy-Authorization: {}\r\n\r\n",
        basic(U1, U1)
    );
    s.write_all(req.as_bytes()).await.unwrap();
    s.flush().await.unwrap();
    assert!(head(&mut s).await.starts_with("HTTP/1.1 200 "));
    ping(&mut s).await;
}

#[test]
fn proxy_config_rules() {
    let e =
        |f: fn(&serde_json::Map<String, serde_json::Value>) -> Result<vless::Spec, String>,
         raw: serde_json::Value| { f(raw.as_object().unwrap()).err().unwrap_or_default() };
    assert!(
        e(vless::parse_socks_spec, json!({"network": "ws"})).contains("transport is unsupported")
    );
    assert!(
        e(vless::parse_http_spec, json!({"network": "udp"})).contains("transport is unsupported")
    );
    assert!(e(vless::parse_http_spec, json!({"security": "reality"})).contains("security"));
    assert!(e(vless::parse_socks_spec, json!({"network": "udp"})).is_empty());
    assert!(
        e(
            vless::parse_socks_spec,
            json!({"network": "TCP", "security": "none"})
        )
        .is_empty()
    );
    // tls 开了但没有证书：报错；tls 不是布尔 true 就当没开
    assert!(!e(vless::parse_http_spec, json!({"tls": true})).is_empty());
    assert!(e(vless::parse_http_spec, json!({"tls": "true"})).is_empty());
}
