//! 编排层集成测试：假内核 + 假会话 + 可拨的时钟，按事件驱动 Server，核对发出去的消息与内核状态。

use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::path::Path;
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use pdnd_panel::nodev1::{
    ConfigPhase, HostMetrics, NodeConfig, NodeRuntime, RuleSet, RuleSets, RuntimeStatus,
    ServerConfig, UsersDelta, Welcome, session_request::Body,
};
use pdnd_panel::{Event, FullUsers};

use crate::access::{Cursor, Pending, Stats, WindowData};
use crate::config::content_digest;
use crate::kernel::{
    AuditHit, DefenseWindow, InboundConfig, KResult, Kernel, KernelError, PanelDefenseRules,
    PanelDefenseSettings, RulesError, RulesResult, User, UserTraffic,
};
use crate::server::{Link, Options, Server};

#[derive(Default)]
struct KState {
    inbounds: HashMap<String, (InboundConfig, Vec<User>)>,
    /// 下一次装入站（带名单）返回的错误；previous_preserved=false 时旧入站视为已拆掉。
    fail_apply: Option<KernelError>,
    fail_add_users: bool,
    applies: u32,
    traffic: HashMap<String, Vec<UserTraffic>>,
    online: HashMap<String, BTreeMap<i64, Vec<String>>>,
    /// 已登记的规则集摘要。
    rule_sets: BTreeSet<String>,
    /// 各入站待取的审计命中。
    audit: HashMap<String, Vec<AuditHit>>,
    /// 访问留证：预置的窗口、已确认到的时刻、收到的确认、读取次数（与真记录器同口径：按游标取，确认后前进）。
    access_all: Vec<WindowData>,
    access_through: i64,
    access_acks: Vec<Cursor>,
    access_reads: u32,
    /// 防御层：内核有没有防御层、待取的窗口、取数时的 consumer、收到的开关与规则包、下次应用返回的错误。
    defense_on: bool,
    defense_windows: std::collections::VecDeque<DefenseWindow>,
    defense_drains: Vec<String>,
    defense_settings: Vec<(String, PanelDefenseSettings)>,
    defense_rules: Vec<(String, PanelDefenseRules)>,
    defense_fail: bool,
    /// 各入站的出站组成员健康。
    groups: HashMap<String, Vec<crate::kernel::GroupMemberHealth>>,
}

#[derive(Clone, Default)]
struct FakeKernel(Arc<Mutex<KState>>);

impl FakeKernel {
    fn st(&self) -> std::sync::MutexGuard<'_, KState> {
        self.0.lock().unwrap()
    }
    fn users(&self, tag: &str) -> Vec<String> {
        let mut v: Vec<String> = self.st().inbounds[tag]
            .1
            .iter()
            .map(|u| u.uuid.clone())
            .collect();
        v.sort();
        v
    }
}

