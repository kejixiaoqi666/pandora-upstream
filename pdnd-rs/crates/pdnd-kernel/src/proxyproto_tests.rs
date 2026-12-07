//! PROXY protocol：解析（v1 / v2 正常与异常）、可信判定、读头后的字节交付，以及接到 VLESS 入站后的端到端。

use std::net::SocketAddr;
use std::time::Duration;

use pdnd_node::{InboundConfig, Kernel, User};
use serde_json::json;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::{TcpListener, TcpStream};

use super::*;
use crate::NativeKernel;

const T: Duration = Duration::from_secs(5);
const U1: &str = "5f8c6a2e-3b1d-4c7a-9e2f-0a1b2c3d4e5f";

fn sa(s: &str) -> SocketAddr {
    s.parse().unwrap()
}

/// 按 go-proxyproto 的格式拼 v2 头（PROXY 命令，TCP over IPv4 / IPv6）。
fn v2(src: SocketAddr, dst: SocketAddr, cmd: u8, tlv: &[u8]) -> Vec<u8> {
    let mut b = SIG_V2.to_vec();
    b.push(cmd);
    let mut body = Vec::new();
    match (src, dst) {
        (SocketAddr::V4(s), SocketAddr::V4(d)) => {
            b.push(0x11);
            body.extend_from_slice(&s.ip().octets());
            body.extend_from_slice(&d.ip().octets());
            body.extend_from_slice(&s.port().to_be_bytes());
            body.extend_from_slice(&d.port().to_be_bytes());
        }
        (SocketAddr::V6(s), SocketAddr::V6(d)) => {
            b.push(0x21);
            body.extend_from_slice(&s.ip().octets());
            body.extend_from_slice(&d.ip().octets());
            body.extend_from_slice(&s.port().to_be_bytes());
            body.extend_from_slice(&d.port().to_be_bytes());
        }
        _ => unreachable!(),
    }
    body.extend_from_slice(tlv);
    b.extend_from_slice(&u16::try_from(body.len()).unwrap().to_be_bytes());
    b.extend_from_slice(&body);
    b
}

#[test]
fn parse_v1_ok() {
    let h = b"PROXY TCP4 203.0.113.10 198.51.100.1 5555 443\r\nhi";
    assert_eq!(
        parse(h),
        Parse::Done(h.len() - 2, Some(sa("203.0.113.10:5555")))
    );
    let h = b"PROXY TCP6 2001:db8::1 2001:db8::2 1 65535\r\n";
    assert_eq!(parse(h), Parse::Done(h.len(), Some(sa("[2001:db8::1]:1"))));
    // TCP6 里写 ::ffff: 映射地址：按 IPv4 来源（Go 的 net.IP 也把它当 IPv4）
    let h = b"PROXY TCP6 ::ffff:203.0.113.5 ::1 80 443\r\n";
    assert_eq!(parse(h), Parse::Done(h.len(), Some(sa("203.0.113.5:80"))));
    // UNKNOWN：前置自己的连接，之后到 CRLF 的内容忽略
    let h = b"PROXY UNKNOWN whatever here\r\nx";
    assert_eq!(parse(h), Parse::Done(h.len() - 1, None));
}

#[test]
fn parse_v1_bad() {
    for h in [
        &b"PROXY TCP4 not-an-ip x y z\r\n"[..],
        b"PROXY TCP4 203.0.113.1 198.51.100.1 5555 443\n",
        b"PROXY TCP4 203.0.113.1 198.51.100.1 5555 443 extra\r\n",
        b"PROXY TCP4 2001:db8::1 198.51.100.1 5555 443\r\n",
        b"PROXY TCP6 203.0.113.1 2001:db8::2 5555 443\r\n",
        b"PROXY TCP4 203.0.113.1 198.51.100.1 05555 443\r\n",
        b"PROXY TCP4 203.0.113.1 198.51.100.1 +555 443\r\n",
        b"PROXY TCP4 203.0.113.1 198.51.100.1 65536 443\r\n",
        b"PROXY TCP4 203.0.113.1 198.51.100.1  443\r\n",
        b"PROXY UDP4 203.0.113.1 198.51.100.1 1 2\r\n",
        b"PROXYjunk TCP4 203.0.113.1 198.51.100.1 1 2\r\n",
        b"PROXY\r\n",
    ] {
        assert!(
            matches!(parse(h), Parse::Bad(_)),
            "{:?}",
            String::from_utf8_lossy(h)
        );
    }
    let long = [b"PROXY ".as_slice(), &[b'a'; 120]].concat();
    assert!(
        matches!(parse(&long), Parse::Bad(_)),
        "超过 107 字节没有换行"
    );
}

