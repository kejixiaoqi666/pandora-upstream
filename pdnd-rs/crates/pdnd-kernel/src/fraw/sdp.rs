//! SDP 小工具：模式检查（同 Go `sdpMatchesMode`）与远端候选过滤（同 pion `SetRemoteIPFilter` + 只走 UDP）。

use std::net::IpAddr;

/// 数据通道模式：至少一条 application、没有别的；媒体模式：恰好一条 video、没有别的。
pub(crate) fn matches_mode(sdp: &str, media: bool) -> bool {
    let (mut video, mut app, mut other) = (0, 0, 0);
    for line in sdp.lines() {
        let Some(rest) = line.strip_prefix("m=") else {
            continue;
        };
        match rest.split(' ').next() {
            Some("video") => video += 1,
            Some("application") => app += 1,
            _ => other += 1,
        }
    }
    if media {
        video == 1 && app == 0 && other == 0
    } else {
        app >= 1 && video == 0 && other == 0
    }
}

/// 候选行是否保留：UDP、地址是字面 IP（mDNS 名字不收）且过地址策略。
fn keep_candidate(attr: &str, allow: &dyn Fn(IpAddr) -> bool) -> bool {
    // candidate:<foundation> <component> <transport> <priority> <address> <port> typ <type> ...
    let mut f = attr.split_ascii_whitespace();
    let (_, _, proto, _, addr) = (f.next(), f.next(), f.next(), f.next(), f.next());
    let udp = proto.is_some_and(|p| p.eq_ignore_ascii_case("udp"));
    udp && addr
        .and_then(|a| a.parse::<IpAddr>().ok())
        .is_some_and(|ip| allow(ip.to_canonical()))
}

/// 去掉不允许的远端候选；返回新的 SDP。
pub(crate) fn filter_candidates(sdp: &str, allow: &dyn Fn(IpAddr) -> bool) -> String {
    let mut out = String::with_capacity(sdp.len());
    for line in sdp.split_inclusive('\n') {
        let body = line.trim_end_matches(['\r', '\n']);
        if let Some(attr) = body.strip_prefix("a=candidate:")
            && !keep_candidate(attr, allow)
        {
            continue;
        }
        out.push_str(line);
    }
    out
}

/// 生产口径的远端 / 本端地址：只认公网（同 Go `allowPublicIP`：非未指定、回环、私网、链路本地、组播）。
pub(crate) fn public_ip(ip: IpAddr) -> bool {
    match ip.to_canonical() {
        IpAddr::V4(v) => {
            !(v.is_unspecified()
                || v.is_loopback()
                || v.is_private()
                || v.is_link_local()
                || v.is_multicast()
                || v.is_broadcast())
        }
        IpAddr::V6(v) => {
            !(v.is_unspecified()
                || v.is_loopback()
                || v.is_unique_local()
                || v.is_unicast_link_local()
                || v.is_multicast())
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn mode_check() {
        let dc = "v=0\r\nm=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\n";
        let media = "v=0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\n";
        assert!(matches_mode(dc, false));
        assert!(!matches_mode(dc, true));
        assert!(matches_mode(media, true));
        assert!(!matches_mode(media, false));
        assert!(!matches_mode(&format!("{dc}m=audio 9 x 0\r\n"), false));
        assert!(!matches_mode("v=0\r\n", false));
    }

    #[test]
    fn filters_candidates() {
        let sdp = "v=0\r\na=candidate:1 1 udp 2130706431 127.0.0.1 5000 typ host\r\n\
                   a=candidate:2 1 tcp 2130706431 127.0.0.1 5001 typ host tcptype passive\r\n\
                   a=candidate:3 1 udp 2130706431 abc.local 5002 typ host\r\n\
                   a=candidate:4 1 UDP 2130706431 10.0.0.1 5003 typ host\r\n\
                   a=mid:0\r\n";
        let out = filter_candidates(sdp, &|ip| ip.is_loopback());
        assert_eq!(
            out,
            "v=0\r\na=candidate:1 1 udp 2130706431 127.0.0.1 5000 typ host\r\na=mid:0\r\n"
        );
        let out = filter_candidates(sdp, &public_ip);
        assert_eq!(out, "v=0\r\na=mid:0\r\n");
    }

    #[test]
    fn public_ip_policy() {
        for bad in [
            "0.0.0.0",
            "127.0.0.1",
            "10.1.1.1",
            "192.168.1.1",
            "169.254.1.1",
            "224.0.0.1",
            "::1",
            "fd00::1",
            "fe80::1",
            "::ffff:127.0.0.1",
        ] {
            assert!(!public_ip(bad.parse().unwrap()), "{bad}");
        }
        for good in ["192.0.2.1", "2001:db8::1"] {
            assert!(public_ip(good.parse().unwrap()), "{good}");
        }
    }
}
