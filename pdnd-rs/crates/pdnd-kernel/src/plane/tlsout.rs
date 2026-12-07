//! 中转出站的客户端 TLS（Go 版 `outbound/tls.go`）：现在只有 `http` 出站用（HTTPS 代理，先 TLS 再 CONNECT）。
//!
//! 键名同 Go（与 sing-box 出站 tls 段一致）：嵌套的 `tls` 对象（`enabled` 缺省为开），或平铺的 `tls: true`；
//! `server_name` / `sni`、`alpn`（数组或单个字符串）、`insecure` / `allow_insecure` / `skip_cert_verify`、
//! `certificate`（PEM，或 base64 的 DER；配了就只信它，不再信系统根证书）。最低 TLS 1.2。
//!
//! 与 Go 的差异：
//! - 不支持 uTLS 指纹（`fingerprint` / `utls`）：没有纯 Rust 实现。配了整表拒绝并说明原因，
//!   不悄悄退回标准栈（Go 对认不出的指纹也是报错，理由相同：配了没生效而没人知道）。
//! - 上游是 IP 且没配 SNI：Go 把 ServerName 留空，校验证书时直接报错（只有 insecure 能连）；
//!   这里按 IP 校验证书（不发 SNI），证书带这个 IP 的 SAN 就能连，不带照样失败。
//!
//! `certificate` 当根证书池用（同 Go `RootCAs`）。对端叶证书与其中一张逐字节相同时照 Go x509 `Verify`：
//! 链就是它自己，只查有效期、主机名、EKU，不查 CA 标志与签名链——`openssl req -x509` 默认带 CA:TRUE 的自签证书
//! Go 能连，webpki 会按「CA 证书当叶证书」拒掉，见 `Pinned`。

use std::io;
use std::sync::{Arc, OnceLock};

use base64::Engine as _;
use serde_json::Value;
use tokio::net::TcpStream;
use tokio_rustls::TlsConnector;
use tokio_rustls::client::TlsStream;
use tokio_rustls::rustls::client::danger::{
    HandshakeSignatureValid, ServerCertVerified, ServerCertVerifier,
};
use tokio_rustls::rustls::client::{WebPkiServerVerifier, verify_server_name};
use tokio_rustls::rustls::crypto::{self, CryptoProvider};
use tokio_rustls::rustls::pki_types::pem::PemObject;
use tokio_rustls::rustls::pki_types::{CertificateDer, ServerName, UnixTime};
use tokio_rustls::rustls::server::ParsedCertificate;
use tokio_rustls::rustls::{
    self, CertificateError, ClientConfig, DigitallySignedStruct, RootCertStore,
};
use x509_parser::prelude::{ASN1Time, FromDer, X509Certificate};

use super::{Raw, text, truthy};
use crate::target::Target;

/// 解析好的 TLS 参数：连上游后在这条 TCP 上握手。
pub(super) struct TlsOut {
    connector: TlsConnector,
    name: ServerName<'static>,
}

pub(super) fn provider() -> Arc<CryptoProvider> {
    Arc::new(crypto::ring::default_provider())
}

/// 系统根证书只读一次（读不出也不报错：真连的时候校验失败，错误里写明是证书问题）。
pub(super) fn system_roots() -> Arc<RootCertStore> {
    static ROOTS: OnceLock<Arc<RootCertStore>> = OnceLock::new();
    ROOTS
        .get_or_init(|| {
            let mut roots = RootCertStore::empty();
            let found = rustls_native_certs::load_native_certs();
            let (ok, _) = roots.add_parsable_certificates(found.certs);
            if ok == 0 {
                tracing::warn!("没有读到系统根证书，HTTPS 代理与 hy3 出站的证书校验会失败");
            }
            Arc::new(roots)
        })
        .clone()
}

