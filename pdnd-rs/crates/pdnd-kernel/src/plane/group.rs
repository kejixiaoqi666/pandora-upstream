//! 出站组：成员健康计数、主动检查地址、成员排序（fallback / hash）。

use std::net::{IpAddr, SocketAddr};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use serde_json::Value;

use super::{BLOCK, Raw, text};
use crate::lock;
use crate::target::Target;

const MAX_MEMBERS: usize = 16;
const DOWN_AFTER: u32 = 3;
const UP_AFTER: u32 = 2;
const PROBE_URL: &str = "http://cp.cloudflare.com/generate_204";

/// 一个成员出站的健康：主动检查与真实拨号共用计数。
/// 连续 3 次失败下线，下线后连续 2 次成功恢复；同一成员被多个组引用共用一份。
#[derive(Default)]
pub(super) struct Health {
    pub(super) down: AtomicBool,
    /// （在线时的连续失败，下线后的连续成功）
    pub(super) streak: Mutex<(u32, u32)>,
}

impl Health {
    pub(super) fn report(&self, ok: bool) {
        let mut s = lock(&self.streak);
        if !self.down.load(Ordering::Relaxed) {
            s.0 = if ok { 0 } else { s.0 + 1 };
            if s.0 >= DOWN_AFTER {
                self.down.store(true, Ordering::Relaxed);
                *s = (0, 0);
            }
        } else {
            s.1 = if ok { s.1 + 1 } else { 0 };
            if s.1 >= UP_AFTER {
                self.down.store(false, Ordering::Relaxed);
                *s = (0, 0);
            }
        }
    }

    pub(super) fn is_down(&self) -> bool {
        self.down.load(Ordering::Relaxed)
    }
}

pub(super) struct Probe {
    pub(super) dest: Target,
    pub(super) host: String,
    pub(super) path: String,
}

/// 只收 `http://主机[:端口]/路径`：检查走成员出站发一条明文请求。
pub(super) fn parse_probe(raw: &str) -> Result<Probe, &'static str> {
    const BAD: &str = "须是 http://主机[:端口]/路径";
    let rest = raw.strip_prefix("http://").ok_or(BAD)?;
    let (authority, path) = match rest.find(['/', '?']) {
        Some(i) if rest.as_bytes()[i] == b'/' => (&rest[..i], rest[i..].to_owned()),
        Some(i) => (&rest[..i], format!("/{}", &rest[i..])),
        None => (rest, "/".to_owned()),
    };
    if authority.is_empty() || authority.contains('@') {
        return Err(BAD);
    }
    let (host, port) = match authority.rsplit_once(':') {
        Some((h, p)) if !authority.ends_with(']') => {
            if h.contains(':') && !h.starts_with('[') {
                // 裸 IPv6 没有端口
                (authority, 80)
            } else {
                match p.parse::<u16>() {
                    Ok(n) if n > 0 => (h, n),
                    _ => return Err("端口不合法"),
                }
            }
        }
        _ => (authority, 80),
    };
    let bare = host.trim_start_matches('[').trim_end_matches(']');
    if bare.is_empty() || host.starts_with('[') != host.ends_with(']') {
        return Err(BAD);
    }
    let dest = match bare.parse::<IpAddr>() {
        Ok(ip) => Target::Ip(SocketAddr::new(ip, port)),
        Err(_) => Target::Domain(bare.to_owned(), port),
    };
    Ok(Probe {
        dest,
        host: authority.to_owned(),
        path,
    })
}

/// 出站组：自己不连网，按策略在成员里选。
pub(super) struct Group {
    pub(super) hash: bool,
    pub(super) members: Vec<(String, Arc<Health>)>,
    pub(super) probe: Probe,
    pub(super) interval: Duration,
}

/// （用户号, 成员标签）的 64 位 FNV-1a 再做一次 splitmix64 收尾；成员集合变化时只有落在变化成员上的用户会动。
pub(super) fn rendezvous(user: i64, tag: &str) -> u64 {
    const PRIME: u64 = 1_099_511_628_211;
    let mut h: u64 = 14_695_981_039_346_656_037;
    for b in (user as u64).to_le_bytes().into_iter().chain(tag.bytes()) {
        h ^= u64::from(b);
        h = h.wrapping_mul(PRIME);
    }
    h ^= h >> 30;
    h = h.wrapping_mul(0xbf58_476d_1ce4_e5b9);
    h ^= h >> 27;
    h = h.wrapping_mul(0x94d0_49bb_1331_11eb);
    h ^ (h >> 31)
}

impl Group {
    pub(super) fn parse(
        tag: &str,
        settings: &Raw,
        is_member: impl Fn(&str) -> bool,
        mut health: impl FnMut(&str) -> Arc<Health>,
    ) -> Result<Self, String> {
        let hash = match text(settings, "strategy").to_lowercase().as_str() {
            "" | "fallback" => false,
            "hash" => true,
            s => {
                return Err(format!(
                    "出站组 {tag:?} 的 strategy {s:?} 不支持（fallback / hash）"
                ));
            }
        };
        let raw = match settings.get("members") {
            Some(Value::Array(a)) if !a.is_empty() => a,
            _ => return Err(format!("出站组 {tag:?} 缺少 members")),
        };
        if raw.len() > MAX_MEMBERS {
            return Err(format!("出站组 {tag:?} 成员超过 {MAX_MEMBERS} 个"));
        }
        let mut members: Vec<(String, Arc<Health>)> = Vec::with_capacity(raw.len());
        for v in raw {
            let m = v.as_str().unwrap_or_default().trim();
            if m.is_empty() || members.iter().any(|(t, _)| t == m) {
                return Err(format!("出站组 {tag:?} 的成员为空或重复"));
            }
            if m == BLOCK || !is_member(m) {
                return Err(format!("出站组 {tag:?} 的成员 {m:?} 不是可用的普通出站"));
            }
            members.push((m.to_owned(), health(m)));
        }
        let url = text(settings, "probe_url");
        let probe = parse_probe(if url.is_empty() { PROBE_URL } else { &url })
            .map_err(|e| format!("出站组 {tag:?} 的 probe_url: {e}"))?;
        let interval = match settings.get("probe_interval_s") {
            None => 30,
            Some(v) => match v.as_f64().filter(|f| f.fract() == 0.0) {
                Some(n) if (5.0..=600.0).contains(&n) => n as u64,
                _ => {
                    return Err(format!(
                        "出站组 {tag:?} 的 probe_interval_s 须是 5–600 的整数"
                    ));
                }
            },
        };
        Ok(Self {
            hash,
            members,
            probe,
            interval: Duration::from_secs(interval),
        })
    }

    /// 这次连接要尝试的成员：先健康的（按策略排），再下线的（按原顺序兜底，不因健康表误判把整组拒掉）。
    pub(super) fn order(&self, user: i64) -> Vec<&(String, Arc<Health>)> {
        let (mut up, down): (Vec<_>, Vec<_>) = self.members.iter().partition(|m| !m.1.is_down());
        if self.hash {
            // 稳定排序：分数相同保持配置顺序
            up.sort_by_key(|m| std::cmp::Reverse(rendezvous(user, &m.0)));
        }
        up.extend(down);
        up
    }
}
