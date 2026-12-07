//! fraw 出站：只做配置校验，校验通过也建不起来（同 Go 节点）。
//!
//! Go 版 `outbound/fraw.go` 要宿主显式提供 WebRTC 网络（`FrawNetworkProvider`，只有客户端的 `hostnet` 实现）；
//! 节点内核交给出站的拨号器是内建 direct（或绑源 IP 的 direct），没有这个能力，所以节点上 fraw 出站
//! 总是在建出站时报「fraw 缺少平台WebRTC网络能力」、整张分流表被拒。这里照搬：先按 Go `parseFrawConfig`
//! 逐条校验（报错文案与先后一致），通过后报同一句。

use std::collections::HashSet;
use std::net::IpAddr;

use serde_json::Value;

use super::Raw;

const KEYS: &[&str] = &[
    "endpoint",
    "signaling",
    "user",
    "password",
    "server_name",
    "certificate_sha256",
    "candidate_ips",
    "local_candidate_ips",
    "mode",
    "wire_version",
];

const ERR_NO_NET: &str = "fraw 缺少平台WebRTC网络能力";

fn has_null(v: &Value) -> bool {
    match v {
        Value::Null => true,
        Value::Array(a) => a.iter().any(has_null),
        Value::Object(o) => o.values().any(has_null),
        _ => false,
    }
}

fn bad() -> String {
    "fraw 配置字段或类型不合法".into()
}

fn string(m: &Raw, k: &str) -> Result<String, String> {
    match m.get(k) {
        None => Ok(String::new()),
        Some(Value::String(s)) => Ok(s.clone()),
        Some(_) => Err(bad()),
    }
}

/// 字符串数组；键不在为 None（Go 的 nil 切片），`[]` 为空 Vec。
fn strings(m: &Raw, k: &str) -> Result<Option<Vec<String>>, String> {
    match m.get(k) {
        None => Ok(None),
        Some(Value::Array(a)) => a
            .iter()
            .map(|v| v.as_str().map(str::to_owned).ok_or_else(bad))
            .collect::<Result<_, _>>()
            .map(Some),
        Some(_) => Err(bad()),
    }
}

/// `endpoint`：只收 `https://主机[:端口]`，不带路径、凭据、查询与片段（Go `url.Parse` 后的那几条）。
fn check_endpoint(raw: &str) -> Result<(), String> {
    const SHAPE: &str = "fraw endpoint 需要无路径和凭据的 HTTPS 来源";
    let shape = || SHAPE.to_owned();
    let rest = match raw.split_once("://") {
        Some((scheme, rest)) if scheme.eq_ignore_ascii_case("https") => rest,
        _ => return Err(shape()),
    };
    // 主机部分之后还有任何东西（路径、查询、片段）都不收；`@` 是凭据
    if rest.contains(['/', '?', '#', '@']) || rest.chars().any(|c| c.is_ascii_control() || c == ' ')
    {
        return Err(shape());
    }
    let (host, port) = if let Some(v6) = rest.strip_prefix('[') {
        let (h, after) = v6.split_once(']').ok_or_else(shape)?;
        match after {
            "" => (h, None),
            p => (h, Some(p.strip_prefix(':').ok_or_else(shape)?)),
        }
    } else {
        match rest.rsplit_once(':') {
            Some((h, p)) => (h, Some(p)),
            None => (rest, None),
        }
    };
    if host.is_empty() || host.contains(['[', ']']) {
        return Err(shape());
    }
    match port {
        None => Ok(()),
        Some("") => Err("fraw endpoint 端口不能为空".into()),
        // url.Parse 本身就拒非数字端口
        Some(p) if !p.bytes().all(|b| b.is_ascii_digit()) => Err(shape()),
        Some(p) => match p.parse::<u16>() {
            Ok(n) if n != 0 => Ok(()),
            _ => Err("fraw endpoint 端口不合法".into()),
        },
    }
}

fn link_local(ip: IpAddr) -> bool {
    match ip {
        IpAddr::V4(v4) => v4.is_link_local(),
        IpAddr::V6(v6) => v6.is_unicast_link_local(),
    }
}

/// 一组候选 IP（Go `netip.ParseAddr` 口径：带 zone 的不收，映射地址按 IPv4 看）。
fn check_ips(list: &[String], parse_err: &str, bad_or_dup: &str) -> Result<(), String> {
    let mut seen = HashSet::new();
    for v in list {
        let ip: IpAddr = v.parse().map_err(|_| parse_err.to_owned())?;
        let ip = ip.to_canonical();
        if ip.is_unspecified() || ip.is_multicast() || link_local(ip) || !seen.insert(ip) {
            return Err(bad_or_dup.to_owned());
        }
    }
    Ok(())
}

