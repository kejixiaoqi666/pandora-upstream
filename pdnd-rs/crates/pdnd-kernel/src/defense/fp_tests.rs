//! 扫描器指纹测试。向量与 Go 版 `internal/tlsfp/testdata` 相同（实验室抓的 nmap / curl / openssl ClientHello）。

use std::sync::Arc;
use std::time::Instant;

use super::*;
use crate::defense::config::Config;

const CURL: &str = include_str!("testdata/curl.hex");
const NMAP_ENUM: &str = include_str!("testdata/nmap-enum.hex");
const NMAP_CERT: &str = include_str!("testdata/nmap-ssl-cert.hex");
const OPENSSL12: &str = include_str!("testdata/openssl-tls12.hex");
const OPENSSL13: &str = include_str!("testdata/openssl-tls13.hex");

fn unhex(s: &str) -> Vec<u8> {
    (0..s.len())
        .step_by(2)
        .map(|i| u8::from_str_radix(&s[i..i + 2], 16).unwrap())
        .collect()
}

fn vectors(f: &str) -> Vec<Vec<u8>> {
    let v: Vec<_> = f
        .lines()
        .filter(|l| !l.trim().is_empty())
        .map(|l| unhex(l.trim()))
        .collect();
    assert!(!v.is_empty());
    v
}

fn sha12(s: &str) -> String {
    hash12(s)
}

/// 按字段拼一条 ClientHello 握手消息（不带记录头），同 Go 测试的 helloSpec。
struct Spec {
    ver: u16,
    ciphers: Vec<u16>,
    exts: Vec<(u16, Vec<u8>)>,
    no_exts: bool,
}

fn u16s(v: &[u16]) -> Vec<u8> {
    v.iter().flat_map(|x| x.to_be_bytes()).collect()
}

fn vec8(b: &[u8]) -> Vec<u8> {
    let mut o = vec![u8::try_from(b.len()).unwrap()];
    o.extend_from_slice(b);
    o
}

fn vec16(b: &[u8]) -> Vec<u8> {
    let mut o = u16::try_from(b.len()).unwrap().to_be_bytes().to_vec();
    o.extend_from_slice(b);
    o
}

fn sni(name: &str) -> Vec<u8> {
    let mut e = vec![0u8];
    e.extend(vec16(name.as_bytes()));
    vec16(&e)
}

fn alpn(p: &str) -> Vec<u8> {
    vec16(&vec8(p.as_bytes()))
}

impl Spec {
    fn build(&self) -> Vec<u8> {
        let mut body = self.ver.to_be_bytes().to_vec();
        body.extend([7u8; 32]);
        body.extend(vec8(&[1u8; 32]));
        body.extend(vec16(&u16s(&self.ciphers)));
        body.extend(vec8(&[0]));
        if !self.no_exts {
            let mut ex = Vec::new();
            for (t, d) in &self.exts {
                ex.extend(t.to_be_bytes());
                ex.extend(vec16(d));
            }
            body.extend(vec16(&ex));
        }
        let n = body.len();
        let mut hs = vec![1, (n >> 16) as u8, (n >> 8) as u8, n as u8];
        hs.extend(body);
        hs
    }
    fn record(&self) -> Vec<u8> {
        let hs = self.build();
        let mut r = vec![0x16, 3, 1, (hs.len() >> 8) as u8, hs.len() as u8];
        r.extend(hs);
        r
    }
}

fn full() -> Spec {
    Spec {
        ver: 0x0303,
        ciphers: vec![0x0a0a, 0x1302, 0x1301],
        exts: vec![
            (0x1a1a, vec![]),
            (EXT_SERVER_NAME, sni("a.example")),
            (EXT_SIG_ALGS, vec16(&u16s(&[0x0403, 0x0804]))),
            (EXT_ALPN, alpn("h2")),
            (
                EXT_SUPPORTED_VERSIONS,
                vec8(&u16s(&[0x2a2a, 0x0304, 0x0303])),
            ),
        ],
        no_exts: false,
    }
}

#[test]
fn ja4_structure_matches_definition() {
    let h = parse_records(&full().record()).unwrap();
    assert_eq!(h.version, 0x0304);
    let want = format!(
        "t13d0204h2_{}_{}",
        sha12("1301,1302"),
        sha12("000d,002b_0403,0804")
    );
    assert_eq!(h.ja4(), want);
}

