//! 内核层桥接的用例（同 Go `defense_fw_test.go` 的范围）：规则合成、放行名单顺序与截断、
//! 写文件的时机与节流、关闭时的拆表通知、助手状态与快照的读取、快照来源转成 syn_scan 信号。

use std::net::{IpAddr, Ipv4Addr, Ipv6Addr};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use pdnd_fwhelper::{FlaggedSource, OffsetDateTime, Rules};

use super::super::config::{Config, L4, L5, Mode, Net};
use super::super::guard::Guard;
use super::*;

const T0: i64 = 1_800_000_000;

type Clock = Arc<Mutex<OffsetDateTime>>;

fn ts(secs: i64) -> OffsetDateTime {
    OffsetDateTime::from_unix_timestamp(secs).unwrap()
}

fn cfg(kernel_fw: bool, l4: Mode, l5: Mode) -> Config {
    let mut c = Config {
        kernel_fw,
        ..Config::default()
    };
    c.levels[L4] = l4;
    c.levels[L5] = l5;
    c
}

fn guard(c: Config) -> Arc<Guard> {
    let g = Arc::new(Guard::new(Box::new(Instant::now)));
    g.set_config(c);
    g
}

fn bridge(dir: &Path, g: Arc<Guard>, ports: &[u16]) -> (Bridge, Clock) {
    let clock: Clock = Arc::new(Mutex::new(ts(T0)));
    let c = clock.clone();
    let served = Arc::new(Mutex::new(ports.to_vec()));
    let b = Bridge::new(dir, g, served, Box::new(move || *crate::lock(&c)));
    (b, clock)
}

fn set(clock: &Clock, secs: i64) {
    *crate::lock(clock) = ts(secs);
}

fn read_rules(dir: &Path) -> Rules {
    pdnd_fwhelper::parse(&std::fs::read(dir.join("rules.json")).unwrap()).unwrap()
}

#[test]
fn inactive_rules_are_empty() {
    for c in [
        cfg(false, Mode::Enforce, Mode::Enforce),
        cfg(true, Mode::Off, Mode::Off),
        Config {
            master: Mode::Off,
            ..cfg(true, Mode::Enforce, Mode::Enforce)
        },
    ] {
        let (r, t) = build_rules(&c, &[443], &[], &[], Instant::now());
        assert!(!t && !r.enabled);
        assert_eq!(r.version, 1);
        assert!(r.served_ports.is_empty() && r.never_block.is_empty() && r.deny.is_empty());
        assert_eq!(r.scan, Scan::default());
    }
}

#[test]
fn scan_follows_l4() {
    let (r, _) = build_rules(
        &cfg(true, Mode::Monitor, Mode::Off),
        &[8443, 443],
        &[],
        &[],
        Instant::now(),
    );
    assert!(r.enabled && r.scan.enabled && !r.scan.drop);
    assert_eq!(r.served_ports, vec![443, 8443]);
    assert_eq!(r.scan.ttl_sec, 600);
    let (r, _) = build_rules(
        &cfg(true, Mode::Enforce, Mode::Off),
        &[443],
        &[],
        &[],
        Instant::now(),
    );
    assert!(r.scan.enabled && r.scan.drop);
    // 没有服务端口：不开扫描判定
    let (r, _) = build_rules(
        &cfg(true, Mode::Enforce, Mode::Off),
        &[],
        &[],
        &[],
        Instant::now(),
    );
    assert!(r.enabled && !r.scan.enabled);
    // 只开 L5：参与（为 D5b 的 deny），但不判扫描
    let (r, _) = build_rules(
        &cfg(true, Mode::Off, Mode::Enforce),
        &[443],
        &[],
        &[],
        Instant::now(),
    );
    assert!(r.enabled && !r.scan.enabled && !r.scan.drop);
    // 所有规则都能被助手接受
    let data = serde_json::to_vec(&r).unwrap();
    assert!(pdnd_fwhelper::parse(&data).is_ok());
}

