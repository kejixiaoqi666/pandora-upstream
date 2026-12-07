//! 移植自 Go `fwhelper` 的 rules / render / apply / prefix / boundary 测试。

use std::cell::{Cell, RefCell};
use std::net::IpAddr;
use std::path::PathBuf;
use std::rc::Rc;
use std::time::Duration;

use rand::rngs::StdRng;
use rand::{Rng, SeedableRng};
use time::OffsetDateTime;
use time::macros::datetime;

use super::*;

const TBL: &str = "inet pandora_defense";
const NOW: OffsetDateTime = datetime!(2026-10-31 12:00:00 UTC);

fn exp(sec: i64) -> i64 {
    NOW.unix_timestamp() + sec
}

fn base_rules() -> Rules {
    Rules {
        version: VERSION,
        seq: 7,
        enabled: true,
        served_ports: vec![443, 8443],
        scan: Scan::default_params(),
        never_block: vec!["203.0.113.0/24".into()],
        deny: vec![Deny {
            prefix: "198.51.100.0/24".into(),
            expires_unix: exp(600),
        }],
    }
}

fn json(r: &Rules) -> Vec<u8> {
    serde_json::to_vec(r).unwrap()
}

fn compile_with(f: impl FnOnce(&mut Rules)) -> Result<Compiled, BadRules> {
    let mut r = base_rules();
    f(&mut r);
    r.compile(NOW)
}

// ---- rules ----

#[test]
fn served_ports_sorted_and_deduped() {
    let c = compile_with(|r| {
        r.served_ports = (0..300)
            .flat_map(|i| [65000 - i * 7, 65000 - i * 7])
            .collect();
    })
    .unwrap();
    assert_eq!(c.served.len(), 300);
    assert!(c.served.windows(2).all(|w| w[0] < w[1]));
}

