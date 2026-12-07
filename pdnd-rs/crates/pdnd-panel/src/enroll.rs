//! 接入：一次性令牌 + 本地生成的 CSR 换客户端证书。与 Go 版 `pdnd/panel/enroll.go` 同口径：
//! 按 CA 指纹钉住面板；接入日志 `enroll.json` 在发请求之前落盘，崩溃或回包丢失后同令牌重跑沿用同一 request_id 与同一份 CSR。

use std::net::IpAddr;
use std::path::PathBuf;
use std::time::Duration;

use anyhow::{Context, Result, anyhow, bail};
use base64::Engine;
use base64::engine::general_purpose::STANDARD as B64;
use rcgen::{CertificateParams, DistinguishedName, KeyPair, PKCS_ECDSA_P256_SHA256};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use x509_parser::prelude::{FromDer, X509CertificationRequest};

use crate::DEFAULT_PANEL_PORT;
use crate::connector::connect;
use crate::fingerprint::{bundle_has_ca, parse_ca_fingerprint};
use crate::fsutil::{ensure_private_dir, write_file_atomic};
use crate::identity::{
    CA_FILE, CERT_FILE, Identity, KEY_FILE, SERVER_ID_FILE, build_identity, load_identity,
    stage_and_promote,
};
use crate::nodev1::enrollment_service_client::EnrollmentServiceClient;
use crate::nodev1::{EnrollRequest, HostInfo};
use crate::tls::{key_spki, pinned_config};

const JOURNAL_FILE: &str = "enroll.json";
const JOURNAL_FORMAT: u32 = 2;

/// 接入参数。
pub struct EnrollOptions {
    /// 面板节点通道地址 host[:port]。
    pub panel: String,
    /// 安装命令里给的 CA 指纹 `sha256:<hex>`。
    pub ca_fingerprint: String,
    /// 一次性令牌：不打印、不进错误信息、不落盘（日志只存哈希）。
    pub token: String,
    pub dir: PathBuf,
    pub agent_version: String,
    pub host: Option<HostInfo>,
    /// 单次 RPC 上限。
    pub timeout: Duration,
}

/// 接入日志，字段与 Go 版相同（csr_der 是标准 base64）。
#[derive(Serialize, Deserialize)]
struct Journal {
    format: u32,
    panel: String,
    ca_sha256: String,
    token_sha256: String,
    request_id: String,
    key_pem: String,
    csr_der: String,
    created_at: String,
}

/// 用一次性令牌接入面板，成功后身份写进 `dir` 并返回。
pub async fn enroll(o: EnrollOptions) -> Result<Identity> {
    let token = o.token.trim();
    if token.is_empty() {
        bail!("接入令牌为空");
    }
    let fp = parse_ca_fingerprint(&o.ca_fingerprint)?;
    let (hostport, host) = panel_host(&o.panel)?;
    ensure_private_dir(&o.dir)?;

    let journal = load_or_create_journal(&o.dir, &hostport, &fp, token)?;
    let csr_der = B64.decode(&journal.csr_der)?;
    let req = EnrollRequest {
        token: token.to_owned(),
        csr_der,
        request_id: journal.request_id.clone(),
        host: o.host.clone(),
        agent_version: o.agent_version.clone(),
    };
    let timeout = if o.timeout.is_zero() {
        Duration::from_secs(30)
    } else {
        o.timeout
    };
    let call = async {
        let channel = connect(&hostport, &host, pinned_config(&fp)?, timeout).await?;
        let resp = EnrollmentServiceClient::new(channel)
            .enroll(req)
            .await
            .map_err(|s| anyhow!("面板拒绝接入: {} {}", s.code(), s.message()))?;
        Ok::<_, anyhow::Error>(resp.into_inner())
    };
    let resp = tokio::time::timeout(timeout, call)
        .await
        .map_err(|_| anyhow!("接入请求超时"))
        .and_then(|r| r)
        // 日志留着：同令牌重跑沿用同一个 request_id，面板若已签发会返回同一张证书。
        .context("接入请求失败（可用同一令牌重跑）")?;

    if !bundle_has_ca(&resp.ca_bundle_pem, &fp) {
        bail!("面板返回的 CA 与安装命令里的指纹不符");
    }
    build_identity(
        &o.dir,
        resp.server_id.clone(),
        resp.cert_chain_pem.clone(),
        resp.ca_bundle_pem.clone(),
        journal.key_pem.clone().into_bytes(),
    )
    .context("面板返回的证书不可用")?;
    let server_id_line = format!("{}\n", resp.server_id);
    stage_and_promote(
        &o.dir,
        &[
            (CERT_FILE, &resp.cert_chain_pem),
            (CA_FILE, &resp.ca_bundle_pem),
            (KEY_FILE, journal.key_pem.as_bytes()),
            (SERVER_ID_FILE, server_id_line.as_bytes()),
        ],
    )?;
    match std::fs::remove_file(o.dir.join(JOURNAL_FILE)) {
        Ok(()) => {}
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
        Err(e) => return Err(e.into()),
    }
    load_identity(&o.dir)
}

