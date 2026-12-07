//! mieru 入站（协议同上游 `github.com/enfein/mieru/v3` v3.38.2），与 Go 版 `kernel/mieru.go`、`core/mieru` 同口径：
//! 配置键 `transport` 取空 / tcp / udp（同端口只开一种）；用户名与口令都是用户 UUID；
//! 服务端不配流量模式（不发低熵段、不拆 TCP 写），收到客户端的低熵数据段照常解码。
//! 会话里先读一条 socks5 请求（无方法协商），CONNECT 直连转发，UDP ASSOCIATE 在流上跑 `0x00 | 长度 | 数据报 | 0xff`。
//!
//! 与 Go 版的差别：用户表为空时也监听（Go 版等有用户才起）；流量只计转发负载（Go 版连 socks5 头和封包头一起计）；
//! 按目标复查出站、sing-mux 留到 D 阶段。

mod cc;
#[cfg(test)]
mod e2e;
#[cfg(test)]
mod e2e_udp;
mod keys;
mod meta;
pub(crate) mod packet;
mod pad;
mod socks;
pub(crate) mod stream;

use std::collections::HashMap;
use std::sync::{Arc, OnceLock, RwLock};
use std::time::Duration;

use chacha20poly1305::XChaCha20Poly1305;
use pdnd_node::User;
use tokio::sync::watch;

use crate::limit::{Bucket, Limiters};
use crate::quota::UserCaps;
use crate::replay::SaltFilter;
use crate::stats::{Counter, Stats};
use keys::{KeyCache, Nonce};

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum Transport {
    Tcp,
    Udp,
}

/// 解析好的入站配置。
pub(crate) struct Spec {
    pub(crate) transport: Transport,
}

/// 按 Go 版 `mieruAdapter.Validate` 的口径校验。
pub(crate) fn parse_spec(raw: &serde_json::Map<String, serde_json::Value>) -> Result<Spec, String> {
    let t = raw
        .get("transport")
        .and_then(|v| v.as_str())
        .unwrap_or_default()
        .trim()
        .to_ascii_lowercase();
    let transport = match t.as_str() {
        "" | "tcp" => Transport::Tcp,
        "udp" => Transport::Udp,
        _ => return Err("native mieru transport must be tcp or udp".into()),
    };
    Ok(Spec { transport })
}

/// 用户表里的一条。
pub(crate) struct UserEntry {
    pub(crate) id: i64,
    /// 用户名（就是 UUID）。
    pub(crate) name: Arc<str>,
    hashed: [u8; 32],
    keys: KeyCache,
    pub(crate) counter: Arc<Counter>,
    pub(crate) caps: UserCaps,
    /// 删人或被替换时置 true：名下连接断开。
    pub(crate) kick: watch::Sender<bool>,
}

impl UserEntry {
    pub(crate) fn retired(&self) -> bool {
        *self.kick.borrow()
    }
}

#[derive(Default, Clone)]
struct Users {
    list: Vec<Arc<UserEntry>>,
    by_name: HashMap<String, Arc<UserEntry>>,
}

/// 认证通过的首段。
pub(crate) struct Found {
    pub(crate) user: Arc<UserEntry>,
    pub(crate) aead: XChaCha20Poly1305,
    /// 解开的明文（元数据）。
    pub(crate) plain: Vec<u8>,
}

/// 一代入站状态。换配置时整个换掉（旧的随之关闭），流量与在线设备在 [`Stats`] 里跨代保留。
pub(crate) struct Shared {
    pub(crate) spec: Spec,
    users: RwLock<Arc<Users>>,
    pub(crate) stats: Arc<Stats>,
    pub(crate) closed: watch::Sender<bool>,
    limiters: Arc<Limiters>,
    node_cap: u32,
}

/// 首段 nonce 的防重放表（只记认证通过的，乱发的字节填不满）：
/// 时间戳只容 ±1 分钟、密钥只容 ±2 分钟，记 4–6 分钟足够。
fn nonces() -> &'static SaltFilter {
    static F: OnceLock<SaltFilter> = OnceLock::new();
    F.get_or_init(|| SaltFilter::with_period(Duration::from_secs(120), 3))
}

