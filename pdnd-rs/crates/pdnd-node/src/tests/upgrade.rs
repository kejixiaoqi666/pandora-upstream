//! 在线升级接进会话（Go `node/upgrade_test.go` 的口径）：协商、暂存成败回报、busy、断线补发、内务补报结局、
//! Welcome 时标记健康并删掉 Hello 已带过的结局、Hello 取上一次结局、详情按 UTF-8 截断。

use std::future::Future;
use std::pin::Pin;

use pdnd_panel::nodev1::{Upgrade, UpgradePhase, UpgradeReport};
use pdnd_upgrade::{StageRequest, UpgradeResult};
use tokio::sync::Notify;

use super::*;
use crate::upgrade::{FEATURE_UPGRADE, SharedUpgrader, Upgrader};

#[derive(Default)]
struct FakeUp {
    /// 暂存返回的错误（None 成功）。
    fail: Mutex<Option<pdnd_upgrade::Error>>,
    /// 设了就等它放行，模拟暂存在跑。
    gate: Option<Arc<Notify>>,
    staged: Mutex<Vec<StageRequest>>,
    result: Mutex<Option<UpgradeResult>>,
    healthy_calls: Mutex<u32>,
}

impl Upgrader for FakeUp {
    fn stage<'a>(
        &'a self,
        req: StageRequest,
    ) -> Pin<Box<dyn Future<Output = Result<(), pdnd_upgrade::Error>> + Send + 'a>> {
        Box::pin(async move {
            if let Some(g) = &self.gate {
                g.notified().await;
            }
            self.staged.lock().unwrap().push(req);
            self.fail.lock().unwrap().clone().map_or(Ok(()), Err)
        })
    }
    fn mark_healthy(&self) -> Result<bool, String> {
        *self.healthy_calls.lock().unwrap() += 1;
        Ok(true)
    }
    fn result(&self) -> Result<Option<UpgradeResult>, String> {
        Ok(self.result.lock().unwrap().clone())
    }
    fn remove_result(&self, r: &UpgradeResult) -> Result<(), String> {
        let mut cur = self.result.lock().unwrap();
        if cur.as_ref() == Some(r) {
            *cur = None;
        }
        Ok(())
    }
}

fn rig(up: Option<Arc<FakeUp>>, negotiate: bool) -> Rig {
    let mut r = Rig::new(None, "s");
    r.s.upgrader = up.map(|u| u as SharedUpgrader);
    let features = if negotiate {
        vec![FEATURE_UPGRADE.into()]
    } else {
        Vec::new()
    };
    r.s.handle_event(Event::Connected(
        Welcome {
            features,
            ..Welcome::default()
        },
        None,
    ));
    r.link.take();
    r
}

fn cmd(job: &str) -> Event {
    Event::Upgrade(Upgrade {
        job_id: job.into(),
        manifest: b"m".to_vec(),
        signature: b"s".to_vec(),
        binary_url: "https://dl.example.test/pdnd".into(),
        confirm_within_sec: 120,
    })
}

fn reports(b: &[Body]) -> Vec<UpgradeReport> {
    b.iter()
        .filter_map(|b| match b {
            Body::UpgradeReport(r) => Some(r.clone()),
            _ => None,
        })
        .collect()
}

async fn finish_stage(r: &mut Rig) {
    let out = r.s.upgrade_rx.as_mut().unwrap().recv().await.unwrap();
    r.s.on_upgrade_done(out);
}

#[tokio::test]
async fn staged_on_success() {
    let up = Arc::new(FakeUp::default());
    let mut r = rig(Some(up.clone()), true);
    assert_eq!(*up.healthy_calls.lock().unwrap(), 1);
    r.s.handle_event(cmd("job-1"));
    finish_stage(&mut r).await;
    let st = up.staged.lock().unwrap();
    assert_eq!(st[0].job_id, "job-1");
    assert_eq!(st[0].binary_url, "https://dl.example.test/pdnd");
    assert_eq!(st[0].confirm_within_sec, 120);
    assert_eq!(
        reports(&r.link.take()),
        vec![UpgradeReport {
            job_id: "job-1".into(),
            phase: UpgradePhase::Staged as i32,
            ..Default::default()
        }]
    );
    assert!(!r.s.upgrade_busy);
}

#[tokio::test]
async fn failed_reason_and_detail_truncated() {
    let up = Arc::new(FakeUp::default());
    *up.fail.lock().unwrap() = Some(pdnd_upgrade::Error::new(
        pdnd_upgrade::REASON_SIGNATURE_INVALID,
        "签".repeat(400),
    ));
    let mut r = rig(Some(up), true);
    r.s.handle_event(cmd("job-2"));
    finish_stage(&mut r).await;
    let rep = &reports(&r.link.take())[0];
    assert_eq!(rep.phase, UpgradePhase::Failed as i32);
    assert_eq!(rep.reason_code, "signature_invalid");
    // 每个「签」3 字节：1024 字节内最多 341 个，不切断字符
    assert_eq!(rep.detail, "签".repeat(341));
}

