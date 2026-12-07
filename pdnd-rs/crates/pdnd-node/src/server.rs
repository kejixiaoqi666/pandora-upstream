//! 主循环与节点状态（Go 版 `node/server.go`、`node.go`、`startup.go`）。

use std::collections::{HashMap, HashSet};
use std::path::PathBuf;
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant, SystemTime};

use pdnd_panel::nodev1::{
    AppliedConfig, AppliedUsers, HostMetrics, UpgradeReport, UsersAck, Welcome, session_request,
};
use pdnd_panel::{AppliedFn, Event, HostSampler, LastUpgradeFn, SessionHandle};
use rand::Rng;
use sha2::{Digest, Sha256};
use tokio::sync::mpsc;

use crate::access_report::AccessReporter;
use crate::audit::AuditReporter;
use crate::cache::{NodeCache, ServerCache};
use crate::certs::{CertWant, SharedCertManager};
use crate::config::{ApplyErr, ApplyFailure};
use crate::defense_report::DefenseReporter;
use crate::kernel::{Kernel, User};
use crate::rulesets::RuleSetStore;
use crate::traffic::TrafficBuffer;
use crate::upgrade::{SharedUpgrader, UpgradeOutcome};

/// 节拍缺省值；Welcome 带了就用面板给的。
const DEFAULT_PUSH: Duration = Duration::from_secs(60);
const DEFAULT_HEARTBEAT: Duration = Duration::from_secs(30);
/// 内务节拍：装失败的重试、health_passed 回执在这里看到点没有。
const HOUSEKEEPING: Duration = Duration::from_secs(1);

/// 编排层看到的会话：发一条，没连上或队列满返回 false。`SessionHandle` 实现它；测试用假的。
pub trait Link: Send {
    fn send(&self, body: session_request::Body) -> bool;
}

impl Link for SessionHandle {
    fn send(&self, body: session_request::Body) -> bool {
        SessionHandle::send(self, body)
    }
}

pub type Clock = Arc<dyn Fn() -> Instant + Send + Sync>;
pub type MetricsFn = Box<dyn FnMut() -> HostMetrics + Send>;

pub struct Options {
    /// 本机身份里的服务器 id；落盘缓存按它认归属。
    pub server_id: String,
    pub kernel: Box<dyn Kernel>,
    /// 落盘缓存根目录；None 不落盘（测试用）。
    pub cache_dir: Option<PathBuf>,
    /// 只给测试替换，None 即 `Instant::now`。
    pub clock: Option<Clock>,
    /// 只给测试替换，None 即 `HostSampler`。
    pub metrics: Option<MetricsFn>,
    /// 自动申请证书管理；None 时 acme 入站一律 cert_pending。
    pub certs: Option<SharedCertManager>,
    /// 证书管理的更新通知（换上了新证书的标识符）。
    pub cert_updates: Option<mpsc::Receiver<String>>,
    /// 在线升级助手；None 表示本机不支持在线升级（或不是主面板），收到指令一律忽略。
    pub upgrader: Option<SharedUpgrader>,
    /// 本机关闭的协议：面板下发的这类节点不交给内核，回执 `protocol_disabled:<协议>`。
    pub disabled_protocols: Vec<String>,
}

