//! 入站级的流量计数与在线设备（换配置重建入站时保留，删入站时随之丢弃）。

use std::collections::{BTreeMap, HashMap};
use std::net::IpAddr;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};

use pdnd_node::UserTraffic;

/// 一个用户的流量计数（连接持有，按字节累加）。
#[derive(Default)]
pub(crate) struct Counter {
    pub(crate) up: AtomicU64,
    pub(crate) down: AtomicU64,
}

#[derive(Default)]
pub(crate) struct Stats {
    counters: Mutex<HashMap<i64, Arc<Counter>>>,
    /// 用户号 → 设备键 → 在用连接 / 会话数。
    online: Mutex<HashMap<i64, HashMap<String, usize>>>,
    /// 这个入站的出口（分流规则与出站）。
    pub(crate) plane: Arc<crate::plane::Plane>,
    /// 这个入站的连接失败上报口（D4c），装入站时绑好 tag 与协议名。
    errs: Mutex<crate::connerr::Errs>,
}

/// 设备键：IPv4 按地址，IPv6 按 /64。
pub(crate) fn device_key(ip: IpAddr) -> String {
    match ip {
        IpAddr::V4(v4) => v4.to_string(),
        IpAddr::V6(v6) => match v6.to_ipv4_mapped() {
            Some(v4) => v4.to_string(),
            None => {
                let s = v6.segments();
                let p = std::net::Ipv6Addr::new(s[0], s[1], s[2], s[3], 0, 0, 0, 0);
                format!("{p}/64")
            }
        },
    }
}

fn lock<T>(m: &Mutex<T>) -> std::sync::MutexGuard<'_, T> {
    m.lock().unwrap_or_else(|e| e.into_inner())
}

impl Stats {
    pub(crate) fn counter(&self, id: i64) -> Arc<Counter> {
        lock(&self.counters).entry(id).or_default().clone()
    }

    /// 取出并清零；没有连接再引用、也没有增量的计数顺手删掉。
    pub(crate) fn take(&self) -> Vec<UserTraffic> {
        let mut out = Vec::new();
        let mut m = lock(&self.counters);
        m.retain(|&id, c| {
            let up = c.up.swap(0, Ordering::Relaxed);
            let down = c.down.swap(0, Ordering::Relaxed);
            if up > 0 || down > 0 {
                out.push(UserTraffic {
                    id,
                    upload: i64::try_from(up).unwrap_or(i64::MAX),
                    download: i64::try_from(down).unwrap_or(i64::MAX),
                });
            }
            Arc::strong_count(c) > 1
        });
        out.sort_by_key(|t| t.id);
        out
    }

    /// 登记一个在线设备，返回的守卫释放时撤掉。`device_limit` > 0 时，新设备在不同设备数已到上限时被拒（返回 None）；
    /// 已在线的设备再来连接一律放行。
    pub(crate) fn enter(
        self: &Arc<Self>,
        id: i64,
        ip: IpAddr,
        device_limit: u32,
    ) -> Option<OnlineGuard> {
        // 认证已经通过（哪怕下面因设备数上限拒绝）：记成认证成功过的来源，来源防御对它免限（同 Go）
        if let Some(g) = self.guard() {
            g.mark_good(ip);
        }
        let key = device_key(ip);
        let mut m = lock(&self.online);
        let devs = m.entry(id).or_default();
        if let Some(n) = devs.get_mut(&key) {
            *n += 1;
        } else if device_limit > 0 && devs.len() >= device_limit as usize {
            if devs.is_empty() {
                m.remove(&id);
            }
            return None;
        } else {
            devs.insert(key.clone(), 1);
        }
        drop(m);
        Some(OnlineGuard {
            stats: self.clone(),
            id,
            key,
        })
    }

    /// 换绑连接失败上报口。
    pub(crate) fn set_errs(&self, errs: crate::connerr::Errs) {
        *lock(&self.errs) = errs;
    }

    /// 报一条入站连接失败（见 [`crate::connerr`]）。
    pub(crate) fn report(
        &self,
        stage: crate::connerr::Stage,
        peer: std::net::SocketAddr,
        err: &std::io::Error,
    ) {
        let errs = lock(&self.errs).clone();
        errs.report(stage, peer, err);
    }

    /// 同 [`Self::report`]，对端是 UDP / QUIC 地址（来源防御只计数，不处置）。
    pub(crate) fn report_udp(
        &self,
        stage: crate::connerr::Stage,
        peer: std::net::SocketAddr,
        err: &std::io::Error,
    ) {
        let errs = lock(&self.errs).clone();
        errs.report_udp(stage, peer, err);
    }

