//! 证书管理主循环，同 Go 版 `certs/manager.go`：单任务逐件办，优先级 申请/续期 > 闲置 7 天回收 > 查 ARI。
//! - `want` 整体替换想要的集合；同一标识符多次出现时带 DNS 配置的优先；DNS 配置变了且还没证书或在失败中，
//!   立刻清掉退避重试。
//! - `certificate` 只做原子读（写时复制的表），握手路径上不碰主锁；换证后新握手用新证书，已建立的连接不受影响。
//! - `purge`（节点被删）清空账户与全部证书；正在进行的下单回来时发现代数变了就丢弃结果。

use std::collections::{HashMap, HashSet};
use std::sync::{Arc, Mutex, RwLock};
use std::time::{Duration, SystemTime};

use pdnd_reality::rustls::sign::CertifiedKey;

use super::issuer::Issuer;
use super::reason::{self, IssueError};
use super::schedule::{
    ARI_POLL_INTERVAL, UNUSED_KEEP, fallback_renew_at, profile_for, retry_delay,
};
use super::store::{Store, StoredCert};
use super::{
    CertSource, CertStatus, CertWant, DnsChallenge, Options, normalize_identifier, scrub_secrets,
};

/// 单次下单的总时限，同 Go。
const ISSUE_TIMEOUT: Duration = Duration::from_secs(600);

#[derive(Default)]
struct Entry {
    cert: Option<StoredCert>,
    /// 有证书时何时续期（先用 fallback，查到 ARI 后改成 ARI 的）
    renew_at: Option<SystemTime>,
    /// 下次查 ARI 的时刻；None = 还没查过，立即查
    ari_next: Option<SystemTime>,
    /// 失败后的下次重试时刻
    next_attempt: Option<SystemTime>,
    failures: u32,
    err_code: String,
    err_detail: String,
    /// 不在想要集合里的起始时刻
    unused_since: Option<SystemTime>,
    dns: Option<DnsChallenge>,
}

struct State {
    store: Store,
    entries: HashMap<String, Entry>,
    wanted: HashSet<String>,
    issuer: Option<Arc<Issuer>>,
    /// CA 说账户不存在：下次强制重新注册
    force_register: bool,
    /// purge 加一；下单回来时代数变了就丢弃结果
    generation: u64,
}

#[derive(Clone, Copy, PartialEq, Eq, PartialOrd, Ord)]
enum Kind {
    Issue = 1,
    Recycle = 2,
    Ari = 3,
}

type CertMap = HashMap<String, Arc<CertifiedKey>>;

/// 按标识符自动申请与续期入站证书。
pub struct Manager {
    opts: Options,
    state: Mutex<State>,
    certs: RwLock<Arc<CertMap>>,
    wake: tokio::sync::Notify,
    updates_tx: tokio::sync::mpsc::Sender<String>,
    updates_rx: Mutex<Option<tokio::sync::mpsc::Receiver<String>>>,
}

impl std::fmt::Debug for Manager {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Manager")
            .field("opts", &self.opts)
            .finish_non_exhaustive()
    }
}

fn time_before(a: Option<SystemTime>, b: Option<SystemTime>) -> bool {
    match (a, b) {
        (None, _) => false,
        (Some(_), None) => true,
        (Some(a), Some(b)) => a < b,
    }
}

impl Manager {
    /// 建管理器并读盘（还没联网：账户等第一次要下单时才注册）；读盘的证书立即可用。
    pub fn new(opts: Options) -> Result<Arc<Self>, String> {
        if opts.dir.as_os_str().is_empty() {
            return Err("证书落盘目录 Dir 不能为空".into());
        }
        let store = Store::new(&opts.dir)?;
        let (loaded, skipped) = store.load_certs();
        for sub in skipped {
            tracing::warn!(identifier = %sub, "跳过无法加载的证书目录");
        }
        let (tx, rx) = tokio::sync::mpsc::channel(16);
        let m = Self {
            state: Mutex::new(State {
                store,
                entries: HashMap::new(),
                wanted: HashSet::new(),
                issuer: None,
                force_register: false,
                generation: 0,
            }),
            certs: RwLock::new(Arc::new(HashMap::new())),
            wake: tokio::sync::Notify::new(),
            updates_tx: tx,
            updates_rx: Mutex::new(Some(rx)),
            opts,
        };
        let now = m.now();
        {
            let mut st = m.lock();
            for (id, sc) in loaded {
                let renew = fallback_renew_at(sc.not_before, sc.not_after, &sc.meta.profile);
                st.entries.insert(
                    id,
                    Entry {
                        cert: Some(sc),
                        renew_at: Some(renew),
                        unused_since: Some(now),
                        ..Default::default()
                    },
                );
            }
            m.publish(&st);
        }
        Ok(Arc::new(m))
    }

