//! 内置 ed25519 发版公钥（Go 版 `upgrade/keyring.go`）。

use std::collections::BTreeMap;

use base64::Engine;
use ring::signature::{ED25519, UnparsedPublicKey};
use sha2::{Digest, Sha256};

use crate::manifest::SignatureFile;
use crate::{Error, MAX_SIGNATURE_BYTES, REASON_SIGNATURE_INVALID};

/// 编进二进制的公钥文件（文件名, 内容），由 build.rs 从 `pdnd/upgrade/keys/*.pub` 生成。
const BUILTIN_KEYS: &[(&str, &str)] = include!(concat!(env!("OUT_DIR"), "/builtin_keys.rs"));

/// 公钥集合，以 key_id 为索引。
#[derive(Debug, Clone, Default)]
pub struct Keyring {
    keys: BTreeMap<String, [u8; 32]>,
}

/// key_id = hex(sha256(公钥 32 字节))[:16]。
#[must_use]
pub fn key_id(pub_key: &[u8; 32]) -> String {
    hex::encode(Sha256::digest(pub_key))[..16].to_owned()
}

/// 去掉首尾空白后按标准 base64 解码，必须正好 32 字节。
pub fn parse_public_key(text: &str) -> Result<[u8; 32], String> {
    let data = base64::engine::general_purpose::STANDARD
        .decode(text.trim())
        .map_err(|e| format!("base64 解码失败: {e}"))?;
    <[u8; 32]>::try_from(data.as_slice())
        .map_err(|_| format!("公钥长度错误: 期望 32 字节，实际 {} 字节", data.len()))
}

/// 内置公钥环；没有任何 .pub 时为空（一切升级 signature_invalid）。
pub fn builtin_keyring() -> Result<Keyring, String> {
    let mut k = Keyring::default();
    for (name, text) in BUILTIN_KEYS {
        let pk =
            parse_public_key(text).map_err(|e| format!("解析公钥文件 keys/{name} 失败: {e}"))?;
        k.insert(pk);
    }
    Ok(k)
}

fn sig_err(detail: impl Into<String>) -> Error {
    Error::new(REASON_SIGNATURE_INVALID, detail)
}

impl Keyring {
    /// 由给定公钥构造（测试与工具用）。
    #[must_use]
    pub fn from_keys(keys: &[[u8; 32]]) -> Self {
        let mut k = Self::default();
        for pk in keys {
            k.insert(*pk);
        }
        k
    }

    fn insert(&mut self, pk: [u8; 32]) {
        self.keys.insert(key_id(&pk), pk);
    }

    #[must_use]
    pub fn len(&self) -> usize {
        self.keys.len()
    }

    #[must_use]
    pub fn is_empty(&self) -> bool {
        self.keys.is_empty()
    }

    /// 验清单签名；任何一步失败都是 signature_invalid（同 Go 的检查顺序与文案）。
    pub fn verify(&self, manifest: &[u8], sig_file: &[u8]) -> Result<(), Error> {
        if sig_file.len() as u64 > MAX_SIGNATURE_BYTES {
            return Err(sig_err(format!(
                "签名文件超过最大大小限制（{MAX_SIGNATURE_BYTES} 字节）"
            )));
        }
        if self.keys.is_empty() {
            return Err(sig_err("内置公钥环为空，无法验证升级签名"));
        }
        let s: SignatureFile = serde_json::from_slice(sig_file)
            .map_err(|e| sig_err(format!("签名文件不是合法的 JSON: {e}")))?;
        if s.key_id.len() != 16
            || !s
                .key_id
                .bytes()
                .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
        {
            return Err(sig_err(format!(
                "签名 key_id 格式不合规（须为 16 位小写十六进制）: {}",
                s.key_id
            )));
        }
        let raw = base64::engine::general_purpose::STANDARD
            .decode(&s.sig)
            .map_err(|e| sig_err(format!("签名 base64 解码失败: {e}")))?;
        if raw.len() != 64 {
            return Err(sig_err(format!(
                "签名长度不合规: 期望 64 字节，实际 {} 字节",
                raw.len()
            )));
        }
        let pk = self
            .keys
            .get(&s.key_id)
            .ok_or_else(|| sig_err(format!("未知的签名 key_id: {}", s.key_id)))?;
        UnparsedPublicKey::new(&ED25519, pk)
            .verify(manifest, &raw)
            .map_err(|_| sig_err("ed25519 签名校验失败"))
    }
}

#[cfg(test)]
pub(crate) fn builtin_key_files() -> &'static [(&'static str, &'static str)] {
    BUILTIN_KEYS
}
