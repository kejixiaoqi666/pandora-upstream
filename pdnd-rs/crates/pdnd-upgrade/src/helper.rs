//! root 侧升级助手（Go 版 `upgrade/helper.go`，`upgrade-apply`）：从 pandora 暂存目录取件、验签、替换二进制并确认或回退。
//!
//! 与 Go 的差别：同步执行（助手是 oneshot 进程，被 systemd 停掉时靠工作区记录续做，和 Go 的 ctx 取消效果相同）。

use std::path::{Path, PathBuf};
use std::time::Duration;

use serde::{Deserialize, Serialize};

use crate::fsops::{self, StateDir};
use crate::keyring::Keyring;
use crate::manifest::{Artifact, check, local_goarch};
use crate::*;

/// 助手重启主服务用；测试换成假的。
pub trait ServiceManager {
    fn restart(&self, unit: &str) -> Result<(), String>;
}

/// 工作区 `applying`：进行中的那一次升级，被打断后据此续做（root 0700 工作区里，可信）。
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub(crate) struct WorkRecord {
    pub job_id: String,
    pub target_sha256: String,
    pub prev_sha256: String,
    pub confirm_within_sec: u32,
    /// Unix 秒；确认时限从这里算。
    pub started_at: i64,
    pub stage: String,
    /// 已续做过一次确认：再被打断就不给新的确认窗口。
    pub resumed: bool,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub result_phase: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub result_code: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub result_detail: String,
}

pub(crate) const STAGE_INSTALLING: &str = "installing";
pub(crate) const STAGE_INSTALLED: &str = "installed";
pub(crate) const STAGE_ROLLING_BACK: &str = "rolling_back";

pub struct Helper {
    pub state_parent: PathBuf,
    pub work_dir: PathBuf,
    /// `.prev` / `.new` 在同目录。
    pub bin_path: PathBuf,
    pub keyring: Keyring,
    pub build_serial: u64,
    pub goarch: String,
    pub service: Box<dyn ServiceManager>,
    pub unit: String,
    pub now: Box<dyn Fn() -> i64>,
    pub sleep: Box<dyn Fn(Duration)>,
    pub poll: Duration,
}

fn unix_now() -> i64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map_or(0, |d| d.as_secs() as i64)
}

fn res(job: &str, phase: &str, code: &str, detail: impl Into<String>) -> UpgradeResult {
    UpgradeResult {
        job_id: job.to_owned(),
        phase: phase.to_owned(),
        reason_code: code.to_owned(),
        detail: detail.into(),
    }
}

fn failed(job: &str, code: &str, detail: impl Into<String>) -> UpgradeResult {
    res(job, PHASE_FAILED, code, detail)
}

impl Helper {
    /// 生产用：固定路径、本机架构、真睡、1 秒轮询。
    pub fn new(keyring: Keyring, build_serial: u64, service: Box<dyn ServiceManager>) -> Self {
        Self {
            state_parent: DEFAULT_STATE_PARENT.into(),
            work_dir: DEFAULT_WORK_DIR.into(),
            bin_path: DEFAULT_BIN_PATH.into(),
            keyring,
            build_serial,
            goarch: local_goarch().to_owned(),
            service,
            unit: MAIN_UNIT.to_owned(),
            now: Box::new(unix_now),
            sleep: Box::new(std::thread::sleep),
            poll: Duration::from_secs(1),
        }
    }

    /// 一次助手主流程：续做工作区里的 applying，或处理新的 request。
    pub fn run(&self) -> Result<(), String> {
        fsops::ensure_work_dir(&self.work_dir).map_err(|e| e.to_string())?;
        match std::fs::symlink_metadata(self.work_applying()) {
            Ok(_) => {
                return match self.load_record() {
                    Ok(rec) => self.resume(rec),
                    Err(e) => {
                        tracing::error!(err = %e, "工作区 applying 解析失败，清空工作区");
                        self.remove_work_artifacts();
                        Ok(())
                    }
                };
            }
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
            Err(e) => return Err(e.to_string()),
        }
        let state = match StateDir::open(&self.state_parent) {
            Ok(s) => s,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(()),
            Err(e) => return Err(format!("打开暂存目录: {e}")),
        };
        if !state.exists(FILE_REQUEST).map_err(|e| e.to_string())? {
            return Ok(());
        }
        self.take(&state)
    }

    pub(crate) fn prev_path(&self) -> PathBuf {
        suffixed(&self.bin_path, ".prev")
    }