#[test]
fn parse_v2_ok() {
    let (s4, d4) = (sa("203.0.113.9:4321"), sa("198.51.100.1:443"));
    let mut h = v2(s4, d4, 0x21, &[]);
    let n = h.len();
    h.extend_from_slice(b"hello");
    assert_eq!(parse(&h), Parse::Done(n, Some(s4)));
    // 带 TLV：整段一起读走
    let h = v2(s4, d4, 0x21, &[0x04, 0, 1, 0]);
    assert_eq!(parse(&h), Parse::Done(h.len(), Some(s4)));
    let s6 = sa("[2001:db8::9]:8080");
    let h = v2(s6, sa("[2001:db8::1]:443"), 0x21, &[]);
    assert_eq!(parse(&h), Parse::Done(h.len(), Some(s6)));
    // LOCAL：带地址块也不能当客户端地址
    let h = v2(s4, d4, 0x20, &[]);
    assert_eq!(parse(&h), Parse::Done(h.len(), None));
    // LOCAL + UNSPEC + 长度 0
    let mut h = SIG_V2.to_vec();
    h.extend_from_slice(&[0x20, 0x00, 0, 0]);
    assert_eq!(parse(&h), Parse::Done(16, None));
    // LOCAL + TCPv4 + 长度 0：规范要求照样接受
    let mut h = SIG_V2.to_vec();
    h.extend_from_slice(&[0x20, 0x11, 0, 0]);
    assert_eq!(parse(&h), Parse::Done(16, None));
    // UDP 族：Go 版只认 TCP 地址，按前置地址服务
    let mut h = v2(s4, d4, 0x21, &[]);
    h[13] = 0x12;
    assert_eq!(parse(&h), Parse::Done(h.len(), None));
}

#[test]
fn parse_v2_bad() {
    let (s4, d4) = (sa("203.0.113.9:4321"), sa("198.51.100.1:443"));
    let mut h = v2(s4, d4, 0x21, &[]);
    h[12] = 0x22;
    assert!(matches!(parse(&h), Parse::Bad(_)), "未知命令");
    let mut h = v2(s4, d4, 0x21, &[]);
    h[12] = 0x11;
    assert!(matches!(parse(&h), Parse::Bad(_)), "版本不是 2");
    let mut h = v2(s4, d4, 0x21, &[]);
    h[13] = 0x13;
    assert!(matches!(parse(&h), Parse::Bad(_)), "未定义的族");
    let mut h = SIG_V2.to_vec();
    h.extend_from_slice(&[0x21, 0x00, 0, 0]);
    assert!(matches!(parse(&h), Parse::Bad(_)), "PROXY + UNSPEC");
    let mut h = SIG_V2.to_vec();
    h.extend_from_slice(&[0x21, 0x11, 0, 4, 1, 2, 3, 4]);
    assert!(matches!(parse(&h), Parse::Bad(_)), "地址块不够长");
    let mut h = SIG_V2.to_vec();
    h.extend_from_slice(&[0x21, 0x11, 0x10, 0x01]);
    assert!(matches!(parse(&h), Parse::Bad(_)), "长度超 4096");
}

#[test]
fn parse_no_header_and_partial() {
    assert_eq!(parse(b"\x16\x03\x01\x02\x00"), Parse::NoHeader);
    assert_eq!(parse(b"GET / HTTP/1.1\r\n"), Parse::NoHeader);
    assert_eq!(parse(b"PRI * HTTP/2.0"), Parse::NoHeader);
    assert_eq!(parse(b"\r\nX"), Parse::NoHeader);
    assert_eq!(parse(b"PRO"), Parse::Need);
    assert_eq!(parse(b"PROXY TCP4 203.0.113.1"), Parse::Need);
    assert_eq!(parse(&SIG_V2[..7]), Parse::Need);
    let h = v2(sa("203.0.113.9:1"), sa("198.51.100.1:2"), 0x21, &[]);
    assert_eq!(parse(&h[..14]), Parse::Need);
    assert_eq!(parse(&h[..h.len() - 1]), Parse::Need);
}

