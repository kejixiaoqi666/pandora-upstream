//! 身份目录：`ca.pem cert.pem key.pem server_id`，整套替换走 `next/` + `ready` 标记再逐个 rename，
//! 与 Go 版 `stageAndPromote` / `promoteStaged` 同一套文件约定（Rust 版能直接读 Go 版接入出来的目录）。

use std::fs;
use std::path::{Path, PathBuf};

use anyhow::{Context, Result, anyhow, bail};
use rustls::RootCertStore;
use rustls::pki_types::pem::PemObject;
use rustls::pki_types::{CertificateDer, PrivateKeyDer, UnixTime};
use rustls::server::WebPkiClientVerifier;
use x509_parser::extensions::GeneralName;
use x509_parser::prelude::{FromDer, X509Certificate};

use crate::fingerprint::ca_fingerprint;
use crate::fsutil::{ensure_private_dir, write_file_atomic};
use crate::tls::{key_spki, provider};

pub(crate) const CA_FILE: &str = "ca.pem";
pub(crate) const CERT_FILE: &str = "cert.pem";
pub(crate) const KEY_FILE: &str = "key.pem";
pub(crate) const SERVER_ID_FILE: &str = "server_id";
const NEXT_DIR: &str = "next";
const READY_MARKER: &str = "ready";
const PROMOTE_ORDER: [&str; 4] = [KEY_FILE, CERT_FILE, CA_FILE, SERVER_ID_FILE];

/// 接入后的服务器身份。
#[derive(Clone)]
pub struct Identity {
    pub dir: PathBuf,
    pub server_id: String,
    cert_chain_pem: Vec<u8>,
    ca_pem: Vec<u8>,
    key_pem: Vec<u8>,
    /// 客户端证书到期时间（Unix 秒）。
    pub not_after_unix: i64,
}

impl Identity {
    pub(crate) fn cert_chain(&self) -> Result<Vec<CertificateDer<'static>>> {
        let certs: Vec<_> = CertificateDer::pem_slice_iter(&self.cert_chain_pem)
            .collect::<Result<_, _>>()
            .map_err(|e| anyhow!("cert.pem 解析失败: {e}"))?;
        if certs.is_empty() {
            bail!("cert.pem 里没有证书");
        }
        Ok(certs)
    }

    pub(crate) fn ca_certs(&self) -> Result<Vec<CertificateDer<'static>>> {
        let cas: Vec<_> = CertificateDer::pem_slice_iter(&self.ca_pem)
            .filter_map(Result::ok)
            .filter(|c| ca_fingerprint(c).is_some())
            .collect();
        if cas.is_empty() {
            bail!("ca.pem 里没有 CA 证书");
        }
        Ok(cas)
    }

    pub(crate) fn private_key(&self) -> Result<PrivateKeyDer<'static>> {
        PrivateKeyDer::from_pem_slice(&self.key_pem).map_err(|e| anyhow!("key.pem 解析失败: {e}"))
    }
}

/// 读身份目录（先补完或丢弃上次没做完的替换），并校验证书、私钥、CA 三者配套。
pub fn load_identity(dir: &Path) -> Result<Identity> {
    promote_staged(dir)?;
    let read = |name: &str| -> Result<Vec<u8>> {
        fs::read(dir.join(name)).with_context(|| format!("读身份文件 {name}（还没接入？）"))
    };
    let server_id = String::from_utf8(read(SERVER_ID_FILE)?)?.trim().to_owned();
    build_identity(
        dir,
        server_id,
        read(CERT_FILE)?,
        read(CA_FILE)?,
        read(KEY_FILE)?,
    )
}

