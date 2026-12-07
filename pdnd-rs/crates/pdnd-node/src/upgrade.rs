//! 在线升级接进节点会话（Go 版 `node/upgrade.go`）：Welcome 协商 upgrade_v1、标记新版本健康、确认上一次结局；
//! 收到 Upgrade 指令后台暂存，结局经通道回主循环回报 STAGED / FAILED；助手写的失败与回退结局在内务节拍里补报。

use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;

use pdnd_panel::nodev1::{Upgrade, UpgradePhase, UpgradeReport, Welcome, session_request};
use pdnd_upgrade::{Agent, StageRequest, UpgradeResult};

use crate::server::Server;

/// 面板协商在线升级用的能力名（Go `panel.FeatureUpgrade`）。
pub const FEATURE_UPGRADE: &str = "upgrade_v1";

/// 编排层用到的那一小块在线升级能力，`pdnd_upgrade::Agent` 实现它；测试用假的。
pub trait Upgrader: Send + Sync {
    fn stage<'a>(
        &'a self,
        req: StageRequest,
    ) -> Pin<Box<dyn Future<Output = Result<(), pdnd_upgrade::Error>> + Send + 'a>>;
    fn mark_healthy(&self) -> Result<bool, String>;
    fn result(&self) -> Result<Option<UpgradeResult>, String>;
    fn remove_result(&self, r: &UpgradeResult) -> Result<(), String>;
}

pub type SharedUpgrader = Arc<dyn Upgrader>;

impl Upgrader for Agent {
    fn stage<'a>(
        &'a self,
        req: StageRequest,
    ) -> Pin<Box<dyn Future<Output = Result<(), pdnd_upgrade::Error>> + Send + 'a>> {
        Box::pin(async move { Agent::stage(self, &req).await })
    }
    fn mark_healthy(&self) -> Result<bool, String> {
        Agent::mark_healthy(self)
    }
    fn result(&self) -> Result<Option<UpgradeResult>, String> {
        Agent::result(self)
    }
    fn remove_result(&self, r: &UpgradeResult) -> Result<(), String> {
        Agent::remove_result(self, r)
    }
}

/// 后台暂存的结局，经通道回主循环。
#[derive(Debug)]
pub(crate) struct UpgradeOutcome {
    pub(crate) job_id: String,
    pub(crate) err: Option<pdnd_upgrade::Error>,
}

/// 给会话 Hello 用：读上一次升级的结局（只读结果文件，并发安全）。
pub fn last_upgrade_fn(up: &SharedUpgrader) -> pdnd_panel::LastUpgradeFn {
    let up = up.clone();
    Arc::new(move || {
        up.result()
            .ok()
            .flatten()
            .as_ref()
            .and_then(report_from_result)
    })
}

impl Server {
    /// Welcome：记下本条流协商没协商 upgrade_v1；新版本连上了就告诉助手；Hello 带过的结局面板已收到，删掉结果文件。
    pub(crate) fn on_welcome_upgrade(&mut self, w: &Welcome, sent: Option<&UpgradeReport>) {
        self.upgrade_negotiated =
            self.upgrader.is_some() && w.features.iter().any(|f| f == FEATURE_UPGRADE);
        let Some(up) = self.upgrader.clone() else {
            return;
        };
        match up.mark_healthy() {
            Err(e) => tracing::warn!(err = %e, "标记升级健康失败"),
            Ok(true) => tracing::info!("新版本已连上面板，已告诉升级助手"),
            Ok(false) => {}
        }
        if let Some(sent) = sent {
            match up.result() {
                Err(e) => tracing::warn!(err = %e, "读取升级结果失败"),
                Ok(Some(r))
                    if r.job_id == sent.job_id
                        && phase_of(&r.phase) as i32 == sent.phase
                        && r.reason_code == sent.reason_code =>
                {
                    if let Err(e) = up.remove_result(&r) {
                        tracing::warn!(err = %e, "删除已确认的升级结果失败");
                    }
                }
                Ok(_) => {}
            }
        }
        self.flush_pending_upgrade();
    }

