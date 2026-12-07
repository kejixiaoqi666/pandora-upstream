//! 工作区已有 applying 记录时续做确认或回退（Go 版 `upgrade/helper_resume.go`）。

use crate::fsops::{self, StateDir};
use crate::helper::{Helper, STAGE_INSTALLED, STAGE_INSTALLING, STAGE_ROLLING_BACK, WorkRecord};
use crate::*;

impl Helper {
    pub(crate) fn resume(&self, mut rec: WorkRecord) -> Result<(), String> {
        let state = match StateDir::open(&self.state_parent) {
            Ok(s) => Some(s),
            Err(e) => {
                tracing::warn!(err = %e, "打开暂存目录失败，跳过对 pandora 目录的读写");
                None
            }
        };
        let state = state.as_ref();
        let cur = fsops::sha256_file(&self.bin_path).unwrap_or_default();
        let now = (self.now)();

        match rec.stage.as_str() {
            STAGE_INSTALLING => {
                if cur == rec.target_sha256 {
                    rec.stage = STAGE_INSTALLED.into();
                    rec.started_at = now;
                    if let Err(e) = self.save_record(&rec) {
                        tracing::warn!(job_id = %rec.job_id, err = %e, "保存续做记录失败");
                    }
                    return self.confirm(state, rec, true);
                }
                if cur == rec.prev_sha256 {
                    let r = UpgradeResult {
                        job_id: rec.job_id.clone(),
                        phase: PHASE_FAILED.into(),
                        reason_code: REASON_APPLY_FAILED.into(),
                        detail: "助手被打断，现有安装没动".into(),
                    };
                    self.finish(state, Some(&rec), Some(r));
                    return Ok(());
                }
                self.rollback(
                    state,
                    rec,
                    PHASE_FAILED,
                    REASON_APPLY_FAILED,
                    "助手被打断后二进制不明".into(),
                )
            }
            STAGE_INSTALLED => {
                if cur != rec.target_sha256 {
                    return self.rollback(
                        state,
                        rec,
                        PHASE_FAILED,
                        REASON_APPLY_FAILED,
                        "二进制已被替换成别的版本".into(),
                    );
                }
                if rec.resumed {
                    if self.healthy_ok(state, &rec) {
                        return self.success(state, rec);
                    }
                    let sec = clamp_confirm(rec.confirm_within_sec).as_secs();
                    return self.rollback(
                        state,
                        rec,
                        PHASE_ROLLED_BACK,
                        REASON_CONFIRM_TIMEOUT,
                        format!("新进程 {sec} 秒内没连上面板，已装回旧版"),
                    );
                }
                rec.resumed = true;
                rec.started_at = now;
                if let Err(e) = self.save_record(&rec) {
                    tracing::warn!(job_id = %rec.job_id, err = %e, "保存续做记录失败");
                }
                self.confirm(state, rec, true)
            }
            STAGE_ROLLING_BACK => {
                let or = |v: &str, d: &str| {
                    if v.is_empty() {
                        d.to_owned()
                    } else {
                        v.to_owned()
                    }
                };
                let phase = or(&rec.result_phase, PHASE_ROLLED_BACK);
                let code = or(&rec.result_code, REASON_CONFIRM_TIMEOUT);
                let detail = or(&rec.result_detail, "助手被打断后继续回退");
                self.rollback(state, rec, &phase, &code, detail)
            }
            _ => self.rollback(
                state,
                rec,
                PHASE_FAILED,
                REASON_APPLY_FAILED,
                "工作区记录不认识".into(),
            ),
        }
    }
}