/// 读出同一次接入（面板、指纹、令牌都相同）的日志；没有或不是同一次就新建并先落盘。
fn load_or_create_journal(
    dir: &std::path::Path,
    hostport: &str,
    fp: &str,
    token: &str,
) -> Result<Journal> {
    let path = dir.join(JOURNAL_FILE);
    let token_hash = hex::encode(Sha256::digest(token.as_bytes()));
    match std::fs::read(&path) {
        Ok(body) => {
            if let Ok(j) = serde_json::from_slice::<Journal>(&body)
                && j.format == JOURNAL_FORMAT
                && j.panel == hostport
                && j.ca_sha256 == fp
                && j.token_sha256 == token_hash
                && !j.request_id.is_empty()
                && csr_matches_key(&j.csr_der, &j.key_pem).is_ok()
            {
                return Ok(j);
            }
        }
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
        Err(e) => return Err(e.into()),
    }
    // CN 留空：接入时还不知道 server_id。CSR 只在这里生成一次，之后重试原样重发。
    let key = KeyPair::generate_for(&PKCS_ECDSA_P256_SHA256)?;
    let mut params = CertificateParams::new(Vec::<String>::new())?;
    params.distinguished_name = DistinguishedName::new();
    let csr = params.serialize_request(&key)?;
    let j = Journal {
        format: JOURNAL_FORMAT,
        panel: hostport.to_owned(),
        ca_sha256: fp.to_owned(),
        token_sha256: token_hash,
        request_id: uuid::Uuid::new_v4().to_string(),
        key_pem: key.serialize_pem(),
        csr_der: B64.encode(csr.der()),
        created_at: time::OffsetDateTime::now_utc()
            .format(&time::format_description::well_known::Rfc3339)?,
    };
    write_file_atomic(&path, &serde_json::to_vec(&j)?)?;
    Ok(j)
}

/// 日志里的 CSR 公钥就是日志里私钥的公钥；不符的日志作废重建。
fn csr_matches_key(csr_b64: &str, key_pem: &str) -> Result<()> {
    let der = B64.decode(csr_b64)?;
    let (_, csr) =
        X509CertificationRequest::from_der(&der).map_err(|e| anyhow!("CSR 解析失败: {e}"))?;
    let key: rustls::pki_types::PrivateKeyDer<'static> =
        rustls::pki_types::pem::PemObject::from_pem_slice(key_pem.as_bytes())
            .map_err(|e| anyhow!("私钥解析失败: {e}"))?;
    if csr.certification_request_info.subject_pki.raw != key_spki(&key)?.as_slice() {
        bail!("CSR 的公钥与私钥不配");
    }
    Ok(())
}

