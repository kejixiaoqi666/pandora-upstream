//! HTTPS 代理出站（http + tls）：自带 CA（PEM / base64 DER）、平铺与嵌套写法、insecure、ALPN、
//! 不信任的证书与名字不符时握手失败、上游是 IP 时按 IP 校验、CA:TRUE 自签证书按 Go 规则，以及 uTLS 指纹整表拒绝。

use base64::Engine as _;
use tokio_rustls::TlsAcceptor;
use tokio_rustls::rustls::pki_types::PrivateKeyDer;
use tokio_rustls::rustls::{self, ServerConfig};

use super::*;

/// 假 HTTPS 代理：TLS 握手后读 CONNECT，记下「协商到的 ALPN|请求行」，回 200 接到 echo。
async fn https_proxy(
    names: &[&str],
    echo: SocketAddr,
) -> (
    SocketAddr,
    rcgen::CertifiedKey<rcgen::KeyPair>,
    Arc<Mutex<Vec<String>>>,
) {
    let c = rcgen::generate_simple_self_signed(
        names.iter().map(|s| (*s).to_owned()).collect::<Vec<_>>(),
    )
    .unwrap();
    let (addr, seen) = serve(c.cert.der().clone(), &c.signing_key, echo).await;
    (addr, c, seen)
}

/// 用给定证书起假 HTTPS 代理（见 `https_proxy`）。
async fn serve(
    cert: rustls::pki_types::CertificateDer<'static>,
    signing: &rcgen::KeyPair,
    echo: SocketAddr,
) -> (SocketAddr, Arc<Mutex<Vec<String>>>) {
    let key = PrivateKeyDer::Pkcs8(signing.serialize_der().into());
    let mut cfg =
        ServerConfig::builder_with_provider(Arc::new(rustls::crypto::ring::default_provider()))
            .with_safe_default_protocol_versions()
            .unwrap()
            .with_no_client_auth()
            .with_single_cert(vec![cert], key)
            .unwrap();
    cfg.alpn_protocols = vec![b"h2".to_vec(), b"http/1.1".to_vec()];
    let acc = TlsAcceptor::from(Arc::new(cfg));
    let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = l.local_addr().unwrap();
    let seen = Arc::new(Mutex::new(Vec::new()));
    let log = seen.clone();
    tokio::spawn(async move {
        while let Ok((s, _)) = l.accept().await {
            let (acc, log) = (acc.clone(), log.clone());
            tokio::spawn(async move {
                let Ok(mut s) = acc.accept(s).await else {
                    return;
                };
                let alpn = s
                    .get_ref()
                    .1
                    .alpn_protocol()
                    .map_or("-".into(), |a| String::from_utf8_lossy(a).into_owned());
                let mut head = Vec::new();
                while !head.ends_with(b"\r\n\r\n") {
                    let Ok(b) = s.read_u8().await else { return };
                    head.push(b);
                }
                let line = String::from_utf8_lossy(&head)
                    .lines()
                    .next()
                    .unwrap_or("")
                    .to_owned();
                lock(&log).push(format!("{alpn}|{line}"));
                let Ok(mut up) = TcpStream::connect(echo).await else {
                    return;
                };
                let _ = s
                    .write_all(b"HTTP/1.1 200 Connection established\r\n\r\n")
                    .await;
                let _ = tokio::io::copy_bidirectional(&mut s, &mut up).await;
            });
        }
    });
    (addr, seen)
}

fn https_plane(port: u16, tls: serde_json::Value) -> Result<Arc<Plane>, String> {
    let mut settings = json!({"server": "127.0.0.1", "server_port": port});
    settings
        .as_object_mut()
        .unwrap()
        .extend(tls.as_object().unwrap().clone());
    let v =
        json!({"outbounds": [{"tag": "h", "type": "http", "settings": settings}], "final": "h"});
    let rt = build(v)?;
    let p = Plane::default();
    p.set(Routing(Arc::new(rt)));
    Ok(Arc::new(p))
}

