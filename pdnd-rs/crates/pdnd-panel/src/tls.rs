//! 两种 TLS 配置：接入时只信指纹匹配的那张 CA（不信系统根）；会话时 mTLS，按身份目录里的 CA 校验面板。

use std::sync::Arc;

use anyhow::{Context, Result, anyhow, bail};
use rustls::client::WebPkiServerVerifier;
use rustls::client::danger::{HandshakeSignatureValid, ServerCertVerified, ServerCertVerifier};
use rustls::crypto::{CryptoProvider, verify_tls12_signature, verify_tls13_signature};
use rustls::pki_types::{CertificateDer, PrivateKeyDer, ServerName, UnixTime};
use rustls::{ClientConfig, DigitallySignedStruct, RootCertStore, SignatureScheme};

use crate::fingerprint::ca_fingerprint;
use crate::identity::Identity;

pub(crate) fn provider() -> Arc<CryptoProvider> {
    Arc::new(rustls::crypto::ring::default_provider())
}

fn builder() -> Result<rustls::ConfigBuilder<ClientConfig, rustls::WantsVerifier>> {
    Ok(ClientConfig::builder_with_provider(provider())
        .with_protocol_versions(&[&rustls::version::TLS13])?)
}

fn finish(mut cfg: ClientConfig) -> Arc<ClientConfig> {
    // gRPC 走 HTTP/2，面板（grpc-go）要求 ALPN 协商到 h2。
    cfg.alpn_protocols = vec![b"h2".to_vec()];
    Arc::new(cfg)
}

/// 接入用：不带客户端证书，按 CA 指纹钉住面板。握手完成前校验，不过就中止，令牌不会发出。
pub(crate) fn pinned_config(fp: &str) -> Result<Arc<ClientConfig>> {
    let verifier = PinnedVerifier {
        fp: fp.to_owned(),
        provider: provider(),
    };
    let cfg = builder()?
        .dangerous()
        .with_custom_certificate_verifier(Arc::new(verifier))
        .with_no_client_auth();
    Ok(finish(cfg))
}

/// 会话用：信身份目录 ca.pem 里的 CA，出示客户端证书。
pub(crate) fn session_config(id: &Identity) -> Result<Arc<ClientConfig>> {
    let mut roots = RootCertStore::empty();
    for ca in id.ca_certs()? {
        roots.add(ca).context("CA 证书加不进信任库")?;
    }
    let cfg = builder()?
        .with_root_certificates(roots)
        .with_client_auth_cert(id.cert_chain()?, id.private_key()?)
        .context("客户端证书与私钥不可用")?;
    Ok(finish(cfg))
}

/// 私钥对应的 SPKI（DER），用来核对证书与私钥是否配套。
pub(crate) fn key_spki(key: &PrivateKeyDer<'static>) -> Result<Vec<u8>> {
    let signer = provider()
        .key_provider
        .load_private_key(key.clone_key())
        .map_err(|e| anyhow!("私钥不可用: {e}"))?;
    let spki = signer
        .public_key()
        .ok_or_else(|| anyhow!("取不出私钥的公钥"))?;
    Ok(spki.to_vec())
}

#[derive(Debug)]
struct PinnedVerifier {
    fp: String,
    provider: Arc<CryptoProvider>,
}

impl ServerCertVerifier for PinnedVerifier {
    fn verify_server_cert(
        &self,
        end_entity: &CertificateDer<'_>,
        intermediates: &[CertificateDer<'_>],
        server_name: &ServerName<'_>,
        ocsp_response: &[u8],
        now: UnixTime,
    ) -> Result<ServerCertVerified, rustls::Error> {
        // 在面板发来的链里找指纹匹配的 CA，再只用它校验叶子的主机名与用途（与 Go 版 verifyPinnedChain 同口径）。
        let ca = std::iter::once(end_entity)
            .chain(intermediates.iter())
            .find(|c| ca_fingerprint(c).as_deref() == Some(self.fp.as_str()))
            .ok_or_else(|| rustls::Error::General("面板证书链里没有指纹匹配的 CA".into()))?;
        let mut roots = RootCertStore::empty();
        roots
            .add(ca.clone().into_owned())
            .map_err(|e| rustls::Error::General(format!("CA 证书不可用: {e}")))?;
        let inner =
            WebPkiServerVerifier::builder_with_provider(Arc::new(roots), self.provider.clone())
                .build()
                .map_err(|e| rustls::Error::General(format!("建校验器失败: {e}")))?;
        inner.verify_server_cert(end_entity, intermediates, server_name, ocsp_response, now)
    }

    fn verify_tls12_signature(
        &self,
        message: &[u8],
        cert: &CertificateDer<'_>,
        dss: &DigitallySignedStruct,
    ) -> Result<HandshakeSignatureValid, rustls::Error> {
        verify_tls12_signature(
            message,
            cert,
            dss,
            &self.provider.signature_verification_algorithms,
        )
    }

    fn verify_tls13_signature(
        &self,
        message: &[u8],
        cert: &CertificateDer<'_>,
        dss: &DigitallySignedStruct,
    ) -> Result<HandshakeSignatureValid, rustls::Error> {
        verify_tls13_signature(
            message,
            cert,
            dss,
            &self.provider.signature_verification_algorithms,
        )
    }

    fn supported_verify_schemes(&self) -> Vec<SignatureScheme> {
        self.provider
            .signature_verification_algorithms
            .supported_schemes()
    }
}

/// 面板主机名转 rustls 的 ServerName（IP 走 IP SAN）。
pub(crate) fn server_name(host: &str) -> Result<ServerName<'static>> {
    match ServerName::try_from(host.to_owned()) {
        Ok(n) => Ok(n),
        Err(_) => bail!("面板主机名 {host:?} 不合法"),
    }
}
