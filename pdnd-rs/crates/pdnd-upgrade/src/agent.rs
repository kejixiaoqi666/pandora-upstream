//! 节点进程侧（Go 版 `upgrade/agent.go`）：在 pandora 用户的暂存目录里验签、下载并最后写 request，供 path 单元拉起助手。

use std::io::Write;
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering};

use crate::download::{Downloader, parse_url, scheme_allowed};
use crate::keyring::Keyring;
use crate::manifest::check;
use crate::*;

/// 面板下发的一次暂存升级请求。
#[derive(Debug, Clone, Default)]
pub struct StageRequest {
    pub job_id: String,
    pub manifest: Vec<u8>,
    pub signature: Vec<u8>,
    pub binary_url: String,
    pub confirm_within_sec: u32,
}

pub struct Agent {
    pub dir: PathBuf,
    pub keyring: Keyring,
    pub build_serial: u64,
    pub goarch: String,
    pub binary_sha256: String,
    pub allow_http: bool,
    /// 0 即 128 MiB。
    pub max_bytes: u64,
    /// 测试用的根证书；None 用系统根证书。
    pub roots: Option<Arc<rustls::RootCertStore>>,
}

impl Agent {
    fn max_bytes(&self) -> u64 {
        if self.max_bytes > 0 {
            self.max_bytes
        } else {
            MAX_BINARY_BYTES
        }
    }

    fn remove_staging_files(&self) {
        for name in [FILE_NEXT_TMP, FILE_NEXT, FILE_MANIFEST, FILE_SIGNATURE] {
            let _ = std::fs::remove_file(self.dir.join(name));
        }
    }

    /// 验签后下载二进制，原子写出 manifest、签名，最后写 request。任一步失败不留半截。
    pub async fn stage(&self, req: &StageRequest) -> Result<(), Error> {
        if !valid_job_id(&req.job_id) {
            return Err(Error::new(REASON_MANIFEST_INVALID, "任务 id 格式不对"));
        }
        if req.manifest.len() as u64 > MAX_MANIFEST_BYTES {
            return Err(Error::new(
                REASON_MANIFEST_INVALID,
                format!("发布清单超过最大大小限制（{MAX_MANIFEST_BYTES} 字节）"),
            ));
        }
        if req.signature.len() as u64 > MAX_SIGNATURE_BYTES {
            return Err(Error::new(
                REASON_SIGNATURE_INVALID,
                format!("签名文件超过最大大小限制（{MAX_SIGNATURE_BYTES} 字节）"),
            ));
        }
        create_dir_0700(&self.dir)
            .map_err(|e| Error::new(REASON_DOWNLOAD_FAILED, format!("建暂存目录失败：{e}")))?;
        for name in [FILE_REQUEST, FILE_APPLYING] {
            if std::fs::symlink_metadata(self.dir.join(name)).is_ok() {
                return Err(Error::new(REASON_BUSY, "已有一次升级在进行"));
            }
        }
        let (m, art) = check(
            &self.keyring,
            &req.manifest,
            &req.signature,
            self.build_serial,
            &self.goarch,
        )?;
        let u = parse_url(&req.binary_url)?;
        if !scheme_allowed(u.scheme_str(), self.allow_http) || u.host().is_none_or(str::is_empty) {
            return Err(Error::new(REASON_DOWNLOAD_FAILED, "下载地址必须是 https"));
        }

        self.remove_staging_files();
        let r = self.stage_files(req, &art.sha256).await;
        if r.is_err() {
            self.remove_staging_files();
        } else {
            tracing::info!(job_id = %req.job_id, version = %m.version, serial = m.serial, "升级暂存完成");
        }
        r
    }

    async fn stage_files(&self, req: &StageRequest, want: &str) -> Result<(), Error> {
        let dl_fail = |d: String| Error::new(REASON_DOWNLOAD_FAILED, d);
        let tmp = self.dir.join(FILE_NEXT_TMP);
        let d = Downloader {
            allow_http: self.allow_http,
            roots: self.roots.clone(),
        };
        let digest = d.fetch(&req.binary_url, &tmp, self.max_bytes()).await?;
        if digest != want {
            return Err(Error::new(
                REASON_SHA256_MISMATCH,
                "下载的二进制摘要与清单不符",
            ));
        }
        std::fs::rename(&tmp, self.dir.join(FILE_NEXT))
            .map_err(|e| dl_fail(format!("重命名暂存二进制失败：{e}")))?;
        write_file_atomic(&self.dir, FILE_MANIFEST, &req.manifest)
            .map_err(|e| dl_fail(format!("写入清单失败：{e}")))?;
        write_file_atomic(&self.dir, FILE_SIGNATURE, &req.signature)
            .map_err(|e| dl_fail(format!("写入签名失败：{e}")))?;
        let body = serde_json::to_vec(&Request {
            job_id: req.job_id.clone(),
            confirm_within_sec: req.confirm_within_sec,
        })
        .map_err(|e| dl_fail(format!("序列化 request 失败：{e}")))?;
        write_file_atomic(&self.dir, FILE_REQUEST, &body)
            .map_err(|e| dl_fail(format!("写入 request 失败：{e}")))
    }

