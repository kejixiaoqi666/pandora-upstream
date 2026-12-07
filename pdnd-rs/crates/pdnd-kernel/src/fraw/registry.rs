//! 预共享准备表（同 Go `PresharedRegistry`）：一个 scope 一份，管准备对象的消费与撤销。
//!
//! 上限同 Go：记录 1024、活动 128、每用户活动 4；会话号在 scope 内唯一，结束后只留墓碑（失效时间）
//! 防重放，到期才删，墓碑里不留对端、凭据与用户。准备与启动都不在锁里做网络 I/O。
//!
//! 与 Go 的差别：Go 在查凭据前取撤销纪元、预留时比对；这里查凭据在信令层（预留之前），改为收集候选后
//! 再查一次凭据并比对（Go 也做），撤销（改口令 / 删用户）同样会被挡住，因此不另设纪元。
//! 准备对象到期 / 被关由每秒一次的扫描退休（Go 是每个对象一个计时协程）。

use std::collections::HashMap;
use std::net::IpAddr;
use std::sync::{Arc, Mutex, Once, Weak};
use std::time::Duration;

use super::peer::{Allow, CONNECT_DEADLINE, Handle, OnStream};
use super::preshared::valid_id;
use super::preshared_peer::{self, PrepOpts, Prepared, unix_now};
use super::signal::Credential;

pub(crate) const MAX_ENTRIES: usize = 1024;
pub(crate) const MAX_ACTIVE: usize = 128;
pub(crate) const MAX_PER_USER: usize = 4;
/// 扫描间隔（同 Go 1 秒 ticker）。
const SWEEP: Duration = Duration::from_secs(1);

struct Entry {
    id: u64,
    user: String,
    cred: Credential,
    /// 描述失效的 Unix 秒；墓碑留到这时。
    expires: i64,
    active: bool,
    used: bool,
    /// 已准备、未启动。
    prepared: Option<Box<Prepared>>,
    /// 准备好之后就有（启动前后同一个）。
    handle: Option<Handle>,
}

#[derive(Default)]
struct Inner {
    entries: HashMap<String, Entry>,
    per_user: HashMap<String, usize>,
    active: usize,
    closed: bool,
    next_id: u64,
}

/// 退休时要在锁外收拾的东西。
type Leftover = (Option<Box<Prepared>>, Option<Handle>);

/// 退休一条记录：计数归还，墓碑只留失效时间。
fn retire(active: &mut usize, per_user: &mut HashMap<String, usize>, e: &mut Entry) -> Leftover {
    if !e.active {
        return (None, None);
    }
    e.active = false;
    *active -= 1;
    if let Some(n) = per_user.get_mut(&e.user) {
        *n -= 1;
        if *n == 0 {
            per_user.remove(&e.user);
        }
    }
    e.user.clear();
    e.cred = [0; 32];
    (e.prepared.take(), e.handle.take())
}

impl Inner {
    /// 退休满足条件的记录。
    fn retire_where(&mut self, mut pick: impl FnMut(&Entry) -> bool) -> Vec<Leftover> {
        let Inner {
            entries,
            per_user,
            active,
            ..
        } = self;
        entries
            .values_mut()
            .filter(|e| e.active && pick(e))
            .map(|e| retire(active, per_user, e))
            .collect()
    }

    /// 删到期墓碑；退休到期或被关的准备对象。
    fn sweep(&mut self, now: i64) -> Vec<Leftover> {
        let left = self.retire_where(|e| {
            e.prepared
                .as_ref()
                .is_some_and(|p| now >= p.expires_at() || p.handle().killed())
        });
        self.entries.retain(|_, e| e.active || now < e.expires);
        left
    }
}

fn finish(left: Vec<Leftover>) {
    for (p, h) in left {
        drop(p);
        if let Some(h) = h {
            h.close();
        }
    }
}

pub(crate) struct Registry {
    scope: String,
    inner: Mutex<Inner>,
    /// 扫描任务在第一次准备时才起（解析配置时可能还没有运行时）。
    sweeper: Once,
}

