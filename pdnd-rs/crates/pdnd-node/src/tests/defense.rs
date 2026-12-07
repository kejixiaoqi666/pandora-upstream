//! 防御层上报与下发（defense_v1，同 Go `node/defense_report_test.go` 的范围）：面板声明才取数与转交；
//! 字段映射；空窗口 5 分钟才报一次；待发队列上限 8 份、挤掉的桶数记进下一份；一份至多 2000 个桶。

use super::*;
use crate::kernel::{DefenseBucket, DefenseStats};
use pdnd_panel::nodev1::{DefenseReport, DefenseRules, DefenseSettings};

fn defense_welcome(r: &mut Rig) {
    r.s.handle_event(Event::Connected(
        Welcome {
            features: vec!["defense_v1".into()],
            ..Welcome::default()
        },
        None,
    ));
}

fn reports(b: &[Body]) -> Vec<DefenseReport> {
    b.iter()
        .filter_map(|b| match b {
            Body::DefenseReport(d) => Some(d.clone()),
            _ => None,
        })
        .collect()
}

fn bucket(source: &str, count: u32) -> DefenseBucket {
    DefenseBucket {
        source: source.into(),
        scenario: 6,
        count,
        first_ms: 1_000,
        last_ms: 2_000,
        inbound: "a".into(),
        level: 3,
        authenticated: false,
        observe_only: true,
        port_pairs: 4,
        port_same: 1,
        port_seq: 2,
        detail: 7,
        distinct_credentials: 0,
        infrastructure: true,
    }
}

fn window(buckets: Vec<DefenseBucket>, dropped: u64) -> DefenseWindow {
    DefenseWindow {
        start_ms: 10,
        end_ms: 20,
        buckets,
        dropped,
        stats: DefenseStats {
            mode: "monitor".into(),
            applied_settings_revision: 5,
            rules_active: 2,
            kernel_fw: "ok".into(),
            ..DefenseStats::default()
        },
    }
}

fn push(r: &Rig, w: DefenseWindow) {
    let mut s = r.k.st();
    s.defense_on = true;
    s.defense_windows.push_back(w);
}

fn settings(rev: u64) -> DefenseSettings {
    DefenseSettings {
        revision: rev,
        mode: "enforce".into(),
        level2: "enforce".into(),
        level3: "monitor".into(),
        level4: "monitor".into(),
        level5: "off".into(),
    }
}

fn rules() -> DefenseRules {
    DefenseRules {
        bundle: vec![1, 2, 3],
        signature: vec![4; 64],
        key_id: "k1".into(),
        public_key: vec![5; 32],
    }
}

#[test]
fn defense_needs_panel_feature() {
    let mut r = Rig::new(None, "s");
    r.welcome();
    push(&r, window(vec![bucket("198.51.100.1", 3)], 0));
    r.link.take();
    r.s.report();
    assert!(
        reports(&r.link.take()).is_empty(),
        "面板没声明 defense_v1 不发"
    );
    assert!(
        r.k.st().defense_drains.is_empty(),
        "也不取数（窗口留给声明了的面板）"
    );
    r.s.handle_event(Event::DefenseSettings(settings(1)));
    r.s.handle_event(Event::DefenseRules(rules()));
    assert!(r.k.st().defense_settings.is_empty() && r.k.st().defense_rules.is_empty());

    defense_welcome(&mut r);
    r.s.handle_event(Event::DefenseSettings(settings(2)));
    r.s.handle_event(Event::DefenseRules(rules()));
    {
        let s = r.k.st();
        assert_eq!(s.defense_settings.len(), 1);
        let (who, got) = &s.defense_settings[0];
        assert_eq!(who, "s", "consumer 是本服务器 id");
        assert_eq!(
            (
                got.revision,
                got.mode.as_str(),
                got.level2.as_str(),
                got.level5.as_str()
            ),
            (2, "enforce", "enforce", "off")
        );
        let (who, got) = &s.defense_rules[0];
        assert_eq!(who, "s");
        assert_eq!(
            (
                got.bundle.as_slice(),
                got.key_id.as_str(),
                got.signature.len(),
                got.public_key.len()
            ),
            (&[1u8, 2, 3][..], "k1", 64, 32)
        );
    }
    // 断线后的协商作废
    r.s.handle_event(Event::Disconnected("x".into()));
    r.s.handle_event(Event::DefenseSettings(settings(3)));
    assert_eq!(r.k.st().defense_settings.len(), 1);
}

#[test]
fn defense_rejected_settings_and_rules_are_only_logged() {
    let mut r = Rig::new(None, "s");
    defense_welcome(&mut r);
    {
        let mut s = r.k.st();
        s.defense_on = true;
        s.defense_fail = true;
    }
    r.s.handle_event(Event::DefenseSettings(settings(1)));
    r.s.handle_event(Event::DefenseRules(rules()));
    // 不断流、不重试、不发任何东西
    assert!(r.s.connected);
    assert!(reports(&r.link.take()).is_empty());
}