/// 按 Go `parseFrawConfig` 的顺序校验。
fn check(m: &Raw) -> Result<(), String> {
    if m.values().any(has_null) {
        return Err("fraw 配置不合法".into());
    }
    if m.keys().any(|k| !KEYS.contains(&k.as_str())) {
        return Err(bad());
    }
    let endpoint = string(m, "endpoint")?;
    let mut signaling = string(m, "signaling")?;
    let user = string(m, "user")?;
    let password = string(m, "password")?;
    string(m, "server_name")?;
    let pin = string(m, "certificate_sha256")?;
    let mode = string(m, "mode")?;
    let version = match m.get("wire_version") {
        None => 0,
        Some(Value::Number(n)) => n.as_i64().ok_or_else(bad)?,
        Some(_) => return Err(bad()),
    };
    let candidates = strings(m, "candidate_ips")?.unwrap_or_default();
    let local = strings(m, "local_candidate_ips")?;

    check_endpoint(&endpoint)?;
    if version != 1
        || (mode != "datachannel" && mode != "media")
        || user.is_empty()
        || user.len() > 256
        || password.is_empty()
    {
        return Err("fraw 需要 wire_version=1、datachannel 或 media 与有效身份凭据".into());
    }
    if signaling.is_empty() {
        signaling = "https".into();
    }
    if !matches!(signaling.as_str(), "https" | "websocket" | "preshared") {
        return Err("fraw 信令模式不支持".into());
    }
    if mode == "media" && signaling == "preshared" {
        return Err("fraw 媒体模式不支持预共享信令".into());
    }
    // Go hex.DecodeString 后要 32 字节：即 64 个十六进制字符（大小写都收）
    if !pin.is_empty() && (pin.len() != 64 || !pin.bytes().all(|b| b.is_ascii_hexdigit())) {
        return Err("fraw 证书钉扎需要64位SHA256十六进制".into());
    }
    if candidates.is_empty() || candidates.len() > 16 {
        return Err("fraw 需要1–16个显式远端候选IP".into());
    }
    check_ips(
        &candidates,
        "fraw 候选地址不合法",
        "fraw 候选地址不合法或重复",
    )?;
    if let Some(local) = local {
        if local.is_empty() || local.len() > 16 {
            return Err("fraw 本地候选筛选需要1–16个IP".into());
        }
        check_ips(
            &local,
            "fraw 本地候选地址不合法",
            "fraw 本地候选地址不合法或重复",
        )?;
    }
    Ok(())
}

/// 建 fraw 出站：配置不合法报对应原因，合法也报「缺少平台WebRTC网络能力」（同 Go 节点）。
pub(super) fn reject(m: &Raw) -> String {
    check(m).err().unwrap_or_else(|| ERR_NO_NET.into())
}

#[cfg(test)]
mod tests {
    use serde_json::json;

    use super::*;

    fn fixture() -> Raw {
        json!({"endpoint": "https://signal.example.test", "user": "public-user-fixture",
            "password": "fixture-pass", "candidate_ips": ["192.0.2.1", "2001:db8::1"],
            "mode": "datachannel", "wire_version": 1})
        .as_object()
        .unwrap()
        .clone()
    }

    fn with(k: &str, v: Value) -> String {
        let mut m = fixture();
        m.insert(k.into(), v);
        reject(&m)
    }

