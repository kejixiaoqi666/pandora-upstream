//! 访问留证上报（照 Go `node/access_report_test.go`）：面板声明 access_v1 才读才发；一份在途等回执，
//! 2 分钟没回执按同一游标重发（新 id）；回执推进游标并立刻发下一份；断线作废在途；没窗口时 5 分钟一份只带 stats；
//! 发送失败不留在途。另加：一份最多 64 个窗口。

use super::*;
use crate::access::{Record, WindowData};
use crate::access_report::{IDLE_REPORT_EVERY, MAX_BUCKETS, MAX_WINDOWS, RESEND_AFTER};
use pdnd_panel::nodev1::AccessReport;

fn access_rig(wins: Vec<WindowData>) -> Rig {
    let r = Rig::new(None, "s");
    r.k.st().access_all = wins;
    r
}

fn access_welcome(r: &mut Rig) {
    r.s.handle_event(Event::Connected(
        Welcome {
            features: vec!["access_v1".into()],
            ..Welcome::default()
        },
        None,
    ));
}

fn win(end: i64, hosts: &[&str]) -> WindowData {
    WindowData {
        start: end - 300_000,
        end,
        buckets: hosts
            .iter()
            .map(|h| Record {
                kind: "b".into(),
                uid: 42,
                src: "203.0.113.9".into(),
                inbound: "in-1".into(),
                dst: (*h).into(),
                port: 443,
                network: "tcp".into(),
                conns: 3,
                fail: 1,
                first: end - 200_000,
                last: end - 100_000,
                ..Record::default()
            })
            .collect(),
        gaps: Vec::new(),
    }
}

/// 发出的访问留证上报。
fn reports(b: &[Body]) -> Vec<AccessReport> {
    b.iter()
        .filter_map(|b| match b {
            Body::AccessReport(a) => Some(a.clone()),
            _ => None,
        })
        .collect()
}

/// 什么都发不出去的链接。
struct Refuse;

impl Link for Refuse {
    fn send(&self, _: Body) -> bool {
        false
    }
}

#[test]
fn access_report_needs_panel_feature() {
    let mut r = access_rig(vec![win(1000, &["a.test"])]);
    r.welcome();
    r.s.report();
    assert_eq!(r.k.st().access_reads, 0, "没协商 access_v1 不该读");
    assert!(
        reports(&r.link.take()).is_empty(),
        "没协商 access_v1 不该发"
    );
}

#[test]
fn access_report_carries_everything_and_waits_for_ack() {
    let mut r = access_rig(vec![
        win(1000, &["a.test", "b.test"]),
        win(2000, &["c.test"]),
    ]);
    access_welcome(&mut r);
    r.s.report();
    let got = reports(&r.link.take());
    assert_eq!(got.len(), 1);
    assert_eq!(got[0].windows.len(), 2);
    let w = &got[0].windows[0];
    let b = &w.buckets[0];
    assert_eq!(
        (w.start_unix_ms, w.end_unix_ms, w.buckets.len()),
        (1000 - 300_000, 1000, 2)
    );
    assert_eq!(
        (
            b.uid,
            b.src.as_str(),
            b.inbound.as_str(),
            b.dst.as_str(),
            b.port,
            b.network.as_str()
        ),
        (42, "203.0.113.9", "in-1", "a.test", 443, "tcp")
    );
    assert_eq!(
        (b.conns, b.fail, b.first_unix_ms, b.last_unix_ms),
        (3, 1, 1000 - 200_000, 1000 - 100_000)
    );
    let st = got[0].stats.as_ref().expect("stats 没带上");
    assert_eq!((st.queued, st.lost_queue_full), (7, 1));
    let id = &got[0].report_id;
    assert!(
        id.starts_with('a') && id.len() <= 64,
        "report_id 格式：{id}"
    );
    // 在途期间不重复发，也不推进游标
    r.s.report();
    assert!(reports(&r.link.take()).is_empty());
    assert!(r.k.st().access_acks.is_empty());
    // 超时没回执：按同一游标重发同样的窗口（新 id）
    r.advance(RESEND_AFTER + Duration::from_secs(1));
    r.s.report();
    let again = reports(&r.link.take());
    assert_eq!(again.len(), 1);
    assert_eq!(again[0].windows.len(), 2);
    assert_ne!(again[0].report_id, got[0].report_id);
    // 迟到的旧 id 回执不算数
    r.s.handle_event(Event::AccessAck(got[0].report_id.clone()));
    assert!(
        r.k.st().access_acks.is_empty(),
        "旧 report_id 的回执不该推进游标"
    );
    r.s.handle_event(Event::AccessAck(again[0].report_id.clone()));
    let acks = r.k.st().access_acks.clone();
    assert_eq!(acks.len(), 1);
    assert_eq!(acks[0].through, 2000);
}