#[tokio::test(flavor = "multi_thread")]
async fn https_proxy_outbound() {
    let e = echo().await;
    let (a, c, seen) = https_proxy(&["proxy.test"], e).await;
    let pem = c.cert.pem();
    let der = base64::engine::general_purpose::STANDARD.encode(c.cert.der());
    let ok_cases = [
        (
            "嵌套写法 + PEM + ALPN",
            json!({"tls": {"server_name": "proxy.test", "certificate": pem, "alpn": ["http/1.1"]}}),
            "http/1.1",
        ),
        (
            "平铺写法 + base64 DER + sni",
            json!({"tls": true, "sni": "proxy.test", "certificate": der, "alpn": "h2"}),
            "h2",
        ),
        (
            "insecure 不校验证书",
            json!({"tls": {"enabled": "1", "skip_cert_verify": true}}),
            "-",
        ),
    ];
    for (what, tls, alpn) in ok_cases {
        let p = https_plane(a.port(), tls).unwrap();
        let mut s = p
            .dial_tcp(1, peer(), &domain("x.test", 443))
            .await
            .unwrap_or_else(|err| panic!("{what}: {err}"));
        ping(&mut s).await;
        assert_eq!(
            lock(&seen).pop().unwrap(),
            format!("{alpn}|CONNECT x.test:443 HTTP/1.1"),
            "{what}"
        );
    }

    // 握手失败：系统根证书不信自签证书；名字与证书不符；enabled=false 时按明文发 CONNECT（TLS 服务端收不到合法请求）
    for (what, tls) in [
        (
            "不信任的证书",
            json!({"tls": {"server_name": "proxy.test"}}),
        ),
        (
            "名字不符",
            json!({"tls": {"server_name": "other.test", "certificate": c.cert.pem()}}),
        ),
    ] {
        let p = https_plane(a.port(), tls).unwrap();
        let err = p
            .dial_tcp(1, peer(), &domain("x.test", 443))
            .await
            .unwrap_err();
        assert!(err.to_string().contains("TLS 握手失败"), "{what}: {err}");
    }
    let p = https_plane(a.port(), json!({"tls": {"enabled": false}})).unwrap();
    assert!(
        p.dial_tcp(1, peer(), &domain("x.test", 443)).await.is_err(),
        "没开 TLS 时按明文 CONNECT"
    );
    assert!(lock(&seen).is_empty());
}

/// 上游是 IP、没配 SNI：按 IP 校验证书（Go 在这里直接报错）。
#[tokio::test(flavor = "multi_thread")]
async fn https_proxy_ip_server_checks_ip_san() {
    let e = echo().await;
    let (a, c, seen) = https_proxy(&["127.0.0.1"], e).await;
    let p = https_plane(a.port(), json!({"tls": {"certificate": c.cert.pem()}})).unwrap();
    ping(&mut p.dial_tcp(1, peer(), &domain("x.test", 80)).await.unwrap()).await;
    assert_eq!(lock(&seen).len(), 1);

    let (a, c, _) = https_proxy(&["proxy.test"], e).await;
    let p = https_plane(a.port(), json!({"tls": {"certificate": c.cert.pem()}})).unwrap();
    let err = p
        .dial_tcp(1, peer(), &domain("x.test", 80))
        .await
        .unwrap_err();
    assert!(err.to_string().contains("TLS 握手失败"), "{err}");
}

#[test]
fn https_proxy_config_errors() {
    for (tls, want) in [
        (
            json!({"tls": {"fingerprint": "Chrome"}}),
            "创建出站 \"h\": Rust 版 pdnd 不支持 uTLS 指纹（\"chrome\"，没有纯 Rust 实现）；去掉 fingerprint / utls 用标准 TLS",
        ),
        (
            json!({"tls": true, "utls": "firefox"}),
            "创建出站 \"h\": Rust 版 pdnd 不支持 uTLS 指纹（\"firefox\"，没有纯 Rust 实现）；去掉 fingerprint / utls 用标准 TLS",
        ),
        (
            json!({"tls": {"certificate": "!!"}}),
            "创建出站 \"h\": certificate 既不是 PEM 也不是 base64: Invalid symbol 33, offset 0.",
        ),
        (
            json!({"tls": {"certificate": "AAAA"}}),
            "创建出站 \"h\": certificate 解析不出任何证书",
        ),
        (
            json!({"tls": {"server_name": "a b"}}),
            "创建出站 \"h\": server_name \"a b\" 不合法",
        ),
    ] {
        assert_eq!(https_plane(1, tls).err().unwrap(), want);
    }
    // 指纹写空串照常
    assert!(https_plane(1, json!({"tls": {"fingerprint": ""}})).is_ok());
}

