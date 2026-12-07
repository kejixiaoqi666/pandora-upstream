//! Fless 内部转交链，同 Go 版 `kernel/fless_relay*.go` 与 `flesswire/relay_*.go`。
//!
//! 两台自有机器之间的专用链路：entry（入口）收下已过 REALITY 与外壳的连接，不看票据、不拨目标，
//! 原样转给 owner；owner 另开一个内部监听，把转来的连接当成一条普通的方向路径处理，
//! 票据、用户、计量都还在 owner 上。
//!
//! 链路是双向 TLS 1.3（ALPN `pandora-fless-owner/1`，不发会话票据）：对端证书既要过专用 CA，
//! 叶证书的 SHA-256 还要在白名单里，同一个 CA 签的别的机器冒充不了。握手之后 entry 先发
//! 44 字节前言：版本 1、地址族 4/6、2 字节保留、scope 16、来源 IP 16、端口 2、6 字节保留。

use std::io;
use std::net::{IpAddr, Ipv6Addr, SocketAddr};
use std::sync::Arc;
use std::time::Duration;

use pdnd_reality::rustls::pki_types::pem::PemObject;
use pdnd_reality::rustls::pki_types::{CertificateDer, PrivateKeyDer, ServerName};
use pdnd_reality::rustls::server::WebPkiClientVerifier;
use pdnd_reality::rustls::{self, ClientConfig, RootCertStore, ServerConfig};
use sha2::{Digest, Sha256};
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::net::TcpStream;
use tokio::sync::watch;
use tokio_rustls::{TlsAcceptor, TlsConnector};

use crate::connerr::Stage;
use crate::vless::Shared;
use crate::wait_true;

type Raw = serde_json::Map<String, serde_json::Value>;

pub(super) const INVALID: &str =
    "fless内部链需要非对称模式、entry/owner角色、独立IP端口及专用mTLS配置";
const UNUSABLE: &str = "fless内部链专用证书或信任配置不可用";
const ALPN: &[u8] = b"pandora-fless-owner/1";
/// 拨号、TLS 握手与前言合计的时限（同 Go 版）。
const HANDSHAKE: Duration = Duration::from_secs(10);
const HEADER: usize = 44;
/// 证书、私钥、CA 文件各自的大小上限。
const MAX_FILE: u64 = 64 << 10;
const KEYS: [&str; 7] = [
    "role",
    "address",
    "cert_path",
    "key_path",
    "ca_path",
    "peer_pins",
    "server_name",
];

enum Role {
    /// 入口：连 owner 的内部地址。
    Entry(TlsConnector, ServerName<'static>),
    /// owner：在内部地址上接入口转来的连接。
    Owner(TlsAcceptor),
}

/// 一代入站的转交链配置。
pub(crate) struct Relay {
    role: Role,
    address: SocketAddr,
    pins: Vec<[u8; 32]>,
    scope: [u8; 16],
}

impl std::fmt::Debug for Relay {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        let role = match self.role {
            Role::Entry(..) => "entry",
            Role::Owner(_) => "owner",
        };
        f.debug_struct("Relay")
            .field("role", &role)
            .field("address", &self.address)
            .finish_non_exhaustive()
    }
}

impl Relay {
    /// owner 要另外绑的内部监听地址。
    pub(crate) fn listen(&self) -> Option<SocketAddr> {
        matches!(self.role, Role::Owner(_)).then_some(self.address)
    }

    pub(super) fn is_entry(&self) -> bool {
        matches!(self.role, Role::Entry(..))
    }