    pub(crate) fn new_path(&self) -> PathBuf {
        suffixed(&self.bin_path, ".new")
    }

    fn work_applying(&self) -> PathBuf {
        self.work_dir.join(FILE_APPLYING)
    }

    fn work_file(&self, name: &str) -> PathBuf {
        self.work_dir.join(name)
    }

    pub(crate) fn save_record(&self, rec: &WorkRecord) -> std::io::Result<()> {
        let data = serde_json::to_vec(rec)?;
        fsops::write_file_sync(&self.work_applying(), &data, 0o600)
    }

    fn load_record(&self) -> Result<WorkRecord, String> {
        let data = std::fs::read(self.work_applying()).map_err(|e| e.to_string())?;
        serde_json::from_slice(&data).map_err(|e| e.to_string())
    }

    fn remove_work_artifacts(&self) {
        if let Ok(rd) = std::fs::read_dir(&self.work_dir) {
            for e in rd.flatten() {
                let p = e.path();
                let _ = if p.is_dir() {
                    std::fs::remove_dir_all(&p)
                } else {
                    std::fs::remove_file(&p)
                };
            }
        }
    }

    fn take(&self, state: &StateDir) -> Result<(), String> {
        let mut copy_errs: Vec<(&str, String)> = Vec::new();
        for (name, max) in [
            (FILE_REQUEST, MAX_SMALL_FILE_BYTES),
            (FILE_NEXT, MAX_BINARY_BYTES),
            (FILE_MANIFEST, MAX_MANIFEST_BYTES),
            (FILE_SIGNATURE, MAX_SIGNATURE_BYTES),
        ] {
            if let Err(e) = state.copy_to(name, &self.work_file(name), max) {
                copy_errs.push((name, e.to_string()));
            }
        }
        let copy_err = |n: &str| copy_errs.iter().find(|(k, _)| *k == n).map(|(_, e)| e);
        for name in [FILE_NEXT, FILE_MANIFEST, FILE_SIGNATURE] {
            let _ = state.remove(name);
        }
        // request 删不掉（被换成非空目录等）时 path 单元会立即再触发：报错退出，让 journal 与单元状态看得出来
        if let Err(e) = state.remove(FILE_REQUEST) {
            tracing::error!(err = %e, "删除暂存 request 失败");
            self.remove_work_artifacts();
            return Err(format!("删除暂存 request: {e}"));
        }

        if let Some(e) = copy_err(FILE_REQUEST) {
            tracing::warn!(err = %e, "request 暂存不可用");
            self.remove_work_artifacts();
            return Ok(());
        }
        let req: Option<Request> = std::fs::read(self.work_file(FILE_REQUEST))
            .ok()
            .and_then(|d| serde_json::from_slice(&d).ok());
        let Some(req) = req.filter(|r| valid_job_id(&r.job_id)) else {
            tracing::warn!("request JSON 无效或 job_id 不合规");
            self.remove_work_artifacts();
            return Ok(());
        };
        let job = req.job_id.as_str();

        for name in [FILE_NEXT, FILE_MANIFEST, FILE_SIGNATURE] {
            if let Some(e) = copy_err(name) {
                self.finish(
                    Some(state),
                    None,
                    Some(failed(
                        job,
                        REASON_APPLY_FAILED,
                        format!("暂存文件不可用：{e}"),
                    )),
                );
                return Ok(());
            }
        }
        let read = |n: &str| std::fs::read(self.work_file(n));
        let (manifest, sig) = match (read(FILE_MANIFEST), read(FILE_SIGNATURE)) {
            (Ok(m), Ok(s)) => (m, s),
            (Err(e), _) | (_, Err(e)) => {
                self.finish(
                    Some(state),
                    None,
                    Some(failed(
                        job,
                        REASON_APPLY_FAILED,
                        format!("暂存文件不可用：{e}"),
                    )),
                );
                return Ok(());
            }
        };
        let art = match check(
            &self.keyring,
            &manifest,
            &sig,
            self.build_serial,
            &self.goarch,
        ) {
            Ok((_, art)) => art,
            Err(e) => {
                self.finish(Some(state), None, Some(failed(job, e.code, e.detail)));
                return Ok(());
            }
        };
        let next_sum = match fsops::sha256_file(&self.work_file(FILE_NEXT)) {
            Ok(s) => s,
            Err(e) => {
                self.finish(
                    Some(state),
                    None,
                    Some(failed(
                        job,
                        REASON_APPLY_FAILED,
                        format!("暂存文件不可用：{e}"),
                    )),
                );
                return Ok(());
            }
        };
        if next_sum != art.sha256 {
            self.finish(
                Some(state),
                None,
                Some(failed(job, REASON_SHA256_MISMATCH, "二进制摘要与清单不符")),
            );
            return Ok(());
        }
        self.install(state, &req, &art)
    }