/// Go `Strings`：数组取非空字符串，单个字符串当一项。
fn strings(m: &Raw, key: &str) -> Vec<String> {
    match m.get(key) {
        Some(Value::String(s)) if !s.trim().is_empty() => vec![s.trim().to_owned()],
        Some(Value::Array(a)) => a
            .iter()
            .filter_map(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(str::to_owned)
            .collect(),
        _ => Vec::new(),
    }
}

fn flag(m: &Raw, key: &str) -> bool {
    m.get(key).is_some_and(truthy)
}

/// `certificate`：PEM 或 base64 的 DER，至少一张证书。返回解析出的证书（原样）与根证书池。
fn custom_roots(raw: &str) -> Result<(Vec<CertificateDer<'static>>, RootCertStore), String> {
    let certs: Vec<CertificateDer<'static>> = if raw.contains("BEGIN") {
        CertificateDer::pem_slice_iter(raw.as_bytes())
            .collect::<Result<_, _>>()
            .map_err(|e| format!("certificate 的 PEM 解析失败: {e}"))?
    } else {
        let der = base64::engine::general_purpose::STANDARD
            .decode(raw)
            .map_err(|e| format!("certificate 既不是 PEM 也不是 base64: {e}"))?;
        vec![CertificateDer::from(der)]
    };
    let mut roots = RootCertStore::empty();
    let (ok, _) = roots.add_parsable_certificates(certs.clone());
    if ok == 0 {
        return Err("certificate 解析不出任何证书".into());
    }
    Ok((certs, roots))
}

impl TlsOut {
    /// 从出站 settings 读 TLS 段；没开返回 None。`server` 是上游地址（没配 SNI 时用它）。
    pub(super) fn parse(m: &Raw, server: &Target) -> Result<Option<Self>, String> {
        let (src, enabled) = match m.get("tls") {
            Some(Value::Object(o)) => (o, o.get("enabled").is_none_or(truthy)),
            Some(v) => (m, truthy(v)),
            None => (m, false),
        };
        if !enabled {
            return Ok(None);
        }
        let mut fp = text(src, "fingerprint");
        if fp.is_empty() {
            fp = text(src, "utls");
        }
        if !fp.is_empty() {
            return Err(format!(
                "Rust 版 pdnd 不支持 uTLS 指纹（{:?}，没有纯 Rust 实现）；去掉 fingerprint / utls 用标准 TLS",
                fp.to_ascii_lowercase()
            ));
        }
        let mut sni = text(src, "server_name");
        if sni.is_empty() {
            sni = text(src, "sni");
        }
        let insecure =
            flag(src, "insecure") || flag(src, "allow_insecure") || flag(src, "skip_cert_verify");
        let cert = text(src, "certificate");
        let custom = if cert.is_empty() {
            None
        } else {
            Some(custom_roots(&cert)?)
        };

        let name = if sni.is_empty() {
            match server {
                Target::Ip(a) => ServerName::IpAddress(a.ip().to_canonical().into()),
                Target::Domain(h, _) => ServerName::try_from(h.clone())
                    .map_err(|_| format!("上游地址 {h:?} 不能当 TLS 服务器名"))?,
            }
        } else {
            ServerName::try_from(sni.clone()).map_err(|_| format!("server_name {sni:?} 不合法"))?
        };

        let p = provider();
        let builder = ClientConfig::builder_with_provider(p.clone())
            .with_safe_default_protocol_versions()
            .map_err(|e| format!("TLS 配置: {e}"))?;
        let mut cfg = match custom {
            _ if insecure => builder
                .dangerous()
                .with_custom_certificate_verifier(Arc::new(AnyCert(p)))
                .with_no_client_auth(),
            Some((certs, roots)) => {
                let inner = WebPkiServerVerifier::builder_with_provider(Arc::new(roots), p)
                    .build()
                    .map_err(|e| format!("certificate: {e}"))?;
                builder
                    .dangerous()
                    .with_custom_certificate_verifier(Arc::new(Pinned { certs, inner }))
                    .with_no_client_auth()
            }
            None => builder
                .with_root_certificates(system_roots())
                .with_no_client_auth(),
        };
        cfg.alpn_protocols = strings(src, "alpn")
            .into_iter()
            .map(String::into_bytes)
            .collect();
        Ok(Some(Self {
            connector: TlsConnector::from(Arc::new(cfg)),
            name,
        }))
    }

    /// 在连上的 TCP 上握手。
    pub(super) async fn connect(&self, s: TcpStream) -> io::Result<TlsStream<TcpStream>> {
        self.connector
            .connect(self.name.clone(), s)
            .await
            .map_err(|e| io::Error::new(e.kind(), format!("TLS 握手失败: {e}")))
    }
}