#[test]
fn ja4_edges() {
    let p = |s: Spec| parse_handshake(&s.build()).unwrap().ja4();
    let s = Spec {
        ver: 0x0301,
        ciphers: vec![0x002f],
        exts: vec![],
        no_exts: true,
    };
    assert_eq!(p(s), format!("t10i010000_{}_000000000000", sha12("002f")));
    let s = Spec {
        ver: 0x0303,
        ciphers: vec![0x1301],
        exts: vec![
            (EXT_SERVER_NAME, sni("a.example")),
            (EXT_ALPN, alpn("http/1.1")),
        ],
        no_exts: false,
    };
    assert!(p(s).starts_with("t12d0102h1_"));
    let s = Spec {
        ver: 0x0303,
        ciphers: vec![0x1301],
        exts: vec![(EXT_SUPPORTED_VERSIONS, vec8(&u16s(&[0x0304])))],
        no_exts: false,
    };
    assert!(p(s).ends_with(&sha12("002b")));
    let s = Spec {
        ver: 0x0303,
        ciphers: vec![0x0a0a],
        exts: vec![(0x0a0a, vec![])],
        no_exts: false,
    };
    assert_eq!(p(s), "t12i000000_000000000000_000000000000");
    // 非字母数字的 ALPN 取十六进制首尾
    assert_eq!(alpn_code(Some(b"\x01ab")), "02");
    assert_eq!(alpn_code(None), "00");
    let many = Spec {
        ver: 0x0303,
        ciphers: (1..=120).collect(),
        exts: vec![],
        no_exts: false,
    };
    assert!(p(many).starts_with("t12i990000_"));
}

#[test]
fn grease_and_version_strings() {
    for v in [0x0a0a, 0x1a1a, 0xfafa] {
        assert!(is_grease(v));
    }
    for v in [0x0a0b, 0x1a0a, 0x0000] {
        assert!(!is_grease(v));
    }
    assert_eq!(version_str(0x0304), "13");
    assert_eq!(version_str(0xfefd), "d2");
    assert_eq!(version_str(0x1234), "00");
}

#[test]
fn nmap_vectors_flagged_and_real_tools_not() {
    let mut exact = 0;
    for f in [NMAP_ENUM, NMAP_CERT] {
        for b in vectors(f) {
            let h = parse_records(&b).unwrap();
            assert!(classify(&h).is_some(), "{} 没被认出", h.ja4());
            if structural(&h).is_none() {
                exact += 1;
            }
        }
    }
    assert!(exact > 0, "没有向量走精确规则，指纹表可能全部失效");
    for f in [CURL, OPENSSL12, OPENSSL13] {
        for b in vectors(f) {
            let h = parse_records(&b).unwrap();
            assert_eq!(classify(&h), None, "{} 被误判", h.ja4());
        }
    }
}

/// 表里每一项都对应某条实测向量、都是形状规则漏掉的；形状规则漏掉的向量都在表里（同 Go 测试），
/// 顺带证明本实现的 JA4 与 Go 版逐字相同。
#[test]
fn known_table_matches_vectors() {
    let mut have = std::collections::HashSet::new();
    for f in [NMAP_ENUM, NMAP_CERT] {
        for b in vectors(f) {
            let h = parse_records(&b).unwrap();
            let listed = KNOWN_SCANNERS.iter().any(|(fp, _)| *fp == h.ja4());
            assert_ne!(listed, structural(&h).is_some(), "{}", h.ja4());
            have.insert(h.ja4());
        }
    }
    for (fp, _) in KNOWN_SCANNERS {
        assert!(have.contains(fp), "{fp} 不在实测向量里");
        assert!(fp.len() == 36 && &fp[10..11] == "_" && &fp[23..24] == "_");
    }
}