/// 一台服务器上的一个节点（入站）。只在主循环里读写。
pub(crate) struct Node {
    pub(crate) id: String,
    pub(crate) node_type: String,
    /// 已下发给内核的用户，按用户号记。
    pub(crate) known: HashMap<i64, User>,
    /// 内核里已是哪一版名单；空串表示不确定，增量一律不收。与 known 只经 reset_user_mirror 一起作废。
    pub(crate) user_version: String,
    /// 入站还没起来时收到的全量名单（版本, 名单）。
    pub(crate) staged: Option<(String, Vec<User>)>,
    pub(crate) users_dirty: bool,
    /// 节点操作中产生、还没交给会话的名单回执。
    pub(crate) pending_users_ack: Option<UsersAck>,
    pub(crate) started: bool,
    /// 正在服务的配置文档，回滚时装回它。
    pub(crate) active: Option<serde_json::Map<String, serde_json::Value>>,
    pub(crate) applied_sha: String,
    pub(crate) applied_at: Option<Instant>,
    pub(crate) health_pending: bool,
    pub(crate) failed: Option<ApplyFailure>,
    pub(crate) last_apply_err: Option<ApplyErr>,
    pub(crate) from_cache: bool,
    pub(crate) offline_start: bool,
    /// 本条流上已报过的配置回执（摘要/阶段）。
    pub(crate) acked: HashSet<String>,
    pub(crate) cache: Option<NodeCache>,
    /// 手填证书（file 模式）的到期时间，装上时解析，只给心跳。
    pub(crate) file_cert_not_after: Option<SystemTime>,
}

pub struct Server {
    pub(crate) scope: String,
    /// 本机身份里的服务器 id（防御层按它分面板）。
    pub(crate) server_id: String,
    pub(crate) kernel: Box<dyn Kernel>,
    /// 本机关闭的协议（见 [`Options::disabled_protocols`]）。
    pub(crate) disabled_protocols: Vec<String>,
    pub(crate) cache: Option<ServerCache>,
    pub(crate) rule_sets: RuleSetStore,
    clock: Clock,
    pub(crate) metrics: MetricsFn,
    pub(crate) link: Option<Box<dyn Link>>,
    pub(crate) connected: bool,
    pub(crate) nodes: HashMap<String, Node>,
    /// 面板 ServerConfig 里的顺序（冷启动时是缓存里的顺序）。
    pub(crate) order: Vec<String>,
    pub(crate) push_interval: Duration,
    pub(crate) heartbeat_interval: Duration,
    pub(crate) traffic: TrafficBuffer,
    /// 审计命中待报（批 1e）。
    pub(crate) audit: AuditReporter,
    /// 访问留证上报（access_v1）。
    pub(crate) access: AccessReporter,
    /// 防御层上报与下发（defense_v1）。
    pub(crate) defense: DefenseReporter,
    applied: Arc<Mutex<(Vec<AppliedConfig>, Vec<AppliedUsers>)>>,
    /// 自动申请证书管理（Go `Server.certs`）。
    pub(crate) certs: Option<SharedCertManager>,
    /// 最近一份配置（面板全量或冷启动缓存）里的 acme 需求；交给证书管理的是它并上在服务的旧配置用的。
    pub(crate) cert_wanted: Vec<CertWant>,
    cert_updates: Option<mpsc::Receiver<String>>,
    /// 在线升级（Go `Server.upgrader` 等）：本条流协商了 upgrade_v1、有一次暂存在后台跑、没发出去的回报。
    pub(crate) upgrader: Option<SharedUpgrader>,
    pub(crate) upgrade_negotiated: bool,
    pub(crate) upgrade_busy: bool,
    pub(crate) upgrade_done: mpsc::UnboundedSender<UpgradeOutcome>,
    pub(crate) upgrade_rx: Option<mpsc::UnboundedReceiver<UpgradeOutcome>>,
    pub(crate) pending_upgrade: Option<UpgradeReport>,
}

/// 收一条证书更新通知；没有证书管理或通道已关时永远等（这一路在 select 里等于关掉）。
async fn recv_cert(rx: &mut Option<mpsc::Receiver<String>>) -> Option<String> {
    let Some(r) = rx else {
        return std::future::pending().await;
    };
    let id = r.recv().await;
    if id.is_none() {
        *rx = None;
        return std::future::pending().await;
    }
    id
}

/// 收一条后台暂存的结局；发送端在 Server 自己手里，通道不会关。
async fn recv_upgrade(
    rx: &mut Option<mpsc::UnboundedReceiver<UpgradeOutcome>>,
) -> Option<UpgradeOutcome> {
    match rx {
        Some(r) => r.recv().await,
        None => std::future::pending().await,
    }
}

