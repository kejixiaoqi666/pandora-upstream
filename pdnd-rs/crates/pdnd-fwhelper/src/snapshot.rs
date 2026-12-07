//! 检测快照（同 Go `fwhelper/snapshot.go`）：助手每次运行后把内核里已被标记的来源与计数器导出到 scanners.json（0644），
//! 节点（pandora 用户）读它来上报面板。节点自己拿不到 `CAP_NET_ADMIN`，没法 `nft list`，只能经助手转一手。

use std::net::IpAddr;

use serde::{Deserialize, Serialize};
use serde_json::Value;
use time::OffsetDateTime;

/// 快照里最多保留的被标记来源数。
pub const MAX_FLAGGED: usize = 10_000;

/// 内核端口扫描判定标记的一个来源。IPv6 是 /64 前缀的网络地址（检测集合按 /64 取键）。
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct FlaggedSource {
    pub addr: String,
    /// 标记还剩多久到期；`timeout_sec` 是标记的总时长。已标记多久 = `timeout_sec − expires_sec`。
    pub expires_sec: i64,
    pub timeout_sec: i64,
}

/// 某一刻内核里的检测状态。计数器是自表创建起的包数（表被删重建会清零）。
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Snapshot {
    #[serde(with = "time::serde::rfc3339")]
    pub at: OffsetDateTime,
    #[serde(default)]
    pub flagged: Vec<FlaggedSource>,
    #[serde(default)]
    pub deny_dropped: u64,
    #[serde(default)]
    pub scan_flagged: u64,
    #[serde(default)]
    pub scan_dropped: u64,
}

impl Default for Snapshot {
    fn default() -> Self {
        Self {
            at: OffsetDateTime::UNIX_EPOCH,
            flagged: Vec::new(),
            deny_dropped: 0,
            scan_flagged: 0,
            scan_dropped: 0,
        }
    }
}

fn nftables(data: &[u8]) -> Result<Vec<Value>, String> {
    let doc: Value = serde_json::from_slice(data).map_err(|e| format!("解析 nft JSON：{e}"))?;
    Ok(match doc.get("nftables") {
        Some(Value::Array(items)) => items.clone(),
        _ => Vec::new(),
    })
}

fn int_of(v: Option<&Value>) -> Option<i64> {
    v.and_then(Value::as_i64)
}

/// 解析 `nft -j list set` 输出里的元素。元素可以是字符串，也可以是 `{"elem":{"val","timeout","expires"}}`。
///
/// # Errors
/// JSON 不合法、元素格式不认识或地址不合法。
pub fn parse_snapshot_set(data: &[u8]) -> Result<Vec<FlaggedSource>, String> {
    let mut out = Vec::new();
    for item in nftables(data)? {
        let Some(set) = item.get("set").filter(|s| s.is_object()) else {
            continue;
        };
        let set_timeout = int_of(set.get("timeout")).unwrap_or(0);
        let elems = set
            .get("elem")
            .and_then(Value::as_array)
            .cloned()
            .unwrap_or_default();
        for raw in elems {
            if let Value::String(addr) = raw {
                out.push(FlaggedSource {
                    addr,
                    expires_sec: set_timeout,
                    timeout_sec: set_timeout,
                });
                continue;
            }
            let elem = raw.get("elem");
            let val = elem
                .and_then(|e| e.get("val"))
                .and_then(Value::as_str)
                .unwrap_or("");
            if val.is_empty() {
                return Err("nft JSON 里的元素格式不认识".into());
            }
            let timeout = int_of(elem.and_then(|e| e.get("timeout"))).unwrap_or(set_timeout);
            let expires = int_of(elem.and_then(|e| e.get("expires"))).unwrap_or(timeout);
            out.push(FlaggedSource {
                addr: val.to_string(),
                expires_sec: expires,
                timeout_sec: timeout,
            });
        }
    }
    for f in &mut out {
        let a: IpAddr = f
            .addr
            .parse()
            .map_err(|_| format!("nft JSON 里的地址 {:?} 不合法", f.addr))?;
        f.addr = a.to_string();
    }
    out.truncate(MAX_FLAGGED);
    Ok(out)
}

/// 解析 `nft -j list counters` 的输出，返回 (`deny_dropped`, `scan_flagged`, `scan_dropped`) 三个计数器的包数。
///
/// # Errors
/// JSON 不合法。
pub fn parse_snapshot_counters(data: &[u8]) -> Result<(u64, u64, u64), String> {
    let (mut deny, mut flagged, mut dropped) = (0, 0, 0);
    for item in nftables(data)? {
        let Some(c) = item.get("counter") else {
            continue;
        };
        let packets = c.get("packets").and_then(Value::as_u64).unwrap_or(0);
        match c.get("name").and_then(Value::as_str) {
            Some("deny_dropped") => deny = packets,
            Some("scan_flagged") => flagged = packets,
            Some("scan_dropped") => dropped = packets,
            _ => {}
        }
    }
    Ok((deny, flagged, dropped))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn set_elements_both_forms() {
        let data = br#"{"nftables":[{"metainfo":{"version":"1.0.6"}},
            {"set":{"family":"inet","name":"scanners6","timeout":600,
              "elem":["2001:db8:0:0::",{"elem":{"val":"2001:db8:1::","timeout":300,"expires":120}},
                      {"elem":{"val":"2001:db8:2::"}}]}}]}"#;
        let got = parse_snapshot_set(data).unwrap();
        assert_eq!(
            got,
            vec![
                FlaggedSource {
                    addr: "2001:db8::".into(),
                    expires_sec: 600,
                    timeout_sec: 600
                },
                FlaggedSource {
                    addr: "2001:db8:1::".into(),
                    expires_sec: 120,
                    timeout_sec: 300
                },
                FlaggedSource {
                    addr: "2001:db8:2::".into(),
                    expires_sec: 600,
                    timeout_sec: 600
                },
            ]
        );
    }

    #[test]
    fn set_rejects_bad_elements() {
        for bad in [
            r#"{"nftables":[{"set":{"elem":[123]}}]}"#,
            r#"{"nftables":[{"set":{"elem":[{"elem":{"timeout":1}}]}}]}"#,
            r#"{"nftables":[{"set":{"elem":["not-an-ip"]}}]}"#,
            "not json",
        ] {
            assert!(parse_snapshot_set(bad.as_bytes()).is_err(), "{bad}");
        }
        // 没有元素的集合
        assert!(
            parse_snapshot_set(br#"{"nftables":[{"set":{"name":"x"}}]}"#)
                .unwrap()
                .is_empty()
        );
    }

    #[test]
    fn set_caps_at_max() {
        let elems: Vec<String> = (0..MAX_FLAGGED + 5)
            .map(|i| format!("\"10.{}.{}.{}\"", i >> 16 & 255, i >> 8 & 255, i & 255))
            .collect();
        let data = format!(
            r#"{{"nftables":[{{"set":{{"timeout":600,"elem":[{}]}}}}]}}"#,
            elems.join(",")
        );
        assert_eq!(
            parse_snapshot_set(data.as_bytes()).unwrap().len(),
            MAX_FLAGGED
        );
    }

    #[test]
    fn counters() {
        let data = br#"{"nftables":[{"metainfo":{}},
            {"counter":{"name":"deny_dropped","packets":7,"bytes":420}},
            {"counter":{"name":"scan_flagged","packets":3}},
            {"counter":{"name":"scan_dropped","packets":1}},
            {"counter":{"name":"other","packets":99}}]}"#;
        assert_eq!(parse_snapshot_counters(data).unwrap(), (7, 3, 1));
        assert!(parse_snapshot_counters(b"[").is_err());
    }
}
