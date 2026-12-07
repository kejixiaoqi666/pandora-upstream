//! 入站普通 TLS 的证书与配置，同 Go 版 `inbound_tls.go` / `inbound_cert*.go`：
//! - `tls: true` 才开（只认布尔真）；最低 TLS 1.2。
//! - 证书来源 `cert_mode`：file（缺省，`cert_path` / `key_path`，握手时每 60 秒最多查一次文件，
//!   变了就重新加载，加载失败保留旧证书）、self（面板内联 `cert_pem` / `key_pem`）。
//!   acme（按 `cert_identifier` 从证书管理取，见 `crate::acme`）：证书还没申请到时入站不起、报 cert_pending；
//!   之后每次握手都取当前那张，续期换证只影响新握手，已建立的连接不受影响。
//! - `ech_keys`：服务端 ECH，见 `tls_ech`；配了就只接受 TLS 1.3。
//! - 对外宣告 ALPN `h2`、`http/1.1`（同常见 Web 服务器）；客户端宣告的 ALPN 与之完全不重叠时
//!   换不带 ALPN 的配置照常握手（不拒绝）。

use std::fs;
use std::path::PathBuf;
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant, SystemTime};

use pdnd_reality::rustls::crypto::CryptoProvider;
use pdnd_reality::rustls::pki_types::pem::PemObject;
use pdnd_reality::rustls::pki_types::{CertificateDer, PrivateKeyDer};
use pdnd_reality::rustls::server::{ClientHello, ResolvesServerCert};
use pdnd_reality::rustls::sign::CertifiedKey;
use pdnd_reality::rustls::{self, ServerConfig};

use crate::acme::CertSource;

type Raw = serde_json::Map<String, serde_json::Value>;

/// Web ALPN，同 Go 版 `inboundWebALPN`。
const WEB_ALPN: [&[u8]; 2] = [b"h2", b"http/1.1"];
/// 两次查证书文件之间的最短间隔，同 Go 版 `certReloadEvery`。
const RELOAD_EVERY: Duration = Duration::from_secs(60);

/// 解析好的 TLS 配置：带 Web ALPN 的一份与不带 ALPN 的一份，共用证书。
#[derive(Debug)]
pub(crate) struct TlsSpec {
    web: Arc<ServerConfig>,
    bare: Arc<ServerConfig>,
    /// grpc 承载用：只宣告 h2（同 Go 版 grpcTLS.NextProtos）。
    h2: Arc<ServerConfig>,
    /// fraw 信令用：只宣告 http/1.1（同 Go 版 fraw 的 NextProtos）。
    http1: Arc<ServerConfig>,
}

impl TlsSpec {
    /// 按客户端宣告的 ALPN 选配置。
    pub(crate) fn pick(&self, hello: &ClientHello<'_>) -> Arc<ServerConfig> {
        let overlap = hello
            .alpn()
            .is_none_or(|mut list| list.any(|p| WEB_ALPN.contains(&p)));
        if overlap {
            self.web.clone()
        } else {
            self.bare.clone()
        }
    }

    /// 按承载选：grpc 只宣告 h2，fraw 信令只宣告 http/1.1，其余按 Web ALPN。
    pub(crate) fn choose(
        &self,
        hello: &ClientHello<'_>,
        grpc: bool,
        http1: bool,
    ) -> Arc<ServerConfig> {
        if grpc {
            self.pick_h2()
        } else if http1 {
            self.pick_http1(hello)
        } else {
            self.pick(hello)
        }
    }

    /// fraw 信令：只宣告 http/1.1；客户端宣告了别的 ALPN 而没有 http/1.1 时不带 ALPN 握手。
    fn pick_http1(&self, hello: &ClientHello<'_>) -> Arc<ServerConfig> {
        let ok = hello
            .alpn()
            .is_none_or(|mut list| list.any(|p| p == b"http/1.1"));
        if ok {
            self.http1.clone()
        } else {
            self.bare.clone()
        }
    }

    /// grpc 承载：只宣告 h2。
    pub(crate) fn pick_h2(&self) -> Arc<ServerConfig> {
        self.h2.clone()
    }
}

/// 读入站配置的 TLS 部分；没开返回 None。
pub(crate) fn parse(raw: &Raw) -> Result<Option<Arc<TlsSpec>>, String> {
    if raw.get("tls").and_then(serde_json::Value::as_bool) != Some(true) {
        return Ok(None);
    }
    build(raw, false).map(Some)
}