    fn install(&self, state: &StateDir, req: &Request, art: &Artifact) -> Result<(), String> {
        let job = req.job_id.as_str();
        let fail = |detail: String| {
            self.finish(
                Some(state),
                None,
                Some(failed(job, REASON_APPLY_FAILED, detail)),
            );
            Ok(())
        };
        let Ok(prev) = fsops::sha256_file(&self.bin_path) else {
            return fail("读不到现有二进制".into());
        };
        if let Err(e) = fsops::copy_file_sync(&self.bin_path, &self.prev_path(), 0o755) {
            return fail(e.to_string());
        }
        if let Err(e) = fsops::copy_file_sync(&self.work_file(FILE_NEXT), &self.new_path(), 0o755) {
            let _ = std::fs::remove_file(self.new_path());
            return fail(e.to_string());
        }
        let mut rec = WorkRecord {
            job_id: job.to_owned(),
            target_sha256: art.sha256.clone(),
            prev_sha256: prev,
            confirm_within_sec: req.confirm_within_sec,
            started_at: (self.now)(),
            stage: STAGE_INSTALLING.into(),
            ..WorkRecord::default()
        };
        if let Err(e) = self.save_record(&rec) {
            let _ = std::fs::remove_file(self.new_path());
            return fail(e.to_string());
        }
        if let Err(e) = fsops::rename_sync(&self.new_path(), &self.bin_path) {
            let _ = std::fs::remove_file(self.new_path());
            return fail(e.to_string());
        }
        rec.stage = STAGE_INSTALLED.into();
        rec.started_at = (self.now)();
        if let Err(e) = self.save_record(&rec) {
            tracing::warn!(job_id = job, err = %e, "更新工作区 applying 失败");
        }
        self.confirm(Some(state), rec, false)
    }

    /// 写好确认标记后重启并等 healthy。running：新版可能已在运行（续做时），写不了标记要回退时据此决定要不要重启。
    pub(crate) fn confirm(
        &self,
        state: Option<&StateDir>,
        rec: WorkRecord,
        running: bool,
    ) -> Result<(), String> {
        // 新进程只认暂存 applying 才会写 healthy：写不了就必然超时回退，所以不重启，直接装回旧版
        if let Err(e) = self.prepare_marker(state, &rec) {
            return self.rollback_with(
                state,
                rec,
                PHASE_FAILED,
                REASON_APPLY_FAILED,
                format!("写不了确认标记：{e}"),
                running,
            );
        }
        if let Err(e) = self.service.restart(&self.unit) {
            return self.rollback(
                state,
                rec,
                PHASE_FAILED,
                REASON_APPLY_FAILED,
                format!("重启失败：{e}"),
            );
        }
        let window = clamp_confirm(rec.confirm_within_sec);
        let deadline = rec.started_at + window.as_secs() as i64;
        loop {
            if self.healthy_ok(state, &rec) {
                return self.success(state, rec);
            }
            if (self.now)() >= deadline {
                break;
            }
            (self.sleep)(self.poll);
        }
        let sec = window.as_secs();
        self.rollback(
            state,
            rec,
            PHASE_ROLLED_BACK,
            REASON_CONFIRM_TIMEOUT,
            format!("新进程 {sec} 秒内没连上面板，已装回旧版"),
        )
    }

    fn prepare_marker(&self, state: Option<&StateDir>, rec: &WorkRecord) -> Result<(), String> {
        let state = state.ok_or("暂存目录不可用")?;
        let marker = serde_json::to_vec(&Marker {
            job_id: rec.job_id.clone(),
            sha256: rec.target_sha256.clone(),
        })
        .map_err(|e| e.to_string())?;
        state
            .write(FILE_APPLYING, &marker)
            .map_err(|e| e.to_string())?;
        state.remove(FILE_HEALTHY).map_err(|e| e.to_string())
    }

