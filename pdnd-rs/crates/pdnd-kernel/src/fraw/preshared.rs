//! fraw 预共享描述与请求，同 Go `frawwire/preshared_parameters.go`、`preshared_http.go`：
//!
//! - 描述（[`Params`]）：一次性、短期（≤ 5 分钟）、逐用户的完整 ORTC 参数（ICE 口令、host 候选、DTLS 指纹与角色、SCTP 上限），
//!   MAC = `HMAC-SHA256(SHA256(口令), "pandora/fraw/preshared/v1\0" | Go json.Marshal(去掉 proof 的描述))`；
//! - 请求（[`Request`]）：prepare / start / watch 三种动作各消费一个挑战，
//!   MAC = `HMAC-SHA256(SHA256(口令), "pandora/fraw/preshared-request/v1\0" | Go json.Marshal(去掉 proof 的请求))`。
//!
//! 两个 MAC 都算在 Go 的序列化结果上（字段顺序、整数枚举、HTML 转义），所以这里解析后按 Go 口径重新序列化再算，
//! 不直接用收到的原文。

use std::net::IpAddr;

use base64::Engine;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use hmac::{Hmac, Mac};
use serde::{Deserialize, Deserializer};
use serde_json::value::RawValue;
use sha2::Sha256;

use super::gojson;
use super::signal::{self, credential};

/// 描述长度上限（同 Go `16<<10`）。
pub(crate) const MAX_WIRE: usize = 16 << 10;
/// SCTP 单条消息上限，两端固定（同 Go `SetSCTPMaxMessageSize(16384)`）。
pub(crate) const MAX_MESSAGE: u32 = 16384;
/// Pion `ICEProtocolUDP` 的 JSON 值。
const PROTO_UDP: i64 = 1;
/// Pion `DTLSRoleClient` / `DTLSRoleServer` 的 JSON 值。
pub(crate) const DTLS_CLIENT: u8 = 2;
pub(crate) const DTLS_SERVER: u8 = 3;

type HmacSha256 = Hmac<Sha256>;

#[derive(Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub(crate) struct Ice {
    #[serde(rename = "usernameFragment")]
    pub(crate) ufrag: String,
    pub(crate) password: String,
    #[serde(rename = "iceLite")]
    pub(crate) ice_lite: bool,
}

#[derive(Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(deny_unknown_fields, rename_all = "camelCase")]
pub(crate) struct Candidate {
    pub(crate) foundation: String,
    pub(crate) priority: u32,
    pub(crate) address: String,
    pub(crate) protocol: i64,
    pub(crate) port: u16,
    /// Pion `ICECandidateType` 按文本序列化（host / srflx / prflx / relay）。
    #[serde(rename = "type", deserialize_with = "candidate_type")]
    pub(crate) typ: String,
    pub(crate) component: u16,
    pub(crate) related_address: String,
    pub(crate) related_port: u16,
    pub(crate) tcp_type: String,
    pub(crate) sdp_mid: String,
    #[serde(rename = "sdpMLineIndex")]
    pub(crate) sdp_mline_index: u16,
}

fn candidate_type<'de, D: Deserializer<'de>>(d: D) -> Result<String, D::Error> {
    let s = String::deserialize(d)?;
    match s.as_str() {
        "host" | "srflx" | "prflx" | "relay" => Ok(s),
        _ => Err(serde::de::Error::custom("未知候选类型")),
    }
}

#[derive(Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub(crate) struct Fingerprint {
    pub(crate) algorithm: String,
    pub(crate) value: String,
}

#[derive(Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub(crate) struct Dtls {
    pub(crate) role: u8,
    pub(crate) fingerprints: Vec<Fingerprint>,
}

#[derive(Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub(crate) struct Sctp {
    #[serde(rename = "maxMessageSize")]
    pub(crate) max_message_size: u32,
}

