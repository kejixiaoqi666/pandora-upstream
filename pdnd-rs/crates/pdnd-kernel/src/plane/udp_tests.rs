//! UDP 闸门：逐包复查；规则要嗅探时攒包认 QUIC SNI、放行时按原顺序交回。

use std::time::Duration;

use super::*;
use crate::sniff::tests::two_initials;

const V1: u32 = 1;
/// QUIC v2（RFC 9369）
const V2: u32 = 0x6b33_43cf;

fn ip(s: &str) -> Target {
    Target::Ip(s.parse().unwrap())
}

/// 客户端发一个包，闸门此刻放行的包（按顺序）。
fn sent(g: &UdpGate, t: &Target, data: &[u8]) -> Vec<Vec<u8>> {
    g.admit(t, data).iter().map(<[u8]>::to_vec).collect()
}

/// 发一个不是 QUIC 的包，看放不放行。
fn pass(g: &UdpGate, t: &Target) -> bool {
    !g.admit(t, b"dns").is_empty()
}

/// 按 SNI 分流：blocked.test 拦、video.example.com 走 d2，其余直连。
fn sni_plane() -> Arc<Plane> {
    plane(json!({
        "outbounds": [{"tag": "d2", "type": "direct"}],
        "routes": [
            {"matcher": {"domain_suffix": "blocked.test"}, "outbound": "block"},
            {"matcher": {"domain_suffix": "video.example.com"}, "outbound": "d2"},
        ],
    }))
}

/// 按应用层协议分流：QUIC 走 d2。
fn quic_plane() -> Arc<Plane> {
    plane(json!({
        "outbounds": [{"tag": "d2", "type": "direct"}],
        "routes": [{"matcher": {"app_protocol": "quic"}, "outbound": "d2"}],
    }))
}

#[test]
fn rechecks_each_target() {
    let p = plane(json!({
        "outbounds": [
            {"tag": "s", "type": "http", "settings": {"server": "192.0.2.1", "server_port": 1080}},
            {"tag": "d2", "type": "direct"},
            {"tag": "g", "type": "group", "settings": {"members": ["s", "d2"]}},
        ],
        "routes": [
            {"matcher": {"ip_cidr": "10.0.0.0/8"}, "outbound": "block"},
            {"matcher": {"port": 5353}, "outbound": "s"},
            {"matcher": {"port": 4000}, "outbound": "g"},
            {"matcher": {"domain_suffix": "alt.test"}, "outbound": "d2"},
            {"matcher": {"network": "tcp"}, "outbound": "block"},
        ],
    }));
    let g = p.udp_gate(1, peer());
    // 首包被拦：会话还没建，后面的包照常选路
    assert!(!pass(&g, &ip("10.1.1.1:53")));
    // 有看域名的规则：IP 目标要嗅探，首包不是 QUIC 当场按无域名定（直连），立即放行
    assert_eq!(sent(&g, &ip("1.1.1.1:53"), b"q"), [b"q".to_vec()]);
    assert!(pass(&g, &ip("1.1.1.1:53")) && pass(&g, &ip("8.8.8.8:53")));
    // 之后的包：选出的出站与会话的不一致就丢
    assert!(!pass(&g, &ip("10.1.1.1:53")));
    assert!(!pass(&g, &ip("1.1.1.1:5353")));
    assert!(
        !pass(&g, &domain("x.alt.test", 53)),
        "同是直连但不是同一个出站"
    );
    assert!(pass(&g, &ip("8.8.4.4:53")));
    // 不承载 UDP 的出站（http）：会话建不起来；组里跳过不承载 UDP 的成员
    let g = p.udp_gate(1, peer());
    assert!(!pass(&g, &ip("1.1.1.1:5353")));
    assert!(pass(&g, &ip("1.1.1.1:4000")));
    assert!(!pass(&g, &ip("1.1.1.1:53")));
}

