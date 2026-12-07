//! 发布清单与校验四步（Go 版 `upgrade/manifest.go`）。

use std::collections::BTreeMap;

use serde::{Deserialize, Serialize};

use crate::keyring::Keyring;
use crate::{Error, MAX_MANIFEST_BYTES, REASON_MANIFEST_INVALID, REASON_SERIAL_NOT_NEWER};

/// 单个目标架构的发布文件名与期望摘要。
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Artifact {
    #[serde(default)]
    pub file: String,
    #[serde(default)]
    pub sha256: String,
}

/// 发布清单（原字节是签名对象，不重新序列化）。
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Manifest {
    #[serde(default)]
    pub schema: i64,
    #[serde(default)]
    pub version: String,
    #[serde(default)]
    pub serial: u64,
    #[serde(default)]
    pub artifacts: BTreeMap<String, Artifact>,
}

/// 签名文件 `manifest.json.sig`。
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct SignatureFile {
    #[serde(default)]
    pub key_id: String,
    #[serde(default)]
    pub sig: String,
}

fn invalid(detail: impl Into<String>) -> Error {
    Error::new(REASON_MANIFEST_INVALID, detail)
}

fn is_sha256_hex(s: &str) -> bool {
    s.len() == 64
        && s.bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
}

fn is_file_name(s: &str) -> bool {
    (1..=128).contains(&s.len())
        && s.bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b'-'))
}

/// 解析并校验清单：≤ 64 KiB、恰好一个 JSON 对象、schema=1、version 非空且 ≤ 64 字节、serial>0、artifacts 非空且每项合规。
pub fn parse_manifest(raw: &[u8]) -> Result<Manifest, Error> {
    if raw.len() as u64 > MAX_MANIFEST_BYTES {
        return Err(invalid(format!(
            "发布清单超过最大大小限制（{MAX_MANIFEST_BYTES} 字节）"
        )));
    }
    let mut it = serde_json::Deserializer::from_slice(raw).into_iter::<Manifest>();
    let m = match it.next() {
        Some(Ok(m)) => m,
        Some(Err(e)) => return Err(invalid(format!("解析清单 JSON 失败: {e}"))),
        None => return Err(invalid("解析清单 JSON 失败: EOF")),
    };
    if it.next().is_some() {
        return Err(invalid("清单 JSON 后面存在多余内容"));
    }
    if m.schema != 1 {
        return Err(invalid(format!(
            "清单 schema 版本不合规（期望 1，实际 {}）",
            m.schema
        )));
    }
    if m.version.is_empty() || m.version.len() > 64 {
        return Err(invalid(format!(
            "清单 version 为空或超过 64 字节: {:?}",
            m.version
        )));
    }
    if m.serial == 0 {
        return Err(invalid("清单 serial 必须大于 0"));
    }
    if m.artifacts.is_empty() {
        return Err(invalid("清单 artifacts 为空"));
    }
    for (arch, art) in &m.artifacts {
        if !is_sha256_hex(&art.sha256) {
            return Err(invalid(format!(
                "架构 {arch} 的 sha256 格式不合规（须为 64 位小写十六进制）: {}",
                art.sha256
            )));
        }
        if !is_file_name(&art.file) {
            return Err(invalid(format!("架构 {arch} 的文件名不合规: {}", art.file)));
        }
    }
    Ok(m)
}

/// 架构键：`linux-` + Go 的 GOARCH 名（`linux-amd64`、`linux-arm64`）。
#[must_use]
pub fn arch_key(goarch: &str) -> String {
    format!("linux-{goarch}")
}

/// 本机架构的 Go 名：清单沿用 Go 的命名，两版发布物同一份清单。
#[must_use]
pub fn local_goarch() -> &'static str {
    match std::env::consts::ARCH {
        "x86_64" => "amd64",
        "aarch64" => "arm64",
        "x86" => "386",
        "arm" => "arm",
        other => other,
    }
}

impl Manifest {
    /// 本机架构对应的发布项。
    pub fn artifact(&self, goarch: &str) -> Result<Artifact, Error> {
        let key = arch_key(goarch);
        self.artifacts
            .get(&key)
            .cloned()
            .ok_or_else(|| invalid(format!("清单里没有 {key}")))
    }
}

/// 节点进程与 root 助手共用的校验四步，顺序固定：验签 → 解析 → 本机架构 → serial（dev 构建 serial=0 一律拒）。
pub fn check(
    k: &Keyring,
    manifest: &[u8],
    sig: &[u8],
    build_serial: u64,
    goarch: &str,
) -> Result<(Manifest, Artifact), Error> {
    k.verify(manifest, sig)?;
    let m = parse_manifest(manifest)?;
    let art = m.artifact(goarch)?;
    if build_serial == 0 {
        return Err(Error::new(
            REASON_SERIAL_NOT_NEWER,
            "当前为开发构建（buildSerial=0），不接受在线升级",
        ));
    }
    if m.serial <= build_serial {
        return Err(Error::new(
            REASON_SERIAL_NOT_NEWER,
            format!(
                "清单版本 serial ({}) 不大于本机构建 serial ({build_serial})",
                m.serial
            ),
        ));
    }
    Ok((m, art))
}
