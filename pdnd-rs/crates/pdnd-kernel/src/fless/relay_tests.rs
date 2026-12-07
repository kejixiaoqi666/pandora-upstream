//! fless 内部转交链用例：入口实例把方向路径转给 owner 实例，会话与计量都落在 owner；
//! 不在白名单的证书、对不上的 owner 证书、对不上的 scope 都转不过去。
//! 两个实例都走测试专用的明文入口，内部链用现签的专用 CA。

use std::net::SocketAddr;
use std::path::PathBuf;

use pdnd_node::Kernel;
use rcgen::{
    BasicConstraints, CertificateParams, DnType, ExtendedKeyUsagePurpose, IsCa, Issuer, KeyPair,
};
use serde_json::json;
use sha2::{Digest, Sha256};

use super::asym_tests::{hello, join, open, path, ticket};
use super::direction as d;
use crate::NativeKernel;
use crate::streamframe::Decoder;
use crate::tests_transport::{T, U1, echo, start_proto};
use tokio::io::{AsyncReadExt, AsyncWriteExt};

const SCOPE: &str = "00112233445566778899aabbccddeeff";

/// 一张叶证书：文件路径与指纹。
struct Leaf {
    cert: String,
    key: String,
    pin: String,
}

struct Pki {
    dir: PathBuf,
    ca: String,
    issuer: Issuer<'static, KeyPair>,
}

impl Pki {
    fn new() -> Self {
        let dir = std::env::temp_dir().join(format!("pdnd-relay-{:016x}", rand::random::<u64>()));
        std::fs::create_dir_all(&dir).unwrap();
        let key = KeyPair::generate().unwrap();
        let mut p = CertificateParams::new(Vec::<String>::new()).unwrap();
        p.is_ca = IsCa::Ca(BasicConstraints::Unconstrained);
        p.distinguished_name
            .push(DnType::CommonName, "relay test ca");
        let ca = dir.join("ca.pem");
        std::fs::write(&ca, p.self_signed(&key).unwrap().pem()).unwrap();
        Self {
            ca: ca.to_string_lossy().into_owned(),
            dir,
            issuer: Issuer::new(p, key),
        }
    }

    fn leaf(&self, name: &str, usage: ExtendedKeyUsagePurpose) -> Leaf {
        let key = KeyPair::generate().unwrap();
        let mut p = CertificateParams::new(vec![format!("{name}.test")]).unwrap();
        p.distinguished_name.push(DnType::CommonName, name);
        p.extended_key_usages = vec![usage];
        let cert = p.signed_by(&key, &self.issuer).unwrap();
        let (c, k) = (
            self.dir.join(format!("{name}.pem")),
            self.dir.join(format!("{name}.key")),
        );
        std::fs::write(&c, cert.pem()).unwrap();
        std::fs::write(&k, key.serialize_pem()).unwrap();
        Leaf {
            cert: c.to_string_lossy().into_owned(),
            key: k.to_string_lossy().into_owned(),
            pin: Sha256::digest(cert.der())
                .iter()
                .map(|b| format!("{b:02x}"))
                .collect(),
        }
    }
}

impl Drop for Pki {
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.dir);
    }
}

fn instance(scope: &str, relay: serde_json::Value) -> (NativeKernel, SocketAddr) {
    start_proto(
        "fless",
        json!({"security": "test-plain", "wire_version": 1, "carrier": "direct",
            "topology": "asymmetric", "scope": scope, "relay": relay}),
    )
}

fn entry(
    pki: &Pki,
    me: &Leaf,
    to: SocketAddr,
    pin: &str,
    scope: &str,
) -> (NativeKernel, SocketAddr) {
    instance(
        scope,
        json!({"role": "entry", "address": to.to_string(), "cert_path": me.cert, "key_path": me.key,
            "ca_path": pki.ca, "peer_pins": [pin], "server_name": "owner.test"}),
    )
}

/// 一条方向握手的结果；连接被关记 None。
async fn status(a: SocketAddr, direction: u8, session: u8) -> Option<u8> {
    let mut wire = d::encode(U1, &ticket(direction, session, 1));
    wire.extend_from_slice(&0u64.to_be_bytes());
    hello(a, &wire).await.1
}