/// 配了证书没有（同 Go 版 `inboundHasCertificate`）：cert_mode acme / self，或给了任一证书路径。
pub(crate) fn has_certificate(raw: &Raw) -> bool {
    let s = |k: &str| {
        raw.get(k)
            .and_then(serde_json::Value::as_str)
            .unwrap_or_default()
            .trim()
            .to_ascii_lowercase()
    };
    matches!(s("cert_mode").as_str(), "acme" | "self")
        || !s("cert_path").is_empty()
        || !s("key_path").is_empty()
}

/// 按证书键建 TLS 配置（不看 `tls` 开关）；`tls13_only` 同 Go 版 `MinVersion: TLS13`（anytls）。
pub(crate) fn build(raw: &Raw, tls13_only: bool) -> Result<Arc<TlsSpec>, String> {
    build_with(raw, tls13_only, crate::acme::cert_source())
}

fn build_with(
    raw: &Raw,
    tls13_only: bool,
    src: Option<Arc<dyn CertSource>>,
) -> Result<Arc<TlsSpec>, String> {
    let ech = crate::tls_ech::parse(raw)?;
    let provider = Arc::new(rustls::crypto::ring::default_provider());
    let resolver = cert_resolver(raw, &provider, src)?;
    let versions: &[&rustls::SupportedProtocolVersion] = if tls13_only || ech.is_some() {
        &[&rustls::version::TLS13]
    } else {
        &[&rustls::version::TLS13, &rustls::version::TLS12]
    };
    let build = |alpn: &[&[u8]]| -> Result<Arc<ServerConfig>, String> {
        let mut c = ServerConfig::builder_with_provider(provider.clone())
            .with_protocol_versions(versions)
            .map_err(|e| format!("TLS 配置: {e}"))?
            .with_no_client_auth()
            .with_cert_resolver(resolver.clone());
        c.alpn_protocols = alpn.iter().map(|p| p.to_vec()).collect();
        c.ech = ech.clone();
        Ok(Arc::new(c))
    };
    Ok(Arc::new(TlsSpec {
        web: build(&WEB_ALPN)?,
        bare: build(&[])?,
        h2: build(&[b"h2"])?,
        http1: build(&[b"http/1.1"])?,
    }))
}

/// xhttp-h3（非 REALITY）的 QUIC TLS 配置：同 Go 版 `inboundCertificate` + `MinVersion TLS13`，
/// ALPN 只宣告 h3（同 http3.ConfigureTLSConfig）。证书键与普通 TLS 相同，但不看 `tls` 开关。
pub(crate) fn h3_server_config(raw: &Raw) -> Result<ServerConfig, String> {
    // QUIC 上的 ECH 未验证，暂不挂；ech_keys 仍照 Go 校验，写错照样报错
    crate::tls_ech::parse(raw)?;
    let provider = Arc::new(rustls::crypto::ring::default_provider());
    let resolver = cert_resolver(raw, &provider, crate::acme::cert_source())?;
    let mut c = ServerConfig::builder_with_provider(provider)
        .with_protocol_versions(&[&rustls::version::TLS13])
        .map_err(|e| format!("TLS 配置: {e}"))?
        .with_no_client_auth()
        .with_cert_resolver(resolver);
    c.alpn_protocols = vec![b"h3".to_vec()];
    Ok(c)
}

/// 证书来源（同 Go 版 `checkInboundCertificate` / `inboundCertificate`）：file 缺省、self 内联、acme 取证书管理。
fn cert_resolver(
    raw: &Raw,
    provider: &Arc<CryptoProvider>,
    src: Option<Arc<dyn CertSource>>,
) -> Result<Arc<dyn ResolvesServerCert>, String> {
    let s = |k: &str| {
        raw.get(k)
            .and_then(serde_json::Value::as_str)
            .unwrap_or_default()
            .trim()
            .to_owned()
    };
    let (cert_path, key_path) = (s("cert_path"), s("key_path"));
    Ok(match s("cert_mode").to_ascii_lowercase().as_str() {
        "acme" => {
            // 报错文案同 Go checkInboundCertificate
            let id = crate::acme::normalize_identifier(&s("cert_identifier"));
            if id.is_empty() {
                return Err("cert_mode acme requires cert_identifier".into());
            }
            if !cert_path.is_empty() || !key_path.is_empty() {
                return Err("cert_mode acme must not set cert_path or key_path".into());
            }
            match src {
                Some(src) if src.certificate(&id).is_some() => Arc::new(AcmeCert { id, src }),
                _ => return Err(crate::acme::pending_error(&id, "")),
            }
        }
        "self" => {
            let (cert, key) = (s("cert_pem"), s("key_pem"));
            if cert.is_empty() || key.is_empty() {
                return Err("cert_mode self 需要 cert_pem 与 key_pem".into());
            }
            if !cert_path.is_empty() || !key_path.is_empty() {
                return Err("cert_mode self 不能同时给 cert_path / key_path".into());
            }
            let ck = certified_key(cert.as_bytes(), key.as_bytes(), provider)?;
            Arc::new(Fixed(Arc::new(ck)))
        }
        _ => {
            if cert_path.is_empty() || key_path.is_empty() {
                return Err("TLS 需要 cert_path 与 key_path".into());
            }
            Arc::new(FileCert::load(
                cert_path.into(),
                key_path.into(),
                provider.clone(),
            )?)
        }
    })
}

