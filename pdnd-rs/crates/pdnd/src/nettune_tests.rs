//! nettune 与 net-tune 子命令的单测（对应 Go `nettune_test.go`、`net_tune_cmd_test.go`）：只在临时目录里造假的 /proc、/sys。

use std::fs;
use std::path::Path;

use crate::net_tune_cmd::{net_restore, net_tune};
use crate::nettune::*;

fn put(root: &Path, rel: &str, v: &str) {
    let p = root.join(rel);
    fs::create_dir_all(p.parent().unwrap()).unwrap();
    fs::write(p, format!("{v}\n")).unwrap();
}

/// 在临时目录里造一份 /proc、/sys 的最小树。
fn fake_host(cc: &str, mem_kb: i64) -> tempfile::TempDir {
    let d = tempfile::tempdir().unwrap();
    let root = d.path();
    let s = "proc/sys/net/";
    for (k, v) in [
        ("ipv4/tcp_congestion_control", cc),
        ("ipv4/tcp_available_congestion_control", "reno cubic bbr"),
        ("core/default_qdisc", "pfifo_fast"),
        ("core/rmem_max", "212992"),
        ("core/wmem_max", "212992"),
        ("core/rmem_default", "212992"),
        ("core/wmem_default", "212992"),
        ("core/somaxconn", "4096"),
        ("core/netdev_max_backlog", "1000"),
        ("ipv4/tcp_rmem", "4096 131072 6291456"),
        ("ipv4/tcp_wmem", "4096 16384 4194304"),
        ("ipv4/tcp_fastopen", "1"),
        ("ipv4/tcp_mtu_probing", "0"),
    ] {
        put(root, &format!("{s}{k}"), v);
    }
    for k in [
        "tcp_max_syn_backlog",
        "tcp_tw_reuse",
        "tcp_fin_timeout",
        "tcp_keepalive_time",
        "tcp_keepalive_intvl",
        "tcp_keepalive_probes",
        "tcp_slow_start_after_idle",
    ] {
        put(root, &format!("{s}ipv4/{k}"), "1");
    }
    put(
        root,
        "proc/meminfo",
        &format!("MemTotal:       {mem_kb} kB"),
    );
    put(
        root,
        "proc/net/route",
        "Iface\tDestination\tGateway\nens5\t00000000\t0100A8C0",
    );
    put(root, "sys/class/net/ens5/mtu", "9001");
    d
}

const MEM8G: i64 = 8 * 1024 * 1024;

fn plan_value(p: &Plan, key: &str) -> String {
    p.settings
        .iter()
        .find(|s| s.key == key)
        .map(|s| s.value.clone())
        .unwrap_or_default()
}

#[test]
fn read_snapshot() {
    let d = fake_host("cubic", MEM8G);
    let s = read(d.path());
    assert_eq!(
        (
            s.cc.as_str(),
            s.rmem_max,
            s.mem_mb,
            s.default_iface.as_str(),
            s.default_iface_mtu
        ),
        ("cubic", 212_992, 8192, "ens5", 9001)
    );
    assert!(!s.partial, "字段都在，不该是 partial：{s:?}");
}

#[test]
fn read_missing_is_partial() {
    let d = tempfile::tempdir().unwrap();
    let s = read(d.path());
    assert!(s.partial);
    assert!(build_plan(&s, false).skip, "读不到参数不该出调优方案");
}

#[test]
fn plan_skips_when_bbr_on() {
    let d = fake_host("bbr", MEM8G);
    let s = read(d.path());
    let p = build_plan(&s, false);
    assert!(p.skip && p.settings.is_empty());
    let p = build_plan(&s, true);
    assert!(!p.skip && !p.settings.is_empty(), "force 应强制出方案");
}

#[test]
fn plan_skips_without_bbr_module() {
    let d = fake_host("cubic", MEM8G);
    let mut s = read(d.path());
    s.available_cc = "reno cubic".into();
    assert!(build_plan(&s, false).skip);
}

#[test]
fn plan_buffer_by_memory() {
    for (mem_mb, want) in [
        (8192, "4096 131072 67108864"),
        (2048, "4096 131072 16777216"),
        // 512MB 档的上限 4MB 小于机器现有的 6MB，只调大不调小，保持原值
        (512, "4096 131072 6291456"),
    ] {
        let d = fake_host("cubic", mem_mb * 1024);
        assert_eq!(
            plan_value(&build_plan(&read(d.path()), false), "net.ipv4.tcp_rmem"),
            want,
            "{mem_mb}MB"
        );
    }
}

#[test]
fn plan_only_network_keys() {
    let d = fake_host("cubic", MEM8G);
    for st in build_plan(&read(d.path()), false).settings {
        assert!(
            st.key.starts_with("net."),
            "方案只能含网络键，出现 {}",
            st.key
        );
    }
}

/// 只调大不调小：机器上已有更大的值原样保留；队列只替换老式 FIFO，已经是 fq 的不写。
#[test]
fn plan_only_raises() {
    let d = fake_host("reno", MEM8G);
    for (k, v) in [
        ("proc/sys/net/core/somaxconn", "131072"),
        ("proc/sys/net/core/wmem_max", "134217728"),
        ("proc/sys/net/core/default_qdisc", "fq"),
        ("proc/sys/net/ipv4/tcp_mtu_probing", "1"),
    ] {
        put(d.path(), k, v);
    }
    let p = build_plan(&read(d.path()), false);
    assert_eq!(plan_value(&p, "net.core.somaxconn"), "131072");
    assert_eq!(plan_value(&p, "net.core.wmem_max"), "134217728");
    assert_eq!(plan_value(&p, "net.core.default_qdisc"), "");
    assert_eq!(plan_value(&p, "net.ipv4.tcp_mtu_probing"), "");
}

