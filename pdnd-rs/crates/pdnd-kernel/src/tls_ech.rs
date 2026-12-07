//! 入站 ECH 密钥（`ech_keys`），同 Go 版 `inbound_tls_ech.go` 的 `inboundECHKeys` / `applyInboundECH`：
//! - 缺省、null、空数组都当没配；不是数组、超过 8 个、单项不是对象都报错。
//! - `config`：标准 base64 的单个 ECHConfig，版本必须是 0xfe0d、长度字段与实际一致。
//! - `private_key`：标准 base64，32 字节；`send_as_retry`：可选布尔，拒绝 ECH 时把该配置发给客户端重试。
//! - 开了 ECH 的入站只接受 TLS 1.3。
//!
//! 服务端 ECH 由仓库内打了补丁的 rustls（`vendor/rustls`）实现，HPKE 用 rustls 自带的 aws-lc 实现。
//! 与 Go 的差别：配置里的 HPKE 套件本地一个都不支持时（Go 只支持 X25519 KEM），这里装入站就报错，
//! Go 要到握手时才失败。

use std::sync::Arc;

use base64::Engine;
use pdnd_reality::rustls;
use rustls::server::{EchServerConfig, EchServerKey};

type Raw = serde_json::Map<String, serde_json::Value>;

/// 入站允许的最多 ECH 密钥数，同 Go 版 `maxInboundECHKeys`。
const MAX_KEYS: usize = 8;

/// 解析 `ech_keys`；没配返回 None。
pub(crate) fn parse(raw: &Raw) -> Result<Option<Arc<EchServerConfig>>, String> {
    let keys = keys(raw)?;
    if keys.is_empty() {
        return Ok(None);
    }
    EchServerConfig::new(keys, rustls::crypto::aws_lc_rs::hpke::ALL_SUPPORTED_SUITES)
        .map(|c| Some(Arc::new(c)))
        .map_err(|e| format!("ech_keys: {e}"))
}

fn keys(raw: &Raw) -> Result<Vec<EchServerKey>, String> {
    let Some(val) = raw.get("ech_keys").filter(|v| !v.is_null()) else {
        return Ok(Vec::new());
    };
    let items = val.as_array().ok_or("ech_keys must be an array")?;
    if items.len() > MAX_KEYS {
        return Err(format!("ech_keys exceeds maximum count of {MAX_KEYS}"));
    }
    let b64 = base64::engine::general_purpose::STANDARD;
    let mut out = Vec::with_capacity(items.len());
    for (i, item) in items.iter().enumerate() {
        let item = item
            .as_object()
            .ok_or_else(|| format!("ech_keys[{i}]: must be an object"))?;
        let text = |k: &str| {
            item.get(k)
                .and_then(serde_json::Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty())
        };
        let cfg = text("config")
            .ok_or_else(|| format!("ech_keys[{i}]: config must be a non-empty string"))?;
        let cfg = b64
            .decode(cfg)
            .map_err(|e| format!("ech_keys[{i}]: config base64 decode: {e}"))?;
        if cfg.len() < 4 {
            return Err(format!("ech_keys[{i}]: config is too short"));
        }
        if u16::from_be_bytes([cfg[0], cfg[1]]) != 0xfe0d {
            return Err(format!("ech_keys[{i}]: config version must be 0xfe0d"));
        }
        if usize::from(u16::from_be_bytes([cfg[2], cfg[3]])) != cfg.len() - 4 {
            return Err(format!("ech_keys[{i}]: config length mismatch"));
        }
        let key = text("private_key")
            .ok_or_else(|| format!("ech_keys[{i}]: private_key must be a non-empty string"))?;
        let key = b64
            .decode(key)
            .map_err(|e| format!("ech_keys[{i}]: private_key base64 decode: {e}"))?;
        if key.len() != 32 {
            return Err(format!(
                "ech_keys[{i}]: private_key must be 32 bytes, got {}",
                key.len()
            ));
        }
        let send_as_retry = match item.get("send_as_retry") {
            None | Some(serde_json::Value::Null) => false,
            Some(v) => v
                .as_bool()
                .ok_or_else(|| format!("ech_keys[{i}]: send_as_retry must be a boolean"))?,
        };
        out.push(EchServerKey {
            config: cfg,
            private_key: key,
            send_as_retry,
        });
    }
    Ok(out)
}

#[cfg(test)]
#[path = "tls_ech_tests.rs"]
mod tests;
