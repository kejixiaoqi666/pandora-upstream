//! 经典 Shadowsocks AEAD 入站（SIP004），与 Go 版 `kernel/shadowsocks*.go` 同口径：
//! 方法 aes-128/192/256-gcm、chacha20-ietf-poly1305、xchacha20-ietf-poly1305；
//! 用户口令就是 UUID（原样，区分大小写），主密钥 EVP_BytesToKey(MD5)，子密钥 HKDF-SHA1(salt, "ss-subkey")。
//! 同端口总是 TCP + UDP；多用户按 salt 逐个试解，来源 IP 提示只决定先试谁。
//!
//! 与 Go 版的差别：UDP 设备空闲 60 秒先放名额、域名解析缓存与按目标复查出站还没做（同 Rust 版 ss2022）；
//! sing-mux 目的地址留到 D 阶段。

mod crypto;
pub(crate) mod tcp;
pub(crate) mod udp;

use std::collections::HashMap;
use std::io;
use std::net::{IpAddr, Ipv6Addr};
use std::sync::{Arc, Mutex, RwLock};

use pdnd_node::User;
use tokio::sync::watch;

use crate::limit::{Bucket, Limiters};
use crate::quota::UserCaps;
use crate::stats::{Counter, Stats};
pub(crate) use crypto::{Aead, Method, StreamCipher};

/// 解析好的入站配置。
pub(crate) struct Spec {
    pub(crate) method: Method,
    /// shadowtls 节点：同一套经典 AEAD 内层套 ShadowTLS v3 外层，只开 TCP。
    pub(crate) shadowtls: Option<Arc<crate::shadowtls::Spec>>,
}

/// 按 Go 版 `shadowsocksAdapter.Validate` 的口径校验（2022 方法由 lib.rs 分到 ss2022）。
/// 目标地址解不开（或端口 0 被拒）时给出与 Go `parseSSAddrOpt` 同样的错误。
/// 只在 [`Target::parse`](crate::target::Target::parse) 失败或端口 0 被拒之后调用，经典与 2022 共用。
pub(crate) fn dest_error(buf: &[u8]) -> io::Error {
    let eof = crate::connerr::unexpected_eof;
    let end = match buf.first() {
        None => return eof(),
        Some(1) => 5,
        Some(4) => 17,
        Some(3) => match buf.get(1).map(|&n| usize::from(n)) {
            None => return eof(),
            Some(n) if n == 0 || n > 253 || buf.len() < 2 + n => {
                return io::Error::other("shadowsocks domain length invalid");
            }
            Some(n) => 2 + n,
        },
        Some(_) => return io::Error::other("shadowsocks address type unsupported"),
    };
    match buf.get(end..end + 2) {
        None => eof(),
        Some([0, 0]) => io::Error::other("shadowsocks destination port invalid"),
        // 结构完整、端口也不是 0 还解不开：域名不是 UTF-8（Go 不查这一条）
        Some(_) => io::Error::other("shadowsocks domain invalid"),
    }
}

pub(crate) fn parse_spec(raw: &serde_json::Map<String, serde_json::Value>) -> Result<Spec, String> {
    if raw.contains_key("network") {
        return Err("shadowsocks 入站不再接受 network 字段：TCP 与 UDP 总是同端口一起开".into());
    }
    let method = raw
        .get("method")
        .and_then(|v| v.as_str())
        .unwrap_or_default()
        .trim()
        .to_ascii_lowercase();
    let method = Method::parse(&method)
        .ok_or_else(|| format!("不支持的加密方式 {method:?}（shadowsocks 只支持经典 AEAD）"))?;
    if raw
        .get("plugin")
        .and_then(|v| v.as_str())
        .is_some_and(|s| !s.trim().is_empty())
    {
        return Err("native shadowsocks rejects plugin transport".into());
    }
    Ok(Spec {
        method,
        shadowtls: None,
    })
}

/// 用户表里的一条。
pub(crate) struct UserEntry {
    pub(crate) id: i64,
    pub(crate) master: Vec<u8>,
    pub(crate) counter: Arc<Counter>,
    pub(crate) caps: UserCaps,
    /// 删人或被替换时置 true：名下连接断开，来源提示里残留的旧记录据此作废。
    pub(crate) kick: watch::Sender<bool>,
}

crate::singmux::mux_user!(UserEntry);

impl UserEntry {
    fn retired(&self) -> bool {
        *self.kick.borrow()
    }
}