#[test]
fn never_block_order_and_dedup() {
    let mut c = cfg(true, Mode::Monitor, Mode::Off);
    c.never_block = vec![
        Net::parse("203.0.113.7").unwrap(),
        Net::parse("10.1.0.0/16").unwrap(),
    ];
    c.infrastructure = vec![Net::parse("198.51.100.0/24").unwrap()];
    c.proxy_protocol_from = vec![Net::parse("::ffff:192.0.2.9/120").unwrap()];
    let good = [
        IpAddr::V6(Ipv6Addr::new(0x2001, 0xdb8, 0, 1, 0, 0, 0, 0)),
        IpAddr::V4(Ipv4Addr::new(203, 0, 113, 7)),
        IpAddr::V4(Ipv4Addr::new(198, 18, 0, 1)),
    ];
    let (r, t) = build_rules(&c, &[443], &good, &[], Instant::now());
    assert!(!t);
    let mut want: Vec<String> = ALWAYS_NEVER.iter().map(|s| (*s).to_string()).collect();
    want.extend(
        [
            "203.0.113.7/32",
            "198.51.100.0/24",
            "192.0.2.0/24",
            "198.18.0.1/32",
            "2001:db8:0:1::/64",
        ]
        .map(String::from),
    );
    // 10.1.0.0/16 与 10.0.0.0/8 掩码不同，照样保留；203.0.113.7 重复只留一条
    want.insert(ALWAYS_NEVER.len() + 1, "10.1.0.0/16".into());
    assert_eq!(r.never_block, want);
    let data = serde_json::to_vec(&r).unwrap();
    assert!(pdnd_fwhelper::parse(&data).is_ok());
}

#[test]
fn never_block_truncation_disables_drop() {
    let c = cfg(true, Mode::Enforce, Mode::Off);
    let good: Vec<IpAddr> = (0..u32::try_from(MAX_NEVER_BLOCK).unwrap())
        .map(|i| IpAddr::V4(Ipv4Addr::from(0x2e00_0000 + i)))
        .collect();
    let (r, t) = build_rules(&c, &[443], &good, &[], Instant::now());
    assert!(t);
    assert_eq!(r.never_block.len(), MAX_NEVER_BLOCK);
    assert!(r.scan.enabled && !r.scan.drop);
}

#[test]
fn flagged_addr_parsing() {
    let v4 = |a, b, c, d| Some(IpAddr::V4(Ipv4Addr::new(a, b, c, d)));
    assert_eq!(parse_flagged_addr(" 198.51.100.4 "), v4(198, 51, 100, 4));
    assert_eq!(
        parse_flagged_addr("::ffff:198.51.100.4"),
        v4(198, 51, 100, 4)
    );
    let net = Some(IpAddr::V6(Ipv6Addr::new(0x2001, 0xdb8, 0, 5, 0, 0, 0, 0)));
    assert_eq!(parse_flagged_addr("2001:db8:0:5::/64"), net);
    assert_eq!(parse_flagged_addr("2001:db8:0:5:1:2:3:4"), net);
    for bad in [
        "",
        "0.0.0.0",
        "::",
        "224.0.0.1",
        "ff02::1",
        "fe80::1%eth0",
        "x",
        "1.2.3.4/32",
    ] {
        assert_eq!(parse_flagged_addr(bad), None, "{bad}");
    }
}

#[test]
fn sync_writes_only_on_change_and_throttles() {
    let dir = tempfile::tempdir().unwrap();
    let g = guard(cfg(true, Mode::Monitor, Mode::Off));
    let (mut b, clock) = bridge(dir.path(), g.clone(), &[443]);
    b.tick();
    let r = read_rules(dir.path());
    assert!(r.enabled && r.scan.enabled);
    assert_eq!(r.seq, u64::try_from(T0).unwrap() + 1);
    // 内容没变不写
    set(&clock, T0 + 60);
    b.tick();
    assert_eq!(read_rules(dir.path()).seq, r.seq);
    // 内容变了但离上次写不到 15 秒：先不写，到点再写
    g.set_config(cfg(true, Mode::Enforce, Mode::Off));
    set(&clock, T0 + 60);
    let last = b.last_write;
    b.last_write = Some(ts(T0 + 50));
    b.tick();
    assert_eq!(read_rules(dir.path()).seq, r.seq);
    set(&clock, T0 + 65);
    b.tick();
    let r2 = read_rules(dir.path());
    assert!(r2.scan.drop);
    assert_eq!(r2.seq, r.seq + 1);
    assert_ne!(last, b.last_write);
}