#[test]
fn rules_boundaries() {
    // 版本 0 不算老协议
    let h = Hello {
        version: 0,
        ciphers: vec![0x002f],
        ..Hello::default()
    };
    assert_eq!(structural(&h), None);
    let h = Hello {
        version: 0x0302,
        ciphers: vec![0x002f],
        ..Hello::default()
    };
    assert_eq!(structural(&h), Some(TOOL_LEGACY));
    // 带 SNI 或 ALPN 的一律放过
    let h = Hello {
        version: 0x0301,
        has_sni: true,
        ..Hello::default()
    };
    assert_eq!(structural(&h), None);
    let h = Hello {
        version: 0x0301,
        alpn: Some(b"h2".to_vec()),
        ..Hello::default()
    };
    assert_eq!(structural(&h), None);
    let h = Hello {
        version: 0x0303,
        ciphers: (1..=40).collect(),
        exts: vec![1, 2, 3],
        ..Hello::default()
    };
    assert_eq!(structural(&h), Some(TOOL_ENUM));
    let h = Hello {
        version: 0x0303,
        ciphers: (1..=40).collect(),
        exts: vec![1, 2, 3, 4],
        ..Hello::default()
    };
    assert_eq!(structural(&h), None);
}

#[test]
fn fragmented_hello_and_trailing_data() {
    let rec = full().record();
    let one = parse_records(&rec).unwrap().ja4();
    // 拆成两条记录
    let hs = full().build();
    let (a, b) = hs.split_at(20);
    let mut two = vec![0x16, 3, 1, 0, a.len() as u8];
    two.extend(a);
    two.extend([0x16, 3, 3, (b.len() >> 8) as u8, b.len() as u8]);
    two.extend(b);
    assert_eq!(parse_records(&two).unwrap().ja4(), one);
    // 记录后面跟着别的数据不影响
    let mut extra = rec.clone();
    extra.extend([0x14, 3, 3, 0, 1, 1]);
    assert_eq!(parse_records(&extra).unwrap().ja4(), one);
    // 最大 32 字节会话 ID 照收；33 字节不收
    assert!(parse_handshake(&hs).is_some());
    let mut bad = hs.clone();
    bad[4 + 2 + 32] = 33;
    assert!(parse_handshake(&bad).is_none());
    // 不是握手记录、不是 ClientHello
    assert!(parse_records(&[0x17, 3, 3, 0, 1, 0]).is_none());
    let mut not_hello = rec;
    not_hello[5] = 2;
    assert!(parse_records(&not_hello).is_none());
}

/// 任意截断都返回 None，任意位翻转都不 panic。
#[test]
fn parse_never_panics() {
    let mut corpus = Vec::new();
    for f in [CURL, NMAP_ENUM, NMAP_CERT, OPENSSL12, OPENSSL13] {
        corpus.extend(vectors(f));
    }
    corpus.push(full().record());
    let mut seed = 1u64;
    let mut rnd = |n: usize| {
        seed = seed.wrapping_mul(6_364_136_223_846_793_005).wrapping_add(1);
        (seed >> 33) as usize % n
    };
    for v in &corpus {
        for n in 0..v.len() {
            assert!(
                parse_records(&v[..n]).is_none(),
                "截断到 {n}/{} 应当失败",
                v.len()
            );
        }
        for _ in 0..300 {
            let mut m = v.clone();
            for _ in 0..1 + rnd(4) {
                let i = rnd(m.len());
                m[i] ^= 1 << rnd(8);
            }
            if let Some(h) = parse_records(&m) {
                let _ = h.ja4();
                let _ = classify(&h);
            }
        }
    }
}

#[test]
fn guard_signals_scanner_only_when_on() {
    let g = Arc::new(Guard::new(Box::new(Instant::now)));
    let peer: SocketAddr = "198.51.100.9:40000".parse().unwrap();
    let nmap = vectors(NMAP_CERT).remove(0);
    let count = |g: &Guard| {
        g.counters.scenarios[Scenario::ScannerFp as usize]
            .load(std::sync::atomic::Ordering::Relaxed)
    };
    // cfg(test) 下守卫缺省关：不解析、不记
    g.observe_hello(peer, &nmap);
    assert_eq!(count(&g), 0);
    g.set_config(Config::default());
    g.observe_hello(peer, &vectors(CURL).remove(0));
    g.observe_hello(peer, b"GET / HTTP/1.1\r\n\r\n");
    assert_eq!(count(&g), 0);
    g.observe_hello(peer, &nmap);
    assert_eq!(count(&g), 1);
}
