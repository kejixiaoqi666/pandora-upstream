//! 入站证书自动申请的主程序接线（Go 版 `acme_config.go` 的 `newCertManagerAt` 与 `tenants.go` 的 `certSourceFor`）：
//! 每个面板一个证书管理（落盘目录 `<面板状态目录>/acme`，账户、证书与吊销互不相干），
//! 内核只有一个证书来源，多个面板时合成一个：同一标识符几个面板都有证书时取到期最晚的。

use std::path::Path;
use std::sync::Arc;

use pdnd_kernel::acme::{self, CertSource, Manager};
use pdnd_kernel::rustls::pki_types::CertificateDer;
use pdnd_kernel::rustls::pki_types::pem::PemObject;
use pdnd_kernel::rustls::sign::CertifiedKey;

use crate::config::AcmeConfig;

/// 按配置建一个面板的证书管理并起后台循环（还没联网：账户等第一次下单时才注册）。
/// 建不起来（落盘目录不可写、ca_file 读不了）不拦整个进程：只记错误，这个面板的 acme 节点一直 cert_pending。
pub(crate) fn start(cfg: &AcmeConfig, state_dir: &Path, panel: &str) -> Option<Arc<Manager>> {
    let dir = state_dir.join("acme");
    match build(cfg, &dir) {
        Ok(m) => {
            tokio::spawn(m.clone().run());
            Some(m)
        }
        Err(e) => {
            tracing::error!(panel_name = %panel, dir = %dir.display(), err = %e, "自动申请证书不可用，acme 节点将一直等待证书");
            None
        }
    }
}

fn build(cfg: &AcmeConfig, dir: &Path) -> Result<Arc<Manager>, String> {
    // 只给测试的字段是私有的，不能用结构体更新语法
    let mut opts = acme::Options::default();
    opts.dir = dir.to_path_buf();
    opts.directory_url = cfg.directory_url.trim().to_owned();
    // 配置读入时已校验 0–65535
    opts.http_port = u16::try_from(cfg.http_port).unwrap_or(0);
    let path = cfg.ca_file.trim();
    if !path.is_empty() {
        let pem = std::fs::read(path).map_err(|e| format!("acme.ca_file: {e}"))?;
        let any = CertificateDer::pem_slice_iter(&pem).any(|c| c.is_ok());
        if !any {
            return Err(format!("acme.ca_file: {path} 里没有可用的 PEM 证书"));
        }
        opts.ca_pem = pem;
    }
    Manager::new(opts)
}

/// 把各面板的证书管理交给内核（没有就清掉来源）。
pub(crate) fn set_source(managers: &[Arc<Manager>]) {
    let src: Option<Arc<dyn CertSource>> = match managers {
        [] => None,
        [one] => Some(one.clone()),
        many => Some(Arc::new(Sources(many.to_vec()))),
    };
    acme::set_cert_source(src);
}

/// 多个面板的证书管理合成的一个来源：同一标识符取到期最晚的那张。
struct Sources(Vec<Arc<Manager>>);

impl CertSource for Sources {
    fn certificate(&self, identifier: &str) -> Option<Arc<CertifiedKey>> {
        self.0
            .iter()
            .filter_map(|m| {
                let key = m.certificate(identifier)?;
                Some((m.status(identifier).not_after, key))
            })
            .max_by_key(|(not_after, _)| *not_after)
            .map(|(_, key)| key)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn bad_ca_file_and_dir() {
        let tmp = tempfile::tempdir().unwrap();
        let ca = tmp.path().join("ca.pem");
        std::fs::write(&ca, "not pem").unwrap();
        let cfg = AcmeConfig {
            ca_file: ca.display().to_string(),
            ..Default::default()
        };
        let e = build(&cfg, &tmp.path().join("acme")).unwrap_err();
        assert!(e.contains("没有可用的 PEM 证书"), "{e}");
        let cfg = AcmeConfig {
            ca_file: tmp.path().join("missing.pem").display().to_string(),
            ..Default::default()
        };
        assert!(
            build(&cfg, &tmp.path().join("acme"))
                .unwrap_err()
                .starts_with("acme.ca_file: ")
        );
        // 正常：建得起来，冷启动没有证书
        let m = build(&AcmeConfig::default(), &tmp.path().join("acme")).unwrap();
        assert!(m.certificate("example.test").is_none());
        set_source(&[m.clone(), m]);
        set_source(&[]);
    }
}