    /// 对端叶证书在白名单里、ALPN 也对上才算数。
    fn trusted(&self, alpn: Option<&[u8]>, certs: Option<&[CertificateDer<'_>]>) -> bool {
        let Some(leaf) = certs.and_then(|c| c.first()) else {
            return false;
        };
        let actual: [u8; 32] = Sha256::digest(leaf.as_ref()).into();
        // 不提前退出，比较次数与命中位置无关
        let hit = self.pins.iter().fold(false, |hit, pin| {
            let diff = pin.iter().zip(actual).fold(0u8, |d, (a, b)| d | (a ^ b));
            hit | (diff == 0)
        });
        hit && alpn == Some(ALPN)
    }
}

fn has_null(v: &serde_json::Value) -> bool {
    match v {
        serde_json::Value::Null => true,
        serde_json::Value::Array(a) => a.iter().any(has_null),
        serde_json::Value::Object(o) => o.values().any(has_null),
        _ => false,
    }
}

fn hex32(s: &str) -> Option<[u8; 32]> {
    if s.len() != 64 || !s.bytes().all(|b| b.is_ascii_hexdigit()) {
        return None;
    }
    let mut out = [0u8; 32];
    for (i, b) in out.iter_mut().enumerate() {
        *b = u8::from_str_radix(&s[i * 2..i * 2 + 2], 16).ok()?;
    }
    (out != [0; 32]).then_some(out)
}

struct Fields {
    owner: bool,
    address: SocketAddr,
    cert: String,
    key: String,
    ca: String,
    pins: Vec<[u8; 32]>,
    name: String,
}

/// 口径同 Go 版 `parseFlessRelay`：不认未知键与任何 null；地址是具体 IP 加非 443 端口；
/// 白名单 1 至 4 个；entry 必须给 server_name，owner 不能给。
fn fields(value: &serde_json::Value) -> Option<Fields> {
    let o = value.as_object()?;
    let size = serde_json::to_vec(value).ok()?.len();
    if size > 16384 || has_null(value) || o.keys().any(|k| !KEYS.contains(&k.as_str())) {
        return None;
    }
    let text = |key: &str| o.get(key).map_or(Some(""), |v| v.as_str());
    let owner = match text("role")? {
        "entry" => false,
        "owner" => true,
        _ => return None,
    };
    let raw = text("address")?;
    if raw.contains('%') {
        return None;
    }
    let parsed: SocketAddr = raw.parse().ok()?;
    let ip = parsed.ip().to_canonical();
    let link_local = match ip {
        IpAddr::V4(v4) => v4.is_link_local(),
        IpAddr::V6(v6) => v6.is_unicast_link_local(),
    };
    if matches!(parsed.port(), 0 | 443) || ip.is_unspecified() || ip.is_multicast() || link_local {
        return None;
    }
    let (cert, key, ca) = (text("cert_path")?, text("key_path")?, text("ca_path")?);
    let pins = match o.get("peer_pins") {
        None => Vec::new(),
        Some(v) => v
            .as_array()?
            .iter()
            .map(|p| hex32(p.as_str()?))
            .collect::<Option<Vec<_>>>()?,
    };
    let name = text("server_name")?;
    if cert.is_empty() || key.is_empty() || ca.is_empty() || pins.is_empty() || pins.len() > 4 {
        return None;
    }
    if owner != name.is_empty() {
        return None;
    }
    Some(Fields {
        owner,
        address: SocketAddr::new(ip, parsed.port()),
        cert: cert.into(),
        key: key.into(),
        ca: ca.into(),
        pins,
        name: name.into(),
    })
}

fn read(path: &str) -> Option<Vec<u8>> {
    use std::io::Read;
    let mut data = Vec::new();
    let file = std::fs::File::open(path).ok()?;
    file.take(MAX_FILE + 1).read_to_end(&mut data).ok()?;
    (data.len() as u64 <= MAX_FILE).then_some(data)
}

fn tls(f: &Fields) -> Option<Role> {
    let certs: Vec<CertificateDer<'static>> = CertificateDer::pem_slice_iter(&read(&f.cert)?)
        .collect::<Result<_, _>>()
        .ok()?;
    let key = PrivateKeyDer::from_pem_slice(&read(&f.key)?).ok()?;
    let mut roots = RootCertStore::empty();
    for ca in CertificateDer::pem_slice_iter(&read(&f.ca)?) {
        roots.add(ca.ok()?).ok()?;
    }
    if certs.is_empty() || roots.is_empty() {
        return None;
    }
    let provider = Arc::new(rustls::crypto::ring::default_provider());
    let versions = [&rustls::version::TLS13];
    if f.owner {
        let verifier = WebPkiClientVerifier::builder_with_provider(roots.into(), provider.clone())
            .build()
            .ok()?;
        let mut c = ServerConfig::builder_with_provider(provider)
            .with_protocol_versions(&versions)
            .ok()?
            .with_client_cert_verifier(verifier)
            .with_single_cert(certs, key)
            .ok()?;
        c.alpn_protocols = vec![ALPN.to_vec()];
        c.send_tls13_tickets = 0;
        return Some(Role::Owner(TlsAcceptor::from(Arc::new(c))));
    }
    let name = ServerName::try_from(f.name.clone()).ok()?;
    let mut c = ClientConfig::builder_with_provider(provider)
        .with_protocol_versions(&versions)
        .ok()?
        .with_root_certificates(roots)
        .with_client_auth_cert(certs, key)
        .ok()?;
    c.alpn_protocols = vec![ALPN.to_vec()];
    c.resumption = rustls::client::Resumption::disabled();
    Some(Role::Entry(TlsConnector::from(Arc::new(c)), name))
}

/// 读配置里的 `relay`；没有返回 None。
pub(super) fn parse(raw: &Raw, scope: Option<[u8; 16]>) -> Result<Option<Relay>, String> {
    let Some(value) = raw.get("relay") else {
        return Ok(None);
    };
    let (Some(scope), Some(f)) = (scope, fields(value)) else {
        return Err(INVALID.into());
    };
    let role = tls(&f).ok_or(UNUSABLE)?;
    Ok(Some(Relay {
        role,
        address: f.address,
        pins: f.pins,
        scope,
    }))
}

/// 前言：只有入口自己从 socket 上看到的来源地址才写进去。
fn header(scope: [u8; 16], source: SocketAddr) -> Option<[u8; HEADER]> {
    let ip = source.ip().to_canonical();
    if source.port() == 0 || ip.is_unspecified() || ip.is_multicast() {
        return None;
    }
    let mut h = [0u8; HEADER];
    h[0] = 1;
    let ip16 = match ip {
        IpAddr::V4(v4) => {
            h[1] = 4;
            v4.to_ipv6_mapped()
        }
        IpAddr::V6(v6) => {
            h[1] = 6;
            v6
        }
    };
    h[4..20].copy_from_slice(&scope);
    h[20..36].copy_from_slice(&ip16.octets());
    h[36..38].copy_from_slice(&source.port().to_be_bytes());
    Some(h)
}

fn source(h: &[u8; HEADER], scope: [u8; 16]) -> Option<SocketAddr> {
    if h[0] != 1 || !matches!(h[1], 4 | 6) || h[2..4] != [0, 0] || h[4..20] != scope {
        return None;
    }
    if h[38..].iter().any(|b| *b != 0) {
        return None;
    }
    let raw: [u8; 16] = h[20..36].try_into().ok()?;
    let ip = IpAddr::V6(Ipv6Addr::from(raw)).to_canonical();
    let port = u16::from_be_bytes([h[36], h[37]]);
    if ip.is_unspecified() || ip.is_multicast() || port == 0 || (h[1] == 4) != ip.is_ipv4() {
        return None;
    }
    Some(SocketAddr::new(ip, port))
}

/// 内部链失败（同 Go `errRelay`，不细分原因）。
fn failed() -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, "fless owner链路失败")
}