/// 自签证书（SAN proxy.test）；`ca` 时带 CA:TRUE（`openssl req -x509` 的默认产物），`f` 再改别的字段。
fn self_signed(
    ca: bool,
    f: impl FnOnce(&mut rcgen::CertificateParams),
) -> (rcgen::Certificate, rcgen::KeyPair) {
    let mut params = rcgen::CertificateParams::new(vec!["proxy.test".to_owned()]).unwrap();
    if ca {
        params.is_ca = rcgen::IsCa::Ca(rcgen::BasicConstraints::Unconstrained);
    }
    f(&mut params);
    let key = rcgen::KeyPair::generate().unwrap();
    (params.self_signed(&key).unwrap(), key)
}

/// 配了 `certificate` 且对端证书与它逐字节相同：照 Go x509 只查主机名、有效期、EKU，CA:TRUE 也认；
/// 别的证书、过期、未生效、名字不符、EKU 只给 clientAuth 都不认（insecure 缺省关）。
#[tokio::test(flavor = "multi_thread")]
async fn https_proxy_self_signed_ca_cert() {
    use rcgen::{ExtendedKeyUsagePurpose as Eku, date_time_ymd};
    let e = echo().await;
    let (other, _) = self_signed(true, |_| {});
    // (说明, 该不该连上, 代理用的证书, 私钥, 配置里写的证书〔None 为同一张〕, server_name)
    let cases = vec![
        {
            let (c, k) = self_signed(true, |_| {});
            ("CA:TRUE 自签", true, c, k, None, "proxy.test")
        },
        {
            let (c, k) = self_signed(false, |_| {});
            ("CA:FALSE 自签", true, c, k, None, "proxy.test")
        },
        {
            let (c, k) = self_signed(true, |p| p.extended_key_usages = vec![Eku::ServerAuth]);
            ("CA:TRUE + EKU serverAuth", true, c, k, None, "proxy.test")
        },
        {
            let (c, k) = self_signed(true, |_| {});
            (
                "配的是别的证书",
                false,
                c,
                k,
                Some(other.pem()),
                "proxy.test",
            )
        },
        {
            let (c, k) = self_signed(true, |_| {});
            ("名字不符", false, c, k, None, "other.test")
        },
        {
            let (c, k) = self_signed(true, |p| {
                p.not_before = date_time_ymd(2000, 1, 1);
                p.not_after = date_time_ymd(2001, 1, 1);
            });
            ("过期", false, c, k, None, "proxy.test")
        },
        {
            let (c, k) = self_signed(true, |p| {
                p.not_before = date_time_ymd(2090, 1, 1);
                p.not_after = date_time_ymd(2091, 1, 1);
            });
            ("未生效", false, c, k, None, "proxy.test")
        },
        {
            let (c, k) = self_signed(true, |p| p.extended_key_usages = vec![Eku::ClientAuth]);
            ("EKU 只有 clientAuth", false, c, k, None, "proxy.test")
        },
    ];
    for (what, ok, cert, key, configured, sni) in cases {
        let (a, seen) = serve(cert.der().clone(), &key, e).await;
        let pem = configured.unwrap_or_else(|| cert.pem());
        let p = https_plane(
            a.port(),
            json!({"tls": {"server_name": sni, "certificate": pem}}),
        )
        .unwrap();
        let r = p.dial_tcp(1, peer(), &domain("x.test", 443)).await;
        if ok {
            ping(&mut r.unwrap_or_else(|err| panic!("{what}: {err}"))).await;
            assert_eq!(lock(&seen).len(), 1, "{what}");
        } else {
            let err = r.err().unwrap_or_else(|| panic!("{what}: 不该连上"));
            assert!(err.to_string().contains("TLS 握手失败"), "{what}: {err}");
            assert!(lock(&seen).is_empty(), "{what}");
        }
    }
}
