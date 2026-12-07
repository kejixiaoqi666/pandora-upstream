//! 入站对端池（同 Go 内核 `frawAdapter.peers` + `preparing`）：动态与预共享共用 128 名额，
//! 准备中（收集候选 / 等 answer）也占名额；对端结束自动腾位。撤销用户由各对端的看守任务关（见 `inbound`）。
//!
//! 服务端空闲回收 5 分钟（同 Go `frawServerPeerIdle`），由各对端驱动自己计时。

use std::collections::HashMap;
use std::sync::{Arc, Mutex, Weak};
use std::time::Duration;

use super::peer::Handle;

/// 入站对端上限（同 Go 128）。
pub(crate) const MAX_PEERS: usize = 128;
/// 服务端对端无通道多久回收（同 Go 5 分钟）。
pub(crate) const SERVER_IDLE: Duration = Duration::from_secs(300);

#[derive(Default)]
struct Inner {
    peers: HashMap<u64, Handle>,
    preparing: usize,
    next: u64,
    closed: bool,
}

#[derive(Default)]
pub(crate) struct Pool {
    inner: Mutex<Inner>,
}

/// 预占的一个名额；不提交就随 drop 归还。
pub(crate) struct Reservation {
    pool: Arc<Pool>,
    live: bool,
}

impl Drop for Reservation {
    fn drop(&mut self) {
        if self.live {
            crate::lock(&self.pool.inner).preparing -= 1;
        }
    }
}

impl Pool {
    /// 预占一个名额（满了或已关闭为 None）。
    pub(crate) fn reserve(self: &Arc<Self>) -> Option<Reservation> {
        let mut g = crate::lock(&self.inner);
        if g.closed || g.peers.len() + g.preparing >= MAX_PEERS {
            return None;
        }
        g.preparing += 1;
        Some(Reservation {
            pool: self.clone(),
            live: true,
        })
    }

    /// 当前占用（对端 + 准备中）。
    #[cfg(test)]
    pub(crate) fn len(&self) -> usize {
        let g = crate::lock(&self.inner);
        g.peers.len() + g.preparing
    }

    /// 关闭池：之后不再收；关掉现有全部对端。
    pub(crate) fn close(&self) {
        let hs: Vec<Handle> = {
            let mut g = crate::lock(&self.inner);
            g.closed = true;
            g.peers.values().cloned().collect()
        };
        for h in hs {
            h.close();
        }
    }
}

impl Reservation {
    /// 名额转给对端：对端结束时自动腾位。池已关闭则关掉对端并返回 false。
    pub(crate) fn commit(mut self, h: &Handle) -> bool {
        self.live = false;
        let id = {
            let mut g = crate::lock(&self.pool.inner);
            g.preparing -= 1;
            if g.closed || h.is_done() {
                None
            } else {
                g.next += 1;
                let id = g.next;
                g.peers.insert(id, h.clone());
                Some(id)
            }
        };
        let Some(id) = id else {
            h.close();
            return false;
        };
        let weak: Weak<Pool> = Arc::downgrade(&self.pool);
        let h = h.clone();
        tokio::spawn(async move {
            h.done().await;
            if let Some(p) = weak.upgrade() {
                crate::lock(&p.inner).peers.remove(&id);
            }
        });
        true
    }
}