/// 预共享描述（Go `PresharedParameters`）。
#[derive(Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub(crate) struct Params {
    pub(crate) version: i64,
    pub(crate) scope: String,
    pub(crate) user: String,
    pub(crate) session: String,
    pub(crate) role: String,
    pub(crate) issued_at: i64,
    pub(crate) expires_at: i64,
    pub(crate) ice: Ice,
    pub(crate) candidates: Vec<Candidate>,
    pub(crate) dtls: Dtls,
    pub(crate) sctp: Sctp,
    pub(crate) proof: String,
}

/// 32 位小写十六进制、不全为 0（同 Go `validPresharedID`）。
pub(crate) fn valid_id(v: &str) -> bool {
    v.len() == 32
        && v.bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
        && v.bytes().any(|b| b != b'0')
}

/// ICE 口令字符集 `[A-Za-z0-9+/]`。
fn valid_ice_text(v: &str, min: usize, max: usize) -> bool {
    (min..=max).contains(&v.len())
        && v.bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'+' || b == b'/')
}

/// `sha-256` 指纹值：32 字节，`XX:XX:…` 共 95 字符，不全为 0。
fn valid_fingerprint(v: &str) -> bool {
    if v.len() != 95 {
        return false;
    }
    let b = v.as_bytes();
    let mut nonzero = false;
    for i in 0..32 {
        let (h, l) = (b[i * 3], b[i * 3 + 1]);
        if !h.is_ascii_hexdigit() || !l.is_ascii_hexdigit() || (i < 31 && b[i * 3 + 2] != b':') {
            return false;
        }
        nonzero |= h != b'0' || l != b'0';
    }
    nonzero
}

impl Params {
    /// 结构与时效校验（同 Go `validate`）；`allow` 是宿主当前的地址策略。
    pub(crate) fn validate(&self, now: i64, allow: &dyn Fn(IpAddr) -> bool) -> bool {
        if self.version != 1
            || !valid_id(&self.scope)
            || !valid_id(&self.session)
            || self.user.is_empty()
            || self.user.len() > 256
        {
            return false;
        }
        if self.issued_at <= 0
            || self.issued_at > now + 5
            || self.expires_at <= self.issued_at
            || self.expires_at - self.issued_at > 300
            || now >= self.expires_at
        {
            return false;
        }
        if !valid_ice_text(&self.ice.ufrag, 4, 256)
            || !valid_ice_text(&self.ice.password, 22, 256)
            || self.ice.ice_lite
            || self.sctp.max_message_size != MAX_MESSAGE
        {
            return false;
        }
        let role_ok = match self.role.as_str() {
            "controlling" => self.dtls.role == DTLS_CLIENT,
            "controlled" => self.dtls.role == DTLS_SERVER,
            _ => false,
        };
        let fp_ok = matches!(&self.dtls.fingerprints[..], [f] if f.algorithm == "sha-256" && valid_fingerprint(&f.value));
        if !role_ok || !fp_ok || self.candidates.is_empty() || self.candidates.len() > 16 {
            return false;
        }
        let mut seen = std::collections::HashSet::new();
        self.candidates.iter().all(|c| {
            let Ok(ip) = c.address.parse::<IpAddr>() else {
                return false;
            };
            let ip = ip.to_canonical();
            let ok = !ip.is_unspecified()
                && !ip.is_multicast()
                && !link_local(ip)
                && allow(ip)
                && c.port != 0
                && c.protocol == PROTO_UDP
                && c.component == 1
                && c.typ == "host"
                && c.related_address.is_empty()
                && c.related_port == 0
                && c.tcp_type.is_empty()
                && c.sdp_mid.is_empty()
                && c.sdp_mline_index == 0
                && valid_ice_text(&c.foundation, 1, 32)
                && c.priority != 0;
            ok && seen.insert((ip, c.port))
        })
    }