#[tokio::test]
async fn ignored_without_negotiation_or_upgrader() {
    let up = Arc::new(FakeUp::default());
    let mut r = rig(Some(up.clone()), false);
    r.s.handle_event(cmd("job-3"));
    assert!(!r.s.upgrade_busy);
    assert!(reports(&r.link.take()).is_empty());
    let mut r = rig(None, true);
    r.s.handle_event(cmd("job-3"));
    assert!(!r.s.upgrade_busy);
    assert!(reports(&r.link.take()).is_empty());
    // 断线后协商作废
    let mut r = rig(Some(up), true);
    r.s.handle_event(Event::Disconnected("x".into()));
    assert!(!r.s.upgrade_negotiated);
}

#[tokio::test]
async fn busy_while_staging() {
    let gate = Arc::new(Notify::new());
    let up = Arc::new(FakeUp {
        gate: Some(gate.clone()),
        ..FakeUp::default()
    });
    let mut r = rig(Some(up), true);
    r.s.handle_event(cmd("job-a"));
    r.s.handle_event(cmd("job-b"));
    assert_eq!(
        reports(&r.link.take()),
        vec![UpgradeReport {
            job_id: "job-b".into(),
            phase: UpgradePhase::Failed as i32,
            reason_code: "busy".into(),
            detail: "已有一次升级在进行".into(),
        }]
    );
    gate.notify_one();
    finish_stage(&mut r).await;
    let rep = reports(&r.link.take());
    assert_eq!(rep[0].job_id, "job-a");
    assert_eq!(rep[0].phase, UpgradePhase::Staged as i32);
}

/// 暂存完时流断着：回报留着，下一条流 Welcome 时补发。
#[tokio::test]
async fn pending_report_flushed_on_welcome() {
    let up = Arc::new(FakeUp::default());
    let mut r = rig(Some(up), true);
    r.s.handle_event(cmd("job-p"));
    r.s.handle_event(Event::Disconnected("x".into()));
    finish_stage(&mut r).await;
    assert!(reports(&r.link.take()).is_empty());
    assert!(r.s.pending_upgrade.is_some());
    r.s.handle_event(Event::Connected(Welcome::default(), None));
    let rep = reports(&r.link.take());
    assert_eq!(rep.len(), 1);
    assert_eq!(rep[0].job_id, "job-p");
    assert!(r.s.pending_upgrade.is_none());
}

#[test]
fn housekeeping_reports_result_then_removes() {
    let up = Arc::new(FakeUp::default());
    let mut r = rig(Some(up.clone()), true);
    *up.result.lock().unwrap() = Some(UpgradeResult {
        job_id: "job-r".into(),
        phase: pdnd_upgrade::PHASE_ROLLED_BACK.into(),
        reason_code: "confirm_timeout".into(),
        detail: "新进程没连上".into(),
    });
    r.s.housekeeping();
    let rep = reports(&r.link.take());
    assert_eq!(rep[0].phase, UpgradePhase::RolledBack as i32);
    assert_eq!(rep[0].reason_code, "confirm_timeout");
    assert!(up.result.lock().unwrap().is_none());
    // 断着线不读也不删
    *up.result.lock().unwrap() = Some(UpgradeResult {
        job_id: "job-s".into(),
        phase: pdnd_upgrade::PHASE_FAILED.into(),
        ..Default::default()
    });
    r.s.handle_event(Event::Disconnected("x".into()));
    r.s.housekeeping();
    assert!(up.result.lock().unwrap().is_some());
}

/// Hello 带过的结局面板已收到：Welcome 时删掉；内容对不上的不删。Hello 取结局走 last_upgrade_fn。
#[test]
fn welcome_removes_acked_result_and_last_upgrade() {
    let up = Arc::new(FakeUp::default());
    let res = UpgradeResult {
        job_id: "job-w".into(),
        phase: pdnd_upgrade::PHASE_FAILED.into(),
        reason_code: "apply_failed".into(),
        detail: "d".into(),
    };
    *up.result.lock().unwrap() = Some(res.clone());
    let mut r = rig(Some(up.clone()), true);
    let f = r.s.last_upgrade_fn().unwrap();
    let sent = f().unwrap();
    assert_eq!(sent.phase, UpgradePhase::Failed as i32);
    assert_eq!(sent.reason_code, "apply_failed");
    let other = UpgradeReport {
        job_id: "job-x".into(),
        ..sent.clone()
    };
    r.s.handle_event(Event::Connected(Welcome::default(), Some(other)));
    assert!(up.result.lock().unwrap().is_some());
    r.s.handle_event(Event::Connected(Welcome::default(), Some(sent)));
    assert!(up.result.lock().unwrap().is_none());
    assert!(f().is_none());
    // 本机不支持在线升级：Hello 不带
    assert!(rig(None, true).s.last_upgrade_fn().is_none());
}
