//! 面板开关、规则丢弃、灰名单与上报统计（对照 Go `defense_rules_test.go`、`defense_grey_test.go`、`defense_panel_test.go`）。

use std::net::IpAddr;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use ring::signature::{Ed25519KeyPair, KeyPair};

use super::*;
use crate::defense::config::Net;
use crate::defense::rules::{Bundle, Kind, Op, Prefix, Rule, encode};
use crate::defense::rules_table::{SIGN_DOMAIN, key_id};
use crate::defense::signal::Scenario;

type Now = Arc<Mutex<Instant>>;

fn guard() -> (Arc<Guard>, Now) {
    let t: Now = Arc::new(Mutex::new(Instant::now()));
    let c = t.clone();
    let g = Arc::new(Guard::new(Box::new(move || *crate::lock(&c))));
    g.set_config(Config::default());
    (g, t)
}

fn ip(s: &str) -> IpAddr {
    s.parse().unwrap()
}

fn ld(c: &AtomicU64) -> u64 {
    c.load(Ordering::Relaxed)
}

fn settings(rev: u64, mode: &str, l: [&str; 4]) -> PanelDefenseSettings {
    PanelDefenseSettings {
        revision: rev,
        mode: mode.into(),
        level2: l[0].into(),
        level3: l[1].into(),
        level4: l[2].into(),
        level5: l[3].into(),
    }
}

pub(crate) fn rule(op: Op, id: u64, p: &str, level: u8, reason: u16) -> Rule {
    let (a, b) = p.split_once('/').unwrap();
    Rule {
        op,
        level,
        prefix: Prefix {
            addr: ip(a),
            bits: b.parse().unwrap(),
        },
        ttl: Duration::from_secs(3600),
        id,
        reason,
    }
}

/// 用测试钥匙签一份快照（同金样本的种子 01..20）。
pub(crate) fn signed(seq: u64, rules: Vec<Rule>, with_key: bool) -> PanelDefenseRules {
    let seed: Vec<u8> = (1..=32).collect();
    let kp = Ed25519KeyPair::from_seed_unchecked(&seed).unwrap();
    let raw = encode(&Bundle {
        kind: Kind::Snapshot,
        seq,
        base_seq: 0,
        issued: 1_793_000_000,
        rules,
    })
    .unwrap();
    let public = kp.public_key().as_ref().to_vec();
    PanelDefenseRules {
        signature: kp.sign(&[SIGN_DOMAIN, &raw[..]].concat()).as_ref().to_vec(),
        bundle: raw,
        key_id: key_id(&public),
        public_key: if with_key { public } else { Vec::new() },
    }
}

fn standard() -> PanelDefenseRules {
    signed(
        5,
        vec![
            rule(Op::Deny, 1, "203.0.113.0/24", 4, 7),
            rule(Op::Deny, 2, "2001:db8::/32", 5, REASON_OBSERVE),
            rule(Op::Grey, 3, "198.51.100.0/24", 2, 0),
            rule(Op::Grey, 4, "192.0.2.0/24", 3, REASON_OBSERVE),
        ],
        true,
    )
}

#[test]
fn never_blocked_fixed_ranges_and_config() {
    let mut cfg = Config::default();
    for a in [
        "127.0.0.1",
        "10.1.2.3",
        "192.168.1.1",
        "169.254.1.1",
        "0.0.0.0",
        "224.0.0.1",
        "::1",
        "fd00::1",
        "fe80::1",
        "::",
        "ff02::1",
        "::ffff:10.0.0.1",
    ] {
        assert!(never_blocked(ip(a), &cfg), "{a}");
    }
    assert!(!never_blocked(ip("203.0.113.9"), &cfg));
    cfg.never_block = vec![Net::parse("203.0.113.0/24").unwrap()];
    assert!(never_blocked(ip("203.0.113.9"), &cfg));
    cfg.never_block.clear();
    cfg.infrastructure = vec![Net::parse("198.51.100.0/24").unwrap()];
    assert!(never_blocked(ip("198.51.100.1"), &cfg));
}

