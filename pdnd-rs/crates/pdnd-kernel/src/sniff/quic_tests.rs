use std::sync::Arc;
use std::time::Duration;

use pdnd_reality::rustls;

use super::*;
use crate::sniff::tests::client_hello;

fn hex(b: &[u8]) -> String {
    b.iter().map(|c| format!("{c:02x}")).collect()
}

const DCID: [u8; 8] = [0x83, 0x94, 0xc8, 0xf0, 0x3e, 0x51, 0x57, 0x08];

#[test]
fn initial_keys_match_rfc_vectors() {
    // RFC 9001 附录 A.1、RFC 9369 附录 A.1（对照值另用 Go 的 crypto/hkdf 算过一遍）
    for (salt, prefix, want) in [
        (
            &SALT_V1,
            "quic ",
            [
                "c00cf151ca5be075ed0ebfb5c80323c42d6b7db67881289af4008f1f6c357aea",
                "1f369613dd76d5467730efcbe3b1a22d",
                "fa044b2f42a3fd3b46fb255c",
                "9f50449e04a0e810283a1e9933adedd2",
            ],
        ),
        (
            &SALT_V2,
            "quicv2 ",
            [
                "14ec9d6eb9fd7af83bf5a668bc17a7e283766aade7ecd0891f70f9ff7f4bf47b",
                "8b1a0bc121284290a29e0971b5cd045d",
                "91f73e2351d8fa91660e909f",
                "45b95e15235d6f45a6b19cbcb0294ba9",
            ],
        ),
    ] {
        let (initial, _) = Hkdf::<Sha256>::extract(Some(salt), &DCID);
        let client = expand_label(&initial, "client in", 32).unwrap();
        let got = [
            hex(&client),
            hex(&expand_label(&client, &format!("{prefix}key"), 16).unwrap()),
            hex(&expand_label(&client, &format!("{prefix}iv"), 12).unwrap()),
            hex(&expand_label(&client, &format!("{prefix}hp"), 16).unwrap()),
        ];
        assert_eq!(got, want, "{prefix}");
    }
}

/// 拼一个客户端 Initial 包（测试用，`open` 的逆过程）：frames 为明文帧，PADDING 补到 1200 字节。
fn seal(version: u32, dcid: &[u8], pn: u32, frames: &[u8]) -> Vec<u8> {
    let keys = Keys::new(dcid, version).unwrap();
    let typ: u8 = if version == V2 { 1 } else { 0 };
    // 包号 4 字节
    let mut pkt = vec![0xc0 | typ << 4 | 0x03];
    pkt.extend_from_slice(&version.to_be_bytes());
    pkt.push(dcid.len() as u8);
    pkt.extend_from_slice(dcid);
    pkt.extend_from_slice(&[4, 9, 9, 9, 9]); // 源连接 ID
    pkt.push(0); // 令牌长度
    let pn_offset_without_len = pkt.len();
    let plain_len = 1200 - (pn_offset_without_len + 2) - 4 - 16;
    assert!(frames.len() <= plain_len, "帧太长");
    let mut plain = frames.to_vec();
    plain.resize(plain_len, 0);
    let length = 4 + plain_len + 16;
    pkt.extend_from_slice(&[0x40 | (length >> 8) as u8, length as u8]);
    let pn_offset = pkt.len();
    pkt.extend_from_slice(&pn.to_be_bytes());
    let ct = keys
        .aead
        .encrypt(
            Nonce::from_slice(&keys.nonce(u64::from(pn))),
            Payload {
                msg: &plain,
                aad: &pkt,
            },
        )
        .unwrap();
    pkt.extend_from_slice(&ct);
    let mask = keys.mask(&pkt[pn_offset + 4..pn_offset + 20]);
    pkt[0] ^= mask[0] & 0x0f;
    for i in 0..4 {
        pkt[pn_offset + i] ^= mask[1 + i];
    }
    pkt
}

fn crypto(off: usize, data: &[u8]) -> Vec<u8> {
    let mut f = vec![0x06];
    f.extend_from_slice(&[0x80, 0, (off >> 8) as u8, off as u8]); // 4 字节变长整数
    f.extend_from_slice(&[0x40 | (data.len() >> 8) as u8, data.len() as u8]);
    f.extend_from_slice(data);
    f
}