    pub(crate) fn healthy_ok(&self, state: Option<&StateDir>, rec: &WorkRecord) -> bool {
        let Some(state) = state else { return false };
        state
            .read(FILE_HEALTHY, MAX_SMALL_FILE_BYTES)
            .ok()
            .and_then(|raw| serde_json::from_slice::<Marker>(&raw).ok())
            .is_some_and(|m| m.job_id == rec.job_id && m.sha256 == rec.target_sha256)
    }

    pub(crate) fn success(&self, state: Option<&StateDir>, rec: WorkRecord) -> Result<(), String> {
        tracing::info!(job_id = %rec.job_id, "升级成功");
        self.finish(state, Some(&rec), None);
        Ok(())
    }

    pub(crate) fn rollback(
        &self,
        state: Option<&StateDir>,
        rec: WorkRecord,
        phase: &str,
        code: &str,
        detail: String,
    ) -> Result<(), String> {
        self.rollback_with(state, rec, phase, code, detail, true)
    }

    /// restart 为 false 时只装回 .prev、不重启（新版还没被拉起，跑着的仍是旧进程）。
    fn rollback_with(
        &self,
        state: Option<&StateDir>,
        mut rec: WorkRecord,
        phase: &str,
        code: &str,
        detail: String,
        restart: bool,
    ) -> Result<(), String> {
        rec.stage = STAGE_ROLLING_BACK.into();
        rec.result_phase = phase.into();
        rec.result_code = code.into();
        rec.result_detail = detail.clone();
        if let Err(e) = self.save_record(&rec) {
            tracing::warn!(job_id = %rec.job_id, err = %e, "保存回退中的工作区记录失败");
        }
        let job = rec.job_id.clone();
        let rb_failed = |d: String| {
            self.finish(
                state,
                Some(&rec),
                Some(failed(&job, REASON_ROLLBACK_FAILED, d)),
            );
            Ok(())
        };
        let cur = fsops::sha256_file(&self.bin_path).unwrap_or_default();
        if cur != rec.prev_sha256 {
            match fsops::sha256_file(&self.prev_path()) {
                Err(e) => return rb_failed(format!(".prev 不可用：{e}（原因：{detail}）")),
                Ok(s) if s != rec.prev_sha256 => {
                    return rb_failed(format!(".prev 不可用：摘要不匹配（原因：{detail}）"));
                }
                Ok(_) => {}
            }
            if let Err(e) = fsops::copy_file_sync(&self.prev_path(), &self.new_path(), 0o755) {
                return rb_failed(e.to_string());
            }
            if let Err(e) = fsops::rename_sync(&self.new_path(), &self.bin_path) {
                return rb_failed(e.to_string());
            }
        }
        if restart && let Err(e) = self.service.restart(&self.unit) {
            return rb_failed(format!("装回旧版后重启失败：{e}"));
        }
        self.finish(state, Some(&rec), Some(res(&job, phase, code, detail)));
        Ok(())
    }

    pub(crate) fn finish(
        &self,
        state: Option<&StateDir>,
        _rec: Option<&WorkRecord>,
        result: Option<UpgradeResult>,
    ) {
        if let (Some(r), Some(st)) = (&result, state) {
            match serde_json::to_vec(r) {
                Ok(data) => {
                    if let Err(e) = st.write(FILE_RESULT, &data) {
                        tracing::error!(job_id = %r.job_id, err = %e, "写入结果文件失败");
                    }
                }
                Err(e) => tracing::error!(job_id = %r.job_id, err = %e, "序列化结果失败"),
            }
            tracing::warn!(job_id = %r.job_id, phase = %r.phase, reason = %r.reason_code, "升级未成功结束");
        }
        if let Some(st) = state {
            let _ = st.remove(FILE_APPLYING);
            let _ = st.remove(FILE_HEALTHY);
        }
        for name in [FILE_REQUEST, FILE_NEXT, FILE_MANIFEST, FILE_SIGNATURE] {
            let _ = std::fs::remove_file(self.work_file(name));
        }
        let _ = std::fs::remove_file(self.work_applying());
        // 提前结束的路径可能留下半截的 .new / .tmp；.prev 留着给下次回退
        for p in [
            self.new_path(),
            suffixed(&self.new_path(), ".tmp"),
            suffixed(&self.prev_path(), ".tmp"),
        ] {
            let _ = std::fs::remove_file(p);
        }
    }
}

pub(crate) fn suffixed(p: &Path, suffix: &str) -> PathBuf {
    let mut s = p.as_os_str().to_owned();
    s.push(suffix);
    PathBuf::from(s)
}
