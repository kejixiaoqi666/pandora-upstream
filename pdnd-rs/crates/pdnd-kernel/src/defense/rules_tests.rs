//! 规则包线格式、匹配表、断路器与按面板的规则状态（对照 Go `nodeapi/defrules` 与 `kernel/defense_rules.go` 的测试）。

use std::net::IpAddr;
use std::time::{Duration, Instant};

use super::super::rules_table::{
    Entry, PanelRules, Set, Store, Table, auth_breaker, best_match, key_id, outranks, verify,
};
use super::*;

/// Go 版 `defrules.Encode` / `Sign` 生成的金样本（种子 01..20 的 Ed25519 钥匙）：
/// 快照 seq 5 = 203.0.113.0/24 L4 1h #1 原因 7、2001:db8::/32 L5 24h #2 只观察、198.51.100.0/24 灰 L2 1h #3；
/// 增量 seq 6 base 5 = 删 #1。
const SNAP: &str = "504452420101000000000000000000050000000000000000000000006ae486c0000000030104041800000e1000000000000000010007cb00710001050620000151800000000000000002800320010db80000000000000000000000000302041800000e1000000000000000030009c6336400d52c79c659d2b0cf5703d60de5733e403241f768f5ed80bc07ebcd76c72f5726";
const SNAP_SIG: &str = "1e653ace9f57f4df58f7ad8d8d6aa96d13f16622f077d0eb85efc6ebc0527c765487d06fbff0d53d0057f5684d06be7574103bc5baae8ff6123e5139875ef80e";
const DELTA: &str = "504452420102000000000000000000060000000000000005000000006ae486c000000001020004000000000000000000000000010000000000001455fa0d97aee6bc22ca1ba2fd5a3b1877b331fcb96ac0927a3291ffad591216";
const DELTA_SIG: &str = "5e0ed629699106d601a33935bed3aaf321e5046b24b17bd87dddcce8cef522a0493258552cfeb7669c5e023d6c51be6aeef8612c87060a11b6dcb5e500c53000";
const PUB: &str = "79b5562e8fe654f94078b112e8a98ba7901f853ae695bed7e0e3910bad049664";
const KEY_ID: &str = "65b60673d6ed884b";

pub(crate) fn unhex(s: &str) -> Vec<u8> {
    (0..s.len())
        .step_by(2)
        .map(|i| u8::from_str_radix(&s[i..i + 2], 16).unwrap())
        .collect()
}

fn ip(s: &str) -> IpAddr {
    s.parse().unwrap()
}

fn pfx(s: &str) -> Prefix {
    let (a, b) = s.split_once('/').unwrap();
    Prefix {
        addr: ip(a),
        bits: b.parse().unwrap(),
    }
}

fn deny(id: u64, p: &str, level: u8, secs: u64) -> Rule {
    Rule {
        op: Op::Deny,
        level,
        prefix: pfx(p),
        ttl: Duration::from_secs(secs),
        id,
        reason: 7,
    }
}

fn snapshot(seq: u64, rules: Vec<Rule>) -> Bundle {
    Bundle {
        kind: Kind::Snapshot,
        seq,
        base_seq: 0,
        issued: 1_793_000_000,
        rules,
    }
}

fn breaker_off(_: &Set, _: Instant) -> Result<(), RulesErr> {
    Ok(())
}

#[test]
fn golden_bundle_from_go_decodes_and_verifies() {
    let raw = unhex(SNAP);
    let public = unhex(PUB);
    verify(&public, &raw, &unhex(SNAP_SIG)).unwrap();
    assert_eq!(key_id(&public), KEY_ID);
    let b = decode(&raw).unwrap();
    assert_eq!(b.kind, Kind::Snapshot);
    assert_eq!(b.seq, 5);
    assert_eq!(b.rules.len(), 3);
    assert_eq!(b.rules[0], deny(1, "203.0.113.0/24", 4, 3600));
    assert_eq!(b.rules[1].reason, REASON_OBSERVE | 3);
    assert_eq!(b.rules[1].prefix, pfx("2001:db8::/32"));
    assert_eq!(b.rules[2].op, Op::Grey);
    // Rust 的编码与 Go 逐字节相同
    assert_eq!(encode(&b).unwrap(), raw);
    let d = decode(&unhex(DELTA)).unwrap();
    assert_eq!((d.kind, d.seq, d.base_seq), (Kind::Delta, 6, 5));
    assert_eq!(d.rules[0].op, Op::Remove);
    verify(&public, &unhex(DELTA), &unhex(DELTA_SIG)).unwrap();
}