#[test]
fn deny_follows_level_switch_observe_flag_and_good_sources() {
    let (g, _) = guard();
    // 没有规则：什么都不丢
    assert!(!g.deny_by_rules(ip("203.0.113.9")));
    g.apply_panel_rules("p", &standard()).unwrap();
    // 缺省 L4 只观察：记 would_rule_drop，不丢
    assert!(!g.deny_by_rules(ip("203.0.113.9")));
    assert_eq!(ld(&g.counters.would_rule_drop), 1);
    assert_eq!(ld(&g.counters.rule_drops), 0);
    // 面板把 L4/L5 开成执行
    g.apply_panel_defense(
        "p",
        &settings(3, "enforce", ["enforce", "monitor", "enforce", "enforce"]),
    )
    .unwrap();
    assert!(g.deny_by_rules(ip("203.0.113.9")));
    assert!(g.deny_by_rules(ip("::ffff:203.0.113.10")));
    assert_eq!(ld(&g.counters.rule_drops), 2);
    // 只观察的规则就算该级执行也只记 would
    assert!(!g.deny_by_rules(ip("2001:db8::1")));
    assert_eq!(ld(&g.counters.would_rule_drop), 2);
    // 不在规则里的放过
    assert!(!g.deny_by_rules(ip("203.0.114.1")));
    // 认证成功过的不丢
    g.mark_good(ip("203.0.113.20"));
    assert!(!g.deny_by_rules(ip("203.0.113.20")));
    // 面板关掉 L4：不丢也不记
    let before = ld(&g.counters.would_rule_drop);
    g.apply_panel_defense(
        "p",
        &settings(4, "enforce", ["enforce", "monitor", "off", "enforce"]),
    )
    .unwrap();
    assert!(!g.deny_by_rules(ip("203.0.113.9")));
    assert_eq!(ld(&g.counters.would_rule_drop), before);
}

#[test]
fn greylist_seeds_floor_once_and_observe_only_counts() {
    let (g, _) = guard();
    g.apply_panel_rules("p", &standard()).unwrap();
    let a = ip("198.51.100.7");
    assert_eq!(g.level(a).0, 0);
    assert!(!g.deny_by_rules(a));
    assert_eq!(ld(&g.counters.grey_applied), 1);
    assert_eq!(g.level(a).0, 2);
    // 只抬不累加
    assert!(!g.deny_by_rules(a));
    assert_eq!(ld(&g.counters.grey_applied), 1);
    // 只观察的灰名单只计数
    assert!(!g.deny_by_rules(ip("192.0.2.5")));
    assert_eq!(ld(&g.counters.would_grey), 1);
    assert_eq!(g.level(ip("192.0.2.5")).0, 0);
    // 认证成功过的不抬
    let b = ip("198.51.100.8");
    g.mark_good(b);
    assert!(!g.deny_by_rules(b));
    assert_eq!(ld(&g.counters.grey_applied), 1);
    // 总开关关了不抬
    g.apply_panel_defense("p", &settings(9, "off", ["off", "off", "off", "off"]))
        .unwrap();
    assert!(!g.deny_by_rules(ip("198.51.100.9")));
    assert_eq!(ld(&g.counters.grey_applied), 1);
}

#[test]
fn panel_settings_merge_revision_and_reject_bad_values() {
    let (g, _) = guard();
    let e = g
        .apply_panel_defense(
            "p",
            &settings(1, "loud", ["enforce", "monitor", "monitor", "monitor"]),
        )
        .unwrap_err();
    assert!(e.contains("panel defense"), "{e}");
    let e = g
        .apply_panel_defense(
            "p",
            &settings(1, "enforce", ["enforce", "x", "monitor", "monitor"]),
        )
        .unwrap_err();
    assert!(e.contains("level L3"), "{e}");
    assert_eq!(g.panel_revision("p"), 0);
    g.apply_panel_defense(
        "p",
        &settings(5, "enforce", ["enforce", "enforce", "enforce", "off"]),
    )
    .unwrap();
    g.apply_panel_defense(
        "q",
        &settings(1, "monitor", ["enforce", "monitor", "enforce", "enforce"]),
    )
    .unwrap();
    // 各面板取最小：总开关 monitor，L2 monitor（被总开关压），L3 monitor，L4 monitor，L5 off
    let c = g.config();
    assert_eq!(c.master, Mode::Monitor);
    assert_eq!(
        c.effective_levels(),
        "L2=monitor,L3=monitor,L4=monitor,L5=off"
    );
    // 旧修订号忽略
    g.apply_panel_defense("p", &settings(4, "off", ["off", "off", "off", "off"]))
        .unwrap();
    assert_eq!(g.panel_revision("p"), 5);
    assert_eq!(g.config().master, Mode::Monitor);
}

#[test]
fn rules_rejections_and_breaker_are_counted() {
    let (g, _) = guard();
    // 没钉公钥又没带
    assert!(matches!(
        g.apply_panel_rules("p", &signed(1, vec![], false)),
        Err(RulesError::Rejected(_))
    ));
    assert_eq!(ld(&g.counters.rules_rejected), 1);
    let r = g.apply_panel_rules("p", &standard()).unwrap();
    assert_eq!((r.seq, r.rules, r.added), (5, 4, 4));
    // 同 seq 不比当前新：不算拒收
    assert!(matches!(
        g.apply_panel_rules("p", &standard()),
        Err(RulesError::Stale)
    ));
    assert_eq!(ld(&g.counters.rules_rejected), 1);
    // 断路器：认证成功过的来源被规则命中
    g.mark_good(ip("203.0.113.50"));
    let bad = signed(6, vec![rule(Op::Deny, 9, "203.0.113.0/24", 5, 0)], false);
    assert!(matches!(
        g.apply_panel_rules("p", &bad),
        Err(RulesError::Rejected(_))
    ));
    assert_eq!(ld(&g.counters.rules_rejected), 2);
    assert_eq!(ld(&g.counters.breaker_trips), 1);
}