impl Kernel for FakeKernel {
    fn set_inbound_owner(&mut self, _: &str, _: &str, _: &str) {}
    fn group_health(&self, tag: &str) -> Vec<crate::kernel::GroupMemberHealth> {
        self.st().groups.get(tag).cloned().unwrap_or_default()
    }
    fn apply_inbound_with_users(&mut self, cfg: &InboundConfig, users: &[User]) -> KResult {
        let mut s = self.st();
        s.applies += 1;
        if let Some(e) = s.fail_apply.clone() {
            if e.users_preload_failed {
                s.inbounds
                    .insert(cfg.tag.clone(), (cfg.clone(), Vec::new()));
            } else if !e.previous_preserved {
                s.inbounds.remove(&cfg.tag);
            }
            return Err(e);
        }
        s.inbounds
            .insert(cfg.tag.clone(), (cfg.clone(), users.to_vec()));
        Ok(())
    }
    fn apply_inbound(&mut self, cfg: &InboundConfig) -> KResult {
        self.st()
            .inbounds
            .insert(cfg.tag.clone(), (cfg.clone(), Vec::new()));
        Ok(())
    }
    fn del_inbound(&mut self, tag: &str) -> KResult {
        self.st().inbounds.remove(tag);
        Ok(())
    }
    fn add_users(&mut self, tag: &str, users: &[User]) -> KResult {
        let mut s = self.st();
        if s.fail_add_users {
            return Err(KernelError::msg("加用户失败"));
        }
        let ib = s
            .inbounds
            .get_mut(tag)
            .ok_or_else(|| KernelError::msg("没有入站"))?;
        ib.1.extend_from_slice(users);
        Ok(())
    }
    fn upsert_users(&mut self, tag: &str, users: &[User]) -> KResult {
        let mut s = self.st();
        let ib = s
            .inbounds
            .get_mut(tag)
            .ok_or_else(|| KernelError::msg("没有入站"))?;
        for u in users {
            if let Some(x) = ib.1.iter_mut().find(|x| x.uuid == u.uuid) {
                *x = u.clone();
            }
        }
        Ok(())
    }
    fn del_users(&mut self, tag: &str, creds: &[String]) -> KResult {
        let mut s = self.st();
        let ib = s
            .inbounds
            .get_mut(tag)
            .ok_or_else(|| KernelError::msg("没有入站"))?;
        ib.1.retain(|u| !creds.contains(&u.uuid));
        Ok(())
    }
    fn get_traffic(&mut self, tag: &str) -> KResult<Vec<UserTraffic>> {
        Ok(self.st().traffic.remove(tag).unwrap_or_default())
    }
    fn online_ips(&mut self, tag: &str) -> BTreeMap<i64, Vec<String>> {
        self.st().online.get(tag).cloned().unwrap_or_default()
    }
    fn inbound_ready(&self, tag: &str) -> KResult {
        if self.st().inbounds.contains_key(tag) {
            Ok(())
        } else {
            Err(KernelError::msg("没有入站"))
        }
    }
    fn put_rule_set(&mut self, sha: &str, content: &[u8]) -> KResult {
        if !content.starts_with(b"{") {
            return Err(KernelError::msg("规则集必须是 JSON 对象"));
        }
        self.st().rule_sets.insert(sha.to_owned());
        Ok(())
    }
    fn retain_rule_sets(&mut self, keep: &BTreeSet<String>) {
        self.st().rule_sets.retain(|s| keep.contains(s));
    }
    fn take_audit_hits(&mut self, tag: &str) -> Vec<AuditHit> {
        self.st().audit.remove(tag).unwrap_or_default()
    }
    fn pending_access(&mut self, max_buckets: usize, max_windows: usize) -> Pending {
        let mut s = self.st();
        s.access_reads += 1;
        let mut p = Pending {
            cursor: Cursor {
                through: s.access_through,
                ..Cursor::default()
            },
            ..Pending::default()
        };
        let mut buckets = 0;
        for w in s.access_all.iter().filter(|w| w.end > s.access_through) {
            if !p.windows.is_empty()
                && (p.windows.len() >= max_windows || buckets + w.buckets.len() > max_buckets)
            {
                break;
            }
            buckets += w.buckets.len();
            p.windows.push(w.clone());
            p.cursor = Cursor {
                through: w.end,
                day: "2026-11-04".into(),
                off: w.end,
            };
        }
        p
    }
    fn ack_access(&mut self, cursor: &Cursor) -> std::io::Result<()> {
        let mut s = self.st();
        s.access_acks.push(cursor.clone());
        s.access_through = s.access_through.max(cursor.through);
        Ok(())
    }
    fn access_stats(&self) -> Stats {
        Stats {
            queued: 7,
            lost_queue_full: 1,
            ..Stats::default()
        }
    }
    fn drain_defense(&mut self, consumer: &str) -> Option<DefenseWindow> {
        let mut s = self.st();
        if !s.defense_on {
            return None;
        }
        s.defense_drains.push(consumer.into());
        Some(s.defense_windows.pop_front().unwrap_or_default())
    }
    fn apply_panel_defense(
        &mut self,
        consumer: &str,
        d: &PanelDefenseSettings,
    ) -> Option<Result<(), String>> {
        let mut s = self.st();
        if !s.defense_on {
            return None;
        }
        if s.defense_fail {
            return Some(Err("bad mode".into()));
        }
        s.defense_settings.push((consumer.into(), d.clone()));
        Some(Ok(()))
    }
    fn apply_panel_rules(
        &mut self,
        consumer: &str,
        r: &PanelDefenseRules,
    ) -> Option<Result<RulesResult, RulesError>> {
        let mut s = self.st();
        if !s.defense_on {
            return None;
        }
        if s.defense_fail {
            return Some(Err(RulesError::Rejected("bad signature".into())));
        }
        s.defense_rules.push((consumer.into(), r.clone()));
        Some(Ok(RulesResult::default()))
    }
}