#[test]
fn quic_sni_releases_held_packets_in_order() {
    let p = sni_plane();
    let (dst, other) = (ip("192.0.2.10:443"), ip("192.0.2.20:443"));
    for v in [V1, V2] {
        let [a, b] = two_initials(v, "Video.Example.COM.");
        let g = p.udp_gate(1, peer());
        // 认不全先攒着；嗅探中发往别的目标的包直接丢
        assert!(g.admit(&dst, &a).is_empty(), "{v:x}");
        assert!(g.admit(&other, b"x").is_empty());
        // 认全：按 SNI 走 d2，攒的包按原顺序交回
        assert_eq!(sent(&g, &dst, &b), [a.clone(), b.clone()], "{v:x}");
        assert_eq!(sent(&g, &dst, b"z"), [b"z".to_vec()]);
        // 会话的出站是嗅探定下的 d2：别的目标按未嗅探口径查出直连，不一致就丢
        assert!(!pass(&g, &other));
        assert!(pass(&g, &domain("cdn.video.example.com", 443)));
        // 定出站时的目标一直放行，最近通过的换成了别的目标也一样
        assert!(pass(&g, &dst));
    }
}

#[test]
fn quic_sni_blocked_drops_held_packets() {
    let p = sni_plane();
    let dst = ip("192.0.2.10:443");
    let [a, b] = two_initials(V1, "x.blocked.test");
    let g = p.udp_gate(1, peer());
    assert!(g.admit(&dst, &a).is_empty());
    assert!(g.admit(&dst, &b).is_empty(), "SNI 命中 block：攒的包一起丢");
    // 会话仍算没建：客户端重发的 Initial 再嗅探一遍照样拦；不是 QUIC 的包按无域名选路
    assert!(g.admit(&dst, &b).is_empty() && g.admit(&dst, &a).is_empty());
    assert_eq!(sent(&g, &dst, b"junk"), [b"junk".to_vec()]);
}

#[test]
fn sniff_caps_and_app_protocol() {
    let p = quic_plane();
    let (dst, other) = (ip("192.0.2.10:443"), ip("192.0.2.20:443"));
    // 只有 ClientHello 的后一半：解得开但一直认不全，攒满 8 个按 quic、无域名定（走 d2）
    let [half, _] = two_initials(V1, "video.example.com");
    let g = p.udp_gate(1, peer());
    for _ in 0..7 {
        assert!(g.admit(&dst, &half).is_empty());
    }
    assert_eq!(sent(&g, &dst, &half).len(), 8);
    assert!(!pass(&g, &other), "会话走 d2，别的目标查出直连");
    // 攒到 18KiB 也定
    let g = p.udp_gate(1, peer());
    assert!(g.admit(&dst, &half).is_empty());
    assert_eq!(sent(&g, &dst, &vec![0u8; 18 << 10]).len(), 2);
    assert!(!pass(&g, &other));
    // 首包不是 QUIC：当场按直连定，之后的 QUIC 包不再嗅探、照常放行
    let g = p.udp_gate(1, peer());
    assert!(pass(&g, &dst) && pass(&g, &other));
    assert_eq!(sent(&g, &dst, &half), std::slice::from_ref(&half));
}

#[test]
fn sniff_deadline_takes_effect_on_next_packet() {
    let p = quic_plane();
    let dst = ip("192.0.2.10:443");
    let [half, _] = two_initials(V1, "video.example.com");
    let g = p.udp_gate(1, peer());
    assert!(g.admit(&dst, &half).is_empty());
    assert!(g.admit(&dst, &half).is_empty(), "没到时间接着攒");
    // 缺省等 300 毫秒：过了时间，下一个包到来时按已有结论（quic）定
    std::thread::sleep(Duration::from_millis(350));
    assert_eq!(sent(&g, &dst, &half).len(), 3);
}

#[test]
fn allows_defers_to_admit_when_sniffing() {
    let p = sni_plane();
    let (dst, other) = (ip("192.0.2.10:443"), ip("192.0.2.20:443"));
    let g = p.udp_gate(1, peer());
    assert!(g.allows(&dst), "要嗅探：先答应，等首包再定");
    let [a, b] = two_initials(V1, "x.blocked.test");
    assert!(g.admit(&dst, &a).is_empty());
    assert!(g.allows(&dst) && !g.allows(&other), "嗅探中只认首包的目标");
    assert!(g.admit(&dst, &b).is_empty());
    // 目标带域名、不用嗅探：当场定
    let g = p.udp_gate(1, peer());
    assert!(!g.allows(&domain("a.blocked.test", 443)));
    assert!(g.allows(&domain("v.video.example.com", 443)));
    assert!(!g.allows(&other), "会话走 d2，别的目标查出直连");
}