#[test]
fn drain_fills_stats() {
    let (g, _) = guard();
    g.apply_panel_defense(
        "p",
        &settings(7, "enforce", ["enforce", "monitor", "enforce", "monitor"]),
    )
    .unwrap();
    g.apply_panel_rules("p", &standard()).unwrap();
    assert!(g.deny_by_rules(ip("203.0.113.9")));
    // 第一次取数只登记（同 Go），从此刻开始记
    assert!(g.drain("p").buckets.is_empty());
    g.signal(
        "198.51.100.77:443".parse().unwrap(),
        false,
        Scenario::ScannerFp,
        "in-a",
    );
    let w = g.drain("p");
    let s = &w.stats;
    assert_eq!(s.mode, "enforce");
    assert_eq!(
        s.effective_levels,
        "L2=enforce,L3=monitor,L4=enforce,L5=monitor"
    );
    assert_eq!(s.applied_settings_revision, 7);
    // rules_active 只数丢弃表（灰名单另算），同 Go
    assert_eq!((s.applied_rules_seq, s.rules_active), (5, 2));
    assert_eq!(s.rule_drops, 1);
    assert_eq!(s.kernel_fw, "", "桥接没跑过时为空（同 Go）");
    assert!(!s.tripped);
    assert_eq!(w.buckets.len(), 1);
    assert_eq!(w.buckets[0].scenario, Scenario::ScannerFp as u8);
    assert_eq!(w.buckets[0].inbound, "in-a");
    // 别的面板只看到自己的修订号与规则版本
    let o = g.drain("q").stats;
    assert_eq!(o.applied_settings_revision, 0);
    assert_eq!(o.applied_rules_seq, 0);
}

#[test]
fn report_buckets_detail_infra_udp_and_ports() {
    let (g, _) = guard();
    g.set_config(
        crate::defense::config::parse(br#"{"infrastructure":["203.0.113.0/28"]}"#).unwrap(),
    );
    let _ = g.drain("p");
    let p = |s: &str| -> std::net::SocketAddr { s.parse().unwrap() };
    let rej = |d: u8| crate::defense::Extra {
        detail: d,
        cred: None,
    };
    // REALITY 拒绝按细分原因分桶
    g.signal_ex(
        p("198.51.100.1:40000"),
        false,
        Scenario::RealityReject,
        "r",
        rej(4),
    );
    g.signal_ex(
        p("198.51.100.1:40001"),
        false,
        Scenario::RealityReject,
        "r",
        rej(4),
    );
    g.signal_ex(
        p("198.51.100.1:40001"),
        false,
        Scenario::RealityReject,
        "r",
        rej(7),
    );
    // 基础设施来源折成网段一桶，不进来源表
    g.signal(p("203.0.113.5:1000"), false, Scenario::AuthFail, "r");
    g.signal(p("203.0.113.9:1000"), false, Scenario::AuthFail, "r");
    // UDP 只观察
    g.signal(
        p("[2001:db8:1:2::9]:5000"),
        true,
        Scenario::ProtocolGarbage,
        "h",
    );
    let w = g.drain("p");
    let find = |src: &str, sc: Scenario, d: u8| {
        w.buckets
            .iter()
            .find(|b| b.source == src && b.scenario == sc as u8 && b.detail == d)
            .unwrap_or_else(|| panic!("缺桶 {src} {sc:?} {d}: {:?}", w.buckets))
    };
    let b = find("198.51.100.1", Scenario::RealityReject, 4);
    assert_eq!(b.count, 2);
    // 源端口相邻只大 1：记一对递增
    assert_eq!((b.port_pairs, b.port_seq, b.port_same), (1, 1, 0));
    assert!(!b.infrastructure);
    assert_eq!(find("198.51.100.1", Scenario::RealityReject, 7).count, 1);
    let infra = find("203.0.113.0", Scenario::AuthFail, 0);
    assert!(infra.infrastructure);
    assert_eq!(infra.count, 2);
    assert_eq!(infra.level, 0);
    let udp = find("2001:db8:1:2::", Scenario::ProtocolGarbage, 0);
    assert!(udp.observe_only);
    // 按计数从大到小
    assert!(w.buckets.windows(2).all(|x| x[0].count >= x[1].count));
    // 基础设施与 UDP 都没进来源表
    assert_eq!(w.stats.tracked_sources, 1);
    assert_eq!(w.stats.udp_observed, 1);
}
