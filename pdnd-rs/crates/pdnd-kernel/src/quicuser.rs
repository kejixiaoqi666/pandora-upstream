//! QUIC 类入站（hysteria2、tuic、juicity）共用的用户表：按凭据找人、热增删、每用户 UDP 会话名额。

use std::collections::HashMap;
use std::io;
use std::net::SocketAddr;
use std::sync::atomic::{AtomicU32, Ordering};
use std::sync::{Arc, RwLock};

use crate::plane::{UdpGate, UdpUp};
use pdnd_node::User;
use tokio::sync::watch;

use crate::connerr::{self, Category};
use crate::limit::{Bucket, Limiters};
use crate::quota::UserCaps;
use crate::stats::{Counter, Stats};

/// QUIC 协议（hysteria2 / tuic / juicity）中转 TCP 的读块。quinn 的 `SendStream::write` 每次把写块拷进一个同样大的
/// 新缓冲；发布构建链入的 libc 分配器（Zig SmpAllocator）最大档是 32 KiB 且每块另加 16 字节头，32 KiB 整的写块会
/// 落到逐次 mmap / munmap 的大块路径（回环实测 hy2 下载 4 秒 4 千多次 mmap，CPU 秒/GB 是 Go 的 1.7 倍）。
/// 留出余量让它走 slab。
pub(crate) const QUIC_COPY_BUF: usize = 32 * 1024 - 64;

/// 每用户在途 UDP 会话上限（同 Go `udpSessionsPerUser`）。
pub(crate) const UDP_SESSIONS_PER_USER: u32 = 1024;

/// 用户表里的一条。
pub(crate) struct UserEntry {
    pub(crate) id: i64,
    pub(crate) counter: Arc<Counter>,
    pub(crate) caps: UserCaps,
    /// 删人或被替换时置 true：名下连接断开。
    pub(crate) kick: watch::Sender<bool>,
    /// 在途 UDP 会话数。
    udp_sessions: AtomicU32,
}

/// 一个 UDP 会话名额；丢掉时归还。
pub(crate) struct UdpSeat(Arc<UserEntry>);

impl Drop for UdpSeat {
    fn drop(&mut self) {
        self.0.udp_sessions.fetch_sub(1, Ordering::Relaxed);
    }
}

impl UserEntry {
    pub(crate) fn retired(&self) -> bool {
        *self.kick.borrow()
    }

    /// 占一个 UDP 会话名额；到上限返回 None（拒新不踢旧）。
    pub(crate) fn udp_seat(self: &Arc<Self>) -> Option<UdpSeat> {
        self.udp_sessions
            .fetch_update(Ordering::Relaxed, Ordering::Relaxed, |n| {
                (n < UDP_SESSIONS_PER_USER).then_some(n + 1)
            })
            .ok()
            .map(|_| UdpSeat(self.clone()))
    }

    /// UDP 会话入场（hy2、masque、tuic 共用）：用户还在名单，会话数、设备数、连接数任一到上限都拒新不踢旧，
    /// 都过了再建路由闸门、绑上游 socket。拒绝原因同 Go 的入场检查、会话名额与 ListenUDP（连接数归 limit、建 socket 失败归 upstream）。
    pub(crate) fn udp_admit(
        self: &Arc<Self>,
        stats: &Arc<Stats>,
        peer: SocketAddr,
    ) -> io::Result<((UdpUp, UdpGate), impl Send + 'static)> {
        if self.retired() {
            return Err(stats.not_authorized());
        }
        let seat = self.udp_seat().ok_or_else(|| stats.udp_session_limit())?;
        let online = stats
            .enter(self.id, peer.ip(), self.caps.device_limit())
            .ok_or_else(|| stats.device_limit())?;
        let permit = self
            .caps
            .conn_permit(self.id)
            .ok_or_else(connerr::conn_limit)?;
        let gate = self.caps.udp_gate(self.id, peer);
        let up = gate
            .upstream()
            .map_err(|e| connerr::mark(Category::Upstream, e))?;
        Ok(((up, gate), (seat, online, permit)))
    }
}

type Users = HashMap<String, Arc<UserEntry>>;

/// 按凭据索引的用户表。流量与在线设备在 [`Stats`] 里，跨代保留。
pub(crate) struct Table {
    users: RwLock<Arc<Users>>,
    pub(crate) stats: Arc<Stats>,
    limiters: Arc<Limiters>,
    node_cap: u32,
}

impl Table {
    pub(crate) fn new(stats: Arc<Stats>, limiters: Arc<Limiters>, node_cap: u32) -> Self {
        Self {
            users: RwLock::default(),
            stats,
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

    pub(crate) fn find(&self, key: &str) -> Option<Arc<UserEntry>> {
        self.users
            .read()
            .unwrap_or_else(|e| e.into_inner())
            .get(key)
            .cloned()
    }

    fn update(&self, f: impl FnOnce(&mut Users)) {
        let mut g = self.users.write().unwrap_or_else(|e| e.into_inner());
        let mut next = (**g).clone();
        f(&mut next);
        *g = Arc::new(next);
    }

    /// 加入或替换用户；`key` 把用户的 UUID 变成表里的键，给不出键的跳过。
    /// 键与用户号都没变的保留原记录（不断线），只更新上限。
    pub(crate) fn add_users(&self, users: &[User], key: impl Fn(&User) -> Option<String>) {
        let (stats, limiters) = (&self.stats, &self.limiters);
        self.update(|t| {
            for u in users {
                let Some(name) = key(u) else { continue };
                if let Some(old) = t.get(&name) {
                    if old.id == u.id {
                        old.caps.update(u);
                        continue;
                    }
                    old.kick.send_replace(true);
                    limiters.remove(old.id);
                }
                let entry = Arc::new(UserEntry {
                    id: u.id,
                    counter: stats.counter(u.id),
                    caps: UserCaps::new(u, limiters.conns.clone(), stats.plane.clone()),
                    kick: watch::Sender::new(false),
                    udp_sessions: AtomicU32::new(0),
                });
                t.insert(name, entry);
            }
        });
    }

    /// 按凭据删，并断开名下连接；`key` 同 [`Table::add_users`]。
    pub(crate) fn del_users(&self, creds: &[String], key: impl Fn(&str) -> Option<String>) {
        let limiters = &self.limiters;
        self.update(|t| {
            for c in creds {
                if let Some(e) = key(c).and_then(|k| t.remove(&k)) {
                    e.kick.send_replace(true);
                    limiters.remove(e.id);
                }
            }
        });
    }
}