/// d 加 ±10% 抖动（与 Go 版 `panel.Jitter` 同口径）。
pub(crate) fn jitter(d: Duration) -> Duration {
    let span = d.as_nanos() as u64 / 5;
    if span == 0 {
        return d;
    }
    d - Duration::from_nanos(span / 2) + Duration::from_nanos(rand::rng().random_range(0..=span))
}

impl Server {
    /// 建编排层。不碰内核、不读缓存；冷启动见 `start`。
    pub fn new(o: Options) -> Server {
        let sum = Sha256::digest(format!("pandora-server\n{}", o.server_id));
        let (upgrade_done, upgrade_rx) = mpsc::unbounded_channel();
        let metrics = o.metrics.unwrap_or_else(|| {
            let mut s = HostSampler::default();
            Box::new(move || s.sample())
        });
        Server {
            scope: hex::encode(&sum[..16]),
            server_id: o.server_id.clone(),
            rule_sets: RuleSetStore::new(o.cache_dir.clone()),
            cache: o
                .cache_dir
                .map(|d| ServerCache::new(&d, o.server_id.clone())),

            kernel: o.kernel,
            disabled_protocols: o.disabled_protocols,
            clock: o.clock.unwrap_or_else(|| Arc::new(Instant::now)),
            metrics,
            link: None,
            connected: false,
            nodes: HashMap::new(),
            order: Vec::new(),
            push_interval: DEFAULT_PUSH,
            heartbeat_interval: DEFAULT_HEARTBEAT,
            traffic: TrafficBuffer::default(),
            audit: AuditReporter::default(),
            access: AccessReporter::default(),
            defense: DefenseReporter::default(),
            applied: Arc::default(),
            certs: o.certs,
            cert_wanted: Vec::new(),
            cert_updates: o.cert_updates,
            upgrader: o.upgrader,
            upgrade_negotiated: false,
            upgrade_busy: false,
            upgrade_done,
            upgrade_rx: Some(upgrade_rx),
            pending_upgrade: None,
        }
    }

    /// 给会话 Hello 用的上一次升级结局（并发安全）；本机不支持在线升级时 None。
    pub fn last_upgrade_fn(&self) -> Option<LastUpgradeFn> {
        self.upgrader.as_ref().map(crate::upgrade::last_upgrade_fn)
    }

    pub(crate) fn now(&self) -> Instant {
        (self.clock)()
    }

    /// 给会话的 Hello 用的已应用版本快照（并发安全）。
    pub fn applied_fn(&self) -> AppliedFn {
        let a = self.applied.clone();
        Arc::new(move || a.lock().unwrap_or_else(|e| e.into_inner()).clone())
    }

    pub(crate) fn new_node(&self, id: &str, node_type: &str) -> Node {
        Node {
            id: id.to_owned(),
            node_type: node_type.trim().to_owned(),
            known: HashMap::new(),
            user_version: String::new(),
            staged: None,
            users_dirty: false,
            pending_users_ack: None,
            started: false,
            active: None,
            applied_sha: String::new(),
            applied_at: None,
            health_pending: false,
            failed: None,
            last_apply_err: None,
            from_cache: false,
            offline_start: false,
            acked: HashSet::new(),
            cache: self.cache.as_ref().map(|c| c.node(id)),
            file_cert_not_after: None,
        }
    }