#[test]
fn parse_rejects() {
    let good = String::from_utf8(json(&base_rules())).unwrap();
    let cases: Vec<(&str, Vec<u8>)> = vec![
        ("空", Vec::new()),
        ("不是 JSON", b"table inet x {}".to_vec()),
        ("未知字段", good.replace(r#""seq":7"#, r#""seq":7,"extra":"flush ruleset""#).into_bytes()),
        ("后面有多余内容", format!(r#"{good} {{"version":1}}"#).into_bytes()),
        ("超大", vec![b' '; MAX_FILE_BYTES + 1]),
        ("字段类型不对", br#"{"version":"1"}"#.to_vec()),
        ("端口是字符串", br#"{"version":1,"enabled":true,"served_ports":["443"]}"#.to_vec()),
        (
            "数组里夹 nft 句",
            br#"{"version":1,"enabled":true,"served_ports":[443],"never_block":["1.0.0.0/8; flush ruleset"]}"#
                .to_vec(),
        ),
    ];
    for (name, data) in cases {
        let res = parse(&data).and_then(|r| r.compile(NOW));
        assert!(res.is_err(), "{name}：应被拒绝");
        assert!(
            res.unwrap_err()
                .to_string()
                .starts_with("fwhelper: 规则文件不合规: "),
            "{name}"
        );
    }
    assert!(parse(good.as_bytes()).is_ok());
    // Go 把空切片编成 null，要能读
    let r = parse(br#"{"version":1,"enabled":false,"served_ports":null,"scan":null,"never_block":null,"deny":null}"#)
        .unwrap();
    assert!(r.compile(NOW).is_ok());
}

#[test]
fn compile_validation() {
    type Case = (&'static str, fn(&mut Rules), bool);
    let cases: Vec<Case> = vec![
        ("基线", |_| {}, true),
        ("版本不对", |r| r.version = 2, false),
        ("端口 0", |r| r.served_ports = vec![0], false),
        ("端口 65536", |r| r.served_ports = vec![65536], false),
        ("端口 65535", |r| r.served_ports = vec![65535], true),
        ("端口 1", |r| r.served_ports = vec![1], true),
        (
            "开了扫描判定却没有服务端口",
            |r| r.served_ports.clear(),
            false,
        ),
        (
            "没有服务端口但没开扫描判定",
            |r| {
                r.served_ports.clear();
                r.scan.enabled = false;
            },
            true,
        ),
        (
            "没开扫描判定时不查扫描参数",
            |r| r.scan = Scan::default(),
            true,
        ),
        (
            "前缀写不对",
            |r| r.deny[0].prefix = "198.51.100.0".into(),
            false,
        ),
        (
            "主机位不为 0",
            |r| r.deny[0].prefix = "198.51.100.5/24".into(),
            false,
        ),
        (
            "IPv4 /8 可以",
            |r| r.deny[0].prefix = "10.0.0.0/8".into(),
            true,
        ),
        (
            "IPv4 /7 太宽",
            |r| r.deny[0].prefix = "10.0.0.0/7".into(),
            false,
        ),
        ("IPv4 /0", |r| r.deny[0].prefix = "0.0.0.0/0".into(), false),
        (
            "IPv6 /16 可以",
            |r| r.deny[0].prefix = "2001::/16".into(),
            true,
        ),
        (
            "IPv6 /15 太宽",
            |r| r.deny[0].prefix = "2000::/15".into(),
            false,
        ),
        ("IPv6 /0", |r| r.deny[0].prefix = "::/0".into(), false),
        (
            "IPv4 映射写法",
            |r| r.deny[0].prefix = "::ffff:198.51.100.0/120".into(),
            false,
        ),
        (
            "带区域",
            |r| r.deny[0].prefix = "fe80::%eth0/64".into(),
            false,
        ),
        (
            "位数前导零",
            |r| r.deny[0].prefix = "198.51.100.0/024".into(),
            false,
        ),
        (
            "never-block IPv4 /0",
            |r| r.never_block = vec!["0.0.0.0/0".into()],
            true,
        ),
        (
            "never-block fc00::/7",
            |r| r.never_block = vec!["fc00::/7".into()],
            true,
        ),
        (
            "never-block ::/0",
            |r| r.never_block = vec!["::/0".into()],
            true,
        ),
        (
            "never-block 主机位",
            |r| r.never_block = vec!["203.0.113.9/24".into()],
            false,
        ),
        (
            "never-block 10.0.0.0/7",
            |r| r.never_block = vec!["10.0.0.0/7".into()],
            true,
        ),
        (
            "never-block 11.0.0.0/7",
            |r| r.never_block = vec!["11.0.0.0/7".into()],
            false,
        ),
        (
            "never-block 映射写法",
            |r| r.never_block = vec!["::ffff:198.51.100.0/120".into()],
            false,
        ),
        ("deny 没有到期时间", |r| r.deny[0].expires_unix = 0, false),
        (
            "deny 30 天",
            |r| r.deny[0].expires_unix = exp(30 * 86400),
            true,
        ),
        (
            "deny 超过 30 天按 30 天算",
            |r| r.deny[0].expires_unix = exp(30 * 86400 + 1),
            true,
        ),
        (
            "端口超上限",
            |r| r.served_ports = (1..=4097).collect(),
            false,
        ),
        (
            "关闭时不查列表内容",
            |r| {
                r.enabled = false;
                r.deny = vec![Deny {
                    prefix: "x".into(),
                    expires_unix: exp(0),
                }];
            },
            true,
        ),
    ];
    for (name, f, ok) in cases {
        let res = compile_with(f);
        assert_eq!(res.is_ok(), ok, "{name}：{res:?}");
    }
}

#[test]
fn error_texts_match_go() {
    let e = |f: fn(&mut Rules)| compile_with(f).unwrap_err().0;
    assert_eq!(e(|r| r.version = 2), "版本 2 不认识（只认 1）");
    assert_eq!(e(|r| r.served_ports = vec![0]), "端口 0 越界");
    assert_eq!(
        e(|r| r.scan.fast_rate = 0),
        "scan.fast_rate=0 不在 1..10000 之内"
    );
    assert_eq!(
        e(|r| r.scan.ttl_sec = 59),
        "scan.ttl_sec=59 不在 60..86400 之内"
    );
    assert_eq!(
        e(|r| r.served_ports.clear()),
        "开了端口扫描判定但没有服务端口"
    );
    assert_eq!(
        e(|r| r.deny[0].prefix = "198.51.100.5/24".into()),
        "deny \"198.51.100.5/24\"：主机位必须为 0"
    );
    assert_eq!(
        e(|r| r.deny[0].prefix = "0.0.0.0/0".into()),
        "deny \"0.0.0.0/0\"：IPv4 前缀不得宽于 /8"
    );
    assert_eq!(
        e(|r| r.deny[0].prefix = "::/0".into()),
        "deny \"::/0\"：IPv6 前缀不得宽于 /16"
    );
    assert_eq!(
        e(|r| r.never_block = vec!["::ffff:1.2.3.0/120".into()]),
        "never_block \"::ffff:1.2.3.0/120\"：不许用 IPv4 映射的 IPv6 写法"
    );
    assert_eq!(
        e(|r| r.deny[0].expires_unix = 0),
        "deny \"198.51.100.0/24\" 缺少 expires_unix"
    );
}

#[test]
fn scan_bounds() {
    type Field = (fn(&mut Scan, i64), i64, i64);
    let fields: [Field; 5] = [
        (|s, v| s.fast_rate = v, 1, 10_000),
        (|s, v| s.fast_burst = v, 1, 10_000),
        (|s, v| s.slow_per_min = v, 1, 100_000),
        (|s, v| s.slow_burst = v, 1, 10_000),
        (|s, v| s.ttl_sec = v, 60, 86_400),
    ];
    for (set, lo, hi) in fields {
        for (v, ok) in [
            (lo - 1, false),
            (lo, true),
            (lo + 1, true),
            (hi - 1, true),
            (hi, true),
            (hi + 1, false),
        ] {
            let mut r = base_rules();
            set(&mut r.scan, v);
            assert_eq!(r.compile(NOW).is_ok(), ok, "{v}");
        }
    }
}

#[test]
fn list_limits() {
    let mut r = base_rules();
    r.never_block = (0..MAX_NEVER_BLOCK)
        .map(|i| format!("10.{}.{}.0/24", i / 256, i % 256))
        .collect();
    assert!(r.compile(NOW).is_ok());
    r.never_block.push("11.0.0.0/24".into());
    assert!(r.compile(NOW).is_err());

    let mut r = base_rules();
    r.served_ports = (1..=4096).collect();
    assert!(r.compile(NOW).is_ok());

    let mut r = base_rules();
    r.deny = (0..=MAX_DENY)
        .map(|i| Deny {
            prefix: format!("{}.{}.{}.0/24", 11 + i / 65536, (i / 256) % 256, i % 256),
            expires_unix: exp(60),
        })
        .collect();
    let e = r.compile(NOW).unwrap_err().0;
    assert!(
        e.starts_with("条目数超过上限（端口 2、never-block 1、deny 200001）"),
        "{e}"
    );
    r.deny.truncate(MAX_DENY);
    assert_eq!(r.compile(NOW).unwrap().deny4.len(), MAX_DENY);
}

#[test]
fn deny_ttl_math() {
    // 已到期跳过；1 秒保留；不足 1 秒（截断后为 0）跳过
    let c = compile_with(|r| {
        r.deny = vec![
            Deny {
                prefix: "192.0.2.0/24".into(),
                expires_unix: exp(0),
            },
            Deny {
                prefix: "198.51.100.0/24".into(),
                expires_unix: exp(1),
            },
            Deny {
                prefix: "203.0.113.0/24".into(),
                expires_unix: exp(-5),
            },
        ];
    })
    .unwrap();
    assert_eq!(c.deny4.len(), 1);
    assert_eq!(c.deny4[0].ttl, Duration::from_secs(1));
    let half = NOW + time::Duration::milliseconds(500);
    let mut r = base_rules();
    r.deny[0].expires_unix = exp(1);
    assert!(
        r.compile(half).unwrap().deny4.is_empty(),
        "剩 0.5 秒截断为 0，跳过"
    );
    r.deny[0].expires_unix = exp(40 * 86400);
    assert_eq!(
        r.compile(NOW).unwrap().deny4[0].ttl,
        Duration::from_secs(30 * 86400)
    );
}

#[test]
fn normalizes_and_splits_families() {
    let c = compile_with(|r| {
        r.served_ports = vec![8443, 443, 443];
        r.never_block = vec![
            "203.0.113.0/24".into(),
            "203.0.113.128/25".into(),
            "2001:db8::/32".into(),
        ];
        r.deny = vec![
            Deny {
                prefix: "198.51.100.0/24".into(),
                expires_unix: exp(600),
            },
            Deny {
                prefix: "198.51.100.0/25".into(),
                expires_unix: exp(60),
            },
            Deny {
                prefix: "2001:db8:1::/48".into(),
                expires_unix: exp(120),
            },
        ];
    })
    .unwrap();
    assert_eq!(c.served, vec![443, 8443]);
    let s = |v: &[Prefix]| v.iter().map(ToString::to_string).collect::<Vec<_>>();
    assert_eq!(s(&c.never4), vec!["203.0.113.0/24"]);
    assert_eq!(s(&c.never6), vec!["2001:db8::/32"]);
    assert_eq!((c.deny4.len(), c.deny6.len()), (1, 1));
}

// ---- prefix ----

fn universe(v6: bool) -> Vec<IpAddr> {
    (0..1024u32)
        .map(|i| {
            if v6 {
                IpAddr::V6((0x2001_0db8u128 << 96 | u128::from(i)).into())
            } else {
                IpAddr::V4((0x0a00_0000u32 | i).into())
            }
        })
        .collect()
}

fn rand_prefix(rng: &mut StdRng, v6: bool) -> Prefix {
    let addrs = universe(v6);
    let a = addrs[rng.random_range(0..addrs.len())];
    let (lo, hi) = if v6 { (118u8, 128u8) } else { (22, 32) };
    let mut bits = rng.random_range(lo..=hi);
    if rng.random_range(0..10) == 0 {
        // 偶尔给个更宽的前缀，包住整个小空间
        bits = lo - 1 - rng.random_range(0..3u8);
    }
    Prefix::new(a, bits).unwrap()
}

#[test]
fn disjoint_deny_matches_brute_force() {
    for v6 in [false, true] {
        let mut rng = StdRng::seed_from_u64(7);
        for _ in 0..300 {
            let n = rng.random_range(1..=12);
            let input: Vec<DenyElem> = (0..n)
                .map(|_| DenyElem {
                    prefix: rand_prefix(&mut rng, v6),
                    ttl: Duration::from_secs(60 * rng.random_range(1..=5)),
                })
                .collect();
            let out = prefix::disjoint_deny(&input).unwrap();
            for a in universe(v6) {
                let want = input
                    .iter()
                    .filter(|e| e.prefix.contains(a))
                    .map(|e| e.ttl)
                    .max();
                let hits: Vec<_> = out.iter().filter(|e| e.prefix.contains(a)).collect();
                assert!(hits.len() <= 1, "{a} 命中多个元素");
                assert_eq!(
                    hits.first().map(|e| e.ttl),
                    want,
                    "{a}：{input:?} → {out:?}"
                );
            }
            assert!(
                out.windows(2)
                    .all(|w| w[0].prefix.addr_key() < w[1].prefix.addr_key())
            );
        }
    }
}

#[test]
fn merge_is_union_and_disjoint() {
    for v6 in [false, true] {
        let mut rng = StdRng::seed_from_u64(11);
        for _ in 0..300 {
            let n = rng.random_range(1..=12);
            let input: Vec<Prefix> = (0..n).map(|_| rand_prefix(&mut rng, v6)).collect();
            let out = prefix::merge(&input);
            for a in universe(v6) {
                let want = input.iter().any(|p| p.contains(a));
                let hits = out.iter().filter(|p| p.contains(a)).count();
                assert_eq!(hits > 0, want);
                assert!(hits <= 1);
            }
        }
    }
}

#[test]
fn disjoint_nested_equal_ttl_not_split() {
    let p = |s| prefix::parse(s).unwrap();
    let out = prefix::disjoint_deny(&[
        DenyElem {
            prefix: p("198.51.100.0/24"),
            ttl: Duration::from_secs(60),
        },
        DenyElem {
            prefix: p("198.51.100.77/32"),
            ttl: Duration::from_secs(60),
        },
    ])
    .unwrap();
    assert_eq!(out.len(), 1);
    assert_eq!(out[0].prefix.bits(), 24);
    // 内层更久：外层拆成 8 段 + 内层自己
    let out = prefix::disjoint_deny(&[
        DenyElem {
            prefix: p("198.51.100.0/24"),
            ttl: Duration::from_secs(60),
        },
        DenyElem {
            prefix: p("198.51.100.77/32"),
            ttl: Duration::from_secs(600),
        },
    ])
    .unwrap();
    assert_eq!(out.len(), 9);
}

// ---- render ----

/// 每一行都在固定语法里：文件内容进不了 nft 语法。
fn assert_grammar(script: &str) {
    let t = "inet pandora_defense";
    for line in script.trim_end_matches('\n').split('\n') {
        let rest = |p: &str| line.strip_prefix(&format!("{p} {t}"));
        let ok = if let Some(r) = rest("add rule") {
            r.starts_with(" in ")
                && r.chars()
                    .all(|c| c.is_ascii_alphanumeric() || "_@{}()|&=!<> :/.,-".contains(c))
        } else if let Some(r) = rest("add element") {
            r.ends_with(" }")
                && r.chars()
                    .all(|c| c.is_ascii_alphanumeric() || " :./,{}_".contains(c))
        } else {
            [
                format!("add table {t}"),
                format!("delete table {t}"),
                format!("flush chain {t} in"),
                format!("add chain {t} in {{ type filter hook prerouting priority -300; policy accept; }}"),
            ]
            .contains(&line.to_string())
                || rest("add set").is_some_and(|r| r.ends_with("; }"))
                || rest("add counter").is_some()
                || rest("flush set").is_some()
        };
        assert!(ok, "脚本里有不在固定语法里的行：{line:?}");
    }
}

#[test]
fn render_disabled_deletes_table() {
    let c = compile_with(|r| r.enabled = false).unwrap();
    assert_eq!(
        render(&c, TABLE_NAME),
        format!("add table {TBL}\ndelete table {TBL}\n")
    );
}

#[test]
fn render_reset_deletes_first() {
    let c = compile_with(|_| {}).unwrap();
    let s = render_reset(&c, TABLE_NAME);
    assert!(s.starts_with(&format!(
        "add table {TBL}\ndelete table {TBL}\nadd table {TBL}\n"
    )));
    assert_grammar(&s);
}

#[test]
fn render_enforce_script() {
    let c = compile_with(|r| {
        r.scan.drop = true;
        r.scan.slow_per_min = 30;
        r.scan.slow_burst = 25;
    })
    .unwrap();
    let s = render(&c, TABLE_NAME);
    assert_grammar(&s);
    let v6 = "ip6 saddr & ffff:ffff:ffff:ffff::";
    for want in [
        format!(
            "add rule {TBL} in tcp flags & (syn|ack) == syn {v6} @scanners6 counter name scan_dropped drop\n"
        ),
        format!("add element {TBL} served {{ 443, 8443 }}\n"),
        format!("add element {TBL} never4 {{ 203.0.113.0/24 }}\n"),
        format!("add element {TBL} deny4 {{ 198.51.100.0/24 timeout 600s }}\n"),
        format!("add rule {TBL} in ip saddr @never4 accept\n"),
        format!("add rule {TBL} in ip6 saddr @never6 accept\n"),
        format!(
            "add rule {TBL} in tcp flags & (syn|ack) == syn ip saddr @deny4 counter name deny_dropped drop\n"
        ),
        format!(
            "add rule {TBL} in tcp flags & (syn|ack) == syn ip6 saddr @deny6 counter name deny_dropped drop\n"
        ),
        format!(
            "add rule {TBL} in tcp flags & (syn|ack) == syn ip saddr @scanners4 counter name scan_dropped drop\n"
        ),
        format!(
            "add rule {TBL} in tcp flags & (syn|ack) == syn tcp dport != @served add @fast4 {{ ip saddr limit rate over 10/second burst 20 packets }} add @scanners4 {{ ip saddr timeout 600s }} counter name scan_flagged drop\n"
        ),
        format!(
            "add rule {TBL} in tcp flags & (syn|ack) == syn tcp dport != @served add @slow6 {{ {v6} limit rate over 30/minute burst 25 packets }} add @scanners6 {{ {v6} timeout 600s }} counter name scan_flagged drop\n"
        ),
        format!(
            "add set {TBL} scanners4 {{ type ipv4_addr; flags dynamic,timeout; timeout 10m; size 65536; }}\n"
        ),
        format!(
            "add set {TBL} fast6 {{ type ipv6_addr; flags dynamic,timeout; timeout 1m; size 65536; }}\n"
        ),
    ] {
        assert!(s.contains(&want), "脚本里缺：{want:?}");
    }
    let mut last = 0;
    for frag in [
        "flush chain",
        "@never4 accept",
        "@deny4 counter",
        "@scanners4 counter name scan_dropped",
        "add @fast4",
    ] {
        let i = s.find(frag).unwrap();
        assert!(i > last, "{frag} 的位置不对");
        last = i;
    }
}

#[test]
fn render_monitor_marks_but_does_not_drop() {
    let s = render(&compile_with(|_| {}).unwrap(), TABLE_NAME);
    assert_grammar(&s);
    assert!(!s.contains("scan_dropped drop"));
    assert!(s.contains("counter name scan_flagged\n"));
    assert!(
        !s.lines()
            .any(|l| l.contains("scan_flagged") && l.ends_with("drop"))
    );
}

#[test]
fn render_scan_disabled_omits_detection() {
    let s = render(
        &compile_with(|r| r.scan.enabled = false).unwrap(),
        TABLE_NAME,
    );
    assert_grammar(&s);
    assert!(
        !s.contains("add @fast") && !s.contains("add @slow") && !s.contains("scan_dropped drop")
    );
    assert!(s.contains("@deny4 counter name deny_dropped drop"));
}

#[test]
fn render_chunk_boundary() {
    for (n, want) in [(500, 1), (501, 2), (1000, 2), (1001, 3), (1200, 3)] {
        let c = compile_with(|r| {
            r.deny = (0..n)
                .map(|i| Deny {
                    prefix: format!("20.{}.{}.0/24", i / 256, i % 256),
                    expires_unix: exp(60),
                })
                .collect();
        })
        .unwrap();
        let s = render(&c, TABLE_NAME);
        assert_grammar(&s);
        assert_eq!(
            s.matches(&format!("add element {TBL} deny4")).count(),
            want,
            "{n}"
        );
    }
}

#[test]
fn render_custom_table() {
    let s = render(&compile_with(|_| {}).unwrap(), "pdnd_rs_test");
    assert!(s.starts_with("add table inet pdnd_rs_test\n"));
    assert!(!s.contains("pandora_defense"));
    assert!(valid_table_name("pdnd_rs_test") && valid_table_name(TABLE_NAME));
    for bad in ["", "1abc", "a b", "a;b", "a-b", &"a".repeat(33)] {
        assert!(!valid_table_name(bad), "{bad}");
    }
}

#[test]
fn render_hostile_inputs_never_escape_grammar() {
    let mut rng = StdRng::seed_from_u64(3);
    let pool = [
        "10.0.0.0/8",
        "1.2.3.4/8\nflush ruleset",
        "2001::/16",
        "fc00::/7",
        "0.0.0.0/0",
        "x;y",
        "203.0.113.0/24",
    ];
    for _ in 0..200 {
        let pick = |rng: &mut StdRng| pool[rng.random_range(0..pool.len())].to_string();
        let mut r = base_rules();
        r.never_block = (0..3).map(|_| pick(&mut rng)).collect();
        r.deny = (0..3)
            .map(|_| Deny {
                prefix: pick(&mut rng),
                expires_unix: exp(60),
            })
            .collect();
        if let Ok(c) = r.compile(NOW) {
            assert_grammar(&render(&c, TABLE_NAME));
        }
    }
}

// ---- apply ----

#[derive(Default)]
struct FakeState {
    exists: bool,
    exists_err: Option<String>,
    check_errs: Vec<String>,
    apply_err: Option<String>,
    checks: Vec<String>,
    applies: Vec<String>,
    snap: Snapshot,
    snap_err: Option<String>,
}

struct Fake(Rc<RefCell<FakeState>>);

impl Runner for Fake {
    fn snapshot(&self) -> Result<Snapshot, String> {
        let s = self.0.borrow();
        s.snap_err.clone().map_or_else(|| Ok(s.snap.clone()), Err)
    }
    fn check(&self, script: &str) -> Result<(), String> {
        let mut s = self.0.borrow_mut();
        s.checks.push(script.into());
        if s.check_errs.is_empty() {
            Ok(())
        } else {
            Err(s.check_errs.remove(0))
        }
    }
    fn apply(&self, script: &str) -> Result<(), String> {
        let mut s = self.0.borrow_mut();
        s.applies.push(script.into());
        if let Some(e) = s.apply_err.clone() {
            return Err(e);
        }
        s.exists = !script.ends_with(&format!("delete table {TBL}\n"));
        Ok(())
    }
    fn table_exists(&self) -> Result<bool, String> {
        let s = self.0.borrow();
        s.exists_err.clone().map_or(Ok(s.exists), Err)
    }
}

struct Env {
    _dir: tempfile::TempDir,
    h: Helper,
    r: Rc<RefCell<FakeState>>,
    now: Rc<Cell<OffsetDateTime>>,
    ports: Rc<RefCell<Result<Vec<u16>, String>>>,
}

impl Env {
    fn new() -> Self {
        let dir = tempfile::tempdir().unwrap();
        let p = |s: &str| -> PathBuf { dir.path().join(s) };
        std::fs::create_dir_all(p("rules")).unwrap();
        std::fs::create_dir_all(p("state")).unwrap();
        let r = Rc::new(RefCell::new(FakeState::default()));
        let now = Rc::new(Cell::new(NOW));
        let ports = Rc::new(RefCell::new(Ok(vec![22, 80])));
        let (n2, p2) = (now.clone(), ports.clone());
        let h = Helper {
            rules_file: p("rules/rules.json"),
            status_file: p("rules/status.json"),
            scanners_file: Some(p("rules/scanners.json")),
            state_dir: p("state"),
            table: TABLE_NAME.into(),
            runner: Box::new(Fake(r.clone())),
            now: Box::new(move || n2.get()),
            listening: Box::new(move || p2.borrow().clone()),
        };
        Self {
            _dir: dir,
            h,
            r,
            now,
            ports,
        }
    }
    fn write_rules(&self, data: &[u8]) {
        std::fs::write(&self.h.rules_file, data).unwrap();
    }
    fn status(&self) -> Status {
        serde_json::from_slice(&std::fs::read(&self.h.status_file).unwrap()).unwrap()
    }
    fn run(&self) {
        self.h.run().unwrap();
    }
    fn last_good(&self) -> PathBuf {
        self.h.state_dir.join("last-good.json")
    }
    fn advance(&self, secs: i64) {
        self.now.set(self.now.get() + time::Duration::seconds(secs));
    }
}

#[test]
fn run_applies_and_records() {
    let e = Env::new();
    e.write_rules(&json(&base_rules()));
    e.run();
    {
        let r = e.r.borrow();
        assert_eq!((r.checks.len(), r.applies.len()), (1, 1));
        assert_eq!(r.checks[0], r.applies[0]);
        assert!(r.applies[0].contains("served { 22, 80, 443, 8443 }"));
    }
    let st = e.status();
    assert!(st.ok && st.applied && !st.reset);
    assert_eq!(
        (st.seq, st.source.as_str(), st.served, st.never, st.deny),
        (7, "rules", 4, 1, 1)
    );
    assert_eq!(st.at, NOW);
    assert_eq!(st.inputs.len(), 64);
    assert_eq!(std::fs::read(e.last_good()).unwrap(), json(&base_rules()));
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let mode = |p: &std::path::Path| std::fs::metadata(p).unwrap().permissions().mode() & 0o777;
        assert_eq!(mode(&e.last_good()), 0o600);
        assert_eq!(mode(&e.h.status_file), 0o644);
    }
    // 状态 JSON 的字段名与 Go 一致
    let raw = std::fs::read_to_string(&e.h.status_file).unwrap();
    for k in [
        "\"at\"",
        "\"ok\"",
        "\"seq\"",
        "\"applied\"",
        "\"source\"",
        "\"enabled\"",
        "\"served_ports\"",
        "\"never_block\"",
        "\"deny\"",
        "\"inputs_sha256\"",
    ] {
        assert!(raw.contains(k), "{k}");
    }
    assert!(!raw.contains("\"error\"") && !raw.contains("\"reset\""));
}

#[test]
fn run_inputs_digest_matches_go_format() {
    use sha2::{Digest, Sha256};
    let e = Env::new();
    let data = json(&base_rules());
    e.write_rules(&data);
    e.run();
    let mut h = Sha256::new();
    h.update(&data);
    h.update(b"\n[22 80 443 8443]");
    assert_eq!(e.status().inputs, hex::encode(h.finalize()));
}

#[test]
fn run_malformed_keeps_kernel_untouched() {
    let e = Env::new();
    e.r.borrow_mut().exists = true;
    e.write_rules(br#"{"version":1,"enabled":true,"served_ports":[443],"deny":[{"prefix":"0.0.0.0/0","ttl_sec":60}]}"#);
    e.run();
    assert!(e.r.borrow().checks.is_empty() && e.r.borrow().applies.is_empty());
    let st = e.status();
    assert!(!st.ok && st.error.contains("不合规") && !st.applied);
    assert!(!e.last_good().exists());
}

#[test]
fn run_rejection_keeps_description_of_kernel_rules() {
    let e = Env::new();
    e.write_rules(&json(&base_rules()));
    e.run();
    let good = e.status();
    e.advance(60);
    e.write_rules(br#"{"version":1,"seq":99,"enabled":true,"served_ports":[0]}"#);
    e.run();
    let st = e.status();
    assert!(!st.ok && !st.error.is_empty() && !st.applied && st.at == e.now.get());
    assert_eq!(
        (st.seq, st.served, st.never, st.deny, &st.inputs),
        (good.seq, good.served, good.never, good.deny, &good.inputs)
    );
    assert!(st.enabled);
}

#[test]
fn run_check_failure_keeps_previous() {
    let e = Env::new();
    {
        let mut r = e.r.borrow_mut();
        r.exists = true;
        r.check_errs = vec!["干跑失败".into(), "重建也失败".into()];
    }
    e.write_rules(&json(&base_rules()));
    e.run();
    assert!(e.r.borrow().applies.is_empty());
    let st = e.status();
    assert!(
        !st.ok && st.error.contains("nft 干跑失败：干跑失败"),
        "{}",
        st.error
    );
}

#[test]
fn run_conflicting_table_is_rebuilt() {
    let e = Env::new();
    {
        let mut r = e.r.borrow_mut();
        r.exists = true;
        r.check_errs = vec!["File exists".into()];
    }
    e.write_rules(&json(&base_rules()));
    e.run();
    let r = e.r.borrow();
    assert_eq!(r.applies.len(), 1);
    assert!(r.applies[0].starts_with(&format!("add table {TBL}\ndelete table {TBL}\nadd table")));
    let st = e.status();
    assert!(st.ok && st.reset && st.applied);
}

#[test]
fn run_apply_failure_is_reported() {
    let e = Env::new();
    {
        let mut r = e.r.borrow_mut();
        r.exists = true;
        r.apply_err = Some("netlink 拒绝".into());
    }
    e.write_rules(&json(&base_rules()));
    e.run();
    let st = e.status();
    assert!(!st.ok && !st.applied && st.error.contains("原有规则未变"));
    assert!(!e.last_good().exists());
}

#[test]
fn run_unchanged_does_not_touch_kernel() {
    let e = Env::new();
    e.write_rules(&json(&base_rules()));
    e.run();
    let clear = || {
        let mut r = e.r.borrow_mut();
        r.checks.clear();
        r.applies.clear();
    };
    clear();
    e.advance(60);
    e.run();
    assert!(e.r.borrow().checks.is_empty() && e.r.borrow().applies.is_empty());
    let st = e.status();
    assert!(st.ok && !st.applied && st.at == e.now.get());
    // 本机多了一个监听端口：要重新应用
    *e.ports.borrow_mut() = Ok(vec![22, 80, 9000]);
    e.run();
    assert_eq!(e.r.borrow().applies.len(), 1);
    assert!(e.r.borrow().applies[0].contains("9000"));
    // 表被人手工删了：内容没变也要重新应用
    clear();
    e.r.borrow_mut().exists = false;
    e.run();
    assert_eq!(e.r.borrow().applies.len(), 1);
}

#[test]
fn run_falls_back_to_last_good_when_table_missing() {
    let e = Env::new();
    e.write_rules(&json(&base_rules()));
    e.run();
    {
        let mut r = e.r.borrow_mut();
        r.exists = false;
        r.applies.clear();
        r.checks.clear();
    }
    e.write_rules(br#"{"version":1,"enabled":true,"served_ports":[443,"#);
    e.advance(3600);
    e.run();
    assert_eq!(e.r.borrow().applies.len(), 1);
    let st = e.status();
    assert!(
        !st.ok && st.source == "last-good" && st.applied && st.error.contains("已退回上一份"),
        "{st:?}"
    );
}

#[test]
fn run_missing_file_leaves_existing_table() {
    let e = Env::new();
    e.r.borrow_mut().exists = true;
    e.run();
    assert!(e.r.borrow().applies.is_empty());
    let st = e.status();
    assert!(!st.ok && st.error.contains("不存在"));
}

#[test]
fn run_missing_file_and_no_last_good_does_nothing() {
    let e = Env::new();
    assert!(e.h.run().unwrap().is_none());
    assert!(e.r.borrow().applies.is_empty());
    assert!(!e.h.status_file.exists());
}

#[test]
fn run_refuses_when_listening_ports_unreadable() {
    let e = Env::new();
    e.r.borrow_mut().exists = true;
    *e.ports.borrow_mut() = Err("读不了 /proc".into());
    e.write_rules(&json(&base_rules()));
    e.run();
    assert!(e.r.borrow().applies.is_empty());
    let st = e.status();
    assert!(!st.ok && st.error.contains("监听端口"));
}

#[test]
fn run_disabled_removes_table() {
    let e = Env::new();
    e.write_rules(&json(&base_rules()));
    e.run();
    let mut r = base_rules();
    r.enabled = false;
    e.write_rules(&json(&r));
    e.r.borrow_mut().applies.clear();
    e.run();
    assert_eq!(
        e.r.borrow().applies,
        vec![format!("add table {TBL}\ndelete table {TBL}\n")]
    );
    let st = e.status();
    assert!(st.ok && !st.enabled && st.applied);
    // 表删了，快照文件也删
    assert!(!e.h.scanners_file.as_ref().unwrap().exists());
}

#[test]
fn run_table_query_failure_is_reported() {
    let e = Env::new();
    e.r.borrow_mut().exists_err = Some("nft 不可用".into());
    e.write_rules(&json(&base_rules()));
    e.run();
    assert!(e.r.borrow().applies.is_empty());
    let st = e.status();
    assert!(!st.ok && st.error.contains("查询 nft 表"));
}

#[test]
fn run_size_boundary() {
    let pad = |size: usize| {
        let mut g = json(&base_rules());
        g.resize(size, b' ');
        g
    };
    assert!(parse(&pad(MAX_FILE_BYTES)).is_ok());
    assert!(parse(&pad(MAX_FILE_BYTES + 1)).is_err());
    let e = Env::new();
    e.write_rules(&pad(MAX_FILE_BYTES));
    e.run();
    let st = e.status();
    assert!(st.ok && st.applied);
    e.r.borrow_mut().applies.clear();
    e.write_rules(&pad(MAX_FILE_BYTES + 10));
    e.run();
    assert!(e.r.borrow().applies.is_empty());
    let st = e.status();
    assert!(!st.ok && st.error.contains("规则文件超过"), "{}", st.error);
}

#[test]
fn snapshot_export() {
    let e = Env::new();
    let path = e.h.scanners_file.clone().unwrap();
    e.r.borrow_mut().snap = Snapshot {
        flagged: vec![FlaggedSource {
            addr: "192.0.2.9".into(),
            expires_sec: 500,
            timeout_sec: 600,
        }],
        deny_dropped: 4,
        ..Snapshot::default()
    };
    e.write_rules(&json(&base_rules()));
    e.run();
    let snap: Snapshot = serde_json::from_slice(&std::fs::read(&path).unwrap()).unwrap();
    assert_eq!(snap.at, NOW);
    assert_eq!(snap.flagged.len(), 1);
    assert_eq!(snap.deny_dropped, 4);
    // 读快照失败：保留旧文件
    e.r.borrow_mut().snap_err = Some("坏了".into());
    e.advance(60);
    e.run();
    let again: Snapshot = serde_json::from_slice(&std::fs::read(&path).unwrap()).unwrap();
    assert_eq!(again.at, NOW);
    // 没有被标记的来源也写空数组而不是 null
    e.r.borrow_mut().snap_err = None;
    e.r.borrow_mut().snap = Snapshot::default();
    e.run();
    assert!(
        std::fs::read_to_string(&path)
            .unwrap()
            .contains("\"flagged\":[]")
    );
}

#[test]
fn union_ports_dedups_and_drops_zero() {
    assert_eq!(
        apply::union_ports(&[443, 22, 0], &[22, 80, 443]),
        vec![22, 80, 443]
    );
}