/// PEM 证书链与私钥 → 校验过配对的 CertifiedKey。
pub(crate) fn certified_key(
    cert_pem: &[u8],
    key_pem: &[u8],
    provider: &CryptoProvider,
) -> Result<CertifiedKey, String> {
    let certs: Vec<CertificateDer<'static>> = CertificateDer::pem_slice_iter(cert_pem)
        .collect::<Result<_, _>>()
        .map_err(|e| format!("TLS 证书: {e}"))?;
    if certs.is_empty() {
        return Err("TLS 证书: 没有 CERTIFICATE 块".into());
    }
    let key = PrivateKeyDer::from_pem_slice(key_pem).map_err(|e| format!("TLS 私钥: {e}"))?;
    CertifiedKey::from_der(certs, key, provider).map_err(|e| format!("TLS 证书与私钥: {e}"))
}

#[derive(Debug)]
struct Fixed(Arc<CertifiedKey>);

impl ResolvesServerCert for Fixed {
    fn resolve(&self, _: ClientHello<'_>) -> Option<Arc<CertifiedKey>> {
        Some(self.0.clone())
    }
}

/// cert_mode acme：每次握手向证书管理取当前那张（原子读，不阻塞）。
struct AcmeCert {
    id: String,
    src: Arc<dyn CertSource>,
}

impl std::fmt::Debug for AcmeCert {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("AcmeCert")
            .field("id", &self.id)
            .finish_non_exhaustive()
    }
}

impl ResolvesServerCert for AcmeCert {
    fn resolve(&self, _: ClientHello<'_>) -> Option<Arc<CertifiedKey>> {
        let got = self.src.certificate(&self.id);
        if got.is_none() {
            // 入站在用的证书不会被回收（证书管理按 want 保留），走到这里说明本机证书目录被人删了
            tracing::warn!(identifier = %self.id, "取不到自动申请的证书，拒绝本次握手");
        }
        got
    }
}

/// 文件的修改时间与大小；任一变了就当换过。
type Stamp = Option<(SystemTime, u64)>;

fn stamp(p: &PathBuf) -> Stamp {
    let m = fs::metadata(p).ok()?;
    Some((m.modified().ok()?, m.len()))
}

/// cert_mode file：握手时按需重新加载。
struct FileCert {
    cert: PathBuf,
    key: PathBuf,
    provider: Arc<CryptoProvider>,
    state: Mutex<FileState>,
}

struct FileState {
    cur: Arc<CertifiedKey>,
    next_check: Instant,
    seen: (Stamp, Stamp),
    /// 上一次加载失败时的文件状态：同一版文件只告警一次。
    failed: Option<(Stamp, Stamp)>,
}

impl std::fmt::Debug for FileCert {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("FileCert").finish_non_exhaustive()
    }
}

impl FileCert {
    fn load(cert: PathBuf, key: PathBuf, provider: Arc<CryptoProvider>) -> Result<Self, String> {
        // 先记文件状态再加载：加载期间文件被换，下次查时状态对不上会再加载一次
        let seen = (stamp(&cert), stamp(&key));
        let ck = Self::read(&cert, &key, &provider)?;
        Ok(Self {
            cert,
            key,
            provider,
            state: Mutex::new(FileState {
                cur: Arc::new(ck),
                next_check: Instant::now() + RELOAD_EVERY,
                seen,
                failed: None,
            }),
        })
    }

    fn read(
        cert: &PathBuf,
        key: &PathBuf,
        provider: &CryptoProvider,
    ) -> Result<CertifiedKey, String> {
        let c = fs::read(cert).map_err(|e| format!("TLS 证书文件: {e}"))?;
        let k = fs::read(key).map_err(|e| format!("TLS 私钥文件: {e}"))?;
        certified_key(&c, &k, provider)
    }