    /// Go `json.Marshal` 的结果（字段顺序同 Go 结构体）。
    pub(crate) fn marshal(&self) -> String {
        let mut s = String::with_capacity(1024);
        let st = |s: &mut String, v: &str| gojson::string(s, v);
        s.push_str(&format!("{{\"version\":{},\"scope\":", self.version));
        st(&mut s, &self.scope);
        s.push_str(",\"user\":");
        st(&mut s, &self.user);
        s.push_str(",\"session\":");
        st(&mut s, &self.session);
        s.push_str(",\"role\":");
        st(&mut s, &self.role);
        s.push_str(&format!(
            ",\"issued_at\":{},\"expires_at\":{},\"ice\":{{\"usernameFragment\":",
            self.issued_at, self.expires_at
        ));
        st(&mut s, &self.ice.ufrag);
        s.push_str(",\"password\":");
        st(&mut s, &self.ice.password);
        s.push_str(&format!(
            ",\"iceLite\":{}}},\"candidates\":[",
            self.ice.ice_lite
        ));
        for (i, c) in self.candidates.iter().enumerate() {
            if i > 0 {
                s.push(',');
            }
            s.push_str("{\"foundation\":");
            st(&mut s, &c.foundation);
            s.push_str(&format!(",\"priority\":{},\"address\":", c.priority));
            st(&mut s, &c.address);
            s.push_str(&format!(
                ",\"protocol\":{},\"port\":{},\"type\":",
                c.protocol, c.port
            ));
            st(&mut s, &c.typ);
            s.push_str(&format!(
                ",\"component\":{},\"relatedAddress\":",
                c.component
            ));
            st(&mut s, &c.related_address);
            s.push_str(&format!(",\"relatedPort\":{},\"tcpType\":", c.related_port));
            st(&mut s, &c.tcp_type);
            s.push_str(",\"sdpMid\":");
            st(&mut s, &c.sdp_mid);
            s.push_str(&format!(",\"sdpMLineIndex\":{}}}", c.sdp_mline_index));
        }
        s.push_str(&format!(
            "],\"dtls\":{{\"role\":{},\"fingerprints\":[",
            self.dtls.role
        ));
        for (i, f) in self.dtls.fingerprints.iter().enumerate() {
            if i > 0 {
                s.push(',');
            }
            s.push_str("{\"algorithm\":");
            st(&mut s, &f.algorithm);
            s.push_str(",\"value\":");
            st(&mut s, &f.value);
            s.push('}');
        }
        s.push_str(&format!(
            "]}},\"sctp\":{{\"maxMessageSize\":{}}},\"proof\":",
            self.sctp.max_message_size
        ));
        st(&mut s, &self.proof);
        s.push('}');
        s
    }

    /// 描述 MAC（proof 字段按空串算）；`cred` 是用户口令的 SHA-256（空口令在查用户时就已拒绝）。
    pub(crate) fn mac(&self, cred: &signal::Credential) -> Option<[u8; 32]> {
        let mut unsigned = self.clone();
        unsigned.proof.clear();
        let wire = unsigned.marshal();
        if wire.len() > MAX_WIRE {
            return None;
        }
        let mut mac = HmacSha256::new_from_slice(cred).ok()?;
        mac.update(b"pandora/fraw/preshared/v1\0");
        mac.update(wire.as_bytes());
        Some(mac.finalize().into_bytes().into())
    }

    /// 签名并给出最终的线上描述。
    pub(crate) fn sign(mut self, cred: &signal::Credential) -> Option<(Self, String)> {
        self.proof = URL_SAFE_NO_PAD.encode(self.mac(cred)?);
        let wire = self.marshal();
        Some((self, wire))
    }
}

fn link_local(ip: IpAddr) -> bool {
    match ip {
        IpAddr::V4(v) => v.is_link_local(),
        IpAddr::V6(v) => v.is_unicast_link_local(),
    }
}

/// 解码并验证对端描述（同 Go `DecodePreshared`）：严格 JSON、结构与时效、候选地址策略、MAC。
pub(crate) fn decode(
    wire: &[u8],
    cred: &signal::Credential,
    now: i64,
    allow: &dyn Fn(IpAddr) -> bool,
) -> Option<Params> {
    if wire.len() > MAX_WIRE {
        return None;
    }
    let p: Params = signal::decode(wire)?;
    if !p.validate(now, allow) {
        return None;
    }
    let proof = URL_SAFE_NO_PAD.decode(&p.proof).ok()?;
    let want = p.mac(cred)?;
    signal::mac_equal(&proof, &want).then_some(p)
}