#[test]
fn access_ack_sends_next_batch_immediately() {
    let hosts: Vec<String> = (0..MAX_BUCKETS).map(|i| format!("h{i}.test")).collect();
    let hosts: Vec<&str> = hosts.iter().map(String::as_str).collect();
    // 第二个窗口装满一份的桶数：第一份只装得下第一个窗口
    let mut r = access_rig(vec![win(1000, &["a.test"]), win(2000, &hosts)]);
    access_welcome(&mut r);
    r.s.report();
    let first = reports(&r.link.take());
    assert_eq!(first.len(), 1);
    assert_eq!(first[0].windows.len(), 1, "第一份应只装第一个窗口");
    r.s.handle_event(Event::AccessAck(first[0].report_id.clone()));
    let next = reports(&r.link.take());
    assert_eq!(next.len(), 1, "回执后应立刻发下一份");
    assert_eq!(next[0].windows[0].end_unix_ms, 2000);
}

#[test]
fn access_report_caps_windows_per_report() {
    let extra = 3;
    let wins = (1..=(MAX_WINDOWS + extra) as i64)
        .map(|i| win(i * 1000, &["a.test"]))
        .collect();
    let mut r = access_rig(wins);
    access_welcome(&mut r);
    r.s.report();
    let first = reports(&r.link.take());
    assert_eq!(first[0].windows.len(), MAX_WINDOWS);
    r.s.handle_event(Event::AccessAck(first[0].report_id.clone()));
    let next = reports(&r.link.take());
    assert_eq!(next[0].windows.len(), extra, "剩下的窗口接着发");
}

#[test]
fn access_inflight_is_dropped_on_disconnect() {
    let mut r = access_rig(vec![win(1000, &["a.test"])]);
    access_welcome(&mut r);
    r.s.report();
    r.s.handle_event(Event::Disconnected("x".into()));
    access_welcome(&mut r);
    r.s.report();
    assert_eq!(reports(&r.link.take()).len(), 2, "重连后应按游标重发");
    assert!(r.k.st().access_acks.is_empty());
}

#[test]
fn access_idle_report_is_stats_only_and_rate_limited() {
    let mut r = access_rig(Vec::new());
    access_welcome(&mut r);
    r.s.report();
    let got = reports(&r.link.take());
    assert_eq!(got.len(), 1);
    assert!(
        got[0].windows.is_empty() && got[0].stats.is_some(),
        "没有窗口时应发一份只带 stats 的报告"
    );
    r.s.handle_event(Event::AccessAck(got[0].report_id.clone()));
    assert!(
        r.k.st().access_acks.is_empty(),
        "只带 stats 的回执不推进游标"
    );
    r.s.report();
    assert!(reports(&r.link.take()).is_empty(), "5 分钟内不该再发空报告");
    r.advance(IDLE_REPORT_EVERY + Duration::from_secs(1));
    r.s.report();
    assert_eq!(reports(&r.link.take()).len(), 1, "过了 5 分钟应再发一份");
}

#[test]
fn access_send_failure_keeps_nothing_inflight() {
    let mut r = access_rig(vec![win(1000, &["a.test"])]);
    access_welcome(&mut r);
    r.link.take();
    r.s.link = Some(Box::new(Refuse));
    r.s.report();
    r.s.link = Some(Box::new(r.link.clone()));
    r.s.report();
    assert_eq!(
        reports(&r.link.take()).len(),
        1,
        "发送失败的下一拍应重新发出"
    );
    assert!(r.k.st().access_acks.is_empty());
}