#[test]
fn plan_skips_other_congestion_control() {
    for cc in ["bbr2", "hybla", "westwood"] {
        let d = fake_host(cc, MEM8G);
        assert!(build_plan(&read(d.path()), false).skip, "{cc} 不该动");
    }
}

#[test]
fn apply_then_restore() {
    let d = fake_host("cubic", MEM8G);
    let root = d.path();
    let plan = build_plan(&read(root), false);
    let res = apply(root, &plan).unwrap();
    assert_eq!(res.applied.len(), plan.settings.len());
    assert!(res.skipped.is_empty());
    let after = read(root);
    assert_eq!(
        (
            after.cc.as_str(),
            after.qdisc.as_str(),
            after.rmem_max,
            after.mtu_probing
        ),
        ("bbr", "fq", 67_108_864, 1)
    );
    let conf = fs::read_to_string(root.join(CONF_FILE)).unwrap();
    assert!(
        conf.contains("net.ipv4.tcp_congestion_control = bbr"),
        "{conf}"
    );
    assert!(root.join(MODULES_FILE).exists(), "bbr 模块自启文件没写");
    // 再次应用（force）不覆盖第一次的备份
    apply(root, &build_plan(&read(root), true)).unwrap();
    restore(root).unwrap();
    let back = read(root);
    assert_eq!(
        (
            back.cc.as_str(),
            back.qdisc.as_str(),
            back.rmem_max,
            back.mtu_probing
        ),
        ("cubic", "pfifo_fast", 212_992, 0)
    );
    for p in [CONF_FILE, MODULES_FILE, BACKUP_FILE] {
        assert!(!root.join(p).exists(), "还原后 {p} 应已删除");
    }
}

#[test]
fn apply_unsupported_key_skipped() {
    let d = fake_host("cubic", MEM8G);
    let plan = Plan {
        settings: vec![
            Setting {
                key: "net.core.somaxconn".into(),
                value: "8192".into(),
            },
            Setting {
                key: "net.ipv4.no_such_dir.key".into(),
                value: "1".into(),
            },
        ],
        ..Plan::default()
    };
    let res = apply(d.path(), &plan).unwrap();
    assert_eq!(res.applied.len(), 1);
    assert_eq!(res.skipped, vec!["net.ipv4.no_such_dir.key".to_owned()]);
    let conf = fs::read_to_string(d.path().join(CONF_FILE)).unwrap();
    assert!(!conf.contains("no_such_dir"));
}

#[test]
fn restore_without_backup() {
    let d = tempfile::tempdir().unwrap();
    assert!(restore(d.path()).is_err());
}

#[test]
fn cmd_check_does_not_change() {
    let d = fake_host("cubic", MEM8G);
    let mut out = Vec::new();
    net_tune(true, false, false, &mut out, d.path(), None).unwrap();
    let text = String::from_utf8(out).unwrap();
    assert!(text.contains("将调整"), "{text}");
    let cc = fs::read_to_string(d.path().join("proc/sys/net/ipv4/tcp_congestion_control")).unwrap();
    assert_eq!(cc.trim(), "cubic");
    assert!(!d.path().join(BACKUP_FILE).exists());
}

#[test]
fn cmd_skips_when_bbr_on() {
    let d = fake_host("bbr", MEM8G);
    let mut out = Vec::new();
    net_tune(false, false, true, &mut out, d.path(), None).unwrap();
    assert!(String::from_utf8(out).unwrap().contains("跳过"));
}

#[test]
fn cmd_needs_root_to_apply() {
    let d = fake_host("cubic", MEM8G);
    let called = std::cell::Cell::new(false);
    let run = |_: &str, _: &[&str]| {
        called.set(true);
        Ok(())
    };
    assert!(net_tune(false, false, false, &mut Vec::new(), d.path(), Some(&run)).is_err());
    assert!(!called.get(), "非 root 不该 modprobe");
    assert!(net_restore(false, &mut Vec::new(), d.path()).is_err());
}

#[test]
fn cmd_apply_and_restore_as_root() {
    let d = fake_host("cubic", MEM8G);
    let calls = std::cell::RefCell::new(Vec::new());
    let run = |n: &str, a: &[&str]| {
        calls.borrow_mut().push(format!("{n} {}", a.join(" ")));
        Ok(())
    };
    let mut out = Vec::new();
    net_tune(false, false, true, &mut out, d.path(), Some(&run)).unwrap();
    assert_eq!(*calls.borrow(), vec!["modprobe tcp_bbr".to_owned()]);
    assert!(String::from_utf8(out).unwrap().contains("现在 cc=bbr"));
    let mut out = Vec::new();
    net_restore(true, &mut out, d.path()).unwrap();
    assert!(
        String::from_utf8(out)
            .unwrap()
            .starts_with("net-restore: 已还原 ")
    );
    assert_eq!(read(d.path()).cc, "cubic");
}