    /// 内核的来源守卫（还没绑上报口时为空，此时不做来源防御）。
    pub(crate) fn guard(&self) -> Option<Arc<crate::defense::Guard>> {
        lock(&self.errs).guard()
    }

    /// 本入站协议名的设备上限错误（同 Go `DeviceLimitError(a.Protocol())`；anytls 与 fless 共用会话代码，文案随入站）。
    pub(crate) fn device_limit(&self) -> std::io::Error {
        crate::connerr::device_limit(lock(&self.errs).protocol())
    }

    /// 子流 / 会话入场时用户已不在名单（同 Go `AdmissionError` 未授权那支）。
    pub(crate) fn not_authorized(&self) -> std::io::Error {
        crate::connerr::mark(
            crate::connerr::Category::Auth,
            format!("{} user is not authorized", lock(&self.errs).protocol()),
        )
    }

    /// 用户的 UDP 会话名额已满（同 Go `udpSessionLimitError`）。
    pub(crate) fn udp_session_limit(&self) -> std::io::Error {
        crate::connerr::mark(
            crate::connerr::Category::Limit,
            format!("{} UDP session limit", lock(&self.errs).protocol()),
        )
    }

    pub(crate) fn online(&self) -> BTreeMap<i64, Vec<String>> {
        lock(&self.online)
            .iter()
            .filter(|(_, d)| !d.is_empty())
            .map(|(&id, d)| {
                let mut v: Vec<String> = d.keys().cloned().collect();
                v.sort();
                (id, v)
            })
            .collect()
    }
}

pub(crate) struct OnlineGuard {
    stats: Arc<Stats>,
    id: i64,
    key: String,
}

impl Drop for OnlineGuard {
    fn drop(&mut self) {
        let mut m = lock(&self.stats.online);
        if let Some(d) = m.get_mut(&self.id) {
            if let Some(n) = d.get_mut(&self.key) {
                *n -= 1;
                if *n == 0 {
                    d.remove(&self.key);
                }
            }
            if d.is_empty() {
                m.remove(&self.id);
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn traffic_and_online() {
        let s = Arc::new(Stats::default());
        let c = s.counter(3);
        c.up.fetch_add(10, Ordering::Relaxed);
        assert_eq!(s.take()[0].upload, 10);
        assert!(s.take().is_empty());
        drop(c);
        assert!(s.take().is_empty());
        assert!(lock(&s.counters).is_empty());

        let g1 = s.enter(1, "2001:db8:1:2:3::9".parse().unwrap(), 0).unwrap();
        let g2 = s
            .enter(1, "2001:db8:1:2:ff::1".parse().unwrap(), 0)
            .unwrap();
        let g3 = s.enter(1, "::ffff:1.2.3.4".parse().unwrap(), 0).unwrap();
        assert_eq!(s.online()[&1], vec!["1.2.3.4", "2001:db8:1:2::/64"]);
        drop((g1, g2, g3));
        assert!(s.online().is_empty());
    }

    #[test]
    fn device_limit() {
        let s = Arc::new(Stats::default());
        let ip = |v: &str| v.parse::<IpAddr>().unwrap();
        let a1 = s.enter(1, ip("1.1.1.1"), 2).unwrap();
        // 同一 /64 的轮换地址算同一台
        let b1 = s.enter(1, ip("2001:db8::1"), 2).unwrap();
        let b2 = s.enter(1, ip("2001:db8::2"), 2).unwrap();
        // 第三台被拒，已在线的照放
        assert!(s.enter(1, ip("3.3.3.3"), 2).is_none());
        let a2 = s.enter(1, ip("1.1.1.1"), 2).unwrap();
        // 别的用户、不限的用户不受影响
        let o = s.enter(2, ip("3.3.3.3"), 1).unwrap();
        assert!(s.enter(2, ip("4.4.4.4"), 1).is_none());
        // 关一条不腾名额，同设备全关才腾
        drop(a1);
        assert!(s.enter(1, ip("3.3.3.3"), 2).is_none());
        drop(a2);
        let c = s.enter(1, ip("3.3.3.3"), 2).unwrap();
        assert_eq!(s.online()[&1], vec!["2001:db8::/64", "3.3.3.3"]);
        drop((b1, b2, c, o));
        assert!(lock(&s.online).is_empty());
        // 上限 0 = 不限；被拒时不留空表
        assert!(s.enter(3, ip("5.5.5.5"), 0).is_some());
        assert!(lock(&s.online).is_empty());
    }
}