    /// 按当前节点状态重建 Hello 快照。每次改了 applied_sha、started、user_version 之后调用。
    pub(crate) fn publish_applied(&self) {
        let (mut configs, mut users) = (Vec::new(), Vec::new());
        for n in self.order.iter().filter_map(|id| self.nodes.get(id)) {
            if n.started && !n.applied_sha.is_empty() {
                configs.push(AppliedConfig {
                    node_id: n.id.clone(),
                    content_sha256: n.applied_sha.clone(),
                });
            }
            if n.started && !n.user_version.is_empty() {
                users.push(AppliedUsers {
                    node_id: n.id.clone(),
                    version: n.user_version.clone(),
                });
            }
        }
        *self.applied.lock().unwrap_or_else(|e| e.into_inner()) = (configs, users);
    }

    /// 发一条；没连着返回 false。
    pub(crate) fn send(&self, body: session_request::Body) -> bool {
        match &self.link {
            Some(l) if self.connected => l.send(body),
            _ => false,
        }
    }

    /// 主循环，一直跑到面板 Tombstone（返回原因）或事件通道关闭（返回 None）。
    /// 冷启动（`start`）要在它之前做完，第一条 Hello 就带着缓存里已装上的版本。
    /// 退出时不在这里做最后一次上报，由调用方随后调 `shutdown`。
    pub async fn run(
        &mut self,
        link: Box<dyn Link>,
        events: &mut mpsc::Receiver<Event>,
    ) -> Option<String> {
        self.link = Some(link);
        let push = tokio::time::sleep(jitter(self.push_interval));
        let heartbeat = tokio::time::sleep(jitter(self.heartbeat_interval));
        tokio::pin!(push, heartbeat);
        let mut house = tokio::time::interval(HOUSEKEEPING);
        let (mut cur_push, mut cur_hb) = (self.push_interval, self.heartbeat_interval);
        let mut cert_updates = self.cert_updates.take();
        let mut upgrade_rx = self.upgrade_rx.take();
        loop {
            tokio::select! {
                ev = events.recv() => match ev {
                    None => return None,
                    Some(Event::Tombstone(reason)) => {
                        self.connected = false;
                        self.reset_access();
                        self.stop_all_for_tombstone(&reason);
                        return Some(reason);
                    }
                    Some(ev) => self.handle_event(ev),
                },
                () = &mut push => {
                    self.report();
                    push.as_mut().reset(tokio::time::Instant::now() + jitter(self.push_interval));
                }
                () = &mut heartbeat => {
                    self.send_heartbeat();
                    heartbeat.as_mut().reset(tokio::time::Instant::now() + jitter(self.heartbeat_interval));
                }
                _ = house.tick() => self.housekeeping(),
                Some(id) = recv_cert(&mut cert_updates) => self.on_cert_ready(&id),
                Some(out) = recv_upgrade(&mut upgrade_rx) => self.on_upgrade_done(out),
            }
            // Welcome 可能改了节拍：按新值重排。
            if self.push_interval != cur_push {
                cur_push = self.push_interval;
                push.as_mut()
                    .reset(tokio::time::Instant::now() + jitter(cur_push));
                tracing::info!(秒 = cur_push.as_secs(), "上报间隔已调整");
            }
            if self.heartbeat_interval != cur_hb {
                cur_hb = self.heartbeat_interval;
                heartbeat
                    .as_mut()
                    .reset(tokio::time::Instant::now() + jitter(cur_hb));
                tracing::info!(秒 = cur_hb.as_secs(), "心跳间隔已调整");
            }
        }
    }

