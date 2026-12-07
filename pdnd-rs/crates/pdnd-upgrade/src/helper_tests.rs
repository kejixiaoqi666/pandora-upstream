//! root 助手：用临时目录模拟暂存目录、工作区与 /usr/local/bin，假的 systemctl 与时钟。

use std::cell::{Cell, RefCell};
use std::path::{Path, PathBuf};
use std::rc::Rc;
use std::time::Duration;

use crate::fsops::StateDir;
use crate::helper::{STAGE_INSTALLED, WorkRecord};
use crate::testkit::*;
use crate::*;

const OLD_BIN: &[u8] = b"old-binary";
const NEW_BIN: &[u8] = b"new-binary";
const JOB: &str = "550e8400-e29b-41d4-a716-446655440000";

type OnRestart = Box<dyn Fn(usize) -> Result<(), String>>;

#[derive(Clone, Default)]
struct FakeService {
    restarts: Rc<Cell<usize>>,
    on_restart: Rc<RefCell<Option<OnRestart>>>,
}

impl ServiceManager for FakeService {
    fn restart(&self, _unit: &str) -> Result<(), String> {
        let n = self.restarts.get() + 1;
        self.restarts.set(n);
        match &*self.on_restart.borrow() {
            Some(f) => f(n),
            None => Ok(()),
        }
    }
}

struct Env {
    _root: tempfile::TempDir,
    parent: PathBuf,
    work: PathBuf,
    bin: PathBuf,
    key: TestKey,
    svc: FakeService,
    now: Rc<Cell<i64>>,
}

impl Env {
    fn new() -> Self {
        let root = tempfile::tempdir().unwrap();
        let parent = root.path().join("parent");
        let work = root.path().join("work");
        let bin = root.path().join("bin").join("pandora-native");
        std::fs::create_dir_all(parent.join(STATE_SUBDIR)).unwrap();
        std::fs::create_dir_all(bin.parent().unwrap()).unwrap();
        std::fs::write(&bin, OLD_BIN).unwrap();
        Self {
            _root: root,
            parent,
            work,
            bin,
            key: TestKey::random(),
            svc: FakeService::default(),
            now: Rc::new(Cell::new(1_700_000_000)),
        }
    }

    fn helper(&self) -> Helper {
        let mut h = Helper::new(self.key.keyring(), 100, Box::new(self.svc.clone()));
        h.state_parent = self.parent.clone();
        h.work_dir = self.work.clone();
        h.bin_path = self.bin.clone();
        let now = self.now.clone();
        h.now = Box::new(move || now.get());
        let now = self.now.clone();
        // 假睡：只把时钟往前拨
        h.sleep = Box::new(move |d: Duration| now.set(now.get() + d.as_secs() as i64));
        h
    }

    fn up(&self) -> PathBuf {
        self.parent.join(STATE_SUBDIR)
    }

    fn stage_with(&self, binary: &[u8], manifest: &[u8], sig: &[u8]) {
        let req = serde_json::to_vec(&Request {
            job_id: JOB.into(),
            confirm_within_sec: 180,
        })
        .unwrap();
        for (name, data) in [
            (FILE_REQUEST, req.as_slice()),
            (FILE_NEXT, binary),
            (FILE_MANIFEST, manifest),
            (FILE_SIGNATURE, sig),
        ] {
            std::fs::write(self.up().join(name), data).unwrap();
        }
    }

    fn stage(&self) {
        let m = manifest_for(200, NEW_BIN);
        self.stage_with(NEW_BIN, &m, &self.key.sign(&m));
    }

    /// 让第 n 次重启时「新进程」写出 healthy。
    fn healthy_on_restart(&self, at: usize) {
        let parent = self.parent.clone();
        *self.svc.on_restart.borrow_mut() = Some(Box::new(move |n| {
            if n == at {
                write_healthy(&parent);
            }
            Ok(())
        }));
    }

    fn result(&self) -> UpgradeResult {
        let st = StateDir::open(&self.parent).unwrap();
        serde_json::from_slice(&st.read(FILE_RESULT, MAX_SMALL_FILE_BYTES).unwrap()).unwrap()
    }

    fn bin_is(&self, want: &[u8]) {
        assert_eq!(std::fs::read(&self.bin).unwrap(), want);
    }

    fn work_empty(&self) {
        let n = std::fs::read_dir(&self.work).map_or(0, |d| d.count());
        assert_eq!(n, 0, "工作区应已清空");
    }

    fn staging_cleared(&self, keep_result: bool) {
        for name in [
            FILE_REQUEST,
            FILE_NEXT,
            FILE_MANIFEST,
            FILE_SIGNATURE,
            FILE_APPLYING,
            FILE_HEALTHY,
        ] {
            assert!(!self.up().join(name).exists(), "暂存目录还有 {name}");
        }
        assert_eq!(self.up().join(FILE_RESULT).exists(), keep_result);
    }
}

