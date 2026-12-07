//! 节点在线升级（Go 版 `pdnd/upgrade`）：从面板接收签名发布清单、签名与下载地址，在节点端下载、校验并替换二进制。
//!
//! 信任根是编进二进制的 ed25519 发版公钥（与 Go 版共用 `pdnd/upgrade/keys/*.pub`）。面板给的地址、摘要、清单都只当搬运工：
//! 节点进程（pandora 用户，[`Agent`]）与 root 助手（[`Helper`]，`upgrade-apply`）各自独立做完整的验签、架构核对与 serial 检查。
//! 文件格式、原因码、路径与 Go 版一致，两边的暂存目录与结果文件可以互认。

use std::time::Duration;

use serde::{Deserialize, Serialize};

mod agent;
mod download;
mod fsops;
mod helper;
mod helper_resume;
mod keyring;
mod manifest;
mod systemctl;

#[cfg(test)]
mod agent_tests;
#[cfg(test)]
mod helper_tests;
#[cfg(test)]
mod manifest_tests;
#[cfg(test)]
pub(crate) mod testkit;

pub use agent::{Agent, StageRequest};
pub use helper::{Helper, ServiceManager};
pub use keyring::{Keyring, builtin_keyring, key_id, parse_public_key};
pub use manifest::{
    Artifact, Manifest, SignatureFile, arch_key, check, local_goarch, parse_manifest,
};
pub use systemctl::Systemctl;

// 失败原因码（与面板契约对齐，用于 UpgradeReport 及结果文件）。
pub const REASON_DOWNLOAD_FAILED: &str = "download_failed";
pub const REASON_SHA256_MISMATCH: &str = "sha256_mismatch";
pub const REASON_SIGNATURE_INVALID: &str = "signature_invalid";
pub const REASON_MANIFEST_INVALID: &str = "manifest_invalid";
pub const REASON_SERIAL_NOT_NEWER: &str = "serial_not_newer";
pub const REASON_BUSY: &str = "busy";
pub const REASON_APPLY_FAILED: &str = "apply_failed";
pub const REASON_CONFIRM_TIMEOUT: &str = "confirm_timeout";
pub const REASON_ROLLBACK_FAILED: &str = "rollback_failed";

// 结果文件里的 phase。
pub const PHASE_FAILED: &str = "FAILED";
pub const PHASE_ROLLED_BACK: &str = "ROLLED_BACK";

// 固定路径：助手只认这些，不信 request 里的任何路径。
pub const DEFAULT_STATE_PARENT: &str = "/var/lib/pandora-native";
pub const STATE_SUBDIR: &str = "upgrade";
pub const DEFAULT_STATE_DIR: &str = "/var/lib/pandora-native/upgrade";
pub const DEFAULT_WORK_DIR: &str = "/var/lib/pandora-native-upgrade";
pub const DEFAULT_BIN_PATH: &str = "/usr/local/bin/pandora-native";
pub const DEFAULT_PATH_UNIT: &str = "/etc/systemd/system/pandora-native-upgrade.path";
pub const MAIN_UNIT: &str = "pandora-native.service";

// 目录里的文件名（暂存目录与工作区共用）。
pub const FILE_REQUEST: &str = "request";
pub const FILE_NEXT: &str = "next";
pub const FILE_NEXT_TMP: &str = "next.tmp";
pub const FILE_MANIFEST: &str = "manifest.json";
pub const FILE_SIGNATURE: &str = "manifest.json.sig";
pub const FILE_APPLYING: &str = "applying";
pub const FILE_HEALTHY: &str = "healthy";
pub const FILE_RESULT: &str = "result";

// 大小上限。
pub const MAX_BINARY_BYTES: u64 = 128 << 20;
pub const MAX_MANIFEST_BYTES: u64 = 64 << 10;
pub const MAX_SIGNATURE_BYTES: u64 = 4 << 10;
pub const MAX_SMALL_FILE_BYTES: u64 = 4 << 10;

/// 带原因码的升级错误；detail 是面向维护者的中文短句，不含机密。
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Error {
    pub code: &'static str,
    pub detail: String,
}

impl Error {
    pub fn new(code: &'static str, detail: impl Into<String>) -> Self {
        Self {
            code,
            detail: detail.into(),
        }
    }
}

impl std::fmt::Display for Error {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        if self.detail.is_empty() {
            f.write_str(self.code)
        } else {
            write!(f, "{}: {}", self.code, self.detail)
        }
    }
}

impl std::error::Error for Error {}

/// 暂存目录 `request`：节点进程最后写，path 单元据此拉起助手。
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Request {
    pub job_id: String,
    pub confirm_within_sec: u32,
}

/// 暂存目录 `result`：助手在失败或回退时写。
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct UpgradeResult {
    pub job_id: String,
    pub phase: String,
    pub reason_code: String,
    pub detail: String,
}

/// `applying` 与 `healthy` 共用的格式。
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Marker {
    pub job_id: String,
    pub sha256: String,
}

/// job_id 合法：`^[A-Za-z0-9-]{1,64}$`。
#[must_use]
pub fn valid_job_id(s: &str) -> bool {
    !s.is_empty() && s.len() <= 64 && s.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'-')
}

/// 等新进程连上面板的时限：0 → 180 秒，小于 30 → 30，大于 300 → 300。
#[must_use]
pub fn clamp_confirm(sec: u32) -> Duration {
    Duration::from_secs(match sec {
        0 => 180,
        1..30 => 30,
        301.. => 300,
        s => u64::from(s),
    })
}

/// 构建时注入的 serial（`PDND_BUILD_SERIAL`，同 Go 的 `-X main.buildSerial`）；没注入或不是正整数为 0（dev 构建）。
#[must_use]
pub fn parse_build_serial(s: Option<&str>) -> u64 {
    s.and_then(|v| v.trim().parse().ok()).unwrap_or(0)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn job_id_and_clamp() {
        assert!(valid_job_id("550e8400-e29b-41d4-a716-446655440000"));
        assert!(!valid_job_id(""));
        assert!(!valid_job_id("a/b"));
        assert!(!valid_job_id(&"a".repeat(65)));
        assert_eq!(clamp_confirm(0), Duration::from_secs(180));
        assert_eq!(clamp_confirm(5), Duration::from_secs(30));
        assert_eq!(clamp_confirm(120), Duration::from_secs(120));
        assert_eq!(clamp_confirm(9999), Duration::from_secs(300));
        assert_eq!(parse_build_serial(Some(" 1700000000 ")), 1_700_000_000);
        assert_eq!(parse_build_serial(Some("dev")), 0);
        assert_eq!(parse_build_serial(None), 0);
        assert_eq!(Error::new(REASON_BUSY, "").to_string(), "busy");
        assert_eq!(Error::new(REASON_BUSY, "x").to_string(), "busy: x");
    }
}