#[test]
fn signature_must_match_bundle_and_key() {
    let raw = unhex(SNAP);
    let public = unhex(PUB);
    let sig = unhex(SNAP_SIG);
    let mut bad = raw.clone();
    bad[20] ^= 1;
    assert!(matches!(
        verify(&public, &bad, &sig),
        Err(RulesErr::BadSignature)
    ));
    assert!(matches!(
        verify(&public[..31], &raw, &sig),
        Err(RulesErr::BadSignature)
    ));
    assert!(matches!(
        verify(&public, &raw, &sig[..63]),
        Err(RulesErr::BadSignature)
    ));
    // 增量的签名不能冒充快照
    assert!(matches!(
        verify(&public, &raw, &unhex(DELTA_SIG)),
        Err(RulesErr::BadSignature)
    ));
}

#[test]
fn decode_is_strict() {
    let raw = unhex(SNAP);
    let mut bad = raw.clone();
    bad[0] = b'X';
    assert!(decode(&bad).is_err());
    let mut bad = raw.clone();
    let n = bad.len();
    bad[n - 1] ^= 1;
    assert!(matches!(decode(&bad), Err(RulesErr::Checksum)));
    assert!(decode(&raw[..10]).is_err());
    assert!(matches!(
        decode(&vec![0; MAX_BUNDLE + 1]),
        Err(RulesErr::TooLarge)
    ));
    // 宽于下限的前缀、过短 / 过长的 TTL、灰名单级别越界都整包拒绝
    for r in [
        deny(1, "10.0.0.0/7", 4, 3600),
        deny(1, "2001::/15", 4, 3600),
        deny(1, "203.0.113.0/24", 4, 59),
        deny(1, "203.0.113.0/24", 4, MAX_TTL + 1),
        deny(1, "203.0.113.0/24", 3, 3600),
        Rule {
            op: Op::Grey,
            level: 4,
            ..deny(1, "203.0.113.0/24", 4, 3600)
        },
        Rule {
            op: Op::Grey,
            level: 2,
            ..deny(1, "203.0.113.0/24", 2, MAX_GREY_TTL + 1)
        },
    ] {
        assert!(encode(&snapshot(1, vec![r])).is_err(), "{r:?}");
    }
    // 快照里不能有删除，同 id 不能出现两次
    let rm = Rule {
        op: Op::Remove,
        ..deny(1, "0.0.0.0/0", 0, 0)
    };
    assert!(encode(&snapshot(1, vec![rm])).is_err());
    assert!(
        encode(&snapshot(
            1,
            vec![
                deny(1, "203.0.113.0/24", 4, 3600),
                deny(1, "198.51.100.0/24", 4, 3600)
            ]
        ))
        .is_err()
    );
}

#[test]
fn table_snapshot_delta_stale_and_need_snapshot() {
    let t = Table::default();
    let now = Instant::now();
    let a = t
        .apply(&decode(&unhex(SNAP)).unwrap(), now, 1000, breaker_off)
        .unwrap();
    assert_eq!((a.seq, a.rules, a.added, a.removed), (5, 3, 3, 0));
    // 丢弃与灰名单分开存
    assert_eq!(t.current().len(), 2);
    assert_eq!(t.grey().len(), 1);
    assert_eq!(t.current().lookup(ip("203.0.113.9"), now).unwrap().id, 1);
    assert!(t.current().lookup(ip("198.51.100.9"), now).is_none());
    assert_eq!(t.grey().lookup(ip("198.51.100.9"), now).unwrap().level, 2);
    // 映射地址按 IPv4 查
    assert!(t.current().lookup(ip("::ffff:203.0.113.9"), now).is_some());
    let es = t.entries(now);
    assert_eq!(es.len(), 2, "entries 只给丢弃规则");
    assert!(
        es.iter()
            .any(|e| e.id == 1 && e.expires_unix == 1000 + 3600)
    );
    // 过期的不再命中
    assert!(
        t.current()
            .lookup(ip("203.0.113.9"), now + Duration::from_secs(3601))
            .is_none()
    );
    assert!(matches!(
        t.apply(&decode(&unhex(SNAP)).unwrap(), now, 1000, breaker_off),
        Err(RulesErr::Stale)
    ));
    let d = t
        .apply(&decode(&unhex(DELTA)).unwrap(), now, 1000, breaker_off)
        .unwrap();
    assert_eq!((d.seq, d.rules, d.removed), (6, 2, 1));
    assert!(t.current().lookup(ip("203.0.113.9"), now).is_none());
    // 基线对不上的增量要快照
    let mut gap = decode(&unhex(DELTA)).unwrap();
    gap.seq = 9;
    gap.base_seq = 7;
    assert!(matches!(
        t.apply(&gap, now, 1000, breaker_off),
        Err(RulesErr::NeedSnapshot)
    ));
}