fn write_healthy(parent: &Path) {
    let st = StateDir::open(parent).unwrap();
    let m = serde_json::to_vec(&Marker {
        job_id: JOB.into(),
        sha256: sha256_hex(NEW_BIN),
    })
    .unwrap();
    st.write(FILE_HEALTHY, &m).unwrap();
}

#[test]
fn success() {
    let e = Env::new();
    e.healthy_on_restart(1);
    e.stage();
    e.helper().run().unwrap();
    e.bin_is(NEW_BIN);
    assert_eq!(
        std::fs::read(format!("{}.prev", e.bin.display())).unwrap(),
        OLD_BIN
    );
    e.staging_cleared(false);
    e.work_empty();
    assert_eq!(e.svc.restarts.get(), 1);
}

/// 验收用例二：二进制摘要与清单不符 → sha256_mismatch，现有程序不动、不重启。
#[test]
fn manifest_hash_mismatch_rejected() {
    let e = Env::new();
    let m = manifest_for(200, NEW_BIN);
    e.stage_with(b"tampered-binary", &m, &e.key.sign(&m));
    e.helper().run().unwrap();
    e.bin_is(OLD_BIN);
    assert_eq!(e.svc.restarts.get(), 0);
    let r = e.result();
    assert_eq!(
        (r.phase.as_str(), r.reason_code.as_str()),
        (PHASE_FAILED, REASON_SHA256_MISMATCH)
    );
    assert_eq!(r.job_id, JOB);
    e.staging_cleared(true);
    e.work_empty();
}

/// 验收用例一（助手侧）：签名错 → signature_invalid，不替换。
#[test]
fn bad_signature_rejected_by_helper() {
    let e = Env::new();
    let m = manifest_for(200, NEW_BIN);
    e.stage_with(NEW_BIN, &m, &TestKey::random().sign(&m));
    e.helper().run().unwrap();
    e.bin_is(OLD_BIN);
    assert_eq!(e.svc.restarts.get(), 0);
    assert_eq!(e.result().reason_code, REASON_SIGNATURE_INVALID);
}

/// 验收用例三：替换后新程序起不来（重启失败）→ 装回旧程序，结局 apply_failed。
#[test]
fn replace_failure_rolls_back_to_old() {
    let e = Env::new();
    *e.svc.on_restart.borrow_mut() = Some(Box::new(|n| {
        if n == 1 {
            Err("新程序启动失败".into())
        } else {
            Ok(())
        }
    }));
    e.stage();
    e.helper().run().unwrap();
    e.bin_is(OLD_BIN);
    assert_eq!(e.svc.restarts.get(), 2, "装回旧版后要再重启一次");
    let r = e.result();
    assert_eq!(
        (r.phase.as_str(), r.reason_code.as_str()),
        (PHASE_FAILED, REASON_APPLY_FAILED)
    );
    assert!(r.detail.contains("重启失败"), "{}", r.detail);
    e.work_empty();
}

/// 验收用例三之二：新程序起来了但时限内没连上面板 → 装回旧程序，ROLLED_BACK / confirm_timeout。
#[test]
fn confirm_timeout_rolls_back_to_old() {
    let e = Env::new();
    e.stage();
    e.helper().run().unwrap();
    e.bin_is(OLD_BIN);
    assert_eq!(e.svc.restarts.get(), 2);
    let r = e.result();
    assert_eq!(
        (r.phase.as_str(), r.reason_code.as_str()),
        (PHASE_ROLLED_BACK, REASON_CONFIRM_TIMEOUT)
    );
    assert!(r.detail.contains("180 秒"), "{}", r.detail);
    e.work_empty();
}

#[test]
fn rollback_fails_when_prev_missing() {
    let e = Env::new();
    let bin = e.bin.clone();
    *e.svc.on_restart.borrow_mut() = Some(Box::new(move |n| {
        if n == 1 {
            let _ = std::fs::remove_file(format!("{}.prev", bin.display()));
            Err("boom".into())
        } else {
            Ok(())
        }
    }));
    e.stage();
    e.helper().run().unwrap();
    e.bin_is(NEW_BIN);
    assert_eq!(e.result().reason_code, REASON_ROLLBACK_FAILED);
}

/// 暂存 applying 写不了：不重启，直接装回旧版（Go TestHelper_MarkerWriteFailsRollsBackWithoutRestart）。
#[test]
fn marker_write_fails_rolls_back_without_restart() {
    let e = Env::new();
    e.stage();
    std::fs::create_dir_all(e.up().join(".applying.tmp").join("x")).unwrap();
    e.helper().run().unwrap();
    assert_eq!(e.svc.restarts.get(), 0);
    e.bin_is(OLD_BIN);
    let r = e.result();
    assert_eq!(r.reason_code, REASON_APPLY_FAILED);
    assert!(r.detail.contains("确认标记"), "{}", r.detail);
    e.work_empty();
}