/// 配了 `certificate`：对端叶证书与配置里某张逐字节相同时按 Go x509 对「叶证书就在根池里」的处理
/// （链只有它自己）：有效期、主机名（只看 SAN，同 Go）、EKU（没有、any 或含 serverAuth）都要过，
/// webpki 解析不了的关键扩展照样拒；不查 CA 标志与签名链。其余照常交 webpki 按根证书池校验。
/// 握手签名两条路都照常验：对端得持有这张证书的私钥。
#[derive(Debug)]
struct Pinned {
    certs: Vec<CertificateDer<'static>>,
    inner: Arc<WebPkiServerVerifier>,
}

impl Pinned {
    fn same_as_root(
        end: &CertificateDer<'_>,
        name: &ServerName<'_>,
        now: UnixTime,
    ) -> Result<(), rustls::Error> {
        let bad = |e: CertificateError| rustls::Error::InvalidCertificate(e);
        verify_server_name(&ParsedCertificate::try_from(end)?, name)?;
        let (_, c) =
            X509Certificate::from_der(end).map_err(|_| bad(CertificateError::BadEncoding))?;
        let at = i64::try_from(now.as_secs())
            .ok()
            .and_then(|t| ASN1Time::from_timestamp(t).ok())
            .ok_or_else(|| bad(CertificateError::BadEncoding))?;
        let v = c.validity();
        if at < v.not_before {
            return Err(bad(CertificateError::NotValidYet));
        }
        if at > v.not_after {
            return Err(bad(CertificateError::Expired));
        }
        match c.extended_key_usage() {
            Ok(None) => Ok(()),
            Ok(Some(e)) if e.value.any || e.value.server_auth => Ok(()),
            Ok(Some(_)) => Err(bad(CertificateError::InvalidPurpose)),
            Err(_) => Err(bad(CertificateError::BadEncoding)),
        }
    }
}

impl ServerCertVerifier for Pinned {
    fn verify_server_cert(
        &self,
        end: &CertificateDer<'_>,
        mid: &[CertificateDer<'_>],
        name: &ServerName<'_>,
        ocsp: &[u8],
        now: UnixTime,
    ) -> Result<ServerCertVerified, rustls::Error> {
        if self.certs.iter().any(|c| c.as_ref() == end.as_ref()) {
            Self::same_as_root(end, name, now)?;
            return Ok(ServerCertVerified::assertion());
        }
        self.inner.verify_server_cert(end, mid, name, ocsp, now)
    }

    fn verify_tls12_signature(
        &self,
        message: &[u8],
        cert: &CertificateDer<'_>,
        dss: &DigitallySignedStruct,
    ) -> Result<HandshakeSignatureValid, rustls::Error> {
        self.inner.verify_tls12_signature(message, cert, dss)
    }

    fn verify_tls13_signature(
        &self,
        message: &[u8],
        cert: &CertificateDer<'_>,
        dss: &DigitallySignedStruct,
    ) -> Result<HandshakeSignatureValid, rustls::Error> {
        self.inner.verify_tls13_signature(message, cert, dss)
    }

    fn supported_verify_schemes(&self) -> Vec<rustls::SignatureScheme> {
        self.inner.supported_verify_schemes()
    }
}

/// insecure：不校验证书链与名字；握手签名照常验（对端得持有它出示的证书的私钥）。
#[derive(Debug)]
pub(super) struct AnyCert(pub(super) Arc<CryptoProvider>);

impl ServerCertVerifier for AnyCert {
    fn verify_server_cert(
        &self,
        _end: &CertificateDer<'_>,
        _mid: &[CertificateDer<'_>],
        _name: &ServerName<'_>,
        _ocsp: &[u8],
        _now: UnixTime,
    ) -> Result<ServerCertVerified, rustls::Error> {
        Ok(ServerCertVerified::assertion())
    }

    fn verify_tls12_signature(
        &self,
        message: &[u8],
        cert: &CertificateDer<'_>,
        dss: &DigitallySignedStruct,
    ) -> Result<HandshakeSignatureValid, rustls::Error> {
        crypto::verify_tls12_signature(
            message,
            cert,
            dss,
            &self.0.signature_verification_algorithms,
        )
    }

    fn verify_tls13_signature(
        &self,
        message: &[u8],
        cert: &CertificateDer<'_>,
        dss: &DigitallySignedStruct,
    ) -> Result<HandshakeSignatureValid, rustls::Error> {
        crypto::verify_tls13_signature(
            message,
            cert,
            dss,
            &self.0.signature_verification_algorithms,
        )
    }

    fn supported_verify_schemes(&self) -> Vec<rustls::SignatureScheme> {
        self.0.signature_verification_algorithms.supported_schemes()
    }
}