/// 把 ClientHello 拆成两个 Initial（前一半在第二个包里，验证乱序拼接）。
pub(crate) fn two_initials(version: u32, sni: &str) -> [Vec<u8>; 2] {
    let ch = client_hello(sni, 0);
    let hs = &ch[5..];
    let mid = hs.len() / 2;
    // 第一个包：PING、后一半 CRYPTO；第二个包：ACK、前一半 CRYPTO
    let mut f1 = vec![0x01];
    f1.extend(crypto(mid, &hs[mid..]));
    let mut f2 = vec![0x02, 0, 0, 0, 0];
    f2.extend(crypto(0, &hs[..mid]));
    [seal(version, &DCID, 0, &f1), seal(version, &DCID, 1, &f2)]
}

#[test]
fn sealed_initials_across_packets() {
    for v in [V1, V2] {
        let [a, b] = two_initials(v, "Video.Example.COM.");
        let mut s = QuicSniffer::default();
        let (r, done) = s.add(&a);
        assert!(!done, "{v:x}：只有后一半不该认全");
        assert_eq!(r.protocol, QUIC);
        let (r, done) = s.add(&b);
        assert!(done, "{v:x}");
        assert_eq!((r.protocol, r.domain.as_str()), (QUIC, "video.example.com"));
        // 认全之后结论不变，坏包也不改
        assert_eq!(s.add(&[1, 2, 3]), (r.clone(), true));

        // 两个 Initial 合并在同一个 UDP 包里
        let mut both = a.clone();
        both.extend_from_slice(&b);
        let mut s = QuicSniffer::default();
        assert_eq!(s.add(&both), (r, true));
    }
}

#[test]
fn initial_without_sni_and_other_dcid() {
    // 没有 SNI：认出 QUIC，域名空
    let ch = client_hello("", 0);
    let mut s = QuicSniffer::default();
    let (r, done) = s.add(&seal(V1, &DCID, 0, &crypto(0, &ch[5..])));
    assert!(done);
    assert_eq!((r.protocol, r.domain.as_str()), (QUIC, ""));

    // 第二个 Initial 换了目标连接 ID：不是同一批，不收它的数据
    let [a, _] = two_initials(V1, "a.example");
    let ch = client_hello("a.example", 0);
    let mid = (ch.len() - 5) / 2;
    let other = seal(V1, &[1, 2, 3, 4], 1, &crypto(0, &ch[5..5 + mid]));
    let mut s = QuicSniffer::default();
    assert!(!s.add(&a).1);
    let (r, done) = s.add(&other);
    assert!(!done);
    assert_eq!((r.protocol, r.domain.as_str()), (QUIC, ""));
}

#[test]
fn bad_frames_and_crypto_limit() {
    let ch = client_hello("x.example", 0);
    // STREAM 帧不该出现在 Initial 里：解开了也不算
    let mut f = vec![0x08, 0, 0];
    f.extend(crypto(0, &ch[5..]));
    let mut s = QuicSniffer::default();
    assert_eq!(s.add(&seal(V1, &DCID, 0, &f)), (Sniffed::default(), true));
    // CRYPTO 超过 16KiB 上限
    let mut s = QuicSniffer::default();
    let far = seal(V1, &DCID, 0, &crypto(MAX_CRYPTO - 2, &ch[5..9]));
    assert_eq!(s.add(&far), (Sniffed::default(), true));
    // CONNECTION_CLOSE 之后的字节不再解析
    let mut f = crypto(0, &ch[5..]);
    f.extend_from_slice(&[0x1c, 0xff, 0xff]);
    let mut s = QuicSniffer::default();
    assert_eq!(s.add(&seal(V1, &DCID, 0, &f)).0.domain, "x.example");
}

#[test]
fn not_quic() {
    let mut unknown = vec![
        0xc0, 0xaa, 0xbb, 0xcc, 0xdd, 4, 1, 2, 3, 4, 0, 0, 0x41, 0x00,
    ];
    unknown.resize(78, 0);
    let [good, _] = two_initials(V1, "a.example");
    let mut corrupted = good.clone();
    *corrupted.last_mut().unwrap() ^= 0xff;
    for (name, p) in [
        ("DNS", vec![0x12, 0x34, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0]),
        ("短头", vec![0x40, 1, 2, 3, 4, 5, 6, 7, 8]),
        ("长头截断", vec![0xc0, 0, 0, 0, 1, 8]),
        ("未知版本", unknown),
        ("空包", vec![]),
        ("改坏一个字节", corrupted),
    ] {
        let mut s = QuicSniffer::default();
        let r = s.add(&p);
        assert_eq!(r, (Sniffed::default(), true), "{name}");
        // 下了结论之后再喂好包也不变
        assert_eq!(s.add(&good), r, "{name}");
    }
}

