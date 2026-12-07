//! fraw 信令认证，同 Go `frawwire/signal.go`：
//!
//! - 挑战：32 字节随机数的 base64url（无填充，43 字符），30 秒有效、只能用一次，最多同时 1024 个；
//! - offer 证明：`HMAC-SHA256(key = SHA256(口令), "pandora/fraw/signal/v1\0" | 挑战原文 32 字节 | SHA256(用户) | SHA256(SDP))`；
//! - 同时在处理的信令请求最多 32 个（HTTPS 与 WebSocket 共用一份，预共享另一份，同 Go），超出直接 404。
//!
//! 认证通过后带出口令摘要（[`Credential`]），建会话时再与当时的用户口令比一次，挡住「认证后改口令」的竞态。

use std::collections::HashMap;
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use base64::Engine;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use hmac::{Hmac, Mac};
use serde::Deserialize;
use sha2::{Digest, Sha256};
use tokio::sync::{OwnedSemaphorePermit, Semaphore};

use super::gojson;

/// 请求体上限（同 Go `maxSignalBody`）。
pub(crate) const MAX_BODY: usize = 128 << 10;
/// SDP 上限（同 Go `maxSignalSDP`）。
pub(crate) const MAX_SDP: usize = 96 << 10;
/// 同时有效的挑战数上限。
const MAX_CHALLENGES: usize = 1024;
/// 挑战有效期。
const CHALLENGE_TTL: Duration = Duration::from_secs(30);
/// 同时在处理的信令请求上限（同 Go `inflight` 32）。
const MAX_INFLIGHT: usize = 32;

type HmacSha256 = Hmac<Sha256>;

/// 认证时用的口令摘要 `SHA256(口令)`。
pub(crate) type Credential = [u8; 32];

/// 口令 → 摘要。
pub(crate) fn credential(password: &str) -> Credential {
    Sha256::digest(password.as_bytes()).into()
}

/// 当前口令是否还是认证时那一份（常数时间比较，同 Go `SignalCredentialMatches`）。
pub(crate) fn credential_matches(verified: &Credential, password: &str) -> bool {
    let now = credential(password);
    verified
        .iter()
        .zip(now.iter())
        .fold(0u8, |acc, (a, b)| acc | (a ^ b))
        == 0
}

/// `{"version":1}`：挑战请求与 WebSocket 开场。
#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct Hello {
    pub(crate) version: i64,
}

/// 客户端提交的 offer。
#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct Offer {
    pub(crate) version: i64,
    pub(crate) user: String,
    pub(crate) challenge: String,
    pub(crate) sdp: String,
    pub(crate) proof: String,
}

/// 挑战响应（Go `SignalChallenge`）。
pub(crate) fn challenge_json(token: &str) -> String {
    let mut s = String::from("{\"version\":1,\"challenge\":");
    gojson::string(&mut s, token);
    s.push('}');
    s
}

/// answer 响应（Go `SignalAnswer`）。
pub(crate) fn answer_json(sdp: &str) -> String {
    let mut s = String::from("{\"version\":1,\"sdp\":");
    gojson::string(&mut s, sdp);
    s.push('}');
    s
}

/// 解请求体：只收一个 JSON 对象，不认识的键、重复键、空值都拒绝（同 Go `decodeSignalBytes` + jsoncheck）。
pub(crate) fn decode<'a, T: Deserialize<'a>>(body: &'a [u8]) -> Option<T> {
    if body.len() > MAX_BODY || body.trim_ascii_start().first() != Some(&b'{') {
        return None;
    }
    serde_json::from_slice(body).ok()
}

fn valid_offer(o: &Offer) -> bool {
    o.version == 1
        && !o.user.is_empty()
        && o.user.len() <= 256
        && !o.sdp.is_empty()
        && o.sdp.len() <= MAX_SDP
        && o.challenge.len() == 43
}

/// offer 证明；挑战不是 32 字节的 base64url 时为 None。
pub(crate) fn offer_proof(
    user: &str,
    challenge: &str,
    sdp: &str,
    password: &str,
) -> Option<[u8; 32]> {
    let raw = URL_SAFE_NO_PAD.decode(challenge).ok()?;
    if raw.len() != 32 {
        return None;
    }
    let key = credential(password);
    let mut mac = HmacSha256::new_from_slice(&key).ok()?;
    mac.update(b"pandora/fraw/signal/v1\0");
    mac.update(&raw);
    mac.update(&Sha256::digest(user.as_bytes()));
    mac.update(&Sha256::digest(sdp.as_bytes()));
    Some(mac.finalize().into_bytes().into())
}

/// 客户端一侧：给 offer 签名（测试与互通夹具用，同 Go `NewSignalOffer`）。
#[cfg(test)]
pub(crate) fn sign_offer(user: &str, password: &str, challenge: &str, sdp: &str) -> String {
    let proof = offer_proof(user, challenge, sdp, password).expect("挑战合法");
    serde_json::json!({
        "version": 1, "user": user, "challenge": challenge, "sdp": sdp,
        "proof": URL_SAFE_NO_PAD.encode(proof),
    })
    .to_string()
}

/// 常数时间比较一段 MAC。
pub(crate) fn mac_equal(a: &[u8], b: &[u8]) -> bool {
    a.len() == b.len() && a.iter().zip(b).fold(0u8, |acc, (x, y)| acc | (x ^ y)) == 0
}

