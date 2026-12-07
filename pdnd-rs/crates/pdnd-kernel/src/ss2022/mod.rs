//! Shadowsocks 2022 入站（SIP022 + SIP023 多用户身份头），与 Go 版 `kernel/shadowsocks2022*.go` 同约定：
//! 配置 `password` 是标准 base64 的服务端身份密钥 iPSK；用户的 uPSK 由 UUID 算（见 [`crypto::user_psk`]），
//! 客户端密码 `base64(iPSK):base64(uPSK)`；同端口总是 TCP + UDP。
//!
//! 已做直连出站、流量计数、在线设备、删人踢线与按用户限速；设备数、连接数、回落后补。

mod crypto;
pub(crate) mod tcp;
pub(crate) mod udp;

use std::collections::HashMap;
use std::sync::{Arc, RwLock};
use std::time::{SystemTime, UNIX_EPOCH};

use base64::Engine;
use pdnd_node::User;
use tokio::sync::watch;

use crate::limit::{Bucket, Limiters};
use crate::quota::UserCaps;
use crate::stats::{Counter, Stats};
pub(crate) use crate::target::Target;
#[cfg(test)]
pub(crate) use crypto::user_psk as crypto_user_psk;
pub(crate) use crypto::{Aead, Block, StreamCipher, identity_key, session_key};

/// 时间戳与当前的允许差（秒）。
const MAX_TIME_DIFF: i64 = 30;

pub(crate) fn now_unix() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| i64::try_from(d.as_secs()).unwrap_or(i64::MAX))
}

fn fresh(ts: u64) -> bool {
    let ts = i64::try_from(ts).unwrap_or(i64::MAX);
    (now_unix() - ts).abs() <= MAX_TIME_DIFF
}

/// 解析好的入站配置。
pub(crate) struct Spec {
    pub(crate) key_len: usize,
    pub(crate) ipsk: Vec<u8>,
    pub(crate) ipsk_block: Block,
}

/// 按 Go 版 `parseSS2022Spec` 的口径校验配置。
pub(crate) fn parse_spec(raw: &serde_json::Map<String, serde_json::Value>) -> Result<Spec, String> {
    if raw.contains_key("network") {
        return Err("shadowsocks 同端口总是 TCP+UDP，配置不能带 network".into());
    }
    if raw
        .get("plugin")
        .and_then(|v| v.as_str())
        .is_some_and(|s| !s.trim().is_empty())
    {
        return Err("shadowsocks 不支持 plugin".into());
    }
    let method = raw
        .get("method")
        .and_then(|v| v.as_str())
        .unwrap_or_default()
        .trim()
        .to_ascii_lowercase();
    let key_len = match method.as_str() {
        "2022-blake3-aes-128-gcm" => 16,
        "2022-blake3-aes-256-gcm" => 32,
        "2022-blake3-chacha20-poly1305" => {
            return Err(format!(
                "不支持的加密方式 {method}：没有多用户身份头（SIP023 只定义了 AES 方法）；请改用 2022-blake3-aes-128-gcm 或 2022-blake3-aes-256-gcm"
            ));
        }
        _ => {
            return Err(format!(
                "不支持的加密方式 {method:?}（2022 方法只支持 2022-blake3-aes-128-gcm / aes-256-gcm）"
            ));
        }
    };
    let password = raw
        .get("password")
        .and_then(|v| v.as_str())
        .unwrap_or_default();
    let ipsk = base64::engine::general_purpose::STANDARD
        .decode(password.trim())
        .map_err(|_| "shadowsocks 2022 的 password 不是标准 base64".to_owned())?;
    if ipsk.len() != key_len {
        return Err(format!(
            "shadowsocks 2022 的 password 解出 {} 字节，{method} 要 {key_len} 字节",
            ipsk.len()
        ));
    }
    Ok(Spec {
        key_len,
        ipsk_block: Block::new(&ipsk),
        ipsk,
    })
}

/// 用户表里的一条。
pub(crate) struct UserEntry {
    pub(crate) id: i64,
    pub(crate) upsk: Vec<u8>,
    pub(crate) block: Block,
    pub(crate) counter: Arc<Counter>,
    /// 限速、设备数、连接数上限；名单更新时原地改，新连接按新值判。
    pub(crate) caps: UserCaps,
    /// 删人时置 true，名下连接与会话随之断开。
    pub(crate) kick: watch::Sender<bool>,
}

crate::singmux::mux_user!(UserEntry);

#[derive(Default, Clone)]
struct Users {
    by_hash: HashMap<[u8; 16], Arc<UserEntry>>,
    /// 小写凭据 → 表键。
    by_cred: HashMap<String, [u8; 16]>,
}

