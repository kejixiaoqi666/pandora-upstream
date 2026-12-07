//! 能力矩阵、自检与 Hello 能力名的单测：名字与 Go 对拍（读仓库里 Go 的 protocols.json、panel/types.go）。

use std::collections::HashSet;
use std::path::PathBuf;

use crate::capabilities::*;
use crate::daemon::session_features;

fn repo_file(rel: &str) -> String {
    let p = PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("../../..")
        .join(rel);
    std::fs::read_to_string(&p).unwrap_or_else(|e| panic!("读 {}: {e}", p.display()))
}

fn strs(v: &serde_json::Value, key: &str) -> Vec<String> {
    v.get(key)
        .and_then(|a| a.as_array())
        .map(|a| a.iter().map(|s| s.as_str().unwrap().to_owned()).collect())
        .unwrap_or_default()
}

/// Rust 矩阵的协议、网络、安全、feature、边界都必须是 Go 矩阵的子集，顺序同 Go；只有 status 允许降级。
#[test]
fn matrix_is_subset_of_go_in_go_order() {
    let go: serde_json::Value =
        serde_json::from_str(&repo_file("nodeapi/protocols/protocols.json")).unwrap();
    let go = go["protocols"].as_array().unwrap();
    let mut last = 0;
    for c in CAPABILITIES {
        let (i, g) = go
            .iter()
            .enumerate()
            .find(|(_, g)| g["name"] == c.protocol)
            .unwrap_or_else(|| panic!("{} 不在 Go 矩阵里", c.protocol));
        assert!(i >= last, "{} 顺序与 Go 不同", c.protocol);
        last = i;
        for (key, mine) in [
            ("networks", c.networks),
            ("security", c.security),
            ("features", c.features),
            ("boundaries", c.boundaries),
        ] {
            let theirs = strs(g, key);
            let pos: Vec<usize> = mine
                .iter()
                .map(|m| {
                    theirs
                        .iter()
                        .position(|t| t == m)
                        .unwrap_or_else(|| panic!("{} 的 {key} 多了 Go 没有的 {m}", c.protocol))
                })
                .collect();
            assert!(pos.is_sorted(), "{} 的 {key} 顺序与 Go 不同", c.protocol);
        }
    }
}

/// 没验收的不列：vless 的 REALITY-QUIC 实验项、REALITY 版 anytls；fraw 媒体模式已验收，列出。
#[test]
fn unaccepted_items_not_listed() {
    let fraw = capability_for("fraw").unwrap();
    assert!(fraw.features.contains(&"srtp-media-vp8"));
    assert!(fraw.boundaries.contains(&"media-no-preshared"));
    let vless = capability_for("vless").unwrap();
    assert!(!vless.features.contains(&"reality-h3-experimental"));
    assert_eq!(vless.status, "stable");
    let anytls = capability_for("anytls").unwrap();
    assert!(!anytls.security.contains(&"reality"));
    assert!(capability_for(" SS ").is_some_and(|c| c.protocol == "shadowsocks"));
}

/// 内核协议表与矩阵一致（发布前 `--self-check` 必须 ok）。
#[test]
fn self_check_ok_against_kernel() {
    let r = self_check();
    assert_eq!(r.status, "ok", "{r:?}");
    assert_eq!(r.capability_count, CAPABILITIES.len());
    assert!(r.registered_adapters.is_sorted());
    let mut out = Vec::new();
    write_json(&mut out, &r).unwrap();
    let text = String::from_utf8(out).unwrap();
    // omitempty：ok 时不出 missing / unexpected
    assert!(!text.contains("missing_capabilities") && !text.contains("unexpected_adapters"));
    assert!(text.starts_with("{\n  \"kernel\": \"pandora-native\",\n  \"status\": \"ok\",\n"));
    assert!(text.ends_with("}\n"));
}

#[test]
fn self_check_reports_drift() {
    let mut reg: Vec<&str> = pdnd_kernel::PROTOCOLS
        .iter()
        .copied()
        .filter(|p| *p != "tuic")
        .collect();
    reg.extend(["ss", "wireguard"]);
    let r = self_check_with(&reg);
    assert_eq!(r.status, "failed");
    assert_eq!(r.missing_capabilities, vec!["tuic"]);
    // 别名 ss 放过（同 Go）
    assert_eq!(r.unexpected_adapters, vec!["wireguard"]);
    assert!(r.registered_adapters.contains(&"ss".to_owned()));
}