#[derive(Clone, Default)]
struct FakeLink(Arc<Mutex<Vec<Body>>>);

impl Link for FakeLink {
    fn send(&self, body: Body) -> bool {
        self.0.lock().unwrap().push(body);
        true
    }
}

impl FakeLink {
    fn take(&self) -> Vec<Body> {
        std::mem::take(&mut *self.0.lock().unwrap())
    }
}

struct Rig {
    s: Server,
    k: FakeKernel,
    link: FakeLink,
    now: Arc<Mutex<Instant>>,
}

impl Rig {
    fn new(cache: Option<&Path>, server_id: &str) -> Rig {
        let k = FakeKernel::default();
        let now = Arc::new(Mutex::new(Instant::now()));
        let n2 = now.clone();
        let mut s = Server::new(Options {
            server_id: server_id.into(),
            kernel: Box::new(k.clone()),
            cache_dir: cache.map(Path::to_path_buf),
            clock: Some(Arc::new(move || *n2.lock().unwrap())),
            metrics: Some(Box::new(HostMetrics::default)),
            certs: None,
            cert_updates: None,
            upgrader: None,
            disabled_protocols: Vec::new(),
        });
        let link = FakeLink::default();
        s.link = Some(Box::new(link.clone()));
        Rig { s, k, link, now }
    }
    fn advance(&self, d: Duration) {
        *self.now.lock().unwrap() += d;
    }
    fn welcome(&mut self) {
        self.s
            .handle_event(Event::Connected(Welcome::default(), None));
    }
    fn config(&mut self, nodes: Vec<NodeConfig>) {
        self.s.handle_event(Event::Config(ServerConfig {
            release_id: "r".into(),
            nodes,
        }));
    }
    fn full(&mut self, node: &str, version: &str, users: &[(i64, &str)]) {
        self.s.handle_event(Event::UsersFull(FullUsers {
            node_id: node.into(),
            version: version.into(),
            users: users.iter().map(|&(uid, id)| pu(uid, id)).collect(),
        }));
    }
    fn delta(&mut self, node: &str, from: &str, to: &str, up: &[(i64, &str)], removed: &[i64]) {
        self.s.handle_event(Event::UsersDelta(UsersDelta {
            node_id: node.into(),
            from_version: from.into(),
            to_version: to.into(),
            upserted: up.iter().map(|&(uid, id)| pu(uid, id)).collect(),
            removed_uids: removed.to_vec(),
        }));
    }
    fn house(&mut self) {
        self.s.housekeeping();
    }
}

fn pu(uid: i64, uuid: &str) -> pdnd_panel::nodev1::User {
    pdnd_panel::nodev1::User {
        uid,
        uuid: uuid.into(),
        ..Default::default()
    }
}