#[test]
fn disabled_without_file_writes_nothing_then_tears_down() {
    let dir = tempfile::tempdir().unwrap();
    let g = guard(cfg(false, Mode::Enforce, Mode::Enforce));
    let (mut b, clock) = bridge(dir.path(), g.clone(), &[443]);
    b.tick();
    assert!(!dir.path().join("rules.json").exists());
    // 打开再关掉：写一份 enabled=false 让助手拆表
    g.set_config(cfg(true, Mode::Monitor, Mode::Off));
    b.tick();
    assert!(read_rules(dir.path()).enabled);
    g.set_config(cfg(false, Mode::Monitor, Mode::Off));
    set(&clock, T0 + 20);
    b.tick();
    let r = read_rules(dir.path());
    assert!(!r.enabled && r.never_block.is_empty());

    // 重启后：文件里已经是关的，不再重写
    let (mut b2, _) = bridge(dir.path(), g.clone(), &[443]);
    b2.tick();
    assert_eq!(read_rules(dir.path()).seq, r.seq);
    // 文件里是开的（上次进程开着退出）：关闭时要写一份拆表
    g.set_config(cfg(true, Mode::Monitor, Mode::Off));
    set(&clock, T0 + 40);
    b.tick();
    g.set_config(cfg(false, Mode::Monitor, Mode::Off));
    let (mut b3, _) = bridge(dir.path(), g, &[443]);
    b3.tick();
    assert!(!read_rules(dir.path()).enabled);
}

#[test]
fn write_failure_warns_once_and_recovers() {
    let dir = tempfile::tempdir().unwrap();
    let missing = dir.path().join("nope");
    let g = guard(cfg(true, Mode::Monitor, Mode::Off));
    let (mut b, _) = bridge(&missing, g, &[443]);
    b.tick();
    assert_eq!(b.warned.get("write"), Some(&MSG_WRITE));
    assert!(!b.warn_once("write", MSG_WRITE));
    std::fs::create_dir(&missing).unwrap();
    b.tick();
    assert_eq!(b.warned.get("write"), Some(&""));
    assert!(read_rules(&missing).enabled);
}