#[test]
fn varints() {
    for (b, want) in [
        (&[0x25][..], 37u64),
        (&[0x7b, 0xbd], 15293),
        (&[0x9d, 0x7f, 0x3e, 0x7d], 494_878_333),
        (
            &[0xc2, 0x19, 0x7c, 0x5e, 0xff, 0x14, 0xe8, 0x8c],
            151_288_809_941_952_652,
        ),
    ] {
        let mut r = Reader(b);
        assert_eq!(varint(&mut r), Some(want), "{b:x?}");
        assert!(r.0.is_empty());
    }
    assert_eq!(varint(&mut Reader(&[0x40])), None, "截断");
}

/// 用真 QUIC 客户端（quinn）向一个只收不回的 UDP 口拨号，收下客户端发出的头几个包。
async fn capture(sni: &str, alpn_bytes: usize) -> Vec<Vec<u8>> {
    let sink = tokio::net::UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let to = sink.local_addr().unwrap();
    let mut tls = rustls::ClientConfig::builder_with_provider(Arc::new(
        rustls::crypto::ring::default_provider(),
    ))
    .with_protocol_versions(&[&rustls::version::TLS13])
    .unwrap()
    .dangerous()
    .with_custom_certificate_verifier(Arc::new(crate::tests_tls::AnyCert))
    .with_no_client_auth();
    // 用一长串 ALPN 把 ClientHello 撑大，一个 Initial 装不下
    tls.alpn_protocols = vec![b"h3".to_vec()];
    for i in 0..alpn_bytes / 200 {
        tls.alpn_protocols.push(vec![b'a' + (i % 26) as u8; 200]);
    }
    let qc = quinn::crypto::rustls::QuicClientConfig::try_from(tls).unwrap();
    let mut ep = quinn::Endpoint::client("127.0.0.1:0".parse().unwrap()).unwrap();
    ep.set_default_client_config(quinn::ClientConfig::new(Arc::new(qc)));
    let connecting = ep.connect(to, sni).unwrap();
    let dial = tokio::spawn(async move {
        let _ = tokio::time::timeout(Duration::from_millis(400), connecting).await;
    });
    let mut pkts = Vec::new();
    let mut buf = vec![0u8; 2048];
    while pkts.len() < 6 {
        match tokio::time::timeout(Duration::from_millis(300), sink.recv(&mut buf)).await {
            Ok(Ok(n)) => pkts.push(buf[..n].to_vec()),
            _ => break,
        }
    }
    dial.abort();
    ep.close(0u32.into(), b"");
    assert!(!pkts.is_empty(), "没收到 QUIC 包");
    pkts
}

#[tokio::test]
async fn real_client_initials() {
    // 小 ClientHello：首包就认全
    let pkts = capture("Video.Example.COM", 0).await;
    let (r, done) = QuicSniffer::default().add(&pkts[0]);
    assert!(done);
    assert_eq!((r.protocol, r.domain.as_str()), (QUIC, "video.example.com"));

    // 大 ClientHello 跨包：首包认不全，顺序、倒序喂完都认得出
    let pkts = capture("video.example.com", 1600).await;
    assert!(
        !QuicSniffer::default().add(&pkts[0]).1,
        "首包就认全了，没测到跨包拼接（共 {} 个包）",
        pkts.len()
    );
    for order in [false, true] {
        let mut s = QuicSniffer::default();
        let mut last = (Sniffed::default(), false);
        let it: Box<dyn Iterator<Item = &Vec<u8>>> = if order {
            Box::new(pkts.iter().rev())
        } else {
            Box::new(pkts.iter())
        };
        for p in it {
            last = s.add(p);
            if last.1 {
                break;
            }
        }
        assert!(last.1, "倒序={order} 包数 {}", pkts.len());
        assert_eq!(last.0.domain, "video.example.com", "倒序={order}");
    }
}