    /// 处理一条会话事件（Tombstone 由 run 处理）。
    pub(crate) fn handle_event(&mut self, ev: Event) {
        match ev {
            Event::Connected(w, sent) => {
                self.on_welcome(&w);
                self.on_welcome_upgrade(&w, sent.as_ref());
            }
            Event::Upgrade(u) => self.on_upgrade(u),
            Event::Config(c) => self.apply_server_config(c),
            Event::UsersFull(u) => self.on_users_full(u),
            Event::UsersDelta(d) => self.on_users_delta(d),
            Event::TrafficAck(id) => self.on_traffic_ack(&id),
            Event::AuditAck(id) => self.on_audit_ack(&id),
            Event::AccessAck(id) => self.on_access_ack(&id),
            Event::RuleSets(r) => self.on_rule_sets(&r),
            Event::DefenseSettings(d) => self.on_defense_settings(&d),
            Event::DefenseRules(r) => self.on_defense_rules(&r),
            Event::Disconnected(_) => {
                self.connected = false;
                self.upgrade_negotiated = false;
                self.defense.negotiated = false;
                self.reset_access();
                // 面板对「节点已有哪些规则集」的认识随流结束作废，下一条流的 Hello 重报：这时清理才不会删掉面板以为还在的。
                self.prune_rule_sets();
            }
            Event::Tombstone(reason) => {
                self.connected = false;
                self.upgrade_negotiated = false;
                self.defense.negotiated = false;
                self.reset_access();
                self.stop_all_for_tombstone(&reason);
            }
        }
    }

    /// 新流建立：复位回执台账，按面板给的节拍调整，重发没确认的流量，立刻报一次心跳；记下面板收不收访问留证与审计上报。
    pub(crate) fn on_welcome(&mut self, w: &Welcome) {
        self.connected = true;
        if w.push_interval_sec > 0 {
            self.push_interval = Duration::from_secs(u64::from(w.push_interval_sec));
        }
        if w.heartbeat_interval_sec > 0 {
            self.heartbeat_interval = Duration::from_secs(u64::from(w.heartbeat_interval_sec));
        }
        if w.server_time_unix_ms > 0 {
            let local = std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .map_or(0, |d| d.as_millis() as i64);
            let skew = (local - w.server_time_unix_ms) / 1000;
            if skew.abs() > 60 {
                tracing::warn!(
                    偏差秒 = skew,
                    "本机时钟与面板相差超过 1 分钟，证书校验可能失败"
                );
            }
        }
        // 上一条流上没送到的 health_passed 在这条流上补报；面板认了缓存里已装上的版本，不再算「只靠缓存」。
        for n in self.nodes.values_mut() {
            n.acked.clear();
            if n.started && n.failed.is_none() && !n.from_cache && !n.applied_sha.is_empty() {
                n.health_pending = true;
            }
            n.from_cache = false;
            if let Some(f) = n.failed.as_mut() {
                f.from_cache = false;
            }
        }
        self.flush_traffic();
        self.send_heartbeat();
        self.on_welcome_access(w);
        self.on_welcome_audit(w);
        self.on_welcome_defense(w);
    }

    /// 身份失效：立刻停掉全部入站、删掉落盘缓存（用户 10-13 定：重启也不靠缓存恢复）。
    pub(crate) fn stop_all_for_tombstone(&mut self, reason: &str) {
        let ids: Vec<String> = self.nodes.keys().cloned().collect();
        for id in ids {
            self.remove_node(&id);
        }
        self.order.clear();
        // 连同自动申请的证书与 ACME 账户
        self.purge_certs();
        if let Some(c) = &self.cache
            && let Err(e) = c.save_order(&[])
        {
            tracing::warn!(err = %e, "清空节点顺序缓存失败");
        }
        self.publish_applied();
        tracing::error!(%reason, "面板吊销了本机身份或删除了这台服务器：已停掉全部代理服务并清掉缓存，需要在后台生成新令牌重新接入");
    }

    /// 内务节拍：到点的装失败重试、到点的 health_passed 回执。
    pub(crate) fn housekeeping(&mut self) {
        let now = self.now();
        for id in self.order.clone() {
            self.retry_failed_config(&id, now);
            self.report_health(&id, now);
        }
        self.upgrade_housekeeping();
    }

    /// 冷启动：会话建立之前把落盘缓存里的配置与名单装上，按缓存顺序。
    pub fn start(&mut self) {
        self.start_from_cache();
        // 缓存的配置不再引用的规则集（上次运行留下的旧版本）在第一条 Hello 之前删掉。
        self.prune_rule_sets();
    }

