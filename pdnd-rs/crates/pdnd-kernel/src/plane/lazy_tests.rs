//! 按需嗅探的懒拨号：按 SNI / Host 选出站、目标地址不改写、服务端先说话的协议、半关、
//! 走向已确定的连接不嗅探。

use tokio::io::{AsyncReadExt, AsyncWriteExt};

use super::*;
use crate::plane::Upstream as Up;
use crate::sniff::tests::client_hello;

fn is_lazy(u: &Up) -> bool {
    matches!(u, Up::Pipe { .. })
}

/// 写一段数据，读回同样长度的回显；读不到返回 None。
async fn roundtrip(s: &mut Up, data: &[u8]) -> Option<Vec<u8>> {
    s.write_all(data).await.ok()?;
    let mut b = vec![0u8; data.len()];
    tokio::time::timeout(T, s.read_exact(&mut b))
        .await
        .ok()?
        .ok()?;
    Some(b)
}

#[tokio::test(flavor = "multi_thread")]
async fn sniff_picks_outbound_by_sni_and_host() {
    let e = echo().await;
    let socks = upstream("socks", e).await;
    let p = plane(json!({
        "outbounds": [{"tag": "s", "type": "socks5", "settings": socks.settings()}],
        "routes": [
            {"matcher": {"domain_suffix": "blocked.test"}, "outbound": "block"},
            {"matcher": {"app_protocol": "http"}, "outbound": "s"},
        ],
    }));
    let t = Target::Ip(e);
    // SNI 命中 block：连接建立后被断开
    let mut s = p.dial_tcp(1, peer(), &t).await.unwrap();
    assert!(is_lazy(&s));
    assert_eq!(
        roundtrip(&mut s, &client_hello("a.blocked.test", 0)).await,
        None
    );
    // SNI 没命中：直连，攒的字节原样送到
    let hello = client_hello("ok.test", 0);
    let mut s = p.dial_tcp(1, peer(), &t).await.unwrap();
    assert_eq!(roundtrip(&mut s, &hello).await.as_deref(), Some(&hello[..]));
    assert_eq!(
        roundtrip(&mut s, b"more").await.as_deref(),
        Some(&b"more"[..])
    );
    assert!(socks.seen().is_empty());
    // HTTP：按应用层协议走 socks；交给上游的仍是客户端给的 IP，不是 Host
    let req = b"GET / HTTP/1.1\r\nHost: h.test\r\n\r\n";
    let mut s = p.dial_tcp(1, peer(), &t).await.unwrap();
    assert_eq!(roundtrip(&mut s, req).await.as_deref(), Some(&req[..]));
    assert_eq!(socks.seen(), [format!("u:p@{e}")]);
    // Host 命中 block（排在前面的规则先中）
    let mut s = p.dial_tcp(1, peer(), &t).await.unwrap();
    let req = b"GET / HTTP/1.1\r\nHost: x.blocked.test\r\n\r\n";
    assert_eq!(roundtrip(&mut s, req).await, None);
}

#[tokio::test(flavor = "multi_thread")]
async fn sniff_timeout_half_close_and_skip() {
    let e = echo().await;
    // 服务端先说话：客户端不发数据，等满嗅探超时后照样连上
    let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let banner = l.local_addr().unwrap();
    tokio::spawn(async move {
        while let Ok((mut s, _)) = l.accept().await {
            let _ = s.write_all(b"220 hi\r\n").await;
        }
    });
    let p = plane(json!({"routes": [
        {"matcher": {"port": 1}, "outbound": "block"},
        {"matcher": {"domain_keyword": "nope"}, "outbound": "block"},
    ]}));
    let mut s = p.dial_tcp(1, peer(), &Target::Ip(banner)).await.unwrap();
    assert!(is_lazy(&s));
    let mut b = [0u8; 8];
    tokio::time::timeout(T, s.read_exact(&mut b))
        .await
        .expect("读超时")
        .unwrap();
    assert_eq!(&b, b"220 hi\r\n");
    // 没认全就半关：立即拨号，攒的字节送到，半关传给上游
    let s = p.dial_tcp(1, peer(), &Target::Ip(e)).await.unwrap();
    let (mut r, mut w) = s.into_split();
    w.write_all(b"GET / HT").await.unwrap();
    w.shutdown().await.unwrap();
    let mut got = Vec::new();
    tokio::time::timeout(T, r.read_to_end(&mut got))
        .await
        .expect("读超时")
        .unwrap();
    assert_eq!(got, b"GET / HT");
    // 目标本来就有域名：不嗅探
    let l2 = echo().await;
    let s = p
        .dial_tcp(1, peer(), &domain("localhost", l2.port()))
        .await
        .unwrap();
    assert!(!is_lazy(&s));
    // 确定命中的规则排在前面：不嗅探
    let p = plane(json!({"routes": [
        {"matcher": {"port": e.port()}, "outbound": "direct"},
        {"matcher": {"app_protocol": "tls"}, "outbound": "block"},
    ]}));
    assert!(!is_lazy(
        &p.dial_tcp(1, peer(), &Target::Ip(e)).await.unwrap()
    ));
    // 没有用得上嗅探的规则：不嗅探
    let p = plane(json!({"routes": [{"matcher": {"port": 1}, "outbound": "block"}]}));
    assert!(!is_lazy(
        &p.dial_tcp(1, peer(), &Target::Ip(e)).await.unwrap()
    ));
}