#[derive(Default, Clone)]
struct Users {
    list: Vec<Arc<UserEntry>>,
    /// 口令（原样）→ 记录。
    by_cred: HashMap<String, Arc<UserEntry>>,
}

/// 每个来源记住的最近用户数：NAT 后几个用户轮流建连也能命中。
const HINT_WAYS: usize = 4;
/// 每代至多这么多来源，满了整代淘汰。
const HINT_PER_GEN: usize = 32 * 1024;

type HintEntry = [Option<Arc<UserEntry>>; HINT_WAYS];

/// 来源 IP（IPv6 取 /64）→ 最近在这里认证通过的用户，只作试解的顺序提示。
#[derive(Default)]
struct Hints {
    cur: HashMap<IpAddr, HintEntry>,
    prev: HashMap<IpAddr, HintEntry>,
}

/// 提示表的键：IPv4（含映射）用整个地址，IPv6 取 /64（临时地址在 /64 内轮换）。
fn source_key(ip: IpAddr) -> IpAddr {
    match ip {
        IpAddr::V6(v6) => match v6.to_ipv4_mapped() {
            Some(v4) => IpAddr::V4(v4),
            None => {
                let s = v6.segments();
                IpAddr::V6(Ipv6Addr::new(s[0], s[1], s[2], s[3], 0, 0, 0, 0))
            }
        },
        v4 => v4,
    }
}

impl Hints {
    fn lookup(&self, k: IpAddr) -> HintEntry {
        self.cur
            .get(&k)
            .or_else(|| self.prev.get(&k))
            .cloned()
            .unwrap_or_default()
    }

    fn remember(&mut self, k: IpAddr, u: &Arc<UserEntry>) {
        let old = self.lookup(k);
        if old[0].as_ref().is_some_and(|o| Arc::ptr_eq(o, u)) && self.cur.contains_key(&k) {
            return;
        }
        let mut next: HintEntry = Default::default();
        next[0] = Some(u.clone());
        let mut filled = 1;
        for o in old.into_iter().flatten() {
            if filled == HINT_WAYS {
                break;
            }
            if !Arc::ptr_eq(&o, u) && !o.retired() {
                next[filled] = Some(o);
                filled += 1;
            }
        }
        if !self.cur.contains_key(&k) && self.cur.len() >= HINT_PER_GEN {
            self.prev = std::mem::take(&mut self.cur);
        }
        self.cur.insert(k, next);
    }
}

/// 一代入站状态。换配置时整个换掉（旧的随之关闭），流量与在线设备在 [`Stats`] 里跨代保留。
pub(crate) struct Shared {
    pub(crate) spec: Spec,
    users: RwLock<Arc<Users>>,
    hints: Mutex<Hints>,
    pub(crate) stats: Arc<Stats>,
    pub(crate) closed: watch::Sender<bool>,
    pub(crate) udp: udp::Sessions,
    limiters: Arc<Limiters>,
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
            hints: Mutex::default(),
            stats,
            closed: watch::Sender::new(false),
            udp: udp::Sessions::default(),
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

    /// 用 salt 对候选用户逐个试：先试 `first`（UDP 同地址已有会话的用户）与来源提示，再按表顺序。
    /// `try_open` 拿到该用户的 AEAD 做完整校验，返回 true 即认证通过（每个候选都过完整 AEAD 校验）。
    pub(crate) fn find_user(
        &self,
        salt: &[u8],
        src: IpAddr,
        first: &[Arc<UserEntry>],
        mut try_open: impl FnMut(&Aead) -> bool,
    ) -> Option<(Arc<UserEntry>, Aead)> {
        let snap = self.snapshot();
        if snap.list.is_empty() {
            return None;
        }
        let key = source_key(src);
        let hinted = crate::lock(&self.hints).lookup(key);
        let m = &self.spec.method;
        let mut tried: Vec<*const UserEntry> = Vec::with_capacity(first.len() + HINT_WAYS);
        let mut attempt = |u: &Arc<UserEntry>| -> Option<Aead> {
            let a = m.aead(&m.subkey(&u.master, salt));
            try_open(&a).then_some(a)
        };
        let priority = first.iter().chain(hinted.iter().flatten());
        for u in priority {
            if u.retired() || tried.contains(&Arc::as_ptr(u)) {
                continue;
            }
            tried.push(Arc::as_ptr(u));
            if let Some(a) = attempt(u) {
                crate::lock(&self.hints).remember(key, u);
                return Some((u.clone(), a));
            }
        }
        for u in &snap.list {
            if tried.contains(&Arc::as_ptr(u)) {
                continue;
            }
            if let Some(a) = attempt(u) {
                crate::lock(&self.hints).remember(key, u);
                return Some((u.clone(), a));
            }
        }
        None
    }

