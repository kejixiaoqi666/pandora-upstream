//! 证书与账户落盘，同 Go 版 `certs/store.go`（两版读写同一目录，互相认得）：
//! - `<dir>/account.json`：`{"directory_url","uri","key_pem"}`，key_pem 是 SEC1 "EC PRIVATE KEY"。
//! - `<dir>/certs/<目录名>/meta.json` 与 `bundle.pem`（私钥在前、证书链在后，一次 rename，
//!   续期中途被杀不会留下不配对的一对）。
//! - 目录 0700、文件 0600，写法是同目录临时文件 → fsync → chmod → rename。

use std::collections::HashMap;
use std::fs;
use std::io::Write;
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::time::{Duration, SystemTime};

use pdnd_reality::rustls::sign::CertifiedKey;
use serde::{Deserialize, Serialize};
use sha2::Digest;

use super::normalize_identifier;

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq)]
pub(super) struct AccountFile {
    #[serde(default)]
    pub directory_url: String,
    #[serde(default)]
    pub uri: String,
    /// 账户私钥 PEM（SEC1）
    #[serde(default)]
    pub key_pem: String,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub(super) struct CertMeta {
    pub identifier: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub profile: String,
    /// RFC 3339，同 Go time.Time 的 JSON
    #[serde(default)]
    pub not_before: String,
    #[serde(default)]
    pub not_after: String,
}

/// 读盘或刚签下来的一张证书。
#[derive(Clone)]
pub(super) struct StoredCert {
    pub meta: CertMeta,
    pub key: Arc<CertifiedKey>,
    pub not_before: SystemTime,
    pub not_after: SystemTime,
    /// 叶子证书 DER（续期时算 ARI 的证书标识）
    pub leaf: Vec<u8>,
}

impl std::fmt::Debug for StoredCert {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("StoredCert")
            .field("meta", &self.meta)
            .finish_non_exhaustive()
    }
}

#[derive(Debug, Clone)]
pub(super) struct Store {
    dir: PathBuf,
}

const BUNDLE_FILE: &str = "bundle.pem";
const META_FILE: &str = "meta.json";

impl Store {
    pub fn new(dir: &Path) -> Result<Self, String> {
        if dir.as_os_str().is_empty() {
            return Err("证书落盘目录不能为空".into());
        }
        mkdir_private(dir).map_err(|e| format!("创建证书根目录 {} 失败: {e}", dir.display()))?;
        let certs = dir.join("certs");
        mkdir_private(&certs).map_err(|e| format!("创建证书目录 {} 失败: {e}", certs.display()))?;
        Ok(Self {
            dir: dir.to_owned(),
        })
    }

    pub fn account_path(&self) -> PathBuf {
        self.dir.join("account.json")
    }

    fn certs_root(&self) -> PathBuf {
        self.dir.join("certs")
    }

    fn cert_dir(&self, id: &str) -> PathBuf {
        self.certs_root().join(dir_name(id))
    }

    pub fn load_account(&self) -> Result<Option<AccountFile>, String> {
        let path = self.account_path();
        let body = match fs::read(&path) {
            Ok(b) => b,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(None),
            Err(e) => return Err(format!("读取账户文件 {} 失败: {e}", path.display())),
        };
        serde_json::from_slice(&body)
            .map(Some)
            .map_err(|e| format!("解析账户文件 {} 失败: {e}", path.display()))
    }

    pub fn save_account(&self, a: &AccountFile) -> Result<(), String> {
        let body = serde_json::to_vec(a).map_err(|e| format!("序列化账户数据失败: {e}"))?;
        let path = self.account_path();
        write_atomic(&path, &body).map_err(|e| format!("写入账户文件 {} 失败: {e}", path.display()))
    }

    /// 读全部证书；读不了的子目录名放进第二个返回值（只告警，不影响其余）。
    pub fn load_certs(&self) -> (HashMap<String, StoredCert>, Vec<String>) {
        let mut out = HashMap::new();
        let mut skipped = Vec::new();
        let root = self.certs_root();
        let entries = match fs::read_dir(&root) {
            Ok(e) => e,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => return (out, skipped),
            Err(e) => return (out, vec![format!("{}: {e}", root.display())]),
        };
        for ent in entries.flatten() {
            if !ent.file_type().is_ok_and(|t| t.is_dir()) {
                continue;
            }
            let sub = ent.file_name().to_string_lossy().into_owned();
            match self.load_cert_dir(&sub) {
                Ok(sc) => {
                    out.insert(normalize_identifier(&sc.meta.identifier), sc);
                }
                Err(_) => skipped.push(sub),
            }
        }
        (out, skipped)
    }

