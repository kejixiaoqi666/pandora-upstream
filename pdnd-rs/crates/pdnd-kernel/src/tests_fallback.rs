//! vless 认证失败的回落接线用例：版本字节不对、UUID 不在名单都交给回落；没配回落是中性 404；
//! 已认证的用户不受影响。

use std::net::SocketAddr;
use std::time::Duration;

use pdnd_node::{InboundConfig, Kernel, User};
use serde_json::json;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::{TcpListener, TcpStream};

use super::*;

const T: Duration = Duration::from_secs(5);
const U1: &str = "5f8c6a2e-3b1d-4c7a-9e2f-0a1b2c3d4e5f";

fn start(raw: serde_json::Value) -> (NativeKernel, SocketAddr) {
    let port = std::net::TcpListener::bind("127.0.0.1:0")
        .unwrap()
        .local_addr()
        .unwrap()
        .port();
    let mut k = NativeKernel::new();
    let cfg = InboundConfig {
        tag: "fb".into(),
        listen: "127.0.0.1".into(),
        protocol: "vless".into(),
        port,
        raw: raw.as_object().unwrap().clone(),
    };
    let u = User {
        id: 1,
        uuid: U1.into(),
        ..User::default()
    };
    k.apply_inbound_with_users(&cfg, &[u]).unwrap();
    (k, SocketAddr::from(([127, 0, 0, 1], port)))
}

/// 回落站点：收完请求后回 `site:` 加收到的全部字节。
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

async fn exchange(server: SocketAddr, send: &[u8]) -> Vec<u8> {
    let mut c = TcpStream::connect(server).await.unwrap();
    c.write_all(send).await.unwrap();
    c.shutdown().await.unwrap();
    let mut out = Vec::new();
    tokio::time::timeout(T, c.read_to_end(&mut out))
        .await
        .expect("回落应答超时")
        .unwrap();
    out
}

#[tokio::test(flavor = "multi_thread")]
async fn vless_rejects_go_to_neutral_page() {
    let (_k, a) = start(json!({}));
    let out = exchange(a, b"GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n").await;
    let out = String::from_utf8_lossy(&out);
    assert!(out.starts_with("HTTP/1.1 404 Not Found\r\n"), "{out}");
    assert!(out.ends_with("\r\n\r\n404 page not found\n"), "{out}");
    // 版本对、UUID 不在名单：同样由中性页面接住（这些字节不是 HTTP，回 400）
    let mut probe = vec![0u8];
    probe.extend_from_slice(&[7u8; 16]);
    probe.extend_from_slice(b"\0\x01");
    let out = exchange(a, &probe).await;
    assert!(out.starts_with(b"HTTP/1.1 400 Bad Request\r\n"));
}

#[tokio::test(flavor = "multi_thread")]
async fn vless_rejects_go_to_fallback_site() {
    set_block_private_destinations(false);
    let s = site().await;
    let (_k, a) = start(json!({"fallback": s.to_string()}));
    let http = b"GET /x HTTP/1.1\r\nHost: a\r\n\r\n";
    let mut want = b"site:".to_vec();
    want.extend_from_slice(http);
    assert_eq!(exchange(a, http).await, want);

    let mut probe = vec![0u8];
    probe.extend_from_slice(&[9u8; 16]);
    probe.extend_from_slice(b"tail-bytes");
    let mut want = b"site:".to_vec();
    want.extend_from_slice(&probe);
    assert_eq!(
        exchange(a, &probe).await,
        want,
        "未知 UUID 的字节原样到回落站点"
    );

    // 已认证用户照常转发
    let echo = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let e = echo.local_addr().unwrap();
    tokio::spawn(async move {
        let (mut s, _) = echo.accept().await.unwrap();
        let mut b = [0u8; 2];
        s.read_exact(&mut b).await.unwrap();
        s.write_all(&b).await.unwrap();
    });
    let mut req = vec![0u8];
    req.extend_from_slice(&vless::parse_uuid(U1).unwrap());
    req.extend_from_slice(&[0, 1]);
    req.extend_from_slice(&e.port().to_be_bytes());
    req.extend_from_slice(&[1, 127, 0, 0, 1]);
    req.extend_from_slice(b"ok");
    let mut c = TcpStream::connect(a).await.unwrap();
    c.write_all(&req).await.unwrap();
    let mut b = [0u8; 4];
    tokio::time::timeout(T, c.read_exact(&mut b))
        .await
        .unwrap()
        .unwrap();
    assert_eq!(&b, b"\0\0ok");
}