/// 入口：把外壳以内的连接原样转给 owner，直到任一方向结束。`first` 是外壳握手时多读到的字节。
/// 连不上 owner 交调用方上报；转发途中断开不报（Go 那时去读已关的连接，报出来的是噪声）。
pub(super) async fn forward<S>(
    mut s: S,
    first: Vec<u8>,
    peer: SocketAddr,
    relay: &Relay,
    closed: watch::Receiver<bool>,
) -> io::Result<()>
where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let Role::Entry(connector, name) = &relay.role else {
        return Ok(());
    };
    let dial = async {
        let h = header(relay.scope, peer)?;
        let tcp = TcpStream::connect(relay.address).await.ok()?;
        let _ = tcp.set_nodelay(true);
        let mut t = connector.connect(name.clone(), tcp).await.ok()?;
        let (_, conn) = t.get_ref();
        if !relay.trusted(conn.alpn_protocol(), conn.peer_certificates()) {
            return None;
        }
        t.write_all(&h).await.ok()?;
        t.write_all(&first).await.ok()?;
        t.flush().await.ok()?;
        Some(t)
    };
    let Ok(Some(mut t)) = tokio::time::timeout(HANDSHAKE, dial).await else {
        return Err(failed());
    };
    // 物理路径没有半关：任一方向结束就两头都关
    let (mut sr, mut sw) = tokio::io::split(&mut s);
    let (mut tr, mut tw) = tokio::io::split(&mut t);
    tokio::select! {
        _ = tokio::io::copy(&mut sr, &mut tw) => {}
        _ = tokio::io::copy(&mut tr, &mut sw) => {}
        () = wait_true(closed) => {}
    }
    Ok(())
}