    fn update(&self, f: impl FnOnce(&mut Users)) {
        let mut g = self.users.write().unwrap_or_else(|e| e.into_inner());
        let mut next = (**g).clone();
        f(&mut next);
        next.list = next.by_cred.values().cloned().collect();
        *g = Arc::new(next);
    }

    /// 加入或替换用户。口令与用户号都没变的保留原记录（不断线），只更新上限。
    pub(crate) fn add_users(&self, users: &[User]) {
        let m = &self.spec.method;
        let stats = &self.stats;
        let quota = &self.limiters.conns;
        let limiters = &self.limiters;
        self.update(|t| {
            for u in users {
                let cred = u.uuid.clone();
                if cred.trim().is_empty() || cred.len() > 256 {
                    tracing::warn!(id = u.id, "shadowsocks 用户口令不合法，跳过");
                    continue;
                }
                if let Some(old) = t.by_cred.get(&cred) {
                    if old.id == u.id {
                        old.caps.update(u);
                        continue;
                    }
                    old.kick.send_replace(true);
                    limiters.remove(old.id);
                }
                let entry = Arc::new(UserEntry {
                    id: u.id,
                    master: m.master_key(&cred),
                    counter: stats.counter(u.id),
                    caps: UserCaps::new(u, quota.clone(), self.stats.plane.clone()),
                    kick: watch::Sender::new(false),
                });
                t.by_cred.insert(cred, entry);
            }
        });
    }

    /// 按口令删，并断开名下连接与会话。
    pub(crate) fn del_users(&self, creds: &[String]) {
        let limiters = &self.limiters;
        self.update(|t| {
            for c in creds {
                if let Some(e) = t.by_cred.remove(c) {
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
        for m in [
            "aes-128-gcm",
            "AES-192-GCM",
            "aes-256-gcm",
            "chacha20-ietf-poly1305",
            "xchacha20-ietf-poly1305",
        ] {
            assert!(parse_spec(&raw(json!({"method": m}))).is_ok(), "{m}");
        }
        let e = |v| parse_spec(&raw(v)).err().unwrap();
        assert!(e(json!({"method":"aes-128-cfb"})).contains("不支持的加密方式"));
        assert!(e(json!({"method":"aes-128-gcm","network":"tcp"})).contains("network"));
        assert!(e(json!({"method":"aes-128-gcm","plugin":"obfs"})).contains("plugin"));
    }

    fn shared() -> Shared {
        let spec = parse_spec(&raw(json!({"method":"aes-128-gcm"}))).unwrap();
        Shared::new(spec, Arc::default(), Arc::default(), 0)
    }

    fn user(id: i64, pw: &str) -> User {
        User {
            id,
            uuid: pw.into(),
            ..User::default()
        }
    }

    #[test]
    fn find_user_uses_hint_and_skips_retired() {
        let sh = shared();
        sh.add_users(&[user(1, "p1"), user(2, "p2"), user(3, "p3")]);
        let salt = [7u8; 16];
        let src: IpAddr = "2001:db8:1:2::5".parse().unwrap();
        // 只认 p2 的子密钥
        let m = sh.spec.method;
        let mut probe = b"x".to_vec();
        m.aead(&m.subkey(&m.master_key("p2"), &salt))
            .seal_at(0, &mut probe, 0);
        let want = |a: &Aead| a.open(0, &mut probe.clone());
        let mut n = 0;
        let (u, _) = sh
            .find_user(&salt, src, &[], |a| {
                n += 1;
                want(a)
            })
            .unwrap();
        assert_eq!(u.id, 2);
        // 同一 /64 的另一个地址：提示命中，第一次就试中
        let mut n = 0;
        let src2: IpAddr = "2001:db8:1:2::9".parse().unwrap();
        sh.find_user(&salt, src2, &[], |a| {
            n += 1;
            want(a)
        })
        .unwrap();
        assert_eq!(n, 1);
        // 换了用户号的同口令：旧记录作废，新的照样找得到
        sh.add_users(&[user(9, "p2")]);
        let (u, _) = sh.find_user(&salt, src2, &[], |a| want(a)).unwrap();
        assert_eq!(u.id, 9);
        sh.del_users(&["p2".into()]);
        assert!(sh.find_user(&salt, src2, &[], |a| want(a)).is_none());
        assert_eq!(sh.user_count(), 2);
    }
}