#[test]
fn longest_prefix_wins_and_same_prefix_merges() {
    let now = Instant::now();
    let e = |id, p, level| Entry {
        id,
        level,
        prefix: pfx(p),
        reason: 0,
        deadline: now + Duration::from_secs(60),
        expires_unix: 0,
    };
    let s = Set::compile(&[
        e(1, "203.0.0.0/16", 5),
        e(2, "203.0.113.0/24", 4),
        e(3, "203.0.113.0/24", 5),
    ]);
    assert_eq!(s.len(), 2);
    let m = s.lookup(ip("203.0.113.1"), now).unwrap();
    assert_eq!((m.id, m.level), (3, 5));
    assert_eq!(s.lookup(ip("203.0.1.1"), now).unwrap().id, 1);
    assert!(s.lookup(ip("0.0.0.0"), now).is_none());
}

#[test]
fn breaker_rejects_rules_hitting_good_sources() {
    let now = Instant::now();
    let s = Set::compile(&[Entry {
        id: 1,
        level: 4,
        prefix: pfx("203.0.113.0/24"),
        reason: 0,
        deadline: now + Duration::from_secs(60),
        expires_unix: 0,
    }]);
    // 1 / 100 = 1% > 0.5%
    let mut srcs: Vec<IpAddr> = (0..99u8).map(|i| ip(&format!("198.51.100.{i}"))).collect();
    srcs.push(ip("203.0.113.5"));
    let e = auth_breaker(&s, &srcs, now).unwrap_err();
    assert!(matches!(e, RulesErr::Breaker(1, 100, _)), "{e}");
    // 1 / 300 < 0.5%
    let many: Vec<IpAddr> = (0..300u32)
        .map(|i| IpAddr::V4((0xC633_6400 + i).into()))
        .chain([ip("203.0.113.5")])
        .collect();
    auth_breaker(&s, &many, now).unwrap();
    auth_breaker(&s, &[], now).unwrap();
}

fn rules<'a>(bundle: &'a [u8], sig: &'a [u8], public: &'a [u8]) -> PanelRules<'a> {
    PanelRules {
        bundle,
        signature: sig,
        key_id: "",
        public_key: public,
    }
}

#[test]
fn store_pins_key_and_applies_per_panel() {
    let st = Store::default();
    let now = Instant::now();
    let (raw, sig, public) = (unhex(SNAP), unhex(SNAP_SIG), unhex(PUB));
    // 没钉公钥又没带：拒收
    let e = st
        .apply("p", &rules(&raw, &sig, &[]), now, 0, Vec::new)
        .unwrap_err();
    assert!(e.to_string().contains("还没钉住"), "{e}");
    // key_id 对不上
    let mut r = rules(&[], &[], &public);
    r.key_id = "0000000000000000";
    assert!(st.apply("p", &r, now, 0, Vec::new).is_err());
    // 只同步公钥
    let a = st
        .apply("p", &rules(&[], &[], &public), now, 0, Vec::new)
        .unwrap();
    assert_eq!(a.seq, 0);
    assert_eq!(st.tables().len(), 1);
    let a = st
        .apply("p", &rules(&raw, &sig, &[]), now, 0, Vec::new)
        .unwrap();
    assert_eq!(a.seq, 5);
    assert_eq!(st.stats("p"), (5, 2));
    assert_eq!(st.stats("other"), (0, 2));
    // 换钥匙拒收
    let mut other = public.clone();
    other[0] ^= 1;
    let e = st
        .apply("p", &rules(&[], &[], &other), now, 0, Vec::new)
        .unwrap_err();
    assert!(e.to_string().contains("不一致"), "{e}");
    // 签名坏了旧表照旧
    let mut bad = sig.clone();
    bad[0] ^= 1;
    assert!(matches!(
        st.apply("p", &rules(&unhex(DELTA), &bad, &[]), now, 0, Vec::new),
        Err(RulesErr::BadSignature)
    ));
    assert_eq!(st.stats("p"), (5, 2));
    // 断路器：认证来源被命中就整包拒收
    let st2 = Store::default();
    let e = st2
        .apply("p", &rules(&raw, &sig, &public), now, 0, || {
            vec![ip("203.0.113.7")]
        })
        .unwrap_err();
    assert!(matches!(e, RulesErr::Breaker(..)), "{e}");
    assert_eq!(st2.stats("p"), (0, 0));
}

#[test]
fn enforcing_rule_outranks_observe_only_at_same_level() {
    let enf = super::super::rules_table::Match {
        id: 1,
        level: 4,
        reason: 0,
    };
    let obs = super::super::rules_table::Match {
        id: 2,
        level: 4,
        reason: REASON_OBSERVE,
    };
    let high = super::super::rules_table::Match {
        id: 3,
        level: 5,
        reason: REASON_OBSERVE,
    };
    assert!(outranks(&enf, &obs));
    assert!(!outranks(&obs, &enf));
    assert!(outranks(&high, &enf));
    let tabs = vec![std::sync::Arc::new(Table::default())];
    assert!(best_match(&tabs, ip("203.0.113.1"), Instant::now(), false).is_none());
}