/// owner：内部监听上来的一条连接。握手、白名单、前言都过了才进方向握手，来源地址用入口报的。
/// 失败同 Go `ownerRelay.ServeConn` 一律报「owner链路失败」，对端记内部链的来源（入口机）。
pub(crate) async fn accept(c: TcpStream, sh: Arc<Shared>) {
    let closed = sh.closed.subscribe();
    let Some(state) = sh.spec.fless.clone() else {
        return;
    };
    let (Some(relay), Some(owner)) = (&state.relay, &state.asym) else {
        return;
    };
    let Role::Owner(acceptor) = &relay.role else {
        return;
    };
    let Some(permit) = state.enter() else {
        return tracing::debug!("fless 外层连接已达上限，拒绝内部链连接");
    };
    let Ok(from) = c.peer_addr() else {
        return;
    };
    let hello = async {
        let mut t = acceptor.accept(c).await.ok()?;
        let (_, conn) = t.get_ref();
        if !relay.trusted(conn.alpn_protocol(), conn.peer_certificates()) {
            return None;
        }
        let mut h = [0u8; HEADER];
        t.read_exact(&mut h).await.ok()?;
        Some((source(&h, relay.scope)?, t))
    };
    let Ok(Some((peer, t))) = tokio::time::timeout(HANDSHAKE, hello).await else {
        return sh.stats.report(Stage::Session, from, &failed());
    };
    let served = super::asym::serve(t, Vec::new(), peer, &sh, closed, owner, permit).await;
    if served.is_err() {
        sh.stats.report(Stage::Session, from, &failed());
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn header_round_trip_and_rejects() {
        let scope = [7u8; 16];
        for addr in ["203.0.113.9:4321", "[2001:db8::9]:4321"] {
            let a: SocketAddr = addr.parse().unwrap();
            let h = header(scope, a).unwrap();
            assert_eq!(source(&h, scope), Some(a));
            assert_eq!(source(&h, [8u8; 16]), None);
            // 版本、地址族、保留位、端口各改一处都不认
            for (i, v) in [(0, 2), (1, 5), (2, 1), (36, 0), (43, 1)] {
                let mut bad = h;
                bad[i] = v;
                if i == 36 {
                    bad[37] = 0;
                }
                assert_eq!(source(&bad, scope), None, "{addr} {i}");
            }
        }
        // 地址族与地址形态要一致
        let mut h = header(scope, "203.0.113.9:1".parse().unwrap()).unwrap();
        h[1] = 6;
        assert_eq!(source(&h, scope), None);
        assert!(header(scope, "0.0.0.0:1".parse().unwrap()).is_none());
        assert!(header(scope, "203.0.113.9:0".parse().unwrap()).is_none());
        // IPv4 映射的来源按 IPv4 写
        let h = header(scope, "[::ffff:203.0.113.9]:5".parse().unwrap()).unwrap();
        assert_eq!(h[1], 4);
    }

    #[test]
    fn config_fields() {
        use serde_json::json;
        let pin = "ab".repeat(32);
        let base = |role: &str| {
            let mut v = json!({"role": role, "address": "192.0.2.7:8443", "cert_path": "c",
                "key_path": "k", "ca_path": "a", "peer_pins": [pin]});
            if role == "entry" {
                v["server_name"] = json!("owner.internal");
            }
            v
        };
        assert!(fields(&base("entry")).is_some_and(|f| !f.owner));
        assert!(fields(&base("owner")).is_some_and(|f| f.owner));
        let with = |role: &str, key: &str, value: serde_json::Value| {
            let mut v = base(role);
            v[key] = value;
            v
        };
        let without = |role: &str, key: &str| {
            let mut v = base(role);
            v.as_object_mut().unwrap().remove(key);
            v
        };
        for bad in [
            json!("x"),
            json!(null),
            with("entry", "role", json!("relay")),
            without("entry", "role"),
            with("entry", "extra", json!(1)),
            with("entry", "address", json!("192.0.2.7:443")),
            with("entry", "address", json!("192.0.2.7:0")),
            with("entry", "address", json!("0.0.0.0:8443")),
            with("entry", "address", json!("[fe80::1]:8443")),
            with("entry", "address", json!("169.254.1.1:8443")),
            with("entry", "address", json!("224.0.0.1:8443")),
            with("entry", "address", json!("owner.internal:8443")),
            with("entry", "address", json!("192.0.2.7")),
            with("entry", "address", json!(8443)),
            without("entry", "cert_path"),
            without("entry", "key_path"),
            without("entry", "ca_path"),
            with("entry", "ca_path", json!(null)),
            without("entry", "peer_pins"),
            with("entry", "peer_pins", json!([])),
            with("entry", "peer_pins", json!(["ab"])),
            with("entry", "peer_pins", json!(["00".repeat(32)])),
            with("entry", "peer_pins", json!([pin, pin, pin, pin, pin])),
            with("entry", "peer_pins", json!([1])),
            without("entry", "server_name"),
            with("owner", "server_name", json!("owner.internal")),
        ] {
            assert!(fields(&bad).is_none(), "{bad}");
        }
        // IPv4 映射的地址归成 IPv4
        let f = fields(&with("owner", "address", json!("[::ffff:192.0.2.7]:9000"))).unwrap();
        assert_eq!(f.address, "192.0.2.7:9000".parse().unwrap());
    }
}