#[test]
fn noop_without_request_or_state_dir() {
    let e = Env::new();
    e.helper().run().unwrap();
    assert_eq!(e.svc.restarts.get(), 0);
    let mut h = e.helper();
    h.state_parent = e.parent.join("missing");
    h.run().unwrap();
    e.bin_is(OLD_BIN);
}

#[test]
fn invalid_request_dropped_silently() {
    let e = Env::new();
    e.stage();
    std::fs::write(e.up().join(FILE_REQUEST), br#"{"job_id":"../x"}"#).unwrap();
    e.helper().run().unwrap();
    e.bin_is(OLD_BIN);
    assert!(!e.up().join(FILE_RESULT).exists());
    assert!(!e.up().join(FILE_NEXT).exists());
    e.work_empty();
}

#[test]
fn serial_not_newer_rejected() {
    let e = Env::new();
    let m = manifest_for(100, NEW_BIN);
    e.stage_with(NEW_BIN, &m, &e.key.sign(&m));
    e.helper().run().unwrap();
    e.bin_is(OLD_BIN);
    assert_eq!(e.result().reason_code, REASON_SERIAL_NOT_NEWER);
}

/// 被打断后续做：已换上新版、还没确认 → 补一次确认窗口；新进程写了 healthy 即成功。
#[test]
fn resume_installed_confirms() {
    let e = Env::new();
    std::fs::write(&e.bin, NEW_BIN).unwrap();
    std::fs::write(format!("{}.prev", e.bin.display()), OLD_BIN).unwrap();
    let h = e.helper();
    crate::fsops::ensure_work_dir(&e.work).unwrap();
    h.save_record(&WorkRecord {
        job_id: JOB.into(),
        target_sha256: sha256_hex(NEW_BIN),
        prev_sha256: sha256_hex(OLD_BIN),
        confirm_within_sec: 60,
        started_at: 1,
        stage: STAGE_INSTALLED.into(),
        ..WorkRecord::default()
    })
    .unwrap();
    e.healthy_on_restart(1);
    h.run().unwrap();
    e.bin_is(NEW_BIN);
    assert_eq!(e.svc.restarts.get(), 1);
    e.work_empty();
}

/// 续做过一次还没 healthy → 不再给窗口，直接回退。
#[test]
fn resume_twice_rolls_back() {
    let e = Env::new();
    std::fs::write(&e.bin, NEW_BIN).unwrap();
    std::fs::write(format!("{}.prev", e.bin.display()), OLD_BIN).unwrap();
    let h = e.helper();
    crate::fsops::ensure_work_dir(&e.work).unwrap();
    h.save_record(&WorkRecord {
        job_id: JOB.into(),
        target_sha256: sha256_hex(NEW_BIN),
        prev_sha256: sha256_hex(OLD_BIN),
        stage: STAGE_INSTALLED.into(),
        resumed: true,
        ..WorkRecord::default()
    })
    .unwrap();
    h.run().unwrap();
    e.bin_is(OLD_BIN);
    assert_eq!(e.result().reason_code, REASON_CONFIRM_TIMEOUT);
}

#[cfg(unix)]
#[test]
fn state_dir_symlink_refused() {
    let e = Env::new();
    let real = e.parent.parent().unwrap().join("real-upgrade");
    std::fs::create_dir_all(&real).unwrap();
    std::fs::remove_dir_all(e.up()).unwrap();
    std::os::unix::fs::symlink(&real, e.up()).unwrap();
    let m = manifest_for(200, NEW_BIN);
    for (name, data) in [
        (FILE_REQUEST, br#"{"job_id":"j1"}"#.to_vec()),
        (FILE_NEXT, NEW_BIN.to_vec()),
        (FILE_MANIFEST, m.clone()),
    ] {
        std::fs::write(real.join(name), data).unwrap();
    }
    assert!(e.helper().run().is_err());
    e.bin_is(OLD_BIN);
    assert!(real.join(FILE_REQUEST).exists());
}

#[cfg(unix)]
#[test]
fn staged_symlink_and_hardlink_refused() {
    let e = Env::new();
    e.stage();
    let secret = e.parent.parent().unwrap().join("secret");
    std::fs::write(&secret, NEW_BIN).unwrap();
    // next 换成符号链接：拷贝失败 → apply_failed
    std::fs::remove_file(e.up().join(FILE_NEXT)).unwrap();
    std::os::unix::fs::symlink(&secret, e.up().join(FILE_NEXT)).unwrap();
    e.helper().run().unwrap();
    e.bin_is(OLD_BIN);
    assert_eq!(e.result().reason_code, REASON_APPLY_FAILED);
    // next 是硬链接：同样拒
    let e = Env::new();
    e.stage();
    std::fs::remove_file(e.up().join(FILE_NEXT)).unwrap();
    std::fs::hard_link(&secret, e.up().join(FILE_NEXT)).unwrap();
    e.helper().run().unwrap();
    e.bin_is(OLD_BIN);
    assert!(e.result().detail.contains("硬链接"));
}