    fn start_from_cache(&mut self) {
        let Some(cache) = &self.cache else { return };
        let order = match cache.load_order() {
            Ok(o) => o,
            Err(e) => {
                tracing::info!(err = %e, "没有可用的落盘缓存，等面板下发配置");
                return;
            }
        };
        let mut cached = Vec::new();
        for id in order {
            if id.is_empty() || cached.iter().any(|(c, _)| *c == id) {
                continue;
            }
            match cache.node(&id).load_config() {
                Ok(nc) => cached.push((id, nc)),
                Err(e) => {
                    tracing::warn!(node = %id, err = %e, "节点的落盘配置不可用，等面板下发");
                }
            }
        }
        // 缓存里的 acme 需求先交给证书管理：读盘的证书冷启动即可用，缺的立即排队申请
        let configs: Vec<_> = cached.iter().map(|(_, nc)| nc.clone()).collect();
        self.want_certs(&configs);
        for (id, nc) in cached {
            if self.nodes.contains_key(&id) {
                continue;
            }
            let mut n = self.new_node(&id, &nc.node_type);
            n.offline_start = true;
            let res = self.install_node_config(&mut n, &nc);
            n.offline_start = false;
            match res {
                Err(e) => {
                    n.failed = Some(ApplyFailure::new(&nc, &e, self.now(), true));
                    tracing::warn!(node = %id, err = %e, "没能用落盘缓存起服务，等面板下发或稍后重试");
                }
                Ok(()) => {
                    n.from_cache = true;
                    n.health_pending = false;
                    tracing::warn!(node = %id, 版本 = %n.applied_sha, 名单版本 = %n.user_version, "面板确认之前先用落盘缓存的配置起服务");
                }
            }
            self.order.push(id.clone());
            self.nodes.insert(id, n);
        }
        self.publish_applied();
    }

    /// 进程退出前的最后一次上报：取最后一轮流量、名单落盘、发出并等面板确认，直到缓冲清空或超时。
    pub async fn shutdown(&mut self, events: &mut mpsc::Receiver<Event>, timeout: Duration) {
        for id in self.order.clone() {
            if self.nodes.get(&id).is_some_and(|n| n.started) {
                self.collect_node_traffic(&id);
            }
        }
        self.flush_users_cache();
        if self.link.is_some() {
            self.flush_traffic();
            let deadline = tokio::time::Instant::now() + timeout;
            while !self.traffic.is_empty() {
                match tokio::time::timeout_at(deadline, events.recv()).await {
                    Err(_) | Ok(None) => break,
                    Ok(Some(Event::Connected(..))) => {
                        self.connected = true;
                        self.flush_traffic();
                    }
                    Ok(Some(Event::TrafficAck(id))) => self.on_traffic_ack(&id),
                    Ok(Some(Event::Disconnected(_) | Event::Tombstone(_))) => {
                        self.connected = false;
                    }
                    Ok(Some(_)) => {}
                }
            }
        }
        if !self.traffic.is_empty() {
            tracing::error!(
                字节 = self.traffic.bytes(),
                累计丢弃字节 = self.traffic.dropped_bytes,
                "退出前流量没能交给面板，这部分已丢失"
            );
        }
    }

    /// 停掉一个节点：先收最后一轮流量与审计计数，再删入站与缓存。
    pub(crate) fn remove_node(&mut self, id: &str) {
        if self.nodes.get(id).is_some_and(|n| n.started) {
            self.collect_node_traffic(id);
            self.collect_node_audit(id);
            if let Err(e) = self.kernel.del_inbound(id) {
                tracing::warn!(node = %id, err = %e, "删除入站失败");
            }
        }
        if let Some(n) = self.nodes.remove(id) {
            if let Some(c) = &n.cache {
                c.remove();
            }
            tracing::info!(node = %id, "节点已不在面板配置里，已停掉");
        }
    }
}
