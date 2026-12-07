//! 审计命中上报：面板声明 audit_v1 才收；按 (节点, 账号, 编号) 合并；一份在途等回执，2 分钟或新流重发；
//! 删节点前收最后一轮；待报与每份的条目上限。

use super::*;
use pdnd_panel::nodev1::AuditReport;

fn audit_welcome(r: &mut Rig) {
    r.s.handle_event(Event::Connected(
        Welcome {
            features: vec!["audit_v1".into()],
            ..Welcome::default()
        },
        None,
    ));
}

fn hit(uid: i64, audit_id: i64, hits: u64) -> AuditHit {
    AuditHit {
        uid,
        audit_id,
        hits,
    }
}

/// 让假内核的入站 tag 攒下这些命中（下次 take_audit_hits 取走）。
fn put(r: &Rig, tag: &str, hits: &[AuditHit]) {
    r.k.st()
        .audit
        .entry(tag.into())
        .or_default()
        .extend_from_slice(hits);
}

/// 发出的审计上报。
fn audits(b: &[Body]) -> Vec<AuditReport> {
    b.iter()
        .filter_map(|b| match b {
            Body::AuditReport(a) => Some(a.clone()),
            _ => None,
        })
        .collect()
}

/// 一份上报的内容：(节点, 账号, 编号, 次数)。
fn rows(a: &AuditReport) -> Vec<(&str, i64, i64, u64)> {
    a.hits
        .iter()
        .map(|h| (h.node_id.as_str(), h.uid, h.audit_id, h.hits))
        .collect()
}

#[test]
fn audit_needs_panel_feature() {
    let mut r = Rig::new(None, "s");
    r.welcome();
    r.config(vec![nc("a", 443)]);
    put(&r, "a", &[hit(7, 3, 2)]);
    r.link.take();
    r.s.report();
    assert!(
        audits(&r.link.take()).is_empty(),
        "面板没声明 audit_v1 不发"
    );
    assert!(r.s.audit.pending.is_empty());
    assert!(r.k.st().audit.is_empty(), "取出即丢，不在内核里越积越多");

    audit_welcome(&mut r);
    put(&r, "a", &[hit(7, 3, 1)]);
    r.link.take();
    r.s.report();
    let got = audits(&r.link.take());
    assert_eq!(got.len(), 1);
    assert_eq!(rows(&got[0]), [("a", 7, 3, 1)]);

    // 换到不收审计的面板：待报与在途一起丢
    put(&r, "a", &[hit(8, 3, 1)]);
    r.s.collect_node_audit("a");
    r.welcome();
    assert!(r.s.audit.pending.is_empty() && r.s.audit.inflight.is_none());
}

#[test]
fn audit_merges_waits_for_ack_and_resends() {
    let mut r = Rig::new(None, "s");
    audit_welcome(&mut r);
    r.config(vec![nc("b", 444), nc("a", 443)]);
    put(&r, "a", &[hit(7, 3, 2), hit(5, 3, 1)]);
    put(&r, "b", &[hit(1, 9, 1)]);
    // 先收一轮，下个节拍再收到的同一组合合并
    r.s.collect_node_audit("a");
    put(&r, "a", &[hit(7, 3, 4)]);
    r.link.take();
    r.s.report();
    let first = audits(&r.link.take());
    assert_eq!(first.len(), 1);
    assert_eq!(
        rows(&first[0]),
        [("a", 5, 3, 1), ("a", 7, 3, 6), ("b", 1, 9, 1)]
    );

    // 在途期间新命中只进待报；没满 2 分钟不重发
    put(&r, "a", &[hit(9, 1, 1)]);
    r.advance(Duration::from_secs(119));
    r.s.report();
    assert!(audits(&r.link.take()).is_empty());
    assert_eq!(r.s.audit.pending.len(), 1);
    // 满 2 分钟：原样重发（同一 report_id、同样内容）
    r.advance(Duration::from_secs(1));
    r.s.report();
    assert_eq!(audits(&r.link.take()), first);

    // 断线不发；新流的 Welcome 本身不发，下个节拍不等 2 分钟原样重发
    r.s.handle_event(Event::Disconnected("x".into()));
    r.s.report();
    assert!(audits(&r.link.take()).is_empty());
    audit_welcome(&mut r);
    assert!(audits(&r.link.take()).is_empty());
    r.s.report();
    assert_eq!(audits(&r.link.take()), first);

    // 对不上的回执不理；对上的立刻封下一份
    r.s.handle_event(Event::AuditAck("nope".into()));
    assert!(audits(&r.link.take()).is_empty());
    r.s.handle_event(Event::AuditAck(first[0].report_id.clone()));
    let next = audits(&r.link.take());
    assert_eq!(next.len(), 1);
    assert_ne!(next[0].report_id, first[0].report_id);
    assert_eq!(rows(&next[0]), [("a", 9, 1, 1)]);
    r.s.handle_event(Event::AuditAck(next[0].report_id.clone()));
    assert!(r.s.audit.inflight.is_none() && r.s.audit.pending.is_empty());
}

#[test]
fn audit_collected_before_node_removed() {
    let mut r = Rig::new(None, "s");
    audit_welcome(&mut r);
    r.config(vec![nc("a", 443), nc("b", 444)]);
    put(&r, "a", &[hit(7, 3, 2)]);
    r.config(vec![nc("b", 444)]);
    assert!(r.k.st().audit.is_empty(), "删入站前收走最后一轮");
    r.link.take();
    r.s.report();
    let got = audits(&r.link.take());
    assert_eq!(rows(&got[0]), [("a", 7, 3, 2)]);
}

#[test]
fn audit_caps_pending_and_splits_reports() {
    let mut r = Rig::new(None, "s");
    audit_welcome(&mut r);
    r.config(vec![nc("a", 443)]);
    // 一份至多 5000 条，其余等回执后再封
    let many: Vec<AuditHit> = (0..5003).map(|i| hit(i, 1, 1)).collect();
    put(&r, "a", &many);
    r.link.take();
    r.s.report();
    let got = audits(&r.link.take());
    assert_eq!(got.len(), 1);
    assert_eq!(got[0].hits.len(), 5000);
    assert_eq!(r.s.audit.pending.len(), 3);
    r.s.handle_event(Event::AuditAck(got[0].report_id.clone()));
    let second = audits(&r.link.take());
    assert_eq!(second[0].hits.len(), 3);

    // 待报上限 2^16 条（在途的另算）：满了新组合丢弃计数、已有的照常累加
    let full: Vec<AuditHit> = (0..1 << 16).map(|i| hit(i, 2, 1)).collect();
    put(&r, "a", &full);
    r.s.collect_node_audit("a");
    put(&r, "a", &[hit(0, 2, 5), hit(-1, 2, 7)]);
    r.s.collect_node_audit("a");
    assert_eq!(r.s.audit.pending.len(), 1 << 16);
    assert_eq!(r.s.audit.pending[&("a".to_owned(), 0, 2)], 6);
    assert_eq!(r.s.audit.dropped, 7);
    // 发出一份后记一笔并清零
    r.s.handle_event(Event::AuditAck(second[0].report_id.clone()));
    assert_eq!(audits(&r.link.take())[0].hits.len(), 5000);
    assert_eq!(r.s.audit.dropped, 0);
}
