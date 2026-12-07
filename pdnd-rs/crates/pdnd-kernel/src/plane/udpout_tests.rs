//! UDP 出站：经本仓库自己的 shadowsocks 入站（AEAD 各方法、2022 两种 AES）与 socks 入站（UDP ASSOCIATE）
//! 往返回显服务；出站组首选成员建不起来时换下一个；connect 过的只收那个地址的回包；
//! 直连按 `send_through` 绑源 IP、按 `domain_strategy` 解析域名目标。

use super::ssout::ss_server;
use super::*;
use crate::outbound;

/// 回显服务在回环上：入站发往它要放开私网闸（同其他端到端测试）。
async fn echo_udp() -> SocketAddr {
    crate::set_block_private_destinations(false);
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

fn canon(a: SocketAddr) -> SocketAddr {
    SocketAddr::new(a.ip().to_canonical(), a.port())
}

/// 经闸门定出站、建上游，往返几个包（含一个大包）。
async fn roundtrip(p: &Arc<Plane>, e: SocketAddr, what: &str) {
    let g = p.udp_gate(1, peer());
    assert!(
        !g.admit(&Target::Ip(e), b"x").is_empty(),
        "{what}: 闸门放行"
    );
    let up = g.upstream().unwrap();
    let big: Vec<u8> = (0..8000u32).map(|i| (i % 251) as u8).collect();
    for msg in [&b"udp-1"[..], &big, b"udp-3"] {
        up.send_to(msg, outbound::to_v6(e))
            .await
            .unwrap_or_else(|err| panic!("{what}: {err}"));
        let mut buf = vec![0u8; 65536];
        let (n, src) = tokio::time::timeout(T, up.recv_from(&mut buf))
            .await
            .unwrap_or_else(|_| panic!("{what}: 收包超时"))
            .unwrap();
        assert_eq!(&buf[..n], msg, "{what}");
        assert_eq!(canon(src), e, "{what}: 源地址");
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn ss_outbound_udp_all_methods() {
    let e = echo_udp().await;
    for method in [
        "aes-128-gcm",
        "aes-256-gcm",
        "chacha20-ietf-poly1305",
        "xchacha20-ietf-poly1305",
        "2022-blake3-aes-128-gcm",
        "2022-blake3-aes-256-gcm",
    ] {
        let (_k, settings) = ss_server(method);
        let p = plane(json!({
            "outbounds": [{"tag": "ss", "type": "shadowsocks", "settings": settings}],
            "final": "ss",
        }));
        roundtrip(&p, e, method).await;
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn ss_udp_try_send_waits_for_relay_and_wrong_key_gets_nothing() {
    let e = echo_udp().await;
    let (_k, mut settings) = ss_server("2022-blake3-aes-128-gcm");
    let p = plane(json!({
        "outbounds": [{"tag": "ss", "type": "shadowsocks", "settings": settings.clone()}],
        "final": "ss",
    }));
    let g = p.udp_gate(1, peer());
    assert!(!g.admit(&Target::Ip(e), b"x").is_empty());
    let up = g.upstream().unwrap();
    // 还没建好：不等的发送报 WouldBlock（入站转去异步发）
    let err = up.try_send_to(b"a", outbound::to_v6(e)).unwrap_err();
    assert_eq!(err.kind(), io::ErrorKind::WouldBlock);
    up.send_to(b"b", outbound::to_v6(e)).await.unwrap();
    let mut buf = vec![0u8; 2048];
    let (n, _) = tokio::time::timeout(T, up.recv_from(&mut buf))
        .await
        .unwrap()
        .unwrap();
    assert_eq!(&buf[..n], b"b");
    // 建好以后不等的发送直接发
    up.try_send_to(b"c", outbound::to_v6(e)).unwrap();
    let (n, _) = tokio::time::timeout(T, up.recv_from(&mut buf))
        .await
        .unwrap()
        .unwrap();
    assert_eq!(&buf[..n], b"c");

    // 错口令：上游认不出，收不到回包
    let wrong = base64::Engine::encode(&base64::engine::general_purpose::STANDARD, [9u8; 16]);
    settings["password"] = json!(format!("{wrong}:{wrong}"));
    let p = plane(json!({
        "outbounds": [{"tag": "ss", "type": "shadowsocks", "settings": settings}],
        "final": "ss",
    }));
    let g = p.udp_gate(1, peer());
    assert!(!g.admit(&Target::Ip(e), b"x").is_empty());
    let up = g.upstream().unwrap();
    up.send_to(b"d", outbound::to_v6(e)).await.unwrap();
    let r = tokio::time::timeout(Duration::from_millis(500), up.recv_from(&mut buf)).await;
    assert!(r.is_err(), "错口令不该有回包");
}

fn socks_out(a: SocketAddr) -> serde_json::Value {
    json!({"server": "127.0.0.1", "server_port": a.port(), "username": U1, "password": U1})
}

#[tokio::test(flavor = "multi_thread")]
async fn socks_outbound_udp_associate() {
    let e = echo_udp().await;
    // 本仓库的 socks 入站回的中继地址是 0.0.0.0：出站要换成连它的那个地址
    let (_k, a) = start_proto("socks", json!({}));
    let p = plane(json!({
        "outbounds": [{"tag": "s", "type": "socks", "settings": socks_out(a)}],
        "final": "s",
    }));
    roundtrip(&p, e, "socks5").await;

    // 目标固定（connect）：只收那个地址的回包
    let g = p.udp_gate(1, peer());
    assert!(g.allows(&Target::Ip(e)));
    let up = g.upstream().unwrap();
    up.connect(outbound::to_v6(e)).await.unwrap();
    up.send(b"fixed").await.unwrap();
    let mut buf = vec![0u8; 2048];
    let n = tokio::time::timeout(T, up.recv(&mut buf))
        .await
        .unwrap()
        .unwrap();
    assert_eq!(&buf[..n], b"fixed");
}

#[tokio::test(flavor = "multi_thread")]
async fn group_falls_back_when_member_cannot_open() {
    let e = echo_udp().await;
    // 首选成员是连不上的 socks 上游：记一次失败，换直连
    let dead = TcpListener::bind("127.0.0.1:0")
        .await
        .unwrap()
        .local_addr()
        .unwrap();
    let p = plane(json!({
        "outbounds": [
            {"tag": "s", "type": "socks", "settings": socks_out(dead)},
            {"tag": "g", "type": "group", "settings": {"members": ["s", "direct"]}},
        ],
        "final": "g",
    }));
    roundtrip(&p, e, "组回落直连").await;
    let rt = p.current();
    let streak = *crate::lock(&rt.core.groups["g"].members[0].1.streak);
    assert_eq!(streak.0, 1, "首选成员记一次失败");

    // 只有一个建不起来的出站：会话作废，发包报错
    let p = plane(json!({
        "outbounds": [{"tag": "s", "type": "socks", "settings": socks_out(dead)}],
        "final": "s",
    }));
    let g = p.udp_gate(1, peer());
    assert!(!g.admit(&Target::Ip(e), b"x").is_empty());
    let up = g.upstream().unwrap();
    assert!(up.send_to(b"x", outbound::to_v6(e)).await.is_err());
    let mut buf = [0u8; 16];
    let r = tokio::time::timeout(Duration::from_millis(300), up.recv_from(&mut buf)).await;
    assert!(r.is_err(), "作废的会话收包一直等");
}

/// 整条链：客户端 → shadowsocks 入站（AEAD）→ 分流选 shadowsocks 出站（2022）→ 上游入站 → 回显。
/// 走入站自己的发包点（先试不等的发送，出站还没建好时转异步发）。
#[tokio::test(flavor = "multi_thread")]
async fn inbound_relays_udp_through_ss_outbound() {
    let e = echo_udp().await;
    let (_up, settings) = ss_server("2022-blake3-aes-128-gcm");
    let (_k, a) = start_proto(
        "shadowsocks",
        json!({
            "method": "aes-256-gcm",
            "outbounds": [{"tag": "ss", "type": "shadowsocks", "settings": settings}],
            "final": "ss",
        }),
    );
    let m = crate::ssaead::Method::parse("aes-256-gcm").unwrap();
    let codec = super::ssudp::Codec::aead(m, m.master_key(U1));
    let c = UdpSocket::bind("127.0.0.1:0").await.unwrap();
    for msg in [&b"chain-1"[..], b"chain-2"] {
        c.send_to(&codec.seal(e, msg), a).await.unwrap();
        let mut buf = vec![0u8; 4096];
        let n = tokio::time::timeout(T, c.recv(&mut buf))
            .await
            .expect("收包超时")
            .unwrap();
        let (src, r) = codec.open(&mut buf[..n]).expect("回包解得开");
        assert_eq!(&buf[r], msg);
        assert_eq!(canon(src), e);
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn direct_send_through_binds_source_and_follows_family() {
    let e = echo_udp().await;
    let p = plane(json!({
        "outbounds": [{"tag": "d", "type": "direct", "settings": {"send_through": "127.0.0.1"}}],
        "final": "d",
    }));
    roundtrip(&p, e, "绑源 IP 的直连").await;

    // 域名只取源 IP 那一族；IP 目标族不同发包报错
    let g = p.udp_gate(1, peer());
    assert!(g.allows(&Target::Ip(e)));
    let up = g.upstream().unwrap();
    let got = up
        .resolve(&Target::Domain("localhost".into(), 53))
        .await
        .unwrap();
    assert!(
        !got.is_empty() && got.iter().all(SocketAddr::is_ipv4),
        "{got:?}"
    );
    let v6: SocketAddr = "[::1]:9".parse().unwrap();
    let err = up.send_to(b"x", v6).await.unwrap_err();
    assert!(err.to_string().contains("地址族不同"), "{err}");
}

#[tokio::test(flavor = "multi_thread")]
async fn udp_resolve_follows_direct_strategy() {
    crate::set_block_private_destinations(false);
    let localhost = Target::Domain("localhost".into(), 53);
    for (strategy, v4) in [("ipv4_only", true), ("ipv6_only", false)] {
        let p = plane(json!({
            "outbounds": [{"tag": "d", "type": "direct", "settings": {"domain_strategy": strategy}}],
            "final": "d",
        }));
        let g = p.udp_gate(1, peer());
        assert!(g.allows(&Target::Ip("192.0.2.1:53".parse().unwrap())));
        let up = g.upstream().unwrap();
        // 本机 localhost 可能没有 v6 记录：解析不到也算守住了策略
        if let Ok(got) = up.resolve(&localhost).await {
            assert!(got.iter().all(|a| a.is_ipv4() == v4), "{strategy}: {got:?}");
        }
    }
}