    fn load_cert_dir(&self, sub: &str) -> Result<StoredCert, String> {
        let dir = self.certs_root().join(sub);
        let meta_path = dir.join(META_FILE);
        let body =
            fs::read(&meta_path).map_err(|e| format!("读取 {} 失败: {e}", meta_path.display()))?;
        let meta: CertMeta = serde_json::from_slice(&body)
            .map_err(|e| format!("解析 {} 失败: {e}", meta_path.display()))?;
        let id = normalize_identifier(&meta.identifier);
        if id.is_empty() {
            return Err(format!("{} 中标识符为空", meta_path.display()));
        }
        if dir_name(&id) != sub {
            return Err(format!("目录名 {sub} 与标识符 {id:?} 不符"));
        }
        let bundle =
            fs::read(dir.join(BUNDLE_FILE)).map_err(|e| format!("读取 bundle 失败: {e}"))?;
        parse_stored_cert(&id, &bundle, &bundle, meta)
    }

    pub fn save_cert(
        &self,
        id: &str,
        cert_pem: &[u8],
        key_pem: &[u8],
        profile: &str,
    ) -> Result<StoredCert, String> {
        let id = normalize_identifier(id);
        if id.is_empty() {
            return Err("证书标识符不能为空".into());
        }
        let meta = CertMeta {
            identifier: id.clone(),
            profile: profile.to_owned(),
            ..Default::default()
        };
        let sc = parse_stored_cert(&id, cert_pem, key_pem, meta)?;
        let dir = self.cert_dir(&id);
        mkdir_private(&dir).map_err(|e| format!("创建证书目录 {} 失败: {e}", dir.display()))?;
        let meta_body =
            serde_json::to_vec(&sc.meta).map_err(|e| format!("序列化元数据失败: {e}"))?;
        let meta_path = dir.join(META_FILE);
        write_atomic(&meta_path, &meta_body)
            .map_err(|e| format!("写入 {} 失败: {e}", meta_path.display()))?;
        let mut bundle = Vec::with_capacity(key_pem.len() + cert_pem.len() + 1);
        bundle.extend_from_slice(key_pem);
        if key_pem.last().is_some_and(|&b| b != b'\n') {
            bundle.push(b'\n');
        }
        bundle.extend_from_slice(cert_pem);
        let bundle_path = dir.join(BUNDLE_FILE);
        write_atomic(&bundle_path, &bundle)
            .map_err(|e| format!("写入 {} 失败: {e}", bundle_path.display()))?;
        Ok(sc)
    }

    pub fn remove(&self, id: &str) -> Result<(), String> {
        let dir = self.cert_dir(&normalize_identifier(id));
        match fs::remove_dir_all(&dir) {
            Ok(()) => Ok(()),
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(()),
            Err(e) => Err(format!("删除证书目录 {} 失败: {e}", dir.display())),
        }
    }

    pub fn purge(&self) -> Result<(), String> {
        match fs::remove_dir_all(&self.dir) {
            Ok(()) => Ok(()),
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(()),
            Err(e) => Err(format!("清空证书目录 {} 失败: {e}", self.dir.display())),
        }
    }
}

/// 解析并校验一张证书：证书与私钥配对、叶子 SAN 含标识符；有效期写回 meta。
pub(super) fn parse_stored_cert(
    id: &str,
    cert_pem: &[u8],
    key_pem: &[u8],
    mut meta: CertMeta,
) -> Result<StoredCert, String> {
    let provider = rustls_provider();
    let key = crate::tls::certified_key(cert_pem, key_pem, &provider)
        .map_err(|e| format!("证书与私钥不配对: {e}"))?;
    let leaf = key.cert.first().ok_or("证书链为空")?.to_vec();
    let (_, cert) =
        x509_parser::parse_x509_certificate(&leaf).map_err(|e| format!("解析叶子证书失败: {e}"))?;
    if !leaf_contains(&cert, id) {
        return Err(format!("叶子证书的 SAN 不包含标识符 {id:?}"));
    }
    let not_before = to_system(cert.validity().not_before.timestamp());
    let not_after = to_system(cert.validity().not_after.timestamp());
    meta.identifier = id.to_owned();
    meta.not_before = rfc3339(not_before);
    meta.not_after = rfc3339(not_after);
    Ok(StoredCert {
        meta,
        key: Arc::new(key),
        not_before,
        not_after,
        leaf,
    })
}