/// 输出形状同 Go json.Encoder + SetIndent：字段顺序、两格缩进、空数组字段省略、末尾换行。
#[test]
fn capability_json_shape() {
    let mut out = Vec::new();
    write_json(&mut out, &capability_report()).unwrap();
    let text = String::from_utf8(out).unwrap();
    assert!(text.starts_with(
        "{\n  \"kernel\": \"pandora-native\",\n  \"capabilities\": [\n    {\n      \"protocol\": \"vless\",\n      \"status\": \"stable\",\n      \"networks\": [\n"
    ));
    assert!(text.ends_with("]\n}\n"));
    let v: serde_json::Value = serde_json::from_str(&text).unwrap();
    let ss = v["capabilities"]
        .as_array()
        .unwrap()
        .iter()
        .find(|c| c["protocol"] == "shadowsocks")
        .unwrap();
    assert!(ss.get("security").is_none(), "空 security 应省略：{ss}");
    // serde_json::Value 的 Map 会按键排序，字段顺序直接看原文
    let first = &text[..text.find("    },").unwrap()];
    let pos: Vec<usize> = [
        "protocol",
        "status",
        "networks",
        "security",
        "features",
        "boundaries",
    ]
    .iter()
    .map(|k| first.find(&format!("\"{k}\":")).unwrap())
    .collect();
    assert!(pos.is_sorted(), "字段顺序与 Go 不同：{pos:?}");
}

/// Hello 能力名都是 Go 定义过的；Go 报的固定能力名全报。
#[test]
fn hello_features_are_go_names_and_accepted_only() {
    let go: HashSet<String> =
        std::fs::read_dir(PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("../../../pdnd/panel"))
            .unwrap()
            .filter_map(|e| {
                let p = e.ok()?.path();
                (p.extension()? == "go").then(|| std::fs::read_to_string(p).unwrap())
            })
            .flat_map(|src| {
                src.lines()
                    .filter(|l| {
                        l.trim_start().starts_with("const Feature") || l.contains("Feature")
                    })
                    .filter_map(|l| {
                        let (_, rest) = l.split_once("= \"")?;
                        Some(rest.split('"').next()?.to_owned())
                    })
                    .collect::<Vec<_>>()
            })
            .collect();
    assert!(
        go.contains("hy2_hop") && go.contains("users_delta"),
        "{go:?}"
    );
    let mine = session_features(true, true);
    for f in &mine {
        // dns:<托管商> 是 Go 按前缀拼出来的
        let known = go.contains(f) || f.strip_prefix("dns:").is_some_and(|n| !n.is_empty());
        assert!(known, "{f} 不是 Go 的能力名");
    }
    for f in [
        "upgrade_v1",
        "access_v1",
        "bandwidth_limit_v1",
        "send_through_v1",
        "outbound_group_v1",
        "cert_acme_v1",
        "dns_providers_v1",
        "dns:cloudflare",
        "users_delta",
        "conn_limit_v1",
        "ss_uot_v1",
        "proto_fraw_v1",
        "fraw_media_v1",
    ] {
        assert!(mine.iter().any(|m| m == f), "{f} 该报");
    }
    // 没本机升级条件（或不是主面板）、没开留证时不报这两项
    let plain = session_features(false, false);
    assert!(!plain.iter().any(|m| m == "upgrade_v1" || m == "access_v1"));
    assert_eq!(
        crate::daemon::dns_provider_features(&["b", "a", "b"]),
        ["dns_providers_v1", "dns:a", "dns:b"]
    );
    let uniq: HashSet<&String> = mine.iter().collect();
    assert_eq!(uniq.len(), mine.len(), "能力名重复");
}

/// 固定能力名与 Go `sessionFeatures` 逐项、同顺序（upgrade_v1 / access_v1 / dns:* 是按条件追加的，不在比对内）。
#[test]
fn hello_fixed_features_match_go_order() {
    let root = PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("../../../pdnd");
    let types = std::fs::read_to_string(root.join("panel/types.go")).unwrap();
    let value = |name: &str| -> String {
        types
            .lines()
            .find_map(|l| {
                let l = l.trim().trim_start_matches("const ");
                let (k, v) = l.split_once('=')?;
                (k.trim() == name).then(|| v.trim().trim_matches('"').to_owned())
            })
            .unwrap_or_else(|| panic!("Go 没定义 {name}"))
    };
    let src = std::fs::read_to_string(root.join("upgrade_cmd.go")).unwrap();
    let body = src.split_once("func sessionFeatures").unwrap().1;
    let list = body
        .split_once("[]string{")
        .unwrap()
        .1
        .split_once('}')
        .unwrap()
        .0;
    let go: Vec<String> = list
        .split(',')
        .filter_map(|x| x.trim().strip_prefix("panel."))
        .map(value)
        .collect();
    assert!(go.len() >= 17 && go[0] == "users_delta", "{go:?}");
    let mine: Vec<String> = session_features(false, false)
        .into_iter()
        .filter(|f| !f.starts_with("dns"))
        .collect();
    assert_eq!(mine, go);
}