/// 预共享请求（Go `PresharedRequest`）。`description` 保留原文，null 也保留（Go RawMessage 同样收下 "null"，之后再拒）。
#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct Request {
    pub(crate) version: i64,
    pub(crate) action: String,
    pub(crate) user: String,
    pub(crate) challenge: String,
    pub(crate) session: String,
    #[serde(default, deserialize_with = "keep_raw")]
    pub(crate) description: Option<Box<RawValue>>,
    pub(crate) proof: String,
}

fn keep_raw<'de, D: Deserializer<'de>>(d: D) -> Result<Option<Box<RawValue>>, D::Error> {
    Box::<RawValue>::deserialize(d).map(Some)
}

/// JSON 文本里有没有 null 记号（字符串外）。
fn has_null(raw: &str) -> bool {
    let v: serde_json::Value = match serde_json::from_str(raw) {
        Ok(v) => v,
        Err(_) => return true,
    };
    fn walk(v: &serde_json::Value) -> bool {
        match v {
            serde_json::Value::Null => true,
            serde_json::Value::Array(a) => a.iter().any(walk),
            serde_json::Value::Object(o) => o.values().any(walk),
            _ => false,
        }
    }
    walk(&v)
}

impl Request {
    /// 请求 MAC（同 Go `presharedRequestProof`）；字段不合规时为 None。
    pub(crate) fn mac(&self, password: &str) -> Option<[u8; 32]> {
        let action_ok = matches!(self.action.as_str(), "prepare" | "start" | "watch");
        if self.version != 1
            || self.user.is_empty()
            || self.user.len() > 256
            || !valid_id(&self.session)
            || !action_ok
            || password.is_empty()
        {
            return None;
        }
        let ch = URL_SAFE_NO_PAD.decode(&self.challenge).ok()?;
        if ch.len() != 32 {
            return None;
        }
        let desc = self.description.as_ref().map(|d| d.get());
        let desc_len = desc.map_or(0, str::len);
        let ok = match self.action.as_str() {
            "start" => {
                let d = desc?;
                desc_len <= MAX_WIRE && d.trim_start().starts_with('{') && !has_null(d)
            }
            _ => desc_len == 0,
        };
        if !ok {
            return None;
        }
        let mut s = format!("{{\"version\":{},\"action\":", self.version);
        gojson::string(&mut s, &self.action);
        s.push_str(",\"user\":");
        gojson::string(&mut s, &self.user);
        s.push_str(",\"challenge\":");
        gojson::string(&mut s, &self.challenge);
        s.push_str(",\"session\":");
        gojson::string(&mut s, &self.session);
        if let Some(d) = desc.filter(|d| !d.is_empty()) {
            s.push_str(",\"description\":");
            gojson::compact(&mut s, d);
        }
        s.push_str(",\"proof\":\"\"}");
        let mut mac = HmacSha256::new_from_slice(&credential(password)).ok()?;
        mac.update(b"pandora/fraw/preshared-request/v1\0");
        mac.update(s.as_bytes());
        Some(mac.finalize().into_bytes().into())
    }

    /// 证明对不对。
    pub(crate) fn verify(&self, password: &str) -> bool {
        let Some(want) = self.mac(password) else {
            return false;
        };
        URL_SAFE_NO_PAD
            .decode(&self.proof)
            .is_ok_and(|p| signal::mac_equal(&p, &want))
    }
}

/// 预共享响应（Go `PresharedResponse`，空字段省略）。
pub(crate) fn response_json(description: Option<&str>, closed: bool) -> String {
    let mut s = String::from("{\"version\":1");
    if let Some(d) = description.filter(|d| !d.is_empty()) {
        s.push_str(",\"description\":");
        gojson::compact(&mut s, d);
    }
    if closed {
        s.push_str(",\"closed\":true");
    }
    s.push('}');
    s
}

#[cfg(test)]
#[path = "preshared_tests.rs"]
mod tests;
