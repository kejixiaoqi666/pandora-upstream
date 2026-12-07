//! 名单下发的按用户上限：限速、设备数、连接数（Go 版 `kernel/online_devices.go`、`kernel/conn_quota.go` 同口径）。
//!
//! - 设备数按入站计（在线设备表在 [`crate::stats::Stats`]）：同一设备（IPv4 地址 / IPv6 /64）的多条连接只占一个名额，
//!   已在线的设备再来连接一律放行，新设备在不同设备数已到上限时被拒。
//! - 连接数按面板作用域计（同限速桶，[`ConnQuota`] 挂在 [`crate::limit::Limiters`] 上）：数用户同时打开的上游连接，
//!   每条 TCP 连接、每个 UDP 会话、mux 里的每个子流各算一条；在拨号上游前占，连接结束时还。0 = 不限。

use std::collections::HashMap;
use std::io;
use std::net::SocketAddr;
use std::sync::atomic::{AtomicU32, Ordering};
use std::sync::{Arc, Mutex};

use pdnd_node::User;

use crate::lock;
use crate::plane::{Plane, UdpGate, Upstream, Who};
use crate::target::Target;

/// 一个用户记录上的上限；名单更新（凭据与用户号不变）时原地改，新连接按新值判。
pub(crate) struct UserCaps {
    speed_kbps: AtomicU32,
    devices: AtomicU32,
    conns: AtomicU32,
    /// 入口链式成员编号（别名账号才非 0）
    chain: i64,
    quota: Arc<ConnQuota>,
    /// 所在入站的出口（按分流规则拨号）。
    plane: Arc<Plane>,
}

impl UserCaps {
    pub(crate) fn new(u: &User, quota: Arc<ConnQuota>, plane: Arc<Plane>) -> Self {
        Self {
            speed_kbps: AtomicU32::new(u.speed_limit_kbps),
            devices: AtomicU32::new(u.device_limit),
            conns: AtomicU32::new(u.conn_limit),
            chain: u.chain_code,
            quota,
            plane,
        }
    }

    /// 按所在入站的分流规则连到 `dest`；`peer` 是客户端地址。
    pub(crate) async fn dial_tcp(
        &self,
        id: i64,
        peer: SocketAddr,
        dest: &Target,
    ) -> io::Result<Upstream> {
        self.plane.dial_tcp(self.who(id), peer, dest).await
    }

    /// 一个 UDP 会话的路由闸门，见 [`UdpGate`]。
    pub(crate) fn udp_gate(&self, id: i64, peer: SocketAddr) -> UdpGate {
        self.plane.udp_gate(self.who(id), peer)
    }

    fn who(&self, id: i64) -> Who {
        Who {
            id,
            chain: self.chain,
        }
    }

    pub(crate) fn update(&self, u: &User) {
        self.speed_kbps.store(u.speed_limit_kbps, Ordering::Relaxed);
        self.devices.store(u.device_limit, Ordering::Relaxed);
        self.conns.store(u.conn_limit, Ordering::Relaxed);
    }

    pub(crate) fn speed_kbps(&self) -> u32 {
        self.speed_kbps.load(Ordering::Relaxed)
    }

    /// 所在入站的总带宽桶（D9）；不限时为 None。
    pub(crate) fn node_bandwidth(&self) -> Option<Arc<crate::limit::NodeBandwidth>> {
        self.plane.bandwidth()
    }

    pub(crate) fn device_limit(&self) -> u32 {
        self.devices.load(Ordering::Relaxed)
    }

    /// 给用户 `id` 占一个上游连接名额；已满返回 None。
    pub(crate) fn conn_permit(&self, id: i64) -> Option<ConnPermit> {
        self.quota.acquire(id, self.conns.load(Ordering::Relaxed))
    }
}

/// 一个面板作用域内按用户的在用上游连接数（只记有上限的用户）。
#[derive(Default)]
pub(crate) struct ConnQuota(Mutex<HashMap<i64, u32>>);

/// 占着的名额，释放时归还。不限的用户拿到空名额，不记数。
pub(crate) struct ConnPermit(Option<(Arc<ConnQuota>, i64)>);

impl ConnQuota {
    pub(crate) fn acquire(self: &Arc<Self>, id: i64, limit: u32) -> Option<ConnPermit> {
        if limit == 0 || id <= 0 {
            return Some(ConnPermit(None));
        }
        let mut m = lock(&self.0);
        let n = m.entry(id).or_default();
        if *n >= limit {
            return None;
        }
        *n += 1;
        Some(ConnPermit(Some((self.clone(), id))))
    }

    #[cfg(test)]
    pub(crate) fn open(&self, id: i64) -> u32 {
        lock(&self.0).get(&id).copied().unwrap_or(0)
    }
}

impl Drop for ConnPermit {
    fn drop(&mut self) {
        if let Some((q, id)) = self.0.take() {
            let mut m = lock(&q.0);
            if let Some(n) = m.get_mut(&id) {
                *n -= 1;
                if *n == 0 {
                    m.remove(&id);
                }
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn conn_quota() {
        let q = Arc::new(ConnQuota::default());
        // 不限：不记数
        let free: Vec<_> = (0..10).map(|_| q.acquire(1, 0).unwrap()).collect();
        assert_eq!(q.open(1), 0);
        drop(free);
        let a = q.acquire(1, 2).unwrap();
        let b = q.acquire(1, 2).unwrap();
        assert!(q.acquire(1, 2).is_none());
        // 别的用户不受影响
        let c = q.acquire(2, 1).unwrap();
        assert!(q.acquire(2, 1).is_none());
        drop(a);
        let a2 = q.acquire(1, 2).unwrap();
        assert!(q.acquire(1, 2).is_none());
        // 上限调高立即放宽
        let d = q.acquire(1, 3).unwrap();
        drop((a2, b, c, d));
        assert!(lock(&q.0).is_empty());
    }

    #[test]
    fn caps_update() {
        let q = Arc::new(ConnQuota::default());
        let mut u = User {
            id: 7,
            conn_limit: 1,
            device_limit: 2,
            speed_limit_kbps: 100,
            ..User::default()
        };
        let caps = UserCaps::new(&u, q, Arc::default());
        let p = caps.conn_permit(7).unwrap();
        assert!(caps.conn_permit(7).is_none());
        u.conn_limit = 0;
        u.device_limit = 3;
        caps.update(&u);
        assert!(caps.conn_permit(7).is_some());
        assert_eq!((caps.device_limit(), caps.speed_kbps()), (3, 100));
        drop(p);
    }
}