    /// 面板下发升级：没协商就忽略；已有一次在跑回 busy；否则后台暂存。
    pub(crate) fn on_upgrade(&mut self, u: Upgrade) {
        let Some(up) = self.upgrader.clone().filter(|_| self.upgrade_negotiated) else {
            tracing::warn!(job_id = %u.job_id, "收到升级指令但本条会话没有协商 upgrade_v1，忽略");
            return;
        };
        if self.upgrade_busy {
            self.send_upgrade_report(UpgradeReport {
                job_id: u.job_id,
                phase: UpgradePhase::Failed as i32,
                reason_code: pdnd_upgrade::REASON_BUSY.into(),
                detail: "已有一次升级在进行".into(),
            });
            return;
        }
        self.upgrade_busy = true;
        let req = StageRequest {
            job_id: u.job_id,
            manifest: u.manifest,
            signature: u.signature,
            binary_url: u.binary_url,
            confirm_within_sec: u.confirm_within_sec,
        };
        tracing::info!(job_id = %req.job_id, "开始暂存升级");
        let done = self.upgrade_done.clone();
        tokio::spawn(async move {
            let job_id = req.job_id.clone();
            let err = up.stage(req).await.err();
            let _ = done.send(UpgradeOutcome { job_id, err });
        });
    }

    pub(crate) fn on_upgrade_done(&mut self, out: UpgradeOutcome) {
        self.upgrade_busy = false;
        let rep = match out.err {
            None => {
                tracing::info!(job_id = %out.job_id, "升级暂存成功");
                UpgradeReport {
                    job_id: out.job_id,
                    phase: UpgradePhase::Staged as i32,
                    ..Default::default()
                }
            }
            Some(e) => {
                tracing::warn!(job_id = %out.job_id, reason = e.code, detail = %e.detail, "升级暂存失败");
                UpgradeReport {
                    job_id: out.job_id,
                    phase: UpgradePhase::Failed as i32,
                    reason_code: e.code.into(),
                    detail: e.detail,
                }
            }
        };
        self.send_upgrade_report(rep);
    }

    /// 发一条回报（原因码截到 64 字节、详情 1 KiB）；没发出去留着，下次 Welcome 或内务节拍补发。
    fn send_upgrade_report(&mut self, r: UpgradeReport) {
        let r = clamp(r);
        if self.send(session_request::Body::UpgradeReport(r.clone())) {
            self.pending_upgrade = None;
        } else {
            self.pending_upgrade = Some(r);
        }
    }

    fn flush_pending_upgrade(&mut self) {
        if self.connected
            && let Some(r) = self.pending_upgrade.take()
        {
            self.send_upgrade_report(r);
        }
    }

    /// 内务节拍：补发没发出去的回报；助手写的失败 / 回退结局发出去后删结果文件。
    pub(crate) fn upgrade_housekeeping(&mut self) {
        let Some(up) = self.upgrader.clone().filter(|_| self.connected) else {
            return;
        };
        self.flush_pending_upgrade();
        let r = match up.result() {
            Ok(Some(r)) => r,
            Ok(None) => return,
            Err(e) => {
                tracing::debug!(err = %e, "内务读取升级结果失败");
                return;
            }
        };
        let Some(rep) = report_from_result(&r) else {
            tracing::warn!(job_id = %r.job_id, phase = %r.phase, "升级结果 phase 无法上报");
            return;
        };
        if self.send(session_request::Body::UpgradeReport(rep)) {
            if let Err(e) = up.remove_result(&r) {
                tracing::warn!(err = %e, "上报升级结局后删除结果失败");
            }
            tracing::info!(job_id = %r.job_id, phase = %r.phase, reason = %r.reason_code, "已上报升级结局");
        }
    }
}

fn report_from_result(r: &UpgradeResult) -> Option<UpgradeReport> {
    let ph = phase_of(&r.phase);
    (ph != UpgradePhase::Unspecified).then(|| {
        clamp(UpgradeReport {
            job_id: r.job_id.clone(),
            phase: ph as i32,
            reason_code: r.reason_code.clone(),
            detail: r.detail.clone(),
        })
    })
}

fn phase_of(p: &str) -> UpgradePhase {
    match p {
        pdnd_upgrade::PHASE_FAILED => UpgradePhase::Failed,
        pdnd_upgrade::PHASE_ROLLED_BACK => UpgradePhase::RolledBack,
        _ => UpgradePhase::Unspecified,
    }
}

fn clamp(mut r: UpgradeReport) -> UpgradeReport {
    trunc_utf8(&mut r.reason_code, 64);
    trunc_utf8(&mut r.detail, 1024);
    r
}

/// 截到不超过 max 字节，不切断多字节字符（Go `strings.ToValidUTF8(s[:max], "")` 的效果）。
fn trunc_utf8(s: &mut String, max: usize) {
    if s.len() > max {
        let mut cut = max;
        while !s.is_char_boundary(cut) {
            cut -= 1;
        }
        s.truncate(cut);
    }
}