/// 挑战表与并发名额；一个入站两份：信令（HTTPS、WebSocket）一份，预共享一份（同 Go 各自 NewSignalHandler）。
pub(crate) struct Auth {
    challenges: Mutex<HashMap<String, Instant>>,
    inflight: Arc<Semaphore>,
}

impl Default for Auth {
    fn default() -> Self {
        Self {
            challenges: Mutex::default(),
            inflight: Arc::new(Semaphore::new(MAX_INFLIGHT)),
        }
    }
}

impl Auth {
    /// 占一个在处理名额；满了返回 None（调用方回 404）。
    pub(crate) fn enter(&self) -> Option<OwnedSemaphorePermit> {
        self.inflight.clone().try_acquire_owned().ok()
    }

    /// 发一个新挑战；表满（清掉过期的之后仍有 1024 个）时为 None。
    pub(crate) fn issue(&self) -> Option<String> {
        let now = Instant::now();
        let mut t = crate::lock(&self.challenges);
        t.retain(|_, exp| now < *exp);
        if t.len() >= MAX_CHALLENGES {
            return None;
        }
        let mut nonce = [0u8; 32];
        rand::fill(&mut nonce);
        let token = URL_SAFE_NO_PAD.encode(nonce);
        t.insert(token.clone(), now + CHALLENGE_TTL);
        Some(token)
    }

    /// 消费一个挑战：不管后面认证成不成功都作废（防重放），返回它是否存在且没过期。
    pub(crate) fn take(&self, token: &str) -> bool {
        let exp = crate::lock(&self.challenges).remove(token);
        exp.is_some_and(|e| Instant::now() < e)
    }

    /// 验 offer（同 Go `verifyOffer`）：先消费挑战，再按当前用户口令验证明；通过返回口令摘要。
    pub(crate) fn verify_offer(
        &self,
        o: &Offer,
        lookup: impl FnOnce(&str) -> Option<String>,
    ) -> Option<Credential> {
        if !valid_offer(o) || !self.take(&o.challenge) {
            return None;
        }
        let password = lookup(&o.user).filter(|p| !p.is_empty())?;
        let proof = URL_SAFE_NO_PAD.decode(&o.proof).ok()?;
        let want = offer_proof(&o.user, &o.challenge, &o.sdp, &password)?;
        mac_equal(&proof, &want).then(|| credential(&password))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn offer(auth: &Auth, user: &str, pw: &str, sdp: &str) -> Offer {
        let ch = auth.issue().unwrap();
        serde_json::from_str(&sign_offer(user, pw, &ch, sdp)).unwrap()
    }

    #[test]
    fn verifies_once_and_binds_credential() {
        let auth = Auth::default();
        let lookup = |u: &str| (u == "7").then(|| "pw-a".to_owned());
        let o = offer(&auth, "7", "pw-a", "v=0");
        let c = auth.verify_offer(&o, lookup).unwrap();
        assert!(credential_matches(&c, "pw-a"));
        assert!(!credential_matches(&c, "pw-b"));
        // 同一挑战不能再用
        assert!(auth.verify_offer(&o, lookup).is_none());
        // 口令不对、用户不存在、SDP 被改都拒
        let o = offer(&auth, "7", "pw-x", "v=0");
        assert!(auth.verify_offer(&o, lookup).is_none());
        let o = offer(&auth, "8", "pw-a", "v=0");
        assert!(auth.verify_offer(&o, lookup).is_none());
        let mut o = offer(&auth, "7", "pw-a", "v=0");
        o.sdp.push('x');
        assert!(auth.verify_offer(&o, lookup).is_none());
        // 没发过的挑战
        let mut o = offer(&auth, "7", "pw-a", "v=0");
        o.challenge = URL_SAFE_NO_PAD.encode([9u8; 32]);
        assert!(auth.verify_offer(&o, lookup).is_none());
    }

    #[test]
    fn challenge_table_is_bounded_and_inflight_capped() {
        let auth = Auth::default();
        for _ in 0..MAX_CHALLENGES {
            assert!(auth.issue().is_some());
        }
        assert!(auth.issue().is_none());
        let permits: Vec<_> = (0..MAX_INFLIGHT).map(|_| auth.enter().unwrap()).collect();
        assert!(auth.enter().is_none());
        drop(permits);
        assert!(auth.enter().is_some());
    }

    #[test]
    fn decode_is_strict() {
        assert!(decode::<Hello>(br#"{"version":1}"#).is_some_and(|h| h.version == 1));
        assert!(decode::<Hello>(br#"{"version":1,"x":2}"#).is_none());
        assert!(decode::<Hello>(br#"{"version":1,"version":1}"#).is_none());
        assert!(decode::<Hello>(br#"{"version":null}"#).is_none());
        assert!(decode::<Hello>(br#"[1]"#).is_none());
        assert!(decode::<Hello>(br#"{"version":1}{}"#).is_none());
    }

    #[test]
    fn proof_vector_matches_go_formula() {
        // 公式固定值：挑战全 0x01、用户 u、SDP s、口令 p
        let ch = URL_SAFE_NO_PAD.encode([1u8; 32]);
        let a = offer_proof("u", &ch, "s", "p").unwrap();
        let key = credential("p");
        let mut mac = HmacSha256::new_from_slice(&key).unwrap();
        mac.update(b"pandora/fraw/signal/v1\0");
        mac.update(&[1u8; 32]);
        mac.update(&Sha256::digest(b"u"));
        mac.update(&Sha256::digest(b"s"));
        assert_eq!(a.to_vec(), mac.finalize().into_bytes().to_vec());
        assert!(offer_proof("u", "short", "s", "p").is_none());
    }
}