#[test]
fn trusted_networks() {
    let list = ["127.0.0.0/8", "2001:db8::/32", "192.0.2.7/32"];
    let t = |s: &str| trusted_in(s.parse().unwrap(), &list);
    assert!(t("127.0.0.1") && t("::ffff:127.9.9.9") && t("2001:db8::5") && t("192.0.2.7"));
    assert!(!t("192.0.2.8") && !t("2001:db9::1") && !t("::1") && !t("10.0.0.1"));
    assert!(!trusted_in("127.0.0.1".parse().unwrap(), &[] as &[&str]));
    assert!(
        !trusted(sa("127.0.0.1:1"), None),
        "防御层没接时不信任任何来源"
    );
}

/// 读头流程的公共部分（不经防御配置）：可信时读头，返回连接与来源。
async fn accept_trusted(l: &TcpListener, trusted: bool) -> Option<(TcpStream, SocketAddr)> {
    let (mut c, peer) = l.accept().await.unwrap();
    if !trusted {
        return Some((c, peer));
    }
    match tokio::time::timeout(T, read_header(&mut c)).await.unwrap() {
        Ok(Some(real)) => Some((c, real)),
        Ok(None) => Some((c, peer)),
        Err(_) => None,
    }
}

async fn read_line(c: &mut TcpStream) -> Vec<u8> {
    let mut out = Vec::new();
    let mut b = [0u8; 1];
    while tokio::time::timeout(T, c.read_exact(&mut b))
        .await
        .unwrap()
        .is_ok()
    {
        if b[0] == b'\n' {
            break;
        }
        out.push(b[0]);
    }
    out
}

#[tokio::test]
async fn header_consumed_and_payload_intact() {
    let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let a = l.local_addr().unwrap();
    let src = sa("203.0.113.9:4321");
    // v2 头 + 负载一次写
    let mut cl = TcpStream::connect(a).await.unwrap();
    let mut msg = v2(src, sa("198.51.100.1:443"), 0x21, &[]);
    msg.extend_from_slice(b"hello\n");
    cl.write_all(&msg).await.unwrap();
    let (mut c, peer) = accept_trusted(&l, true).await.unwrap();
    assert_eq!(peer, src, "可信来源解析出真实来源地址");
    assert_eq!(read_line(&mut c).await, b"hello");
    // v1 头分两次写（头不全时等）
    let mut cl = TcpStream::connect(a).await.unwrap();
    cl.write_all(b"PROXY TCP4 203.0.113.10 198.51")
        .await
        .unwrap();
    let w = tokio::spawn(async move {
        tokio::time::sleep(Duration::from_millis(50)).await;
        cl.write_all(b".100.1 5555 443\r\nhi\n").await.unwrap();
        cl
    });
    let (mut c, peer) = accept_trusted(&l, true).await.unwrap();
    assert_eq!(peer, sa("203.0.113.10:5555"));
    assert_eq!(read_line(&mut c).await, b"hi");
    drop(w.await.unwrap());
    // 可信来源没带头：按前置地址服务，字节不丢
    let mut cl = TcpStream::connect(a).await.unwrap();
    cl.write_all(b"GET / HTTP/1.0\n").await.unwrap();
    let (mut c, peer) = accept_trusted(&l, true).await.unwrap();
    assert!(peer.ip().is_loopback());
    assert_eq!(read_line(&mut c).await, b"GET / HTTP/1.0");
    // 非信任来源带头：头不被解析，原样当协议数据交下去（来源不变）
    let mut cl = TcpStream::connect(a).await.unwrap();
    cl.write_all(b"PROXY TCP4 203.0.113.10 198.51.100.1 5555 443\r\n")
        .await
        .unwrap();
    let (mut c, peer) = accept_trusted(&l, false).await.unwrap();
    assert!(peer.ip().is_loopback(), "非信任来源不能改写来源");
    assert_eq!(
        read_line(&mut c).await,
        b"PROXY TCP4 203.0.113.10 198.51.100.1 5555 443\r"
    );
    // 头非法：报错（调用方关连接）
    let mut cl = TcpStream::connect(a).await.unwrap();
    cl.write_all(b"PROXY TCP4 not-an-ip x y z\r\n")
        .await
        .unwrap();
    assert!(accept_trusted(&l, true).await.is_none());
}