/// 准备中途被放弃（请求断开）时退休记录。
struct Reserve<'a> {
    reg: &'a Registry,
    session: &'a str,
    id: u64,
    armed: bool,
}

impl Drop for Reserve<'_> {
    fn drop(&mut self) {
        if self.armed {
            self.reg.retire(self.session, self.id);
        }
    }
}

/// 启动途中被放弃：关掉对端。
struct CloseOnDrop(Option<Handle>);

impl Drop for CloseOnDrop {
    fn drop(&mut self) {
        if let Some(h) = self.0.take() {
            h.close();
        }
    }
}

impl Registry {
    /// 新建（扫描任务第一次准备时起）。
    pub(crate) fn new(scope: String) -> Option<Arc<Self>> {
        valid_id(&scope).then(|| {
            Arc::new(Self {
                scope,
                inner: Mutex::default(),
                sweeper: Once::new(),
            })
        })
    }

    /// 起每秒扫描任务（表被丢弃或关闭后任务自行退出）。
    fn start_sweeper(self: &Arc<Self>) {
        let weak = Arc::downgrade(self);
        tokio::spawn(async move {
            let mut tick = tokio::time::interval(SWEEP);
            loop {
                tick.tick().await;
                let Some(r) = weak.upgrade() else { break };
                if !r.sweep() {
                    break;
                }
            }
        });
    }

    #[cfg(test)]
    pub(crate) fn scope(&self) -> &str {
        &self.scope
    }

    /// 扫一次；表已关闭返回 false。
    fn sweep(&self) -> bool {
        let (left, open) = {
            let mut g = crate::lock(&self.inner);
            (g.sweep(unix_now()), !g.closed)
        };
        finish(left);
        open
    }

    fn retire(&self, session: &str, id: u64) {
        let left = {
            let mut g = crate::lock(&self.inner);
            let Inner {
                entries,
                per_user,
                active,
                ..
            } = &mut *g;
            match entries.get_mut(session) {
                Some(e) if e.id == id => retire(active, per_user, e),
                _ => (None, None),
            }
        };
        finish(vec![left]);
    }

    /// 准备（同 Go `PreparePeer`）：先预留名额，再在锁外收集候选；`recheck` 在收集后重查用户当前凭据。
    /// 成功返回本端描述与对端句柄（宿主拿句柄计入共同的 128 名额）。
    #[allow(clippy::too_many_arguments)]
    pub(crate) async fn prepare(
        self: &Arc<Self>,
        user: &str,
        session: &str,
        role: &str,
        lifetime: i64,
        cred: Credential,
        local_ip: IpAddr,
        allow: Allow,
        recheck: impl Fn(&str) -> Option<Credential>,
    ) -> Option<(String, Handle)> {
        if !valid_id(session) || !(1..=300).contains(&lifetime) {
            return None;
        }
        self.sweeper.call_once(|| self.start_sweeper());
        let id = {
            let mut g = crate::lock(&self.inner);
            let left = g.sweep(unix_now());
            let full = g.closed
                || g.entries.len() >= MAX_ENTRIES
                || g.active >= MAX_ACTIVE
                || g.per_user.get(user).copied().unwrap_or(0) >= MAX_PER_USER
                || g.entries.contains_key(session);
            let id = (!full).then(|| {
                g.next_id += 1;
                let id = g.next_id;
                g.entries.insert(
                    session.to_string(),
                    Entry {
                        id,
                        user: user.to_string(),
                        cred,
                        expires: unix_now() + lifetime,
                        active: true,
                        used: false,
                        prepared: None,
                        handle: None,
                    },
                );
                g.active += 1;
                *g.per_user.entry(user.to_string()).or_default() += 1;
                id
            });
            drop(g);
            finish(left);
            id?
        };
        let mut reserve = Reserve {
            reg: self,
            session,
            id,
            armed: true,
        };
        let p = preshared_peer::prepare(PrepOpts {
            local_ip,
            scope: &self.scope,
            user,
            session,
            role,
            lifetime,
            cred: &cred,
            allow,
        })
        .await?;
        if recheck(user) != Some(cred) {
            return None;
        }
        let (wire, handle) = (p.wire().to_string(), p.handle().clone());
        {
            let mut g = crate::lock(&self.inner);
            let closed = g.closed;
            let e = g.entries.get_mut(session).filter(|e| e.id == id)?;
            if closed || !e.active {
                return None;
            }
            // 墓碑不能早于真实描述到期
            e.expires = p.expires_at();
            e.handle = Some(handle.clone());
            e.prepared = Some(Box::new(p));
        }
        reserve.armed = false;
        let weak: Weak<Self> = Arc::downgrade(self);
        let (h, s) = (handle.clone(), session.to_string());
        tokio::spawn(async move {
            h.done().await;
            if let Some(r) = weak.upgrade() {
                r.retire(&s, id);
            }
        });
        Some((wire, handle))
    }