fn rustls_provider() -> pdnd_reality::rustls::crypto::CryptoProvider {
    pdnd_reality::rustls::crypto::ring::default_provider()
}

fn leaf_contains(cert: &x509_parser::certificate::X509Certificate<'_>, id: &str) -> bool {
    use x509_parser::extensions::GeneralName;
    let id = normalize_identifier(id);
    let Ok(Some(san)) = cert.subject_alternative_name() else {
        return false;
    };
    let ip: Option<std::net::IpAddr> = id.parse().ok();
    san.value.general_names.iter().any(|n| match (n, ip) {
        (GeneralName::IPAddress(b), Some(ip)) => match (b.len(), ip) {
            (4, std::net::IpAddr::V4(v4)) => *b == v4.octets(),
            (16, std::net::IpAddr::V6(v6)) => *b == v6.octets(),
            (16, std::net::IpAddr::V4(v4)) => *b == v4.to_ipv6_mapped().octets(),
            _ => false,
        },
        (GeneralName::DNSName(name), None) => name.eq_ignore_ascii_case(&id),
        _ => false,
    })
}

fn to_system(ts: i64) -> SystemTime {
    if ts >= 0 {
        SystemTime::UNIX_EPOCH + Duration::from_secs(ts as u64)
    } else {
        SystemTime::UNIX_EPOCH - Duration::from_secs(ts.unsigned_abs())
    }
}

pub(super) fn rfc3339(t: SystemTime) -> String {
    time::OffsetDateTime::from(t)
        .format(&time::format_description::well_known::Rfc3339)
        .unwrap_or_default()
}

/// 证书子目录名（同 Go `dirName`）：`:` 换成 `_` 后合规就直接用，否则 `h-` + sha256 前 16 位十六进制。
pub(super) fn dir_name(id: &str) -> String {
    let id = normalize_identifier(id);
    let name = id.replace(':', "_");
    let b = name.as_bytes();
    let safe = !b.is_empty()
        && b.len() <= 200
        && matches!(b[0], b'a'..=b'z' | b'0'..=b'9' | b'_')
        && b[1..]
            .iter()
            .all(|c| matches!(c, b'a'..=b'z' | b'0'..=b'9' | b'.' | b'_' | b'-'));
    if safe {
        return name;
    }
    let sum = sha2::Sha256::digest(id.as_bytes());
    let hex: String = sum.iter().map(|b| format!("{b:02x}")).collect();
    format!("h-{}", &hex[..16])
}

fn mkdir_private(dir: &Path) -> std::io::Result<()> {
    fs::create_dir_all(dir)?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        fs::set_permissions(dir, fs::Permissions::from_mode(0o700))?;
    }
    Ok(())
}

/// 原子写：同目录临时文件（0600）→ fsync → rename。
pub(super) fn write_atomic(path: &Path, data: &[u8]) -> std::io::Result<()> {
    let dir = path.parent().unwrap_or(Path::new("."));
    let tmp = dir.join(format!(".acme-{:016x}", rand::random::<u64>()));
    let res = (|| {
        let mut opts = fs::OpenOptions::new();
        opts.write(true).create_new(true);
        #[cfg(unix)]
        {
            use std::os::unix::fs::OpenOptionsExt;
            opts.mode(0o600);
        }
        let mut f = opts.open(&tmp)?;
        f.write_all(data)?;
        f.sync_all()?;
        drop(f);
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            fs::set_permissions(&tmp, fs::Permissions::from_mode(0o600))?;
        }
        fs::rename(&tmp, path)
    })();
    if res.is_err() {
        let _ = fs::remove_file(&tmp);
    }
    res
}