    /// 暂存 applying 的摘要等于本进程时写 healthy（新进程拿到 Welcome 后调）。
    pub fn mark_healthy(&self) -> Result<bool, String> {
        let data = match read_small_file(&self.dir.join(FILE_APPLYING)) {
            Ok(d) => d,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(false),
            Err(e) => return Err(e.to_string()),
        };
        let m: Marker =
            serde_json::from_slice(&data).map_err(|e| format!("解析 applying 失败: {e}"))?;
        if !valid_job_id(&m.job_id) || m.sha256.is_empty() || m.sha256 != self.binary_sha256 {
            return Ok(false);
        }
        let body = serde_json::to_vec(&m).map_err(|e| e.to_string())?;
        write_file_atomic(&self.dir, FILE_HEALTHY, &body).map_err(|e| e.to_string())?;
        Ok(true)
    }

    /// 读助手写的结果文件；没有时 None。
    pub fn result(&self) -> Result<Option<UpgradeResult>, String> {
        let data = match read_small_file(&self.dir.join(FILE_RESULT)) {
            Ok(d) => d,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(None),
            Err(e) => return Err(e.to_string()),
        };
        let r: UpgradeResult =
            serde_json::from_slice(&data).map_err(|e| format!("解析 result 失败: {e}"))?;
        if r.phase != PHASE_FAILED && r.phase != PHASE_ROLLED_BACK {
            return Err(format!("result phase 无效: {:?}", r.phase));
        }
        Ok(Some(r))
    }

    /// 磁盘上的 result 与 r 四字段一致时才删。
    pub fn remove_result(&self, r: &UpgradeResult) -> Result<(), String> {
        match self.result()? {
            Some(cur) if &cur == r => {
                std::fs::remove_file(self.dir.join(FILE_RESULT)).map_err(|e| e.to_string())
            }
            _ => Ok(()),
        }
    }
}

fn create_dir_0700(dir: &Path) -> std::io::Result<()> {
    let mut b = std::fs::DirBuilder::new();
    b.recursive(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::DirBuilderExt;
        b.mode(0o700);
    }
    b.create(dir)
}

static TMP_SEQ: AtomicU64 = AtomicU64::new(0);

/// 在 dir 下原子写 name（0644）：独占新建临时文件 → 写 → sync → 改名。
pub(crate) fn write_file_atomic(dir: &Path, name: &str, data: &[u8]) -> std::io::Result<()> {
    let tmp = dir.join(format!(
        ".{name}.tmp-{}-{}",
        std::process::id(),
        TMP_SEQ.fetch_add(1, Ordering::Relaxed)
    ));
    let r = (|| {
        let mut o = std::fs::OpenOptions::new();
        o.write(true).create_new(true);
        #[cfg(unix)]
        {
            use std::os::unix::fs::OpenOptionsExt;
            o.mode(0o644);
        }
        let mut f = o.open(&tmp)?;
        f.write_all(data)?;
        f.sync_all()?;
        drop(f);
        std::fs::rename(&tmp, dir.join(name))
    })();
    if r.is_err() {
        let _ = std::fs::remove_file(&tmp);
    }
    r
}

/// 读普通小文件（≤ 4 KiB）。
fn read_small_file(p: &Path) -> std::io::Result<Vec<u8>> {
    let md = std::fs::symlink_metadata(p)?;
    if !md.file_type().is_file() {
        return Err(std::io::Error::other(format!(
            "不是普通文件: {}",
            p.display()
        )));
    }
    if md.len() > MAX_SMALL_FILE_BYTES {
        return Err(std::io::Error::other(format!(
            "文件超过大小上限 {MAX_SMALL_FILE_BYTES} 字节"
        )));
    }
    std::fs::read(p)
}