fn nc(id: &str, port: u16) -> NodeConfig {
    let body = format!(r#"{{"server_port":{port}}}"#).into_bytes();
    NodeConfig {
        node_id: id.into(),
        node_type: "vless".into(),
        content_sha256: content_digest(&body),
        config_json: body,
    }
}

/// 发出的配置回执：(节点, 摘要前 8 位, 阶段, 原因)。
fn config_acks(b: &[Body]) -> Vec<(String, String, ConfigPhase, String)> {
    b.iter()
        .filter_map(|b| match b {
            Body::ConfigAck(a) => Some((
                a.node_id.clone(),
                a.content_sha256[..8].to_owned(),
                ConfigPhase::try_from(a.phase).unwrap(),
                a.reason_code.clone(),
            )),
            _ => None,
        })
        .collect()
}

/// 发出的名单回执：(节点, 版本, ok, 原因)。
fn users_acks(b: &[Body]) -> Vec<(String, String, bool, String)> {
    b.iter()
        .filter_map(|b| match b {
            Body::UsersAck(a) => Some((
                a.node_id.clone(),
                a.version.clone(),
                a.ok,
                a.reason_code.clone(),
            )),
            _ => None,
        })
        .collect()
}

fn runtimes(b: &[Body]) -> Vec<NodeRuntime> {
    b.iter()
        .rev()
        .find_map(|b| match b {
            Body::Heartbeat(h) => Some(h.nodes.clone()),
            _ => None,
        })
        .expect("没有心跳")
}

fn sha8(c: &NodeConfig) -> String {
    c.content_sha256[..8].to_owned()
}

fn ack(n: &str, sha: &str, p: ConfigPhase, r: &str) -> (String, String, ConfigPhase, String) {
    (n.into(), sha.into(), p, r.into())
}

fn uack(n: &str, v: &str, ok: bool, r: &str) -> (String, String, bool, String) {
    (n.into(), v.into(), ok, r.into())
}

#[test]
fn switched_health_passed_and_reack_per_stream() {
    let mut r = Rig::new(None, "s");
    r.welcome();
    let c1 = nc("a", 443);
    r.config(vec![c1.clone()]);
    let sent = r.link.take();
    assert_eq!(
        config_acks(&sent),
        vec![ack("a", &sha8(&c1), ConfigPhase::Switched, "")]
    );

    // 不到 5 秒不报 health_passed，到了报一次
    r.advance(Duration::from_secs(3));
    r.house();
    assert!(config_acks(&r.link.take()).is_empty());
    r.advance(Duration::from_secs(3));
    r.house();
    r.house();
    assert_eq!(
        config_acks(&r.link.take()),
        vec![ack("a", &sha8(&c1), ConfigPhase::HealthPassed, "")]
    );

    // 同一条流上重发同一版：不重装、不重复回执
    let applies = r.k.st().applies;
    r.config(vec![c1.clone()]);
    assert!(config_acks(&r.link.take()).is_empty());
    assert_eq!(r.k.st().applies, applies);

    // 新流：重发同一版补报 switched，并补报 health_passed
    r.welcome();
    r.config(vec![c1.clone()]);
    r.house();
    assert_eq!(
        config_acks(&r.link.take()),
        vec![
            ack("a", &sha8(&c1), ConfigPhase::Switched, ""),
            ack("a", &sha8(&c1), ConfigPhase::HealthPassed, "")
        ]
    );
    assert_eq!(r.k.st().applies, applies);
}

#[test]
fn bad_version_ledger_backoff_and_rollback() {
    let mut r = Rig::new(None, "s");
    r.welcome();
    let (c1, c2) = (nc("a", 443), nc("a", 444));
    r.config(vec![c1.clone()]);
    r.full("a", "v1", &[(1, "u1"), (2, "u2")]);
    r.link.take();

    // 新版装不上、旧入站被拆：装回旧配置与旧名单，回 failed，心跳 DEGRADED
    r.k.st().fail_apply = Some(KernelError {
        message: "坏".into(),
        runtime_reason: Some("port_in_use:444/tcp:other".into()),
        ..KernelError::default()
    });
    r.config(vec![c2.clone()]);
    let sent = r.link.take();
    assert_eq!(
        config_acks(&sent),
        vec![ack(
            "a",
            &sha8(&c2),
            ConfigPhase::Failed,
            "port_in_use:444/tcp:other"
        )]
    );
    assert_eq!(r.k.users("a"), vec!["u1", "u2"]);
    assert_eq!(r.k.st().inbounds["a"].0.port, 443);
    r.s.send_heartbeat();
    let rt = &runtimes(&r.link.take())[0];
    assert_eq!(rt.status, RuntimeStatus::Degraded as i32);
    assert_eq!(
        (rt.reason.as_str(), rt.reason_node_id.as_str()),
        ("port_in_use:444/tcp", "")
    );
    assert_eq!(r.s.applied_fn()().0[0].content_sha256, c1.content_sha256);

    // 面板重发同一个坏版本、没到重试点：不重装
    let applies = r.k.st().applies;
    r.config(vec![c2.clone()]);
    assert_eq!(r.k.st().applies, applies);
    assert!(config_acks(&r.link.take()).is_empty());

    // 第一次重试点约 1 分钟（±10%）：到点重装，仍失败，第二次约 2 分钟
    r.advance(Duration::from_secs(67));
    r.house();
    assert_eq!(r.k.st().applies, applies + 1);
    assert_eq!(r.s.nodes["a"].failed.as_ref().unwrap().attempts, 2);
    r.advance(Duration::from_secs(100));
    r.house();
    assert_eq!(r.k.st().applies, applies + 1);

    // 内核好了：下个重试点装上，报 switched
    r.k.st().fail_apply = None;
    r.advance(Duration::from_secs(40));
    r.house();
    assert_eq!(
        config_acks(&r.link.take()),
        vec![ack("a", &sha8(&c2), ConfigPhase::Switched, "")]
    );
    assert_eq!(r.k.st().inbounds["a"].0.port, 444);
    assert_eq!(r.k.users("a"), vec!["u1", "u2"]);
    assert!(r.s.nodes["a"].failed.is_none());
}

#[test]
fn previous_preserved_and_rollback_lost() {
    let mut r = Rig::new(None, "s");
    r.welcome();
    r.config(vec![nc("a", 443)]);
    r.full("a", "v1", &[(1, "u1")]);
    // 内核保留旧入站：只把旧名单补回
    r.k.st().fail_apply = Some(KernelError {
        message: "坏".into(),
        previous_preserved: true,
        ..KernelError::default()
    });
    r.config(vec![nc("a", 444)]);
    assert!(r.s.nodes["a"].started);
    assert_eq!(r.s.nodes["a"].user_version, "v1");

    // 回滚补名单也失败：入站视为丢失，名单镜像作废并回 resync
    r.k.st().fail_apply = Some(KernelError::msg("坏"));
    r.k.st().fail_add_users = true;
    r.link.take();
    r.config(vec![nc("a", 445)]);
    let sent = r.link.take();
    assert!(!r.s.nodes["a"].started);
    assert!(r.s.nodes["a"].user_version.is_empty());
    assert_eq!(users_acks(&sent), vec![uack("a", "v1", false, "resync")]);
    r.s.send_heartbeat();
    assert_eq!(
        runtimes(&r.link.take())[0].status,
        RuntimeStatus::Down as i32
    );
}

#[test]
fn users_full_delta_staged_and_mismatch() {
    let mut r = Rig::new(None, "s");
    r.welcome();
    // 入站之前收到全量：先存着，装入站时一起装，再回 ok
    r.full("a", "v1", &[(1, "u1"), (2, "u2")]);
    assert!(users_acks(&r.link.take()).is_empty());
    r.config(vec![nc("a", 443)]);
    assert_eq!(users_acks(&r.link.take()), vec![uack("a", "v1", true, "")]);
    assert_eq!(r.k.users("a"), vec!["u1", "u2"]);
    assert_eq!(r.s.applied_fn()().1[0].version, "v1");

    // 增量：删 1、换 2 的凭据、加 3
    r.delta("a", "v1", "v2", &[(2, "u2b"), (3, "u3")], &[1]);
    assert_eq!(users_acks(&r.link.take()), vec![uack("a", "v2", true, "")]);
    assert_eq!(r.k.users("a"), vec!["u2b", "u3"]);

    // 基准对不上
    r.delta("a", "v1", "v3", &[(4, "u4")], &[]);
    assert_eq!(
        users_acks(&r.link.take()),
        vec![uack("a", "v3", false, "version_mismatch")]
    );

    // 全量只改差异：去掉 3、加 5
    r.full("a", "v4", &[(2, "u2b"), (5, "u5")]);
    assert_eq!(users_acks(&r.link.take()), vec![uack("a", "v4", true, "")]);
    assert_eq!(r.k.users("a"), vec!["u2b", "u5"]);

    // 内核加用户失败：apply_failed，增量基准作废
    r.k.st().fail_add_users = true;
    r.full("a", "v5", &[(6, "u6")]);
    assert_eq!(
        users_acks(&r.link.take()),
        vec![uack("a", "v5", false, "apply_failed")]
    );
    r.delta("a", "v5", "v6", &[], &[]);
    assert_eq!(
        users_acks(&r.link.take()),
        vec![uack("a", "v6", false, "version_mismatch")]
    );
}

#[test]
fn users_preload_failed_reports_apply_failed() {
    let mut r = Rig::new(None, "s");
    r.welcome();
    r.full("a", "v1", &[(1, "u1")]);
    r.k.st().fail_apply = Some(KernelError {
        message: "名单没装上".into(),
        users_preload_failed: true,
        ..KernelError::default()
    });
    let c = nc("a", 443);
    r.config(vec![c.clone()]);
    let sent = r.link.take();
    assert_eq!(
        config_acks(&sent),
        vec![ack("a", &sha8(&c), ConfigPhase::Switched, "")]
    );
    assert_eq!(
        users_acks(&sent),
        vec![uack("a", "v1", false, "apply_failed")]
    );
    assert!(r.s.nodes["a"].started && r.s.nodes["a"].user_version.is_empty());
}

#[test]
fn traffic_resent_until_acked() {
    let mut r = Rig::new(None, "s");
    r.welcome();
    r.config(vec![nc("a", 443)]);
    let tr = |up| UserTraffic {
        id: 1,
        upload: up,
        download: 0,
    };
    r.k.st().traffic.insert("a".into(), vec![tr(10)]);
    r.k.st()
        .online
        .insert("a".into(), BTreeMap::from([(1, vec!["1.2.3.4".into()])]));
    r.link.take();
    r.s.report();
    let reports = |b: &[Body]| -> Vec<(String, u64)> {
        b.iter()
            .filter_map(|b| match b {
                Body::Traffic(t) => Some((
                    t.report_id.clone(),
                    t.entries.iter().map(|e| e.upload).sum(),
                )),
                _ => None,
            })
            .collect()
    };
    let sent = r.link.take();
    let first = reports(&sent);
    assert_eq!(first.len(), 1);
    assert_eq!(first[0].1, 10);
    assert!(
        sent.iter()
            .any(|b| matches!(b, Body::Online(o) if o.entries[0].ips == ["1.2.3.4"]))
    );

    // 没收到 ack：下一节拍原样重发，新流量留在 pending
    r.k.st().traffic.insert("a".into(), vec![tr(5)]);
    r.s.report();
    assert_eq!(reports(&r.link.take())[0], first[0]);

    // 断线不发；重连 Welcome 原样重发
    r.s.handle_event(Event::Disconnected("x".into()));
    r.s.report();
    assert!(r.link.take().is_empty());
    r.welcome();
    assert_eq!(reports(&r.link.take())[0], first[0]);

    // 对不上的 ack 不理；对上的 ack 立刻封下一份
    r.s.handle_event(Event::TrafficAck("nope".into()));
    assert!(reports(&r.link.take()).is_empty());
    r.s.handle_event(Event::TrafficAck(first[0].0.clone()));
    let next = reports(&r.link.take());
    assert_eq!(next.len(), 1);
    assert_ne!(next[0].0, first[0].0);
    assert_eq!(next[0].1, 5);
    r.s.handle_event(Event::TrafficAck(next[0].0.clone()));
    assert!(r.s.traffic.is_empty());
}

#[test]
fn heartbeat_reports_down_with_port_owner() {
    let mut r = Rig::new(None, "s");
    r.welcome();
    r.k.st().fail_apply = Some(KernelError {
        message: "端口被占".into(),
        runtime_reason: Some("port_in_use:443/tcp:n9".into()),
        ..KernelError::default()
    });
    r.config(vec![nc("a", 443)]);
    r.s.send_heartbeat();
    let rt = &runtimes(&r.link.take())[0];
    assert_eq!(rt.status, RuntimeStatus::Down as i32);
    assert_eq!(
        (rt.reason.as_str(), rt.reason_node_id.as_str()),
        ("port_in_use:443/tcp", "n9")
    );
    // 节点已停：约 1 分钟重试
    r.k.st().fail_apply = None;
    r.advance(Duration::from_secs(67));
    r.house();
    r.s.send_heartbeat();
    assert_eq!(
        runtimes(&r.link.take())[0].status,
        RuntimeStatus::Running as i32
    );
}

#[test]
fn cold_start_from_cache_and_tombstone() {
    let tmp = tempfile::tempdir().unwrap();
    let c1 = nc("a", 443);
    {
        let mut r = Rig::new(Some(tmp.path()), "s");
        r.welcome();
        r.config(vec![c1.clone(), nc("b", 8443)]);
        r.full("a", "v1", &[(1, "u1")]);
        r.s.report();
    }

    // 另一个身份：缓存整个丢弃，不起任何入站
    {
        let other = tempfile::tempdir().unwrap();
        copy_dir(tmp.path(), other.path());
        let mut r = Rig::new(Some(other.path()), "s2");
        r.s.start();
        assert!(r.k.st().inbounds.is_empty());
        assert!(!other.path().join("nodes").exists());
    }

    // 面板连不上时重启：按缓存起服务，带落盘名单，Hello 报缓存版本，心跳报靠缓存服务
    let mut r = Rig::new(Some(tmp.path()), "s");
    r.s.start();
    assert_eq!(r.k.users("a"), vec!["u1"]);
    assert!(r.k.st().inbounds.contains_key("b"));
    let (configs, users) = r.s.applied_fn()();
    assert_eq!(configs.len(), 2);
    assert_eq!(
        (users[0].node_id.as_str(), users[0].version.as_str()),
        ("a", "v1")
    );
    r.s.connected = true;
    r.s.send_heartbeat();
    let rt = runtimes(&r.link.take());
    assert_eq!(rt[0].status, RuntimeStatus::Degraded as i32);
    assert_eq!(rt[0].reason, "serving_cached_config");

    // 连上之后面板重发同一版：不重装，补报 switched；心跳 RUNNING
    let applies = r.k.st().applies;
    r.welcome();
    r.config(vec![c1.clone(), nc("b", 8443)]);
    assert_eq!(r.k.st().applies, applies);
    let sent = r.link.take();
    assert_eq!(config_acks(&sent).len(), 2);
    r.s.send_heartbeat();
    assert!(
        runtimes(&r.link.take())
            .iter()
            .all(|n| n.status == RuntimeStatus::Running as i32)
    );

    // 吊销：停掉全部入站、清缓存，之后重启也不靠缓存
    r.s.handle_event(Event::Tombstone("revoked".into()));
    assert!(r.k.st().inbounds.is_empty());
    assert!(r.s.applied_fn()().0.is_empty());
    let mut r2 = Rig::new(Some(tmp.path()), "s");
    r2.s.start();
    assert!(r2.k.st().inbounds.is_empty());
}

fn copy_dir(from: &Path, to: &Path) {
    for e in std::fs::read_dir(from).unwrap() {
        let e = e.unwrap();
        let dst = to.join(e.file_name());
        if e.file_type().unwrap().is_dir() {
            std::fs::create_dir_all(&dst).unwrap();
            copy_dir(&e.path(), &dst);
        } else {
            std::fs::copy(e.path(), dst).unwrap();
        }
    }
}

mod access_report;
mod audit;
mod certs;
mod defense;
mod disabled;
mod groups;
mod rulesets;
mod scoped_defense;
mod upgrade;