#[test]
fn helper_status_is_watched() {
    let dir = tempfile::tempdir().unwrap();
    let g = guard(cfg(true, Mode::Monitor, Mode::Off));
    let (mut b, _) = bridge(dir.path(), g, &[443]);
    let st = dir.path().join("status.json");
    std::fs::write(
        &st,
        br#"{"at":"2027-01-15T08:00:00Z","ok":false,"error":"boom","seq":3}"#,
    )
    .unwrap();
    b.tick();
    assert_eq!(b.warned.get("helper"), Some(&MSG_HELPER));
    std::fs::write(&st, br#"{"at":"2027-01-15T08:00:05Z","ok":true,"seq":4}"#).unwrap();
    b.tick();
    assert_eq!(b.warned.get("helper"), Some(&""));
    // 坏文件、过大文件都不改判断
    std::fs::write(&st, b"{").unwrap();
    b.tick();
    assert_eq!(b.warned.get("helper"), Some(&""));
}

fn snapshot(at: i64, flagged: &[(&str, i64)]) -> Vec<u8> {
    let snap = Snapshot {
        at: ts(at),
        flagged: flagged
            .iter()
            .map(|(a, e)| FlaggedSource {
                addr: (*a).to_string(),
                expires_sec: *e,
                timeout_sec: 600,
            })
            .collect(),
        ..Snapshot::default()
    };
    serde_json::to_vec(&snap).unwrap()
}

#[test]
fn scanners_become_syn_scan_signals() {
    let dir = tempfile::tempdir().unwrap();
    let g = guard(cfg(true, Mode::Monitor, Mode::Off));
    let (mut b, clock) = bridge(dir.path(), g.clone(), &[443]);
    let file = dir.path().join("scanners.json");
    let a = IpAddr::V4(Ipv4Addr::new(198, 51, 100, 9));
    let net = IpAddr::V6(Ipv6Addr::new(0x2001, 0xdb8, 0, 7, 0, 0, 0, 0));

    std::fs::write(
        &file,
        snapshot(T0 - 30, &[("198.51.100.9", 500), ("2001:db8:0:7::", 400)]),
    )
    .unwrap();
    b.tick();
    // syn_scan 权重 30：一次就到 L2
    assert_eq!(g.level(a).0, 2);
    assert_eq!(g.level(net).0, 2);
    assert_eq!(b.flagged_total, 2);

    // 快照没更新（at 相同）不重复发
    set(&clock, T0 + 5);
    b.tick();
    assert_eq!(b.flagged_total, 2);

    // 新快照：剩余秒数在减少的不再发；变大（过期后又被标记）再发一次
    std::fs::write(
        &file,
        snapshot(T0 + 30, &[("198.51.100.9", 450), ("2001:db8:0:7::", 590)]),
    )
    .unwrap();
    set(&clock, T0 + 31);
    b.tick();
    assert_eq!(b.flagged_total, 3);
    assert!(g.level(net).1 > g.level(a).1);
}

#[test]
fn stale_or_inactive_snapshot_is_ignored() {
    let dir = tempfile::tempdir().unwrap();
    let g = guard(cfg(true, Mode::Monitor, Mode::Off));
    let (mut b, clock) = bridge(dir.path(), g.clone(), &[443]);
    let file = dir.path().join("scanners.json");
    std::fs::write(&file, snapshot(T0 - 301, &[("198.51.100.9", 500)])).unwrap();
    b.tick();
    assert_eq!(b.warned.get("snapshot"), Some(&MSG_SNAPSHOT));
    assert_eq!(b.flagged_total, 0);
    // 超前一分钟以上同样不信
    std::fs::write(&file, snapshot(T0 + 61, &[("198.51.100.9", 500)])).unwrap();
    b.tick();
    assert_eq!(b.flagged_total, 0);
    // 零值时间、缺 at：跳过
    std::fs::write(&file, br#"{"at":"0001-01-01T00:00:00Z","flagged":[{"addr":"198.51.100.9","expires_sec":1,"timeout_sec":1}]}"#).unwrap();
    b.tick();
    std::fs::write(&file, br#"{"flagged":[]}"#).unwrap();
    b.tick();
    assert_eq!(b.flagged_total, 0);
    // 新鲜快照恢复提示
    std::fs::write(&file, snapshot(T0, &[("198.51.100.9", 500)])).unwrap();
    b.tick();
    assert_eq!(b.warned.get("snapshot"), Some(&""));
    assert_eq!(b.flagged_total, 1);
    // 内核层关了：不读快照，记的来源清空
    g.set_config(cfg(true, Mode::Off, Mode::Off));
    set(&clock, T0 + 20);
    b.tick();
    assert!(b.seen.is_empty());
}

#[test]
fn good_sources_feed_never_block() {
    let dir = tempfile::tempdir().unwrap();
    let g = guard(cfg(true, Mode::Monitor, Mode::Off));
    g.mark_good(IpAddr::V6(Ipv6Addr::new(0x2001, 0xdb8, 0, 9, 1, 2, 3, 4)));
    g.mark_good(IpAddr::V4(Ipv4Addr::new(203, 0, 113, 50)));
    let (mut b, _) = bridge(dir.path(), g, &[443]);
    b.tick();
    let r = read_rules(dir.path());
    let tail = &r.never_block[ALWAYS_NEVER.len()..];
    assert_eq!(tail, ["203.0.113.50/32", "2001:db8:0:9::/64"]);
}

fn entry(p: &str, level: u8, reason: u16, deadline: Instant, exp: i64) -> Entry {
    let (a, b) = p.split_once('/').unwrap();
    Entry {
        id: 1,
        level,
        prefix: crate::defense::rules::Prefix {
            addr: a.parse().unwrap(),
            bits: b.parse().unwrap(),
        },
        reason,
        deadline,
        expires_unix: exp,
    }
}

#[test]
fn deny_takes_enforced_l4_l5_only() {
    use crate::defense::rules::REASON_OBSERVE;
    let now = Instant::now();
    let later = now + Duration::from_secs(600);
    let es = [
        entry("203.0.113.0/24", 4, 0, later, T0 + 600),
        // 前缀写得不规整：输出按掩码后的
        entry("192.0.2.77/24", 4, 7, later, T0 + 500),
        entry("2001:db8::/32", 5, 0, later, T0 + 600),
        entry("198.51.100.0/24", 4, REASON_OBSERVE, later, T0 + 600),
        entry("198.51.101.0/24", 3, 0, later, T0 + 600),
        entry("198.51.102.0/24", 4, 0, now, T0),
    ];
    let d = deny(&cfg(true, Mode::Enforce, Mode::Monitor), &es, now);
    let got: Vec<_> = d
        .iter()
        .map(|x| (x.prefix.as_str(), x.expires_unix))
        .collect();
    assert_eq!(
        got,
        [("192.0.2.0/24", T0 + 500), ("203.0.113.0/24", T0 + 600)]
    );
    let d = deny(&cfg(true, Mode::Enforce, Mode::Enforce), &es, now);
    assert_eq!(d.len(), 3);
    // 总开关只观察：一条都不进内核
    let mut c = cfg(true, Mode::Enforce, Mode::Enforce);
    c.master = Mode::Monitor;
    assert!(deny(&c, &es, now).is_empty());
}

#[test]
fn deny_truncates_keeping_latest_expiry() {
    let now = Instant::now();
    let mut es: Vec<Entry> = (0..MAX_DENY + 2)
        .map(|i| {
            let ip = Ipv4Addr::from(0x0a00_0000_u32 + u32::try_from(i).unwrap());
            let s = u64::try_from(i).unwrap();
            entry(
                &format!("{ip}/32"),
                4,
                0,
                now + Duration::from_secs(100 + s),
                T0 + 100 + i64::try_from(i).unwrap(),
            )
        })
        .collect();
    es.reverse();
    let d = deny(&cfg(true, Mode::Enforce, Mode::Off), &es, now);
    assert_eq!(d.len(), MAX_DENY);
    // 到期最早的两条（10.0.0.0、10.0.0.1）被丢掉
    assert!(
        d.iter()
            .all(|x| x.prefix != "10.0.0.0/32" && x.prefix != "10.0.0.1/32")
    );
    assert!(d.windows(2).all(|w| w[0].prefix <= w[1].prefix));
}

#[test]
fn panel_rules_reach_rules_file() {
    use crate::defense::panel::tests::{rule, signed};
    use crate::defense::rules::Op;
    let dir = tempfile::tempdir().unwrap();
    let g = guard(cfg(true, Mode::Enforce, Mode::Monitor));
    g.apply_panel_rules(
        "p",
        &signed(
            3,
            vec![
                rule(Op::Deny, 1, "192.0.2.0/24", 4, 0),
                rule(Op::Deny, 2, "2001:db8::/32", 5, 0),
                rule(Op::Grey, 3, "198.51.100.0/24", 3, 0),
            ],
            true,
        ),
    )
    .unwrap();
    let (mut b, _) = bridge(dir.path(), g, &[443]);
    b.tick();
    let r = read_rules(dir.path());
    let prefixes: Vec<_> = r.deny.iter().map(|d| d.prefix.as_str()).collect();
    // L5 只观察、灰名单都不进内核
    assert_eq!(prefixes, ["192.0.2.0/24"]);
    // 到期点是应用时的墙钟加 TTL
    assert!(r.deny[0].expires_unix > crate::defense::report::wall_ms() / 1000 + 3000);
}

#[test]
fn state_codes_follow_go_order() {
    let dir = tempfile::tempdir().unwrap();
    let g = guard(cfg(false, Mode::Monitor, Mode::Off));
    let (mut b, _) = bridge(dir.path(), g.clone(), &[443]);
    let st = || *crate::lock(&g.fw_state);
    assert_eq!(st(), "");
    b.tick();
    assert_eq!(st(), "off");
    g.set_config(cfg(true, Mode::Off, Mode::Off));
    b.tick();
    assert_eq!(st(), "idle");
    g.set_config(cfg(true, Mode::Monitor, Mode::Off));
    b.tick();
    assert_eq!(st(), "no_snapshot");
    std::fs::write(dir.path().join("scanners.json"), snapshot(T0, &[])).unwrap();
    b.tick();
    assert_eq!(st(), "ok");
    std::fs::write(
        dir.path().join("status.json"),
        br#"{"at":"2027-01-15T08:00:00Z","ok":false,"error":"boom","seq":3}"#,
    )
    .unwrap();
    b.tick();
    assert_eq!(st(), "helper_error");
}