#[test]
fn pending_cap() {
    let held: Vec<_> = (0..PENDING_MAX).map_while(|_| Pending::take()).collect();
    assert!(Pending::take().is_none(), "超过上限的直接关");
    drop(held);
    assert!(Pending::take().is_some(), "名额归还");
}

fn limited() -> User {
    User {
        id: 1,
        uuid: U1.into(),
        ..User::default()
    }
}

async fn echo() -> SocketAddr {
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

/// 可选 PROXY 头 + 手写的 vless 裸 TCP 请求；成功时读到响应头与回显，连接留着。
async fn vless_via(server: SocketAddr, target: SocketAddr, header: &[u8]) -> Option<TcpStream> {
    let mut s = TcpStream::connect(server).await.ok()?;
    let SocketAddr::V4(t) = target else {
        unreachable!()
    };
    let mut req = header.to_vec();
    req.push(0);
    req.extend_from_slice(&crate::vless::parse_uuid(U1).unwrap());
    req.extend_from_slice(&[0, 1]);
    req.extend_from_slice(&t.port().to_be_bytes());
    req.push(1);
    req.extend_from_slice(&t.ip().octets());
    req.push(b'x');
    s.write_all(&req).await.ok()?;
    let mut b = [0u8; 3];
    tokio::time::timeout(T, s.read_exact(&mut b))
        .await
        .ok()?
        .ok()?;
    (b == [0, 0, b'x']).then_some(s)
}

/// 装一个 vless 入站，防御配置的可信前置是 `from`；等配置读进来再返回。
async fn kernel_with(from: &str, dir: &std::path::Path) -> (NativeKernel, SocketAddr) {
    crate::set_block_private_destinations(false);
    let path = dir.join("defense.json");
    std::fs::write(
        &path,
        format!(r#"{{"proxy_protocol":{{"from":["{from}"]}}}}"#),
    )
    .unwrap();
    let mut k = NativeKernel::new();
    let _w = k.watch_defense_config(path);
    for _ in 0..100 {
        if !k.errs.guard().config().proxy_protocol_from.is_empty() {
            break;
        }
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    assert!(
        !k.errs.guard().config().proxy_protocol_from.is_empty(),
        "防御配置没读进来"
    );
    let port = crate::free_test_port();
    let cfg = InboundConfig {
        tag: "pp".into(),
        listen: "127.0.0.1".into(),
        protocol: "vless".into(),
        port,
        raw: json!({}).as_object().unwrap().clone(),
    };
    k.apply_inbound_with_users(&cfg, &[limited()]).unwrap();
    (k, SocketAddr::from(([127, 0, 0, 1], port)))
}

#[tokio::test(flavor = "multi_thread")]
async fn vless_inbound_trusted_source_uses_real_address() {
    let dir = tempfile::tempdir().unwrap();
    let (mut k, a) = kernel_with("127.0.0.0/8", dir.path()).await;
    let e = echo().await;
    let hdr = b"PROXY TCP4 203.0.113.9 198.51.100.1 4321 443\r\n";
    let c = vless_via(a, e, hdr)
        .await
        .expect("可信前置带头的连接照常服务");
    let ips = k.online_ips("pp");
    assert!(
        ips.get(&1)
            .is_some_and(|v| v.iter().any(|s| s.starts_with("203.0.113."))),
        "在线 IP 应是真实来源：{ips:?}"
    );
    drop(c);
    // 没带头的可信前置照常服务
    let c = vless_via(a, e, b"").await.expect("没带头按前置地址服务");
    drop(c);
    // 非法头：关连接
    assert!(vless_via(a, e, b"PROXY TCP4 bad x y z\r\n").await.is_none());
}

#[tokio::test(flavor = "multi_thread")]
async fn vless_inbound_untrusted_source_header_rejected() {
    let dir = tempfile::tempdir().unwrap();
    let (mut k, a) = kernel_with("192.0.2.0/24", dir.path()).await;
    let e = echo().await;
    let hdr = b"PROXY TCP4 203.0.113.9 198.51.100.1 4321 443\r\n";
    assert!(
        vless_via(a, e, hdr).await.is_none(),
        "非信任来源带头：头当协议数据，请求被拒"
    );
    let c = vless_via(a, e, b"").await.expect("不带头照常服务");
    let ips = k.online_ips("pp");
    assert!(
        !ips.values().flatten().any(|s| s.starts_with("203.0.113.")),
        "非信任来源不能伪造来源：{ips:?}"
    );
    drop(c);
}