    /// 启动（同 Go `StartWithSetup`）：核对并原子消费准备资格，`setup` 在任何网络握手之前登记宿主会话；
    /// 之后起 ICE/DTLS/SCTP 并等建好（15 秒）。失败都关对端，不恢复已消费的资格。
    #[allow(clippy::too_many_arguments)]
    pub(crate) async fn start(
        &self,
        user: &str,
        session: &str,
        remote: &[u8],
        current: Option<Credential>,
        setup: impl FnOnce(&Handle) -> bool,
        idle: Duration,
        on_stream: OnStream,
    ) -> Option<Handle> {
        let now = unix_now();
        let (p, id, remote) = {
            let mut g = crate::lock(&self.inner);
            let closed = g.closed;
            let e = g.entries.get_mut(session)?;
            let ok = !closed
                && e.user == user
                && e.active
                && !e.used
                && now < e.expires
                && current == Some(e.cred);
            if !ok {
                return None;
            }
            // 错的描述不消耗资格
            let remote = e.prepared.as_ref()?.check_remote(remote, &e.cred, now)?;
            e.used = true;
            (e.prepared.take()?, e.id, remote)
        };
        let mut guard = CloseOnDrop(Some(p.handle().clone()));
        let handle = p.handle().clone();
        if !setup(&handle) || !p.start(&remote, idle, on_stream) {
            return None;
        }
        if !tokio::time::timeout(CONNECT_DEADLINE, handle.connected())
            .await
            .unwrap_or(false)
        {
            return None;
        }
        let live = {
            let g = crate::lock(&self.inner);
            !g.closed
                && g.entries
                    .get(session)
                    .is_some_and(|e| e.id == id && e.active)
        };
        if !live || handle.is_done() {
            return None;
        }
        guard.0 = None;
        Some(handle)
    }

    /// 准备过的会话是否已不再活动（同 Go `Watch`；没有记录也算关闭）。
    pub(crate) fn watch(&self, user: &str, session: &str) -> bool {
        let g = crate::lock(&self.inner);
        g.closed
            || g.entries
                .get(session)
                .is_none_or(|e| e.user != user || !e.active)
    }

    /// 撤销用户（改口令 / 删用户后调用）：退休其全部活动记录并关对端。
    pub(crate) fn revoke(&self, user: &str) {
        let left = crate::lock(&self.inner).retire_where(|e| e.user == user);
        finish(left);
    }

    /// 关闭：退休全部、清空记录。
    pub(crate) fn close(&self) {
        let left = {
            let mut g = crate::lock(&self.inner);
            g.closed = true;
            let left = g.retire_where(|_| true);
            g.entries.clear();
            left
        };
        finish(left);
    }

    #[cfg(test)]
    fn counts(&self) -> (usize, usize) {
        let g = crate::lock(&self.inner);
        (g.entries.len(), g.active)
    }
}

#[cfg(test)]
#[path = "registry_tests.rs"]
mod tests;