    /// 同 Go `TestFrawConfigStrict` / `TestFrawMediaMode` / `TestFrawRequiresExplicitNetwork`。
    #[test]
    fn config_follows_go() {
        assert_eq!(reject(&fixture()), ERR_NO_NET);
        for (mode, sig) in [
            ("media", "https"),
            ("media", "websocket"),
            ("datachannel", "preshared"),
        ] {
            let mut m = fixture();
            m.insert("mode".into(), json!(mode));
            m.insert("signaling".into(), json!(sig));
            assert_eq!(reject(&m), ERR_NO_NET, "{mode} {sig}");
        }
        let ok = [
            ("endpoint", json!("HTTPS://signal.example.test:8443")),
            ("endpoint", json!("https://[2001:db8::1]:443")),
            ("certificate_sha256", json!("AB".repeat(32))),
            ("server_name", json!("")),
            ("local_candidate_ips", json!(["192.0.2.9"])),
            ("user", json!("u".repeat(256))),
        ];
        for (k, v) in ok {
            assert_eq!(with(k, v.clone()), ERR_NO_NET, "{k} {v}");
        }
        let shape = "fraw endpoint 需要无路径和凭据的 HTTPS 来源";
        let cred = "fraw 需要 wire_version=1、datachannel 或 media 与有效身份凭据";
        let cand = "fraw 候选地址不合法或重复";
        let local = "fraw 本地候选地址不合法或重复";
        let many: Vec<String> = vec![String::new(); 17];
        for (k, v, want) in [
            ("endpoint", json!("http://signal.example.test"), shape),
            (
                "endpoint",
                json!("https://signal.example.test/offer"),
                shape,
            ),
            ("endpoint", json!("https://signal.example.test/"), shape),
            (
                "endpoint",
                json!("https://user:pw@signal.example.test"),
                shape,
            ),
            (
                "endpoint",
                json!("https://signal.example.test?secret=x"),
                shape,
            ),
            ("endpoint", json!("https://signal.example.test?"), shape),
            (
                "endpoint",
                json!("https://signal.example.test#fragment"),
                shape,
            ),
            ("endpoint", json!("https://"), shape),
            ("endpoint", json!("https://signal.example.test:x"), shape),
            (
                "endpoint",
                json!("https://signal.example.test:0"),
                "fraw endpoint 端口不合法",
            ),
            (
                "endpoint",
                json!("https://signal.example.test:65536"),
                "fraw endpoint 端口不合法",
            ),
            (
                "endpoint",
                json!("https://signal.example.test:"),
                "fraw endpoint 端口不能为空",
            ),
            ("signaling", json!("unknown"), "fraw 信令模式不支持"),
            ("signaling", json!(true), "fraw 配置字段或类型不合法"),
            ("mode", json!("srtp"), cred),
            ("wire_version", json!(2), cred),
            ("wire_version", json!(1.5), "fraw 配置字段或类型不合法"),
            ("user", json!(""), cred),
            ("user", json!("u".repeat(257)), cred),
            ("password", json!(true), "fraw 配置字段或类型不合法"),
            (
                "certificate_sha256",
                json!("not-hex"),
                "fraw 证书钉扎需要64位SHA256十六进制",
            ),
            (
                "certificate_sha256",
                json!("abcd"),
                "fraw 证书钉扎需要64位SHA256十六进制",
            ),
            ("insecure", json!(true), "fraw 配置字段或类型不合法"),
            ("candidate_ips", json!([]), "fraw 需要1–16个显式远端候选IP"),
            (
                "candidate_ips",
                json!(many),
                "fraw 需要1–16个显式远端候选IP",
            ),
            ("candidate_ips", json!(["0.0.0.0"]), cand),
            ("candidate_ips", json!(["224.0.0.1"]), cand),
            ("candidate_ips", json!(["169.254.1.1"]), cand),
            (
                "candidate_ips",
                json!(["fe80::1%fixture"]),
                "fraw 候选地址不合法",
            ),
            (
                "candidate_ips",
                json!(["node.example.test"]),
                "fraw 候选地址不合法",
            ),
            ("candidate_ips", json!(["::ffff:0.0.0.0"]), cand),
            ("candidate_ips", json!(["::ffff:224.0.0.1"]), cand),
            ("candidate_ips", json!(["::ffff:169.254.1.1"]), cand),
            (
                "candidate_ips",
                json!(["192.0.2.1", "::ffff:192.0.2.1"]),
                cand,
            ),
            ("candidate_ips", json!([1]), "fraw 配置字段或类型不合法"),
            ("signaling", Value::Null, "fraw 配置不合法"),
            ("certificate_sha256", Value::Null, "fraw 配置不合法"),
            ("server_name", Value::Null, "fraw 配置不合法"),
            ("local_candidate_ips", Value::Null, "fraw 配置不合法"),
            (
                "local_candidate_ips",
                json!([]),
                "fraw 本地候选筛选需要1–16个IP",
            ),
            (
                "local_candidate_ips",
                json!(["fixture.example.test"]),
                "fraw 本地候选地址不合法",
            ),
            ("local_candidate_ips", json!(["::ffff:0.0.0.0"]), local),
            (
                "local_candidate_ips",
                json!(["192.0.2.1", "::ffff:192.0.2.1"]),
                local,
            ),
            ("local_candidate_ips", json!(["224.0.0.1"]), local),
            ("local_candidate_ips", json!(["169.254.1.1"]), local),
            (
                "local_candidate_ips",
                json!(["fe80::1%fixture"]),
                "fraw 本地候选地址不合法",
            ),
            (
                "local_candidate_ips",
                json!(many),
                "fraw 本地候选筛选需要1–16个IP",
            ),
        ] {
            assert_eq!(with(k, v.clone()), want, "{k} {v}");
        }
        let mut m = fixture();
        m.insert("mode".into(), json!("media"));
        m.insert("signaling".into(), json!("preshared"));
        assert_eq!(reject(&m), "fraw 媒体模式不支持预共享信令");
    }
}