/// 补缺省端口，返回拨号用的 host:port 与主机部分（IPv6 去方括号），与 Go 版 `PanelHost` 同口径。
pub fn panel_host(addr: &str) -> Result<(String, String)> {
    let addr = addr.trim();
    if addr.is_empty() {
        bail!("面板地址为空");
    }
    if addr.contains("://") || addr.chars().any(|c| "/?#@ ".contains(c)) {
        bail!("面板地址 {addr:?} 应为 host 或 host:port");
    }
    let (host, port) = split_host_port(addr)?;
    if host.is_empty() {
        bail!("面板地址 {addr:?} 缺主机");
    }
    if port.is_empty() {
        bail!("面板地址 {addr:?} 缺端口");
    }
    let hostport = if host.contains(':') {
        format!("[{host}]:{port}")
    } else {
        format!("{host}:{port}")
    };
    Ok((hostport, host))
}

fn split_host_port(addr: &str) -> Result<(String, String)> {
    if let Some(rest) = addr.strip_prefix('[') {
        let Some((h, tail)) = rest.split_once(']') else {
            bail!("面板地址 {addr:?} 不合法");
        };
        let port = match tail {
            "" => DEFAULT_PANEL_PORT.to_owned(),
            t => t
                .strip_prefix(':')
                .ok_or_else(|| anyhow!("面板地址 {addr:?} 不合法"))?
                .to_owned(),
        };
        return Ok((h.to_owned(), port));
    }
    match addr.matches(':').count() {
        0 => Ok((addr.to_owned(), DEFAULT_PANEL_PORT.to_owned())),
        1 => {
            let (h, p) = addr.split_once(':').unwrap_or((addr, ""));
            Ok((h.to_owned(), p.to_owned()))
        }
        // 不带方括号的多个冒号只能是裸 IPv6。
        _ => match addr.parse::<IpAddr>() {
            Ok(_) => Ok((addr.to_owned(), DEFAULT_PANEL_PORT.to_owned())),
            Err(_) => bail!("面板地址 {addr:?} 不合法"),
        },
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn panel_host_matches_go() {
        let ok = |a: &str| panel_host(a).unwrap();
        assert_eq!(
            ok("panel.example"),
            ("panel.example:9443".into(), "panel.example".into())
        );
        assert_eq!(
            ok("panel.example:17443"),
            ("panel.example:17443".into(), "panel.example".into())
        );
        assert_eq!(
            ok("192.0.2.1"),
            ("192.0.2.1:9443".into(), "192.0.2.1".into())
        );
        assert_eq!(
            ok("2001:db8::1"),
            ("[2001:db8::1]:9443".into(), "2001:db8::1".into())
        );
        assert_eq!(
            ok("[2001:db8::1]"),
            ("[2001:db8::1]:9443".into(), "2001:db8::1".into())
        );
        assert_eq!(
            ok("[2001:db8::1]:8443"),
            ("[2001:db8::1]:8443".into(), "2001:db8::1".into())
        );
        for bad in ["", "https://x", "x/y", "a@b", ":9443", "x:", "a:b:c"] {
            assert!(panel_host(bad).is_err(), "{bad:?} 应被拒");
        }
    }

    #[test]
    fn journal_is_reused_for_same_token_and_replaced_otherwise() {
        let dir = std::env::temp_dir().join(format!("pdnd-rs-journal-{}", uuid::Uuid::new_v4()));
        ensure_private_dir(&dir).unwrap();
        let fp = format!("sha256:{}", "ab".repeat(32));
        let a = load_or_create_journal(&dir, "p:9443", &fp, "tok").unwrap();
        let b = load_or_create_journal(&dir, "p:9443", &fp, "tok").unwrap();
        assert_eq!(a.request_id, b.request_id);
        assert_eq!(a.csr_der, b.csr_der);
        let c = load_or_create_journal(&dir, "p:9443", &fp, "other").unwrap();
        assert_ne!(a.request_id, c.request_id);
        assert!(
            !String::from_utf8(std::fs::read(dir.join(JOURNAL_FILE)).unwrap())
                .unwrap()
                .contains("other")
        );
        std::fs::remove_dir_all(&dir).unwrap();
    }
}