    fn current(&self, now: Instant) -> Arc<CertifiedKey> {
        let mut st = self.state.lock().unwrap_or_else(|e| e.into_inner());
        if now >= st.next_check {
            st.next_check = now + RELOAD_EVERY;
            let seen = (stamp(&self.cert), stamp(&self.key));
            if seen != st.seen && st.failed != Some(seen) {
                match Self::read(&self.cert, &self.key, &self.provider) {
                    Ok(ck) => {
                        st.cur = Arc::new(ck);
                        st.seen = seen;
                        st.failed = None;
                        tracing::info!("TLS 证书文件已更新，新握手用新证书");
                    }
                    Err(e) => {
                        st.failed = Some(seen);
                        tracing::warn!(err = %e, "TLS 证书文件变了但加载失败，继续用旧证书");
                    }
                }
            }
        }
        st.cur.clone()
    }
}

impl ResolvesServerCert for FileCert {
    fn resolve(&self, _: ClientHello<'_>) -> Option<Arc<CertifiedKey>> {
        Some(self.current(Instant::now()))
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    pub(crate) fn self_signed() -> (String, String) {
        let c = rcgen::generate_simple_self_signed(vec!["example.test".into()]).unwrap();
        (c.cert.pem(), c.signing_key.serialize_pem())
    }

    fn raw(v: serde_json::Value) -> Raw {
        v.as_object().unwrap().clone()
    }

    #[test]
    fn parse_modes() {
        assert!(parse(&raw(json!({}))).unwrap().is_none());
        assert!(
            parse(&raw(json!({"tls": "true"}))).unwrap().is_none(),
            "只认布尔真"
        );
        assert!(parse(&raw(json!({"tls": true}))).is_err(), "缺证书");
        let e = build_with(
            &raw(json!({"tls": true, "cert_mode": "ACME", "cert_identifier": "A.test."})),
            false,
            None,
        )
        .unwrap_err();
        assert!(crate::acme::is_cert_pending(&e), "{e}");
        assert!(e.contains("a.test"), "{e}");
        assert_eq!(
            build_with(&raw(json!({"cert_mode": "acme"})), false, None).unwrap_err(),
            "cert_mode acme requires cert_identifier"
        );
        assert_eq!(
            build_with(
                &raw(json!({"cert_mode": "acme", "cert_identifier": "a.test", "cert_path": "/x"})),
                false,
                None
            )
            .unwrap_err(),
            "cert_mode acme must not set cert_path or key_path"
        );
        let (c, k) = self_signed();
        assert!(
            parse(&raw(
                json!({"tls": true, "cert_mode": "self", "cert_pem": c, "key_pem": k})
            ))
            .unwrap()
            .is_some()
        );
        assert!(
            parse(&raw(json!({"tls": true, "cert_mode": "self", "cert_pem": c, "key_pem": k, "ech_keys": [{"config": "x"}]})))
                .unwrap_err()
                .starts_with("ech_keys[0]")
        );
        let (_, other) = self_signed();
        assert!(
            parse(&raw(
                json!({"tls": true, "cert_mode": "self", "cert_pem": c, "key_pem": other})
            ))
            .is_err(),
            "证书与私钥不配对"
        );
    }

    /// 测试用证书来源：可随时换证。
    struct Swap(std::sync::RwLock<Option<Arc<CertifiedKey>>>);

    impl CertSource for Swap {
        fn certificate(&self, id: &str) -> Option<Arc<CertifiedKey>> {
            assert_eq!(id, "a.example.test");
            self.0.read().unwrap().clone()
        }
    }

    fn keyed(names: &[&str]) -> (CertificateDer<'static>, Arc<CertifiedKey>) {
        let c = rcgen::generate_simple_self_signed(
            names.iter().map(|s| s.to_string()).collect::<Vec<_>>(),
        )
        .unwrap();
        let ck = certified_key(
            c.cert.pem().as_bytes(),
            c.signing_key.serialize_pem().as_bytes(),
            &rustls::crypto::ring::default_provider(),
        )
        .unwrap();
        (c.cert.der().clone(), Arc::new(ck))
    }

    async fn handshake(
        server: Arc<ServerConfig>,
        roots: &[CertificateDer<'static>],
    ) -> (
        CertificateDer<'static>,
        tokio_rustls::client::TlsStream<tokio::io::DuplexStream>,
        tokio_rustls::server::TlsStream<tokio::io::DuplexStream>,
    ) {
        let mut store = rustls::RootCertStore::empty();
        for r in roots {
            store.add(r.clone()).unwrap();
        }
        let client = rustls::ClientConfig::builder_with_provider(Arc::new(
            rustls::crypto::ring::default_provider(),
        ))
        .with_safe_default_protocol_versions()
        .unwrap()
        .with_root_certificates(store)
        .with_no_client_auth();
        let (a, b) = tokio::io::duplex(64 * 1024);
        let name = rustls::pki_types::ServerName::try_from("a.example.test").unwrap();
        let (c, s) = tokio::join!(
            tokio_rustls::TlsConnector::from(Arc::new(client)).connect(name, a),
            tokio_rustls::TlsAcceptor::from(server).accept(b)
        );
        let c = c.unwrap();
        let s = s.unwrap();
        let peer = c.get_ref().1.peer_certificates().unwrap()[0].clone();
        (peer, c, s)
    }

    #[tokio::test]
    async fn acme_cert_hot_swap_keeps_existing_connections() {
        use tokio::io::{AsyncReadExt, AsyncWriteExt};
        let (d1, k1) = keyed(&["a.example.test"]);
        let (d2, k2) = keyed(&["a.example.test"]);
        let src = Arc::new(Swap(std::sync::RwLock::new(None)));
        let r = raw(json!({"tls": true, "cert_mode": "acme", "cert_identifier": "a.example.test"}));
        assert!(crate::acme::is_cert_pending(
            &build_with(&r, false, Some(src.clone())).unwrap_err()
        ));
        *src.0.write().unwrap() = Some(k1);
        let spec = build_with(&r, false, Some(src.clone())).unwrap();
        let roots = [d1.clone(), d2.clone()];
        let (peer1, mut c1, mut s1) = handshake(spec.web.clone(), &roots).await;
        assert_eq!(peer1, d1);

        // 续期换证：新握手拿新证书，旧连接照常收发
        *src.0.write().unwrap() = Some(k2);
        let (peer2, _c2, _s2) = handshake(spec.web.clone(), &roots).await;
        assert_eq!(peer2, d2);
        c1.write_all(b"ping").await.unwrap();
        c1.flush().await.unwrap();
        let mut buf = [0u8; 4];
        s1.read_exact(&mut buf).await.unwrap();
        assert_eq!(&buf, b"ping");

        // 证书目录被删：握手失败（不崩）
        *src.0.write().unwrap() = None;
        let mut store = rustls::RootCertStore::empty();
        store.add(d2).unwrap();
        let client = rustls::ClientConfig::builder_with_provider(Arc::new(
            rustls::crypto::ring::default_provider(),
        ))
        .with_safe_default_protocol_versions()
        .unwrap()
        .with_root_certificates(store)
        .with_no_client_auth();
        let (a, b) = tokio::io::duplex(64 * 1024);
        let name = rustls::pki_types::ServerName::try_from("a.example.test").unwrap();
        let (c, s) = tokio::join!(
            tokio_rustls::TlsConnector::from(Arc::new(client)).connect(name, a),
            tokio_rustls::TlsAcceptor::from(spec.web.clone()).accept(b)
        );
        assert!(c.is_err() && s.is_err());
    }

    #[test]
    fn file_cert_reload() {
        let dir = std::env::temp_dir().join(format!("pdnd-tls-{}", rand::random::<u64>()));
        fs::create_dir_all(&dir).unwrap();
        let (cp, kp) = (dir.join("c.pem"), dir.join("k.pem"));
        let (c1, k1) = self_signed();
        fs::write(&cp, &c1).unwrap();
        fs::write(&kp, &k1).unwrap();
        let fc = FileCert::load(
            cp.clone(),
            kp.clone(),
            Arc::new(rustls::crypto::ring::default_provider()),
        )
        .unwrap();
        let t0 = Instant::now();
        let first = fc.current(t0);
        // 换成坏文件：保留旧证书
        fs::write(&cp, "garbage-longer-than-before").unwrap();
        let later = t0 + RELOAD_EVERY + Duration::from_secs(1);
        assert!(Arc::ptr_eq(&fc.current(later), &first));
        // 换成新的一对：间隔到了才换
        let (c2, k2) = self_signed();
        fs::write(&cp, &c2).unwrap();
        fs::write(&kp, &k2).unwrap();
        // 新旧 PEM 等长，几毫秒内连写时修改时间也可能落在同一刻度：把时间明确拨后，免得偶发判成没变
        for p in [&cp, &kp] {
            let f = fs::File::options().write(true).open(p).unwrap();
            f.set_modified(SystemTime::now() + Duration::from_secs(5))
                .unwrap();
        }
        assert!(Arc::ptr_eq(&fc.current(later), &first), "没到间隔不查");
        let got = fc.current(later + RELOAD_EVERY + Duration::from_secs(1));
        assert!(!Arc::ptr_eq(&got, &first));
        let _ = fs::remove_dir_all(dir);
    }
}