    fn now(&self) -> SystemTime {
        self.opts.now.as_ref().map_or_else(SystemTime::now, |f| f())
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, State> {
        self.state.lock().unwrap_or_else(|e| e.into_inner())
    }

    fn publish(&self, st: &State) {
        let map: CertMap = st
            .entries
            .iter()
            .filter_map(|(id, e)| e.cert.as_ref().map(|c| (id.clone(), c.key.clone())))
            .collect();
        *self.certs.write().unwrap_or_else(|e| e.into_inner()) = Arc::new(map);
    }

    /// 证书更新通知（标识符）；只能取一次。
    pub fn take_updates(&self) -> Option<tokio::sync::mpsc::Receiver<String>> {
        self.updates_rx
            .lock()
            .unwrap_or_else(|e| e.into_inner())
            .take()
    }

    /// 整体替换想要的证书集合（不阻塞）。
    pub fn want(&self, wants: Vec<CertWant>) {
        let mut normalized: Vec<CertWant> = Vec::new();
        let mut index: HashMap<String, usize> = HashMap::new();
        for w in wants {
            let id = normalize_identifier(&w.identifier);
            if id.is_empty() {
                continue;
            }
            if let Some(&i) = index.get(&id) {
                if normalized[i].dns.is_none() {
                    normalized[i].dns = w.dns;
                }
                continue;
            }
            index.insert(id.clone(), normalized.len());
            normalized.push(CertWant {
                identifier: id,
                dns: w.dns,
            });
        }
        let now = self.now();
        let mut new_wanted = false;
        {
            let mut st = self.lock();
            st.wanted = normalized.iter().map(|w| w.identifier.clone()).collect();
            for w in normalized {
                let e = match st.entries.entry(w.identifier) {
                    std::collections::hash_map::Entry::Vacant(v) => {
                        new_wanted = true;
                        v.insert(Entry::default())
                    }
                    std::collections::hash_map::Entry::Occupied(o) => {
                        let e = o.into_mut();
                        e.unused_since = None;
                        e
                    }
                };
                if e.dns != w.dns {
                    e.dns = w.dns;
                    if e.cert.is_none() || !e.err_code.is_empty() {
                        e.next_attempt = None;
                        e.failures = 0;
                        new_wanted = true;
                    }
                }
            }
            let State {
                entries, wanted, ..
            } = &mut *st;
            for (id, e) in entries.iter_mut() {
                if !wanted.contains(id) && e.unused_since.is_none() {
                    e.unused_since = Some(now);
                }
            }
        }
        if new_wanted {
            self.wake.notify_one();
        }
    }

    pub fn status(&self, id: &str) -> CertStatus {
        let id = normalize_identifier(id);
        let st = self.lock();
        let mut out = CertStatus {
            identifier: id.clone(),
            ..Default::default()
        };
        if let Some(e) = st.entries.get(&id) {
            out.not_after = e.cert.as_ref().map(|c| c.not_after);
            out.error_code = e.err_code.clone();
            out.error_detail = e.err_detail.clone();
            out.next_attempt = e
                .next_attempt
                .or(if e.cert.is_some() { e.renew_at } else { None });
        }
        out
    }

    /// 清空账户与全部证书（节点被删时）。
    pub fn purge(&self) -> Result<(), String> {
        let store = {
            let mut st = self.lock();
            st.entries.clear();
            st.wanted.clear();
            st.issuer = None;
            st.generation += 1;
            self.publish(&st);
            st.store.clone()
        };
        let purge_err = store.purge().err();
        match Store::new(&self.opts.dir) {
            Ok(s) => {
                self.lock().store = s;
                purge_err.map_or(Ok(()), Err)
            }
            Err(e) => Err(purge_err.unwrap_or(e)),
        }
    }

    /// 主循环：调用方 spawn，abort 即停。
    pub async fn run(self: Arc<Self>) {
        loop {
            let next = self.step().await;
            // 最多睡 1 分钟；下一件已到期只歇 1 秒（每件失败都会把自己的时刻往后推，不会空转）
            let mut wait = Duration::from_secs(60);
            if let Some(n) = next {
                match n.duration_since(self.now()) {
                    Ok(d) if d.is_zero() => wait = Duration::from_secs(1),
                    Ok(d) => wait = wait.min(d),
                    Err(_) => wait = Duration::from_secs(1),
                }
            }
            tokio::select! {
                _ = self.wake.notified() => {}
                _ = tokio::time::sleep(wait) => {}
            }
        }
    }

    fn issue_due(e: &Entry, now: SystemTime) -> bool {
        let need = match &e.cert {
            None => true,
            Some(c) => e.renew_at.is_none_or(|r| now >= r) || now >= c.not_after,
        };
        need && e.next_attempt.is_none_or(|n| now >= n)
    }

    fn issue_deadline(e: &Entry, now: SystemTime) -> Option<SystemTime> {
        let Some(c) = &e.cert else {
            return Some(e.next_attempt.filter(|n| now < *n).unwrap_or(now));
        };
        let mut renew = e.renew_at.unwrap_or(now);
        if now >= c.not_after && renew > now {
            renew = now;
        }
        match e.next_attempt {
            Some(n) if n > renew => Some(n),
            _ => Some(renew),
        }
    }

    fn next_wake(st: &State, now: SystemTime) -> Option<SystemTime> {
        let mut next: Option<SystemTime> = None;
        let mut take = |t: SystemTime| {
            if next.is_none_or(|n| t < n) {
                next = Some(t);
            }
        };
        for (id, e) in &st.entries {
            if st.wanted.contains(id) {
                if let Some(t) = Self::issue_deadline(e, now) {
                    take(t);
                }
                if e.cert.is_some() && !Self::issue_due(e, now) {
                    take(e.ari_next.unwrap_or(now));
                }
            } else if let Some(u) = e.unused_since {
                take(u + UNUSED_KEEP);
            }
        }
        next
    }

    /// 办到期的一件，返回下次该醒的时刻。
    pub(super) async fn step(&self) -> Option<SystemTime> {
        let now = self.now();
        let (kind, id, store, generation) = {
            let st = self.lock();
            let mut pick: Option<(Kind, String, Option<SystemTime>)> = None;
            let mut consider = |k: Kind, id: &String, at: Option<SystemTime>| {
                let better = match &pick {
                    None => true,
                    Some((pk, _, pat)) => k < *pk || (k == *pk && time_before(at, *pat)),
                };
                if better {
                    pick = Some((k, id.clone(), at));
                }
            };
            for (id, e) in &st.entries {
                if st.wanted.contains(id) && Self::issue_due(e, now) {
                    consider(Kind::Issue, id, Self::issue_deadline(e, now));
                }
            }
            for (id, e) in &st.entries {
                if st.wanted.contains(id) {
                    continue;
                }
                if let Some(u) = e.unused_since {
                    let dl = u + UNUSED_KEEP;
                    if now >= dl {
                        consider(Kind::Recycle, id, Some(dl));
                    }
                }
            }
            for (id, e) in &st.entries {
                if !st.wanted.contains(id) || e.cert.is_none() || Self::issue_due(e, now) {
                    continue;
                }
                if e.ari_next.is_some_and(|a| now < a) {
                    continue;
                }
                consider(Kind::Ari, id, e.ari_next);
            }
            match pick {
                Some((k, id, at)) if at.is_none_or(|a| now >= a) => {
                    (k, id, st.store.clone(), st.generation)
                }
                _ => return Self::next_wake(&st, now),
            }
        };
        match kind {
            Kind::Issue => self.do_issue(&id, &store, generation).await,
            Kind::Recycle => self.do_recycle(&id, &store),
            Kind::Ari => self.do_ari(&id, &store).await,
        }
        let st = self.lock();
        Self::next_wake(&st, self.now())
    }

    async fn ensure_issuer(&self, store: &Store) -> Result<Arc<Issuer>, IssueError> {
        let (force, generation) = {
            let st = self.lock();
            if let (Some(is), false) = (&st.issuer, st.force_register) {
                return Ok(is.clone());
            }
            (st.force_register, st.generation)
        };
        let is = Arc::new(Issuer::new(store, &self.opts, force).await?);
        let mut st = self.lock();
        if st.generation != generation {
            // 注册期间被 purge：账户不挂回，刚写回的 account.json 也删掉
            drop(st);
            let _ = std::fs::remove_file(store.account_path());
            return Err(IssueError::new(
                reason::STORE_FAILED,
                "证书目录在注册账户期间被清空",
            ));
        }
        st.issuer = Some(is.clone());
        st.force_register = false;
        Ok(is)
    }

    async fn do_issue(&self, id: &str, store: &Store, generation: u64) {
        let is = match self.ensure_issuer(store).await {
            Ok(is) => is,
            Err(e) => return self.apply_failure(id, e, None),
        };
        let (previous, dns) = {
            let st = self.lock();
            let e = st.entries.get(id);
            (
                e.and_then(|e| e.cert.as_ref().map(|c| c.leaf.clone())),
                e.and_then(|e| e.dns.clone()),
            )
        };
        let res = tokio::time::timeout(
            ISSUE_TIMEOUT,
            is.obtain(id, previous.as_deref(), dns.as_ref()),
        )
        .await
        .unwrap_or_else(|_| Err(IssueError::new(reason::ACME_UNREACHABLE, "申请超时")));
        let (cert_pem, key_pem) = match res {
            Ok(v) => v,
            Err(e) => return self.apply_failure(id, e, dns.as_ref()),
        };
        let sc = match store.save_cert(id, cert_pem.as_bytes(), key_pem.as_bytes(), profile_for(id))
        {
            Ok(sc) => sc,
            Err(e) => {
                return self.apply_failure(id, IssueError::new(reason::STORE_FAILED, e), None);
            }
        };
        let not_after = sc.not_after;
        let renewed;
        {
            let mut st = self.lock();
            if st.generation != generation || !st.entries.contains_key(id) {
                // 下单期间被 purge（节点被删）：刚写的证书也不留
                if st.generation != generation {
                    let _ = store.remove(id);
                }
                return;
            }
            let now = self.now();
            let Some(e) = st.entries.get_mut(id) else {
                return;
            };
            renewed = e.cert.is_some();
            e.renew_at = Some(fallback_renew_at(
                sc.not_before,
                sc.not_after,
                &sc.meta.profile,
            ));
            e.cert = Some(sc);
            e.failures = 0;
            e.err_code.clear();
            e.err_detail.clear();
            e.next_attempt = None;
            e.ari_next = Some(now);
            self.publish(&st);
        }
        if self.updates_tx.try_send(id.to_owned()).is_err() {
            tracing::debug!(identifier = %id, "证书更新通知通道已满，已丢弃");
        }
        tracing::info!(identifier = %id, not_after = %super::store::rfc3339(not_after), renewed, "证书已更新");
    }

    /// 记一次失败并定下次重试；详情里的凭据值先抹掉再存、记日志、上报。
    fn apply_failure(&self, id: &str, err: IssueError, dns: Option<&DnsChallenge>) {
        let detail = scrub_secrets(&err.detail, dns);
        let now = self.now();
        let mut st = self.lock();
        let mut next = None;
        if let Some(e) = st.entries.get_mut(id) {
            e.failures += 1;
            e.err_code = err.code.to_owned();
            e.err_detail = detail.clone();
            let n = now + retry_delay(err.code, e.failures, err.retry_after);
            e.next_attempt = Some(n);
            next = Some(n);
        }
        if err.account_missing {
            st.issuer = None;
            st.force_register = true;
        }
        drop(st);
        tracing::warn!(
            identifier = %id,
            error_code = err.code,
            detail = %detail,
            next_attempt = %next.map(super::store::rfc3339).unwrap_or_default(),
            "证书申请或续期失败"
        );
    }

    fn do_recycle(&self, id: &str, store: &Store) {
        {
            // 锁内复核仍闲置满期才删；删条目在删盘之前
            let mut st = self.lock();
            let now = self.now();
            let ok = !st.wanted.contains(id)
                && st
                    .entries
                    .get(id)
                    .and_then(|e| e.unused_since)
                    .is_some_and(|u| now >= u + UNUSED_KEEP);
            if !ok {
                return;
            }
            st.entries.remove(id);
            self.publish(&st);
        }
        if let Err(e) = store.remove(id) {
            tracing::warn!(identifier = %id, detail = %e, "删除闲置证书失败");
        }
    }

    async fn do_ari(&self, id: &str, store: &Store) {
        let now = self.now();
        let leaf = {
            let st = self.lock();
            st.entries
                .get(id)
                .and_then(|e| e.cert.as_ref().map(|c| c.leaf.clone()))
        };
        let Some(leaf) = leaf else { return };
        let res = match self.ensure_issuer(store).await {
            Ok(is) => is.renewal_info(&leaf, now).await,
            Err(e) => Err(e),
        };
        let mut st = self.lock();
        let Some(e) = st.entries.get_mut(id).filter(|e| e.cert.is_some()) else {
            return;
        };
        match res {
            Ok((renew_at, poll)) => {
                e.renew_at = Some(renew_at);
                e.ari_next = Some(now + poll);
            }
            Err(err) => {
                e.ari_next = Some(now + ARI_POLL_INTERVAL);
                tracing::debug!(identifier = %id, detail = %err, "查询 ARI 失败");
            }
        }
    }
}

/// 编排层（pdnd-node）经这个接口要证书、查状况、清空。
impl pdnd_node::certs::CertManager for Manager {
    fn has_certificate(&self, identifier: &str) -> bool {
        self.certificate(identifier).is_some()
    }
    fn want(&self, wants: Vec<CertWant>) {
        Manager::want(self, wants);
    }
    fn status(&self, identifier: &str) -> CertStatus {
        Manager::status(self, identifier)
    }
    fn purge(&self) -> Result<(), String> {
        Manager::purge(self)
    }
}

impl CertSource for Manager {
    fn certificate(&self, identifier: &str) -> Option<Arc<CertifiedKey>> {
        let id = normalize_identifier(identifier);
        if id.is_empty() {
            return None;
        }
        let map = self.certs.read().unwrap_or_else(|e| e.into_inner()).clone();
        map.get(&id).cloned()
    }
}
