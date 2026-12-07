//! 配置解析与 UUID。

use super::*;
use serde_json::json;

fn raw(v: serde_json::Value) -> Raw {
    v.as_object().unwrap().clone()
}

const KEY: &str = "SGVsbG9IZWxsb0hlbGxvSGVsbG9IZWxsb0hlbGxvMDE";

#[test]
fn spec() {
    assert!(parse_spec(&raw(json!({}))).unwrap().reality.is_none());
    let ok = parse_spec(&raw(json!({
        "security": "reality", "dest": "example.com:443", "server_names": ["Example.COM."],
        "private_key": KEY, "short_ids": ["", "0123abcd"], "max_time_diff": "1m30s", "xver": "1"
    })))
    .unwrap();
    let r = ok.reality.unwrap();
    assert!(r.server_names.contains("example.com"));
    assert_eq!(r.short_ids, [[0; 8], [1, 0x23, 0xab, 0xcd, 0, 0, 0, 0]]);
    assert_eq!((r.max_time_diff, r.xver), (Some(90_000), 1));
    let e = |v| parse_spec(&raw(v)).err().unwrap();
    assert!(e(json!({"network": "kcp", "mtu": 100})).contains("mtu"));
    assert!(matches!(
        &*parse_spec(&raw(json!({"network": "m-kcp"})))
            .unwrap()
            .network,
        crate::transport::Network::Mkcp(_)
    ));
    assert!(e(json!({"network": "xhttp", "mode": "nope"})).contains("mode"));
    assert!(matches!(
        parse_spec(&raw(json!({"network": "xhttp", "path": "/x"})))
            .unwrap()
            .network
            .as_ref(),
        crate::transport::Network::Xhttp(_)
    ));
    // REALITY + grpc 配了 host 时另认 server_names 作 :authority
    let g = parse_spec(&raw(json!({
        "network": "grpc", "host": "h.test", "security": "reality", "dest": "a.com:443",
        "server_names": "a.com", "private_key": KEY
    })))
    .unwrap();
    assert_eq!(
        *g.network,
        crate::transport::Network::Grpc {
            path: "/GunService/Tun".into(),
            hosts: vec!["h.test".into(), "a.com".into()]
        }
    );
    assert!(e(json!({"tls": true})).contains("TLS"));
    assert!(e(json!({"fallback": "http://127.0.0.1:80"})).contains("fallback"));
    let fb = parse_spec(&raw(json!({"fallback": "127.0.0.1:80"}))).unwrap();
    assert_eq!(fb.fallback.as_deref(), Some("127.0.0.1:80"));
    assert!(parse_spec(&raw(json!({}))).unwrap().fallback.is_none());
    let base = json!({"security": "reality", "dest": "a.com:443", "server_names": "a.com", "private_key": KEY});
    let with = |k: &str, v: serde_json::Value| {
        let mut m = base.clone();
        m[k] = v;
        e(m)
    };
    assert!(with("dest", json!("a.com")).contains("host:port"));
    assert!(with("server_names", json!([])).contains("server_name"));
    assert!(with("private_key", json!("abc")).contains("32"));
    assert!(with("short_ids", json!(["abc"])).contains("short_id"));
    assert!(with("max_time_diff", json!(601)).contains("10 分钟"));
    assert!(with("xver", json!(3)).contains("xver"));
    assert_eq!(go_duration_ms("500ms"), Some(500));
    assert_eq!(go_duration_ms("x"), None);
}

#[test]
fn uuids() {
    let u = parse_uuid("5F8C6A2E-3B1D-4C7A-9E2F-0A1B2C3D4E5F").unwrap();
    assert_eq!(u[0], 0x5f);
    assert_eq!(parse_uuid("5f8c6a2e3b1d4c7a9e2f0a1b2c3d4e5f"), Some(u));
    assert!(parse_uuid("5f8c").is_none());
}
