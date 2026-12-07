//! CA 指纹：`sha256:` + 小写 hex(SHA-256(CA 证书的 SPKI DER))，与 Go 版 `CAFingerprint` 同口径。

use anyhow::{Result, bail};
use rustls::pki_types::CertificateDer;
use rustls::pki_types::pem::PemObject;
use sha2::{Digest, Sha256};
use x509_parser::prelude::{FromDer, X509Certificate};

/// 校验指纹格式，返回规范化（小写）的 `sha256:<hex>`。
pub fn parse_ca_fingerprint(s: &str) -> Result<String> {
    let s = s.trim().to_ascii_lowercase();
    let Some(h) = s.strip_prefix("sha256:") else {
        bail!("CA 指纹要以 sha256: 开头");
    };
    if h.len() != 64 {
        bail!("CA 指纹应为 64 位十六进制");
    }
    if hex::decode(h).is_err() {
        bail!("CA 指纹不是十六进制");
    }
    Ok(s)
}

/// 证书是 CA 时返回它的指纹；不是 CA 或解析不了返回 None。
pub(crate) fn ca_fingerprint(der: &[u8]) -> Option<String> {
    let (_, cert) = X509Certificate::from_der(der).ok()?;
    if !cert.is_ca() {
        return None;
    }
    let sum = Sha256::digest(cert.public_key().raw);
    Some(format!("sha256:{}", hex::encode(sum)))
}

/// PEM 里有没有一张指纹为 `fp` 的 CA 证书。
pub(crate) fn bundle_has_ca(bundle_pem: &[u8], fp: &str) -> bool {
    CertificateDer::pem_slice_iter(bundle_pem)
        .filter_map(Result::ok)
        .any(|c| ca_fingerprint(&c).as_deref() == Some(fp))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parse_normalizes_and_rejects() {
        let ok = format!("SHA256:{}", "AB".repeat(32));
        assert_eq!(
            parse_ca_fingerprint(&ok).unwrap(),
            format!("sha256:{}", "ab".repeat(32))
        );
        assert!(parse_ca_fingerprint("md5:00").is_err());
        assert!(parse_ca_fingerprint(&format!("sha256:{}", "zz".repeat(32))).is_err());
        assert!(parse_ca_fingerprint("sha256:abcd").is_err());
    }
}