/// 认证通过的首段 nonce 没见过才返回 true。
pub(crate) fn fresh_nonce(nonce: &Nonce) -> bool {
    nonces().check_and_add(nonce)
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
            limiters,
            node_cap,
        }
    }

    pub(crate) fn limiter(&self, u: &UserEntry) -> Option<Arc<Bucket>> {
        crate::limit::with_node(
            self.limiters.get(u.id, u.caps.speed_kbps(), self.node_cap),
            u.caps.node_bandwidth().as_deref(),
        )
    }

    fn snapshot(&self) -> Arc<Users> {
        self.users.read().unwrap_or_else(|e| e.into_inner()).clone()
    }

    pub(crate) fn user_count(&self) -> usize {
        self.snapshot().list.len()
    }

    /// 找出能解开 `sealed`（密文 ‖ 标签，用 `nonce`）的用户：先试 `first`（同来源已有会话的用户），
    /// 再试 nonce 提示指向的，最后试其余的（提示不是必须的，同上游缺省）；每个用户试三把时间窗密钥。
    pub(crate) fn discover(
        &self,
        nonce: &Nonce,
        sealed: &[u8],
        first: &[Arc<UserEntry>],
    ) -> Option<Found> {
        let snap = self.snapshot();
        let now = keys::unix_now();
        let mut buf = vec![0u8; sealed.len()];
        let mut attempt = |u: &Arc<UserEntry>| -> Option<Found> {
            let set = u.keys.get(&u.hashed, now);
            for k in &set.keys {
                buf.copy_from_slice(sealed);
                if keys::open_with(k, nonce, &mut buf) {
                    return Some(Found {
                        user: u.clone(),
                        aead: k.clone(),
                        plain: buf[..sealed.len() - keys::TAG_LEN].to_vec(),
                    });
                }
            }
            None
        };
        for u in first {
            if !u.retired()
                && let Some(f) = attempt(u)
            {
                return Some(f);
            }
        }
        let (hinted, rest): (Vec<_>, Vec<_>) = snap
            .list
            .iter()
            .partition(|u| keys::hint_matches(u.name.as_bytes(), nonce));
        hinted.into_iter().chain(rest).find_map(attempt)
    }

    fn update(&self, f: impl FnOnce(&mut Users)) {
        let mut g = self.users.write().unwrap_or_else(|e| e.into_inner());
        let mut next = (**g).clone();
        f(&mut next);
        next.list = next.by_name.values().cloned().collect();
        *g = Arc::new(next);
    }

    /// 加入或替换用户。UUID 与用户号都没变的保留原记录（不断线），只更新上限。
    pub(crate) fn add_users(&self, users: &[User]) {
        let stats = &self.stats;
        let quota = &self.limiters.conns;
        let limiters = &self.limiters;
        self.update(|t| {
            for u in users {
                let name = u.uuid.clone();
                if name.trim().is_empty() || name.len() > keys::MAX_USER_LEN {
                    tracing::warn!(id = u.id, "mieru 用户名不合法，跳过");
                    continue;
                }
                if let Some(old) = t.by_name.get(&name) {
                    if old.id == u.id {
                        old.caps.update(u);
                        continue;
                    }
                    old.kick.send_replace(true);
                    limiters.remove(old.id);
                }
                let entry = Arc::new(UserEntry {
                    id: u.id,
                    hashed: keys::hash_password(name.as_bytes(), name.as_bytes()),
                    name: name.as_str().into(),
                    keys: KeyCache::default(),
                    counter: stats.counter(u.id),
                    caps: UserCaps::new(u, quota.clone(), self.stats.plane.clone()),
                    kick: watch::Sender::new(false),
                });
                t.by_name.insert(name, entry);
            }
        });
    }

    /// 按 UUID 删，并断开名下连接。
    pub(crate) fn del_users(&self, creds: &[String]) {
        let limiters = &self.limiters;
        self.update(|t| {
            for c in creds {
                if let Some(e) = t.by_name.remove(c) {
                    e.kick.send_replace(true);
                    limiters.remove(e.id);
                }
            }
        });
    }

    pub(crate) fn close(&self) {
        self.closed.send_replace(true);
    }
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
        let t = |v| parse_spec(&raw(v)).map(|s| s.transport);
        assert_eq!(t(json!({})), Ok(Transport::Tcp));
        assert_eq!(t(json!({"transport":" TCP "})), Ok(Transport::Tcp));
        assert_eq!(t(json!({"transport":"udp"})), Ok(Transport::Udp));
        assert_eq!(
            t(json!({"transport":"quic"})),
            Err("native mieru transport must be tcp or udp".into())
        );
    }

    fn user(id: i64, name: &str) -> User {
        User {
            id,
            uuid: name.into(),
            ..User::default()
        }
    }

    #[test]
    fn discover_by_hint_and_without() {
        let sh = Shared::new(
            parse_spec(&raw(json!({}))).unwrap(),
            Arc::default(),
            Arc::default(),
            0,
        );
        sh.add_users(&[user(1, "u1"), user(2, "u2"), user(3, "u3")]);
        let hashed = keys::hash_password(b"u2", b"u2");
        let set = keys::KeySet::derive(&hashed, keys::epoch_of(keys::unix_now()));
        // 带提示
        let n = keys::new_nonce(b"u2");
        let mut sealed = Vec::new();
        keys::seal_with(&set.keys[1], &n, b"meta", &mut sealed);
        let f = sh.discover(&n, &sealed, &[]).unwrap();
        assert_eq!((f.user.id, f.plain.as_slice()), (2, &b"meta"[..]));
        // 提示指向别人（或没有提示）：照样找得到
        let n = keys::new_nonce(b"nobody");
        let mut sealed = Vec::new();
        keys::seal_with(&set.keys[0], &n, b"m2", &mut sealed);
        assert_eq!(sh.discover(&n, &sealed, &[]).unwrap().user.id, 2);
        // 删掉后找不到
        sh.del_users(&["u2".into()]);
        assert!(sh.discover(&n, &sealed, &[]).is_none());
        assert_eq!(sh.user_count(), 2);
        // 首段 nonce 只认一次
        assert!(fresh_nonce(&n));
        assert!(!fresh_nonce(&n));
    }
}