#[test]
fn defense_report_maps_fields_and_idles_five_minutes() {
    let mut r = Rig::new(None, "s");
    defense_welcome(&mut r);
    push(&r, window(vec![bucket("198.51.100.1", 3)], 1));
    r.link.take();
    r.s.report();
    let got = reports(&r.link.take());
    assert_eq!(got.len(), 1);
    let rep = &got[0];
    assert_eq!(rep.boot_id.len(), 16, "8 字节随机数的十六进制");
    assert_eq!(rep.batch_seq, 1);
    assert_eq!((rep.window_start_unix_ms, rep.window_end_unix_ms), (10, 20));
    assert_eq!(rep.dropped_buckets, 1);
    let b = &rep.buckets[0];
    assert_eq!(
        (
            b.source.as_str(),
            b.scenario,
            b.count,
            b.inbound.as_str(),
            b.level,
            b.detail
        ),
        ("198.51.100.1", 6, 3, "a", 3, 7)
    );
    assert_eq!((b.first_unix_ms, b.last_unix_ms), (1_000, 2_000));
    assert!(b.observe_only && b.infrastructure && !b.authenticated);
    assert_eq!((b.port_pairs, b.port_same, b.port_seq), (4, 1, 2));
    let st = rep.stats.as_ref().unwrap();
    assert_eq!(
        (
            st.mode.as_str(),
            st.applied_settings_revision,
            st.rules_active,
            st.kernel_fw.as_str()
        ),
        ("monitor", 5, 2, "ok")
    );
    assert_eq!(r.k.st().defense_drains, ["s"]);

    // 空窗口：5 分钟内不报，到点报一份只带统计的
    r.s.report();
    assert!(reports(&r.link.take()).is_empty());
    r.advance(Duration::from_secs(299));
    r.s.report();
    assert!(reports(&r.link.take()).is_empty());
    r.advance(Duration::from_secs(1));
    r.s.report();
    let got = reports(&r.link.take());
    assert_eq!(got.len(), 1);
    assert!(got[0].buckets.is_empty() && got[0].stats.is_some());
    assert_eq!(got[0].batch_seq, 2, "同一 boot_id 下序号递增");
    assert_eq!(got[0].boot_id, rep.boot_id);
}

#[test]
fn defense_queue_caps_and_carries_drops() {
    let mut r = Rig::new(None, "s");
    defense_welcome(&mut r);
    // 发不出去（模拟流断了但协商还在）：最多攒 8 份，挤掉的桶数记进下一份
    r.s.connected = false;
    for i in 0..10u32 {
        push(
            &r,
            window(
                vec![bucket("198.51.100.1", i + 1), bucket("198.51.100.2", 1)],
                0,
            ),
        );
        r.s.report();
    }
    assert_eq!(r.s.defense.pending.len(), 8);
    r.link.take();
    r.s.connected = true;
    push(&r, window(vec![bucket("198.51.100.3", 1)], 1));
    r.s.report();
    let got = reports(&r.link.take());
    // 先入队再发：第 11 份入队时又挤掉一份，补发的是 4..=11
    let seqs: Vec<u64> = got.iter().map(|d| d.batch_seq).collect();
    assert_eq!(seqs, (4..=11).collect::<Vec<_>>(), "最旧的三份被挤掉");
    let drops: Vec<u64> = got.iter().map(|d| d.dropped_buckets).collect();
    // 第 9、10、11 份入队时各挤掉一份（2 个桶），记进紧接着的下一份；第 11 份另带本窗口的 1
    assert_eq!(drops, [0, 0, 0, 0, 0, 0, 2, 2 + 1]);
    assert!(r.s.defense.pending.is_empty());
    // 第 11 份挤掉的那 2 个桶记进下一份
    push(&r, window(vec![bucket("198.51.100.4", 1)], 0));
    r.s.report();
    assert_eq!(reports(&r.link.take())[0].dropped_buckets, 2);
}

#[test]
fn defense_report_truncates_to_2000_buckets() {
    let mut r = Rig::new(None, "s");
    defense_welcome(&mut r);
    let many: Vec<DefenseBucket> = (0..2003u32)
        .map(|i| bucket(&format!("10.0.{}.{}", i / 256, i % 256), 2003 - i))
        .collect();
    push(&r, window(many, 3));
    r.link.take();
    r.s.report();
    let got = reports(&r.link.take());
    assert_eq!(got[0].buckets.len(), 2000);
    assert_eq!(got[0].dropped_buckets, 3 + 3);
    // 内核已按计数从大到小排好，截掉的是计数最小的
    assert_eq!(got[0].buckets.last().unwrap().count, 4);
}

#[test]
fn defense_absent_kernel_sends_nothing() {
    let mut r = Rig::new(None, "s");
    defense_welcome(&mut r);
    r.link.take();
    r.s.report();
    r.advance(Duration::from_secs(600));
    r.s.report();
    assert!(
        reports(&r.link.take()).is_empty(),
        "内核没有防御层就什么都不报"
    );
}