#[tokio::test(flavor = "multi_thread")]
async fn entry_hands_paths_to_owner() {
    let e = echo().await;
    let pki = Pki::new();
    let own = pki.leaf("owner", ExtendedKeyUsagePurpose::ServerAuth);
    let ent = pki.leaf("entry", ExtendedKeyUsagePurpose::ClientAuth);
    let rogue = pki.leaf("rogue", ExtendedKeyUsagePurpose::ClientAuth);
    let inner = {
        let l = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        l.local_addr().unwrap()
    };
    let (mut owner, direct) = instance(
        SCOPE,
        json!({"role": "owner", "address": inner.to_string(), "cert_path": own.cert,
            "key_path": own.key, "ca_path": pki.ca, "peer_pins": [ent.pin]}),
    );
    let (mut front, a) = entry(&pki, &ent, inner, &own.pin, SCOPE);

    // 上下行都经入口：会话在 owner 上配对，目标由 owner 拨，计量记在 owner
    let (up, st) = path(a, U1, &ticket(d::UP, 1, 1), 0).await;
    assert_eq!(st, 0);
    let (down, st) = path(a, U1, &ticket(d::DOWN, 1, 1), 0).await;
    assert_eq!(st, 0);
    let mut p = join(up, down, U1).await;
    open(&mut p, 1, e).await;
    p.cl.data(1, b"relay").await;
    assert_eq!(p.cl.recv(1, &mut Decoder::default(), 5).await.0, b"relay");
    let t = owner.get_traffic("tr").unwrap();
    assert_eq!((t[0].id, t[0].upload, t[0].download), (1, 5, 5));
    assert!(front.get_traffic("tr").unwrap().is_empty());

    // 上行经入口、下行直连 owner：准入状态只有 owner 那一份
    let (up, st) = path(a, U1, &ticket(d::UP, 2, 1), 0).await;
    assert_eq!(st, 0);
    let (down, st) = path(direct, U1, &ticket(d::DOWN, 2, 1), 0).await;
    assert_eq!(st, 0);
    let mut p = join(up, down, U1).await;
    open(&mut p, 1, e).await;
    p.cl.data(1, b"mixed").await;
    assert_eq!(p.cl.recv(1, &mut Decoder::default(), 5).await.0, b"mixed");

    // 同一个 CA 签的别的证书不在 owner 的白名单里
    let (_k1, bad) = entry(&pki, &rogue, inner, &own.pin, SCOPE);
    assert_eq!(status(bad, d::UP, 3).await, None);
    // 入口认的 owner 证书对不上
    let (_k2, bad) = entry(&pki, &ent, inner, &ent.pin, SCOPE);
    assert_eq!(status(bad, d::UP, 4).await, None);
    // 入口报的 scope 与 owner 不一致
    let (_k3, bad) = entry(
        &pki,
        &ent,
        inner,
        &own.pin,
        "ffeeddccbbaa99887766554433221100",
    );
    assert_eq!(status(bad, d::UP, 5).await, None);
    // 内部监听不当普通入口用：明文方向握手过不去
    let mut raw = tokio::net::TcpStream::connect(inner).await.unwrap();
    let mut wire = d::encode(U1, &ticket(d::UP, 6, 1));
    wire.extend_from_slice(&0u64.to_be_bytes());
    raw.write_all(&wire).await.unwrap();
    let mut got = Vec::new();
    let _ = tokio::time::timeout(T, raw.read_to_end(&mut got)).await;
    assert!(!got.starts_with(&[1, 0]), "{got:?}");
    // 正常入口不受影响
    assert_eq!(status(a, d::UP, 7).await, Some(0));
}

#[test]
fn relay_config_is_checked_when_applied() {
    let pki = Pki::new();
    let own = pki.leaf("owner", ExtendedKeyUsagePurpose::ServerAuth);
    let with = |raw: serde_json::Value| super::parse_spec(raw.as_object().unwrap(), 443, "").err();
    let base = |relay: serde_json::Value, topology: &str| {
        json!({"security": "test-plain", "wire_version": 1, "carrier": "direct",
            "topology": topology, "scope": SCOPE, "relay": relay})
    };
    let good = json!({"role": "owner", "address": "127.0.0.1:18443", "cert_path": own.cert,
        "key_path": own.key, "ca_path": pki.ca, "peer_pins": [own.pin]});
    assert_eq!(with(base(good.clone(), "asymmetric")), None);
    // 标准拓扑不能配
    let shape = Some(super::relay::INVALID.to_string());
    let mut standard = base(good.clone(), "standard");
    standard.as_object_mut().unwrap().remove("scope");
    assert_eq!(with(standard), shape);
    assert_eq!(with(base(json!({}), "asymmetric")), shape);
    // 文件读不到、证书与私钥不配套
    let unusable = Some("fless内部链专用证书或信任配置不可用".to_string());
    let mut missing = good.clone();
    missing["ca_path"] = json!(pki.dir.join("none.pem").to_string_lossy());
    assert_eq!(with(base(missing, "asymmetric")), unusable);
    let mut swapped = good.clone();
    swapped["cert_path"] = json!(pki.ca);
    assert_eq!(with(base(swapped, "asymmetric")), unusable);
    let mut not_pem = good;
    not_pem["ca_path"] = json!(own.key);
    assert_eq!(with(base(not_pem, "asymmetric")), unusable);
}