/// 校验一套身份：server_id 是 UUID；证书与私钥配套；叶子由 CA 签、用途 clientAuth；URI SAN 是本服务器。
pub(crate) fn build_identity(
    dir: &Path,
    server_id: String,
    cert_chain_pem: Vec<u8>,
    ca_pem: Vec<u8>,
    key_pem: Vec<u8>,
) -> Result<Identity> {
    uuid::Uuid::parse_str(&server_id).context("server_id 不是合法 UUID")?;
    let id = Identity {
        dir: dir.to_owned(),
        server_id,
        cert_chain_pem,
        ca_pem,
        key_pem,
        not_after_unix: 0,
    };
    let chain = id.cert_chain()?;
    let leaf_der = &chain[0];
    let (_, leaf) =
        X509Certificate::from_der(leaf_der).map_err(|e| anyhow!("叶子证书解析失败: {e}"))?;
    if leaf.public_key().raw != key_spki(&id.private_key()?)?.as_slice() {
        bail!("证书与私钥不匹配");
    }

    let mut roots = RootCertStore::empty();
    for ca in id.ca_certs()? {
        roots.add(ca)?;
    }
    let verifier = WebPkiClientVerifier::builder_with_provider(roots.into(), provider())
        .build()
        .map_err(|e| anyhow!("建校验器失败: {e}"))?;
    verifier
        .verify_client_cert(leaf_der, &chain[1..], UnixTime::now())
        .map_err(|e| anyhow!("客户端证书不由 ca.pem 签发或用途不对: {e}"))?;

    let want = format!("spiffe://pandora/server/{}", id.server_id);
    let uri_ok = leaf
        .subject_alternative_name()
        .ok()
        .flatten()
        .is_some_and(|san| {
            san.value
                .general_names
                .iter()
                .any(|g| matches!(g, GeneralName::URI(u) if *u == want))
        });
    if !uri_ok {
        bail!("证书的 URI SAN 不是 {want}");
    }
    let not_after = leaf.validity().not_after.timestamp();
    Ok(Identity {
        not_after_unix: not_after,
        ..id
    })
}

/// 续期：校验面板签回的证书与待配对的私钥，整套原子换上（server_id 不变）。
pub(crate) fn replace_identity(
    id: &Identity,
    cert_chain_pem: Vec<u8>,
    ca_pem: Vec<u8>,
    key_pem: Vec<u8>,
) -> Result<Identity> {
    let next = build_identity(
        &id.dir,
        id.server_id.clone(),
        cert_chain_pem.clone(),
        ca_pem.clone(),
        key_pem.clone(),
    )?;
    stage_and_promote(
        &id.dir,
        &[
            (CERT_FILE, &cert_chain_pem),
            (CA_FILE, &ca_pem),
            (KEY_FILE, &key_pem),
        ],
    )?;
    Ok(next)
}

/// 续期用的新私钥与 CSR（CN 写 server_id，与 Go 版 newKeyAndCSR 同口径）。私钥只在内存里，收到证书才落盘。
pub(crate) fn new_key_and_csr(server_id: &str) -> Result<(String, Vec<u8>)> {
    let key = rcgen::KeyPair::generate_for(&rcgen::PKCS_ECDSA_P256_SHA256)?;
    let mut params = rcgen::CertificateParams::new(Vec::<String>::new())?;
    let mut dn = rcgen::DistinguishedName::new();
    dn.push(rcgen::DnType::CommonName, server_id);
    params.distinguished_name = dn;
    let csr = params.serialize_request(&key)?;
    Ok((key.serialize_pem(), csr.der().to_vec()))
}

/// 把一整套文件先写进 `next/`、写 `ready` 标记，再逐个 rename 到位。
pub(crate) fn stage_and_promote(dir: &Path, files: &[(&str, &[u8])]) -> Result<()> {
    let next = dir.join(NEXT_DIR);
    let _ = fs::remove_dir_all(&next);
    ensure_private_dir(&next)?;
    for (name, body) in files {
        write_file_atomic(&next.join(name), body)?;
    }
    write_file_atomic(&next.join(READY_MARKER), b"1\n")?;
    promote_staged(dir)
}

/// 完成（或丢弃）上次没做完的 stage_and_promote：有 ready 标记就按序 rename，没有就整个丢掉 `next/`。
fn promote_staged(dir: &Path) -> Result<()> {
    let next = dir.join(NEXT_DIR);
    let ready = next.join(READY_MARKER);
    if !ready.exists() {
        if next.exists() {
            fs::remove_dir_all(&next)?;
        }
        return Ok(());
    }
    for name in PROMOTE_ORDER {
        let src = next.join(name);
        if src.exists() {
            fs::rename(&src, dir.join(name))?;
        }
    }
    let _ = fs::remove_file(&ready);
    let _ = fs::remove_dir_all(&next);
    Ok(())
}