#[cfg(test)]
mod tests {
    use super::*;

    fn cert(names: &[&str]) -> (String, String) {
        let c = rcgen::generate_simple_self_signed(
            names.iter().map(|s| s.to_string()).collect::<Vec<_>>(),
        )
        .unwrap();
        (c.cert.pem(), c.signing_key.serialize_pem())
    }

    #[test]
    fn dir_names() {
        assert_eq!(dir_name("A.Example."), "a.example");
        assert_eq!(dir_name("2001:db8::1"), "2001_db8__1");
        assert_eq!(dir_name("[2001:db8::1]"), "2001_db8__1");
        assert!(dir_name("*.example").starts_with("h-"));
        assert_eq!(dir_name("*.example").len(), 18);
    }

    #[test]
    fn save_load_roundtrip() {
        let tmp = tempfile::tempdir().unwrap();
        let st = Store::new(&tmp.path().join("acme")).unwrap();
        let (c, k) = cert(&["a.example"]);
        let sc = st
            .save_cert("A.example", c.as_bytes(), k.as_bytes(), "")
            .unwrap();
        assert!(sc.not_after > sc.not_before);
        let (ip_c, ip_k) = cert(&["192.0.2.7"]);
        st.save_cert("192.0.2.7", ip_c.as_bytes(), ip_k.as_bytes(), "shortlived")
            .unwrap();
        // SAN 不含标识符、证书私钥不配对都拒绝
        assert!(
            st.save_cert("b.example", c.as_bytes(), k.as_bytes(), "")
                .is_err()
        );
        assert!(
            st.save_cert("a.example", c.as_bytes(), ip_k.as_bytes(), "")
                .is_err()
        );
        // 坏目录跳过
        fs::create_dir_all(st.certs_root().join("junk")).unwrap();
        let (all, skipped) = st.load_certs();
        assert_eq!(all.len(), 2);
        assert_eq!(skipped, vec!["junk".to_owned()]);
        assert_eq!(all["192.0.2.7"].meta.profile, "shortlived");
        let bundle = fs::read_to_string(st.cert_dir("a.example").join(BUNDLE_FILE)).unwrap();
        assert!(bundle.find("PRIVATE KEY").unwrap() < bundle.find("CERTIFICATE").unwrap());
        let meta = fs::read_to_string(st.cert_dir("a.example").join(META_FILE)).unwrap();
        assert!(meta.contains(r#""not_after":""#) && !meta.contains("profile"));
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            let mode = |p: &Path| fs::metadata(p).unwrap().permissions().mode() & 0o777;
            assert_eq!(mode(&st.cert_dir("a.example")), 0o700);
            assert_eq!(mode(&st.cert_dir("a.example").join(BUNDLE_FILE)), 0o600);
        }
        st.remove("a.example").unwrap();
        assert_eq!(st.load_certs().0.len(), 1);
        // 账户
        assert!(st.load_account().unwrap().is_none());
        let a = AccountFile {
            directory_url: "https://ca.test/dir".into(),
            uri: "https://ca.test/acct/1".into(),
            key_pem: "k".into(),
        };
        st.save_account(&a).unwrap();
        assert_eq!(st.load_account().unwrap(), Some(a));
        st.purge().unwrap();
        assert!(!tmp.path().join("acme").exists());
    }

    #[test]
    fn reads_go_written_meta() {
        // Go 写的 meta.json（time.Time 的 RFC3339Nano 形式、带 profile）
        let tmp = tempfile::tempdir().unwrap();
        let st = Store::new(tmp.path()).unwrap();
        let (c, k) = cert(&["go.example"]);
        let dir = st.cert_dir("go.example");
        fs::create_dir_all(&dir).unwrap();
        fs::write(
            dir.join(META_FILE),
            r#"{"identifier":"go.example","not_before":"2026-01-01T00:00:00.5Z","not_after":"2026-04-01T00:00:00Z"}"#,
        )
        .unwrap();
        fs::write(dir.join(BUNDLE_FILE), format!("{k}{c}")).unwrap();
        let (all, skipped) = st.load_certs();
        assert!(skipped.is_empty(), "{skipped:?}");
        assert!(all.contains_key("go.example"));
    }
}