/// 一代入站状态。换配置时整个换掉（旧的随之关闭），流量与在线设备在 [`Stats`] 里跨代保留。
pub(crate) struct Shared {
    pub(crate) spec: Spec,
    /// copy-on-write 快照，收包只读一次指针。
    users: RwLock<Arc<Users>>,
    pub(crate) stats: Arc<Stats>,
    pub(crate) closed: watch::Sender<bool>,
    pub(crate) udp: udp::Sessions,
    /// 本面板作用域共用的限速桶。
    limiters: Arc<Limiters>,
    /// 节点级每用户限速上限（kbps，0 = 不限）。
    node_cap: u32,
}

impl Shared {
    pub(crate) fn new(
        spec: Spec,
        stats: Arc<Stats>,
        limiters: Arc<Limiters>,
        node_cap: u32,
    ) -> Self {
        Self {
            spec,
            users: RwLock::default(),
            stats,
            closed: watch::Sender::new(false),
            udp: udp::Sessions::default(),
            limiters,
            node_cap,
        }
    }

    /// 该用户此刻的限速桶；不限速返回 None。连接 / 会话建立时取一次。
    pub(crate) fn limiter(&self, u: &UserEntry) -> Option<Arc<Bucket>> {
        crate::limit::with_node(
            self.limiters.get(u.id, u.caps.speed_kbps(), self.node_cap),
            u.caps.node_bandwidth().as_deref(),
        )
    }

    fn snapshot(&self) -> Arc<Users> {
        self.users.read().unwrap_or_else(|e| e.into_inner()).clone()
    }

    /// 当前这一代表里的用户数（排障日志用）。
    pub(crate) fn user_count(&self) -> usize {
        self.snapshot().by_hash.len()
    }

    pub(crate) fn lookup(&self, hash: &[u8; 16]) -> Option<Arc<UserEntry>> {
        self.snapshot().by_hash.get(hash).cloned()
    }

    fn update(&self, f: impl FnOnce(&mut Users)) {
        let mut g = self.users.write().unwrap_or_else(|e| e.into_inner());
        let mut next = (**g).clone();
        f(&mut next);
        *g = Arc::new(next);
    }

    /// 加入或替换用户。凭据与用户号都没变的保留原记录（不断线），只更新上限。
    pub(crate) fn add_users(&self, users: &[User]) {
        let key_len = self.spec.key_len;
        let stats = &self.stats;
        let quota = &self.limiters.conns;
        self.update(|t| {
            for u in users {
                let cred = u.uuid.to_lowercase();
                if let Some(old) = t.by_cred.get(&cred).and_then(|h| t.by_hash.get(h))
                    && old.id == u.id
                {
                    old.caps.update(u);
                    continue;
                }
                remove_cred(t, &cred);
                let upsk = crypto::user_psk(&cred, key_len);
                let hash = crypto::user_hash(&upsk);
                let entry = Arc::new(UserEntry {
                    id: u.id,
                    block: Block::new(&upsk),
                    upsk,
                    counter: stats.counter(u.id),
                    caps: UserCaps::new(u, quota.clone(), self.stats.plane.clone()),
                    kick: watch::Sender::new(false),
                });
                t.by_hash.insert(hash, entry);
                t.by_cred.insert(cred, hash);
            }
        });
    }

    /// 按凭据删，并断开名下连接与会话。
    pub(crate) fn del_users(&self, creds: &[String]) {
        let limiters = &self.limiters;
        self.update(|t| {
            for c in creds {
                if let Some(id) = remove_cred(t, &c.to_lowercase()) {
                    limiters.remove(id);
                }
            }
        });
    }

    /// 关掉这一代：全部连接与会话断开。
    pub(crate) fn close(&self) {
        self.closed.send_replace(true);
    }
}

/// 删一条并踢线，返回被删的用户号。
fn remove_cred(t: &mut Users, cred: &str) -> Option<i64> {
    let e = t.by_hash.remove(&t.by_cred.remove(cred)?)?;
    e.kick.send_replace(true);
    Some(e.id)
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn raw(v: serde_json::Value) -> serde_json::Map<String, serde_json::Value> {
        v.as_object().unwrap().clone()
    }

    #[test]
    fn spec() {
        let k16 = "AAAAAAAAAAAAAAAAAAAAAA==";
        assert!(
            parse_spec(&raw(
                json!({"method":"2022-blake3-aes-128-gcm","password":k16})
            ))
            .is_ok()
        );
        let e = |v| parse_spec(&raw(v)).err().unwrap();
        assert!(e(json!({"method":"2022-blake3-aes-256-gcm","password":k16})).contains("32"));
        assert!(
            e(json!({"method":"2022-blake3-chacha20-poly1305","password":k16}))
                .contains("不支持的加密方式")
        );
        assert!(
            e(json!({"method":"2022-blake3-aes-128-gcm","password":k16,"network":"tcp"}))
                .contains("network")
        );
        assert!(
            e(json!({"method":"2022-blake3-aes-128-gcm","password":k16,"plugin":"x"}))
                .contains("plugin")
        );
        assert!(e(json!({"method":"2022-x","password":"x"})).contains("不支持的加密方式"));
    }
}

#[cfg(test)]
mod uot_tests;
