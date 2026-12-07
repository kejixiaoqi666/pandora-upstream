//! 入站证书自动申请与续期（cert_mode acme），同 Go 版 `pdnd/certs` + `acme_config.go`：
//! 按配置文档里 cert_mode=acme 的标识符（域名或 IP）向 ACME CA 申请证书（IP 用 shortlived 档），
//! 落盘复用、按 ARI 续期、失败退避，经 [`CertSource`] 交给内核按握手取用。私钥与账户密钥只在本机。
//!
//! ACME 客户端用纯 Rust 的 instant-acme；HTTP-01 在本机 80（`http_port`）临时应答；
//! DNS-01 经托管商 API 写 TXT（见 `dns01`）。

mod der;
mod dns01;
mod issuer;
mod manager;
pub mod reason;
mod schedule;
mod store;

#[cfg(test)]
mod fake_ca;
#[cfg(test)]
mod tests;

use std::path::PathBuf;
use std::sync::Arc;
use std::time::SystemTime;

use pdnd_reality::rustls::sign::CertifiedKey;

pub use dns01::provider_names;
// 证书需求、状况与配置解析和编排层共用一份（pdnd-node `certs`，同 Go 放在 core 里三方共认）
pub use manager::Manager;
pub use pdnd_node::certs::{
    CERT_PENDING_PREFIX, CertStatus, CertWant, DnsChallenge, inbound_cert_want, is_acme,
    is_cert_pending, normalize_identifier, pending_error,
};
pub use schedule::PROFILE_SHORTLIVED;

/// Let's Encrypt 生产目录（`directory_url` 留空时用）。
pub const LETS_ENCRYPT: &str = "https://acme-v02.api.letsencrypt.org/directory";

/// 证书管理的配置；只有 `dir` 必填（同 Go `certs.Options`）。
#[derive(Clone, Default)]
pub struct Options {
    /// `<cache_dir>/acme`（每个面板一个目录）
    pub dir: PathBuf,
    /// 空 = Let's Encrypt 生产
    pub directory_url: String,
    /// HTTP-01 本机监听端口；0 = 80
    pub http_port: u16,
    /// 额外信任的 CA（PEM，`acme.ca_file` 的内容）；空 = 只信系统根
    pub ca_pem: Vec<u8>,
    /// 只给测试：只信 `ca_pem`、不叠系统根
    pub(crate) roots_only: bool,
    /// 只给测试：DNS-01 写完 TXT 后不等传播
    pub(crate) dns_no_wait: bool,
    /// 只给测试：注入时钟
    pub(crate) now: Option<Arc<dyn Fn() -> SystemTime + Send + Sync>>,
    /// 只给测试：注入 DNS 托管商
    pub(crate) dns_override: Option<Arc<dyn dns01::Provider>>,
}

impl std::fmt::Debug for Options {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Options")
            .field("dir", &self.dir)
            .field("directory_url", &self.directory_url)
            .field("http_port", &self.http_port)
            .finish_non_exhaustive()
    }
}

/// `acme` 配置段的形状检查（同 Go `acmeConfig.validate`）：directory_url 只收 https 完整地址。
pub fn validate_directory_url(s: &str) -> Result<(), String> {
    let s = s.trim();
    if s.is_empty() {
        return Ok(());
    }
    match s.parse::<http::Uri>() {
        Ok(u) if u.scheme_str() == Some("https") && u.host().is_some_and(|h| !h.is_empty()) => {
            Ok(())
        }
        _ => Err("acme.directory_url 必须是 https:// 开头的完整地址".into()),
    }
}

/// 内核按握手取证书的来源（同 Go `core.CertSource`）：只做无阻塞读。
pub trait CertSource: Send + Sync {
    fn certificate(&self, identifier: &str) -> Option<Arc<CertifiedKey>>;
}

/// 内核取 acme 证书的全局来源（同 Go 把 `core.CertSource` 交给内核）；节点编排起证书管理后设一次。
/// 一个进程接多个面板时由编排层把各面板的管理器合成一个来源再设。
static SOURCE: std::sync::RwLock<Option<Arc<dyn CertSource>>> = std::sync::RwLock::new(None);

/// 设置（或清掉）内核取 acme 证书的来源。已起的入站继续用起时拿到的来源。
pub fn set_cert_source(src: Option<Arc<dyn CertSource>>) {
    *SOURCE.write().unwrap_or_else(|e| e.into_inner()) = src;
}

pub(crate) fn cert_source() -> Option<Arc<dyn CertSource>> {
    SOURCE.read().unwrap_or_else(|e| e.into_inner()).clone()
}

/// 错误详情里的凭据值抹成 `***`（同 Go `scrubSecrets`：只抹 6 个字符以上的值）。
pub(crate) fn scrub_secrets(text: &str, dns: Option<&DnsChallenge>) -> String {
    let mut out = text.to_owned();
    if let Some(dns) = dns {
        for v in dns.env.values() {
            if v.trim().len() >= 6 {
                out = out.replace(v.as_str(), "***");
            }
        }
    }
    out
}
