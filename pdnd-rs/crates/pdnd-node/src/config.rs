//! 配置下发（Go 版 `node/server_config.go`、`config_apply.go`、`install_users.go`）。
//!
//! 面板每次发这台服务器全部节点的全量（ServerConfig），按列表顺序逐个装，不在列表里的停掉。
//! 版本身份只认 content_sha256。回执 switched / health_passed / failed 按「摘要/阶段」每条流各报一次。
//! 坏版本台账每节点一个槽：旧配置在服务时按 1、2、4、5 分钟退避重试，节点已停时每分钟重试；
//! 面板重发同一个坏版本、还没到重试点时不重装，只补报 failed。

use std::fmt;
use std::net::IpAddr;
use std::time::{Duration, Instant};

use pdnd_panel::USERS_REASON_APPLY_FAILED;
use pdnd_panel::nodev1::{
    ConfigAck, ConfigPhase, NodeConfig, ServerConfig, UsersAck, session_request,
};
use serde_json::{Map, Value};
use sha2::{Digest, Sha256};

use crate::kernel::{InboundConfig, KernelError, User};
use crate::rulesets::{GetErr, REASON_RULE_SET_MISSING, rule_set_refs};
use crate::server::{Node, Server, jitter};
use crate::status::ascii_reason;
use crate::users::{mirror_of, normalize_users};

/// 节点已停（没有旧配置在服务）时重试装配置的间隔。
const STOPPED_RETRY: Duration = Duration::from_secs(60);
/// 切换后报 health_passed 之前要稳定运行的时长。
const HEALTH_WINDOW: Duration = Duration::from_secs(5);
/// 回执 detail 的上限（面板截断到同样长度）。
const MAX_DETAIL_BYTES: usize = 2048;
const APPLY_RETRY_MAX: Duration = Duration::from_secs(300);

const REASON_DIGEST_MISMATCH: &str = "digest_mismatch";
const REASON_INVALID_JSON: &str = "invalid_json";
const REASON_APPLY_FAILED: &str = "apply_failed";

type Doc = Map<String, Value>;

/// 装配置失败：自己的原因码（摘要不符、不是 JSON 对象）或内核给的机器可读原因。
#[derive(Debug, Clone, Default)]
pub(crate) struct ApplyErr {
    pub(crate) code: Option<&'static str>,
    pub(crate) runtime_reason: Option<String>,
    pub(crate) message: String,
}

impl ApplyErr {
    fn own(code: &'static str, message: impl Into<String>) -> Self {
        Self {
            code: Some(code),
            runtime_reason: None,
            message: message.into(),
        }
    }

    /// acme 证书还没到（运行原因 cert_pending）。
    pub(crate) fn cert_pending(message: String) -> Self {
        Self {
            code: None,
            runtime_reason: Some(crate::certs::REASON_CERT_PENDING.to_owned()),
            message,
        }
    }

    fn plain(message: impl Into<String>) -> Self {
        Self {
            message: message.into(),
            ..Self::default()
        }
    }

    /// 回执的原因码：自己的码、内核的 RuntimeReason，都没有给 apply_failed。
    pub(crate) fn reason(&self) -> String {
        if let Some(c) = self.code {
            return c.to_owned();
        }
        self.runtime_or(REASON_APPLY_FAILED)
    }

    /// 内核给的机器可读原因（可打印 ASCII、截断），没有就用 fallback。
    pub(crate) fn runtime_or(&self, fallback: &str) -> String {
        self.runtime_reason
            .as_deref()
            .map(ascii_reason)
            .filter(|r| !r.is_empty())
            .unwrap_or_else(|| fallback.to_owned())
    }

    /// 后来的错误接在后面（回滚也失败时）。
    fn join(mut self, more: String) -> Self {
        self.message = format!("{}\n{more}", self.message);
        self
    }
}

impl From<KernelError> for ApplyErr {
    fn from(e: KernelError) -> Self {
        Self {
            code: None,
            runtime_reason: e.runtime_reason,
            message: e.message,
        }
    }
}

impl fmt::Display for ApplyErr {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.message)
    }
}

/// 一个节点最近一个装不上的配置版本（坏版本台账）。
#[derive(Debug, Clone)]
pub(crate) struct ApplyFailure {
    pub(crate) sha: String,
    pub(crate) cfg: NodeConfig,
    pub(crate) attempts: u32,
    pub(crate) next_retry: Instant,
    pub(crate) reason: String,
    pub(crate) detail: String,
    /// 冷启动用落盘缓存没装上记的：面板确认之前重装照冷启动的做法带落盘名单。Welcome 时清掉。
    pub(crate) from_cache: bool,
}

impl ApplyFailure {
    /// 冷启动失败记的台账（已停，按 STOPPED_RETRY 重试）。
    pub(crate) fn new(nc: &NodeConfig, e: &ApplyErr, now: Instant, from_cache: bool) -> Self {
        Self {
            sha: nc.content_sha256.to_lowercase(),
            cfg: nc.clone(),
            attempts: 1,
            next_retry: now + jitter(STOPPED_RETRY),
            reason: e.reason(),
            detail: report_detail(&e.message),
            from_cache,
        }
    }
}

/// 装上时一起交给内核的名单与它的来源。
struct Prepared {
    users: Vec<User>,
    version: String,
    source: Source,
    /// 入站装上了但名单没装上，按「内核用户表已空」处理。
    failed: bool,
}

#[derive(PartialEq)]
enum Source {
    Known,
    Staged,
    Cache,
    None,
}

/// 本机配置关闭了节点的协议时的回执原因前缀（后接 `:<协议>`）。
pub const REASON_PROTOCOL_DISABLED: &str = "protocol_disabled";

/// 第 attempts 次装失败之后的等待：1、2、4 分钟，之后封顶 5 分钟，各带 ±10% 抖动。
pub(crate) fn apply_retry_delay(attempts: u32) -> Duration {
    let a = attempts.max(1);
    let d = if a <= 3 {
        Duration::from_secs(60 << (a - 1))
    } else {
        APPLY_RETRY_MAX
    };
    jitter(d)
}

/// 配置文档的摘要：小写 hex(SHA-256(原字节))。
pub(crate) fn content_digest(b: &[u8]) -> String {
    hex::encode(Sha256::digest(b))
}

/// 按 UTF-8 字符边界把回执 detail 截到上限。
pub(crate) fn report_detail(s: &str) -> String {
    if s.len() <= MAX_DETAIL_BYTES {
        return s.to_owned();
    }
    let mut cut = MAX_DETAIL_BYTES;
    while !s.is_char_boundary(cut) {
        cut -= 1;
    }
    s[..cut].to_owned()
}

/// 读整数：JSON 数字（整值）或数字字符串（与 Go 版 confnum 同口径）。
fn int_from(m: &Doc, key: &str) -> Option<i64> {
    match m.get(key)? {
        Value::Number(n) => n
            .as_i64()
            .or_else(|| n.as_f64().filter(|f| f.fract() == 0.0).map(|f| f as i64)),
        Value::String(s) => {
            let f: f64 = s.trim().parse().ok()?;
            (f.fract() == 0.0).then_some(f as i64)
        }
        _ => None,
    }
}

/// 读 listen_ip：IP 字面量，不收组播；不给、空串或全零地址都是全部地址（空串）。
fn listen_ip_from(m: &Doc) -> Result<String, ApplyErr> {
    let text = match m.get("listen_ip") {
        None | Some(Value::Null) => return Ok(String::new()),
        Some(Value::String(s)) => s.trim(),
        Some(_) => return Err(ApplyErr::plain("listen_ip 必须是字符串")),
    };
    if text.is_empty() {
        return Ok(String::new());
    }
    let addr: IpAddr = text
        .parse()
        .ok()
        .filter(|a: &IpAddr| !a.is_multicast())
        .ok_or_else(|| ApplyErr::plain(format!("listen_ip 不是可用的 IP 地址: {text:?}")))?;
    let addr = match addr {
        IpAddr::V6(v6) => v6.to_ipv4_mapped().map_or(IpAddr::V6(v6), IpAddr::V4),
        v4 => v4,
    };
    Ok(if addr.is_unspecified() {
        String::new()
    } else {
        addr.to_string()
    })
}

impl Server {
    /// 处理一份全量 ServerConfig。
    pub(crate) fn apply_server_config(&mut self, cfg: ServerConfig) {
        // 先把全部 acme 需求交给证书管理（不论这次能不能装上），新出现的立即排队申请。
        self.want_certs(&cfg.nodes);
        let mut order: Vec<String> = Vec::with_capacity(cfg.nodes.len());
        for nc in cfg.nodes {
            let id = nc.node_id.clone();
            if id.is_empty() {
                tracing::warn!("面板下发的节点配置缺 node_id，跳过");
                continue;
            }
            if order.contains(&id) {
                tracing::warn!(node = %id, "面板下发的节点配置重复，只认第一份");
                continue;
            }
            order.push(id.clone());
            let mut n = self
                .nodes
                .remove(&id)
                .unwrap_or_else(|| self.new_node(&id, &nc.node_type));
            self.apply_node_config(&mut n, nc);
            self.nodes.insert(id, n);
        }
        let gone: Vec<String> = self
            .nodes
            .keys()
            .filter(|id| !order.contains(id))
            .cloned()
            .collect();
        for id in gone {
            self.remove_node(&id);
        }
        if let Some(c) = &self.cache
            && let Err(e) = c.save_order(&order)
        {
            tracing::warn!(err = %e, "节点顺序落盘失败（不影响服务）");
        }
        let count = order.len();
        self.order = order;
        // 停掉的节点、换了证书名字并已装上的节点，旧标识符不再有人用：交回证书管理开始闲置计时
        self.sync_cert_want();
        self.publish_applied();
        tracing::info!(release_id = %cfg.release_id, 节点数 = count, "已处理面板下发的配置");
    }

    /// 处理运行期收到的一个节点的配置。
    fn apply_node_config(&mut self, n: &mut Node, nc: NodeConfig) {
        let sha = nc.content_sha256.to_lowercase();
        if n.started && n.applied_sha == sha && n.node_type == nc.node_type.trim() {
            // 已是这一版（面板回到了当前版，或重连后的对齐）：不重装，补报回执。
            n.failed = None;
            self.send_config_ack(n, &sha, ConfigPhase::Switched, "", "");
        } else if let Some(f) = n
            .failed
            .as_ref()
            .filter(|f| f.sha == sha && n.started && self.now() < f.next_retry)
        {
            // 已知装不上、旧配置仍在服务、还没到重试点：不重装，只补报 failed。
            let (reason, detail) = (f.reason.clone(), f.detail.clone());
            self.send_config_ack(n, &sha, ConfigPhase::Failed, &reason, &detail);
        } else {
            self.try_install(n, nc);
        }
        self.flush_users_ack(n);
    }

    /// 装一个节点的配置，按结果记坏版本台账、报回执。
    pub(crate) fn try_install(&mut self, n: &mut Node, nc: NodeConfig) {
        let sha = nc.content_sha256.to_lowercase();
        let served_cert = |n: &Node| {
            n.active
                .as_ref()
                .filter(|_| n.started)
                .map(crate::certs::acme_identifier)
                .unwrap_or_default()
        };
        let old_cert_id = served_cert(n);
        let offline = n
            .failed
            .as_ref()
            .is_some_and(|f| f.from_cache && f.sha == sha);
        n.offline_start = offline;
        let res = self.install_node_config(n, &nc);
        n.offline_start = false;
        if let Err(e) = res {
            let now = self.now();
            let f = match n.failed.take() {
                Some(f) if f.sha == sha => f,
                _ => ApplyFailure {
                    sha: sha.clone(),
                    cfg: nc.clone(),
                    attempts: 0,
                    next_retry: now,
                    reason: e.reason(),
                    detail: report_detail(&e.message),
                    from_cache: false,
                },
            };
            let mut f = ApplyFailure { cfg: nc, ..f };
            f.attempts += 1;
            f.next_retry = now
                + if n.started {
                    apply_retry_delay(f.attempts)
                } else {
                    jitter(STOPPED_RETRY)
                };
            self.send_config_ack(n, &sha, ConfigPhase::Failed, &f.reason, &f.detail);
            if f.reason == crate::certs::REASON_CERT_PENDING {
                // 首次申请证书必经这一步，不算故障：证书一到就重装（on_cert_ready），申请失败由证书管理自己报
                tracing::info!(node = %n.id, 版本 = %sha, 证书 = %crate::certs::config_acme_identifier(&f.cfg), 第几次 = f.attempts, 旧配置仍在服务 = n.started, "等证书申请下来再装入站");
                n.failed = Some(f);
                return;
            }
            if f.reason.starts_with(REASON_PROTOCOL_DISABLED) {
                tracing::warn!(node = %n.id, 版本 = %sha, 原因 = %f.reason, 下次重试秒 = (f.next_retry - now).as_secs(), "本机配置关闭了这个协议，跳过该节点（其他节点照常服务）");
                n.failed = Some(f);
                return;
            }
            tracing::error!(node = %n.id, 版本 = %sha, 原因 = %f.reason, 第几次 = f.attempts, 旧配置仍在服务 = n.started, 下次重试秒 = (f.next_retry - now).as_secs(), err = %e, "配置装不上");
            n.failed = Some(f);
            return;
        }
        if offline {
            // 面板还没连上：回执发不出去，Hello 会报这个版本；与冷启动装上的一样标成靠缓存服务。
            n.from_cache = true;
            n.health_pending = false;
            tracing::warn!(node = %n.id, 版本 = %sha, "面板确认之前用落盘缓存的配置起服务（冷启动时没装上，重试成功）");
            return;
        }
        if !old_cert_id.is_empty() && served_cert(n) != old_cert_id {
            // 旧配置的证书名字不再在服务：重算一次，让旧证书开始闲置计时
            self.sync_cert_want();
        }
        self.send_config_ack(n, &sha, ConfigPhase::Switched, "", "");
        tracing::info!(node = %n.id, r#type = %n.node_type, 版本 = %sha, "入站已就绪");
    }

    /// 核对摘要、解码、装入站，成功时记下已应用版本并落盘；不报回执。
    pub(crate) fn install_node_config(
        &mut self,
        n: &mut Node,
        nc: &NodeConfig,
    ) -> Result<(), ApplyErr> {
        let sha = nc.content_sha256.to_lowercase();
        if content_digest(&nc.config_json) != sha {
            let e = ApplyErr::own(REASON_DIGEST_MISMATCH, "配置内容与 content_sha256 不符");
            n.last_apply_err = Some(e.clone());
            return Err(e);
        }
        let cfg = match serde_json::from_slice::<Value>(&nc.config_json) {
            Ok(Value::Object(m)) => m,
            Ok(_) => return Err(self.invalid_json(n, "不是 JSON 对象")),
            Err(e) => return Err(self.invalid_json(n, &e.to_string())),
        };
        if let Err(e) = self.ensure_rule_sets(&cfg) {
            n.last_apply_err = Some(e.clone());
            return Err(e);
        }
        // acme 证书没到不碰内核，旧配置（若有）继续服务，走坏版本台账
        let not_after = crate::certs::file_cert_not_after(&cfg);
        let res = self
            .cert_precheck(&cfg)
            .and_then(|()| self.apply_config_once(n, cfg, &nc.node_type));
        n.last_apply_err = res.as_ref().err().cloned();
        res?;
        n.file_cert_not_after = not_after;
        n.applied_sha = sha;
        n.applied_at = Some(self.now());
        n.health_pending = true;
        n.failed = None;
        if let Some(c) = &n.cache
            && let Err(e) = c.save_config(nc)
        {
            tracing::warn!(node = %n.id, err = %e, "配置落盘失败（不影响服务，只是面板不可达时重启无法用缓存）");
        }
        Ok(())
    }

    /// 配置引用的规则集都交给内核：没交过的从落盘读回，本机没有的报 rule_set_missing 等面板补发。
    fn ensure_rule_sets(&mut self, cfg: &Doc) -> Result<(), ApplyErr> {
        for sha in rule_set_refs(cfg) {
            self.rule_sets
                .ensure(&mut *self.kernel, &sha)
                .map_err(|e| match e {
                    GetErr::Missing(m) => ApplyErr::own(REASON_RULE_SET_MISSING, m),
                    GetErr::Bad(m) => ApplyErr::plain(m),
                })?;
        }
        Ok(())
    }

    fn invalid_json(&self, n: &mut Node, why: &str) -> ApplyErr {
        let e = ApplyErr::own(
            REASON_INVALID_JSON,
            format!("配置不是合法的 JSON 对象: {why}"),
        );
        n.last_apply_err = Some(e.clone());
        e
    }

    /// 装一份配置；失败时按内核是否保留旧入站决定是否回滚装回旧配置与旧名单。
    fn apply_config_once(
        &mut self,
        n: &mut Node,
        cfg: Doc,
        node_type: &str,
    ) -> Result<(), ApplyErr> {
        let previous = n.active.clone();
        let previous_type = n.node_type.clone();
        let previous_users: Vec<User> = n.known.values().cloned().collect();
        let mut prepared = self.prepare_install_users(n);
        let Err(err) = self.install_config(n, &cfg, node_type, Some(&mut prepared)) else {
            n.active = Some(cfg);
            n.node_type = node_type.trim().to_owned();
            // 入站重建会丢掉内核里的用户表：本地镜像对齐到随入站一起装的那份名单。
            adopt_installed_users(n, prepared);
            n.started = true;
            return Ok(());
        };
        if err.previous_preserved {
            if !previous_users.is_empty()
                && let Err(re) = self.kernel.add_users(&n.id, &previous_users)
            {
                mark_inbound_lost(n);
                return Err(ApplyErr::from(err).join(format!("restore previous users: {re}")));
            }
            return Err(err.into());
        }
        let Some(previous) = previous else {
            return Err(err.into());
        };
        if let Err(re) = self.install_config(n, &previous, &previous_type, None) {
            mark_inbound_lost(n);
            return Err(
                ApplyErr::from(err).join(format!("restore previous config: {}", re.message))
            );
        }
        if !previous_users.is_empty()
            && let Err(re) = self.kernel.add_users(&n.id, &previous_users)
        {
            mark_inbound_lost(n);
            return Err(ApplyErr::from(err).join(format!("restore previous users: {re}")));
        }
        // 旧入站已装回、正在服务（此前可能因回滚失败被标成已停）。
        n.started = true;
        tracing::warn!(node = %n.id, err = %err, "新配置应用失败，已恢复上一版本");
        Err(err.into())
    }

    /// 装入站。prepared 为 None 只出现在回滚装回旧配置时。
    fn install_config(
        &mut self,
        n: &Node,
        cfg: &Doc,
        node_type: &str,
        prepared: Option<&mut Prepared>,
    ) -> Result<(), KernelError> {
        let protocol = node_type.trim();
        if protocol.is_empty() {
            return Err(KernelError::msg("面板没给 node_type"));
        }
        if self
            .disabled_protocols
            .iter()
            .any(|p| p.eq_ignore_ascii_case(protocol))
        {
            // 不碰内核：这类协议的任何运行时资源都不建
            return Err(KernelError {
                message: format!("本机配置 disabled_protocols 关闭了 {protocol}，这个节点不装"),
                runtime_reason: Some(format!("{REASON_PROTOCOL_DISABLED}:{protocol}")),
                ..KernelError::default()
            });
        }
        let port = int_from(cfg, "server_port").unwrap_or(0);
        let port = u16::try_from(port)
            .ok()
            .filter(|p| *p > 0)
            .ok_or_else(|| KernelError::msg(format!("面板下发的 server_port 非法: {port}")))?;
        let listen = listen_ip_from(cfg).map_err(|e| KernelError::msg(e.message))?;
        let inbound = InboundConfig {
            tag: n.id.clone(),
            listen,
            protocol: protocol.to_owned(),
            port,
            raw: cfg.clone(),
        };
        self.kernel.set_inbound_owner(&n.id, &self.scope, &n.id);
        match prepared {
            Some(p) => match self.kernel.apply_inbound_with_users(&inbound, &p.users) {
                Err(e) if e.users_preload_failed => {
                    // 入站已起、名单没装上：作废镜像，面板收到 resync 回执会发全量。
                    tracing::warn!(node = %n.id, err = %e, "入站已就绪，随入站一起装的用户名单失败，等面板发全量");
                    p.failed = true;
                    Ok(())
                }
                other => other,
            },
            None => self.kernel.apply_inbound(&inbound),
        }
    }

    /// 装入站之前准备名单：内核里现有的 → 入站之前收到的全量 → 冷启动的落盘缓存 → 空。
    fn prepare_install_users(&self, n: &Node) -> Prepared {
        if !n.known.is_empty() {
            return Prepared {
                users: n.known.values().cloned().collect(),
                version: n.user_version.clone(),
                source: Source::Known,
                failed: false,
            };
        }
        if let Some((version, users)) = &n.staged {
            return Prepared {
                users: normalize_users(users.clone()),
                version: version.clone(),
                source: Source::Staged,
                failed: false,
            };
        }
        if n.offline_start
            && let Some(c) = &n.cache
        {
            match c.load_users() {
                Ok((version, users)) => {
                    return Prepared {
                        users: normalize_users(users),
                        version,
                        source: Source::Cache,
                        failed: false,
                    };
                }
                Err(e) => {
                    tracing::warn!(node = %n.id, err = %e, "落盘名单不可用，先带空名单起服务，等面板发全量");
                }
            }
        }
        Prepared {
            users: Vec::new(),
            version: String::new(),
            source: Source::None,
            failed: false,
        }
    }

    /// 内务节拍：坏版本到了重试点就再装一次。
    pub(crate) fn retry_failed_config(&mut self, id: &str, now: Instant) {
        let Some(mut n) = self.nodes.remove(id) else {
            return;
        };
        if let Some(f) = n.failed.as_ref().filter(|f| now >= f.next_retry) {
            let cfg = f.cfg.clone();
            tracing::info!(node = %id, 版本 = %f.sha, 第几次 = f.attempts + 1, "重试之前装不上的配置");
            self.try_install(&mut n, cfg);
            self.flush_users_ack(&mut n);
            self.nodes.insert(id.to_owned(), n);
            self.publish_applied();
            return;
        }
        self.nodes.insert(id.to_owned(), n);
    }

    /// 内务节拍：切换后稳定够久、内核确认入站就绪，就报 health_passed。
    pub(crate) fn report_health(&mut self, id: &str, now: Instant) {
        let Some(n) = self.nodes.get(id) else { return };
        let stable = n
            .applied_at
            .is_some_and(|t| now.saturating_duration_since(t) >= HEALTH_WINDOW);
        if !n.health_pending || !n.started || n.failed.is_some() || !stable {
            return;
        }
        if self.kernel.inbound_ready(id).is_err() {
            return;
        }
        let Some(mut n) = self.nodes.remove(id) else {
            return;
        };
        let sha = n.applied_sha.clone();
        if self.send_config_ack(&mut n, &sha, ConfigPhase::HealthPassed, "", "") {
            n.health_pending = false;
        }
        self.nodes.insert(id.to_owned(), n);
    }

    /// 报配置回执；同一条流上同一版本同一阶段只报一次。没连着返回 false、不记台账。
    pub(crate) fn send_config_ack(
        &self,
        n: &mut Node,
        sha: &str,
        phase: ConfigPhase,
        reason: &str,
        detail: &str,
    ) -> bool {
        let key = format!("{sha}/{}", phase.as_str_name());
        if n.acked.contains(&key) {
            return true;
        }
        let sent = self.send(session_request::Body::ConfigAck(ConfigAck {
            node_id: n.id.clone(),
            content_sha256: sha.to_owned(),
            phase: phase as i32,
            reason_code: reason.to_owned(),
            detail: detail.to_owned(),
        }));
        if sent {
            n.acked.insert(key);
        }
        sent
    }

    /// 发出节点操作中产生的名单回执；没连着就丢掉（重连的 Hello 会报真实版本）。
    pub(crate) fn flush_users_ack(&self, n: &mut Node) {
        if let Some(ack) = n.pending_users_ack.take() {
            self.send(session_request::Body::UsersAck(ack));
        }
    }
}

/// 入站装好之后把本地用户镜像对齐到「内核里已是这份名单」。
fn adopt_installed_users(n: &mut Node, p: Prepared) {
    if p.failed {
        crate::users::reset_user_mirror(n);
        if n.pending_users_ack.is_none() && !p.version.is_empty() {
            n.pending_users_ack = Some(UsersAck {
                node_id: n.id.clone(),
                version: p.version,
                ok: false,
                reason_code: USERS_REASON_APPLY_FAILED.into(),
            });
        }
        n.staged = None;
        return;
    }
    n.known = mirror_of(&p.users);
    n.user_version = p.version.clone();
    match p.source {
        Source::Staged => {
            n.staged = None;
            n.users_dirty = true;
            n.pending_users_ack = Some(UsersAck {
                node_id: n.id.clone(),
                version: p.version,
                ok: true,
                reason_code: String::new(),
            });
        }
        Source::Cache => n.users_dirty = false,
        Source::Known | Source::None => {}
    }
}

/// 回滚也失败：入站已不可用，内核用户表处于未知状态。
fn mark_inbound_lost(n: &mut Node) {
    n.started = false;
    crate::users::reset_user_mirror(n);
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn helpers() {
        let d = apply_retry_delay(1);
        assert!(d >= Duration::from_secs(54) && d <= Duration::from_secs(66));
        let d = apply_retry_delay(3);
        assert!(d >= Duration::from_secs(216) && d <= Duration::from_secs(264));
        let d = apply_retry_delay(9);
        assert!(d >= Duration::from_secs(270) && d <= Duration::from_secs(330));
        let s = "中".repeat(1000);
        let cut = report_detail(&s);
        assert!(cut.len() <= MAX_DETAIL_BYTES && cut.len() % 3 == 0);
        let doc: Doc = serde_json::from_str(r#"{"server_port":"443","a":1.0,"b":1.5}"#).unwrap();
        assert_eq!(int_from(&doc, "server_port"), Some(443));
        assert_eq!(int_from(&doc, "a"), Some(1));
        assert_eq!(int_from(&doc, "b"), None);
        let ip = |s: &str| {
            let doc: Doc = serde_json::from_value(serde_json::json!({ "listen_ip": s })).unwrap();
            listen_ip_from(&doc)
        };
        assert_eq!(ip("::").unwrap(), "");
        assert_eq!(ip(" 10.0.0.1 ").unwrap(), "10.0.0.1");
        assert_eq!(ip("::ffff:10.0.0.2").unwrap(), "10.0.0.2");
        assert!(ip("224.0.0.1").is_err());
        assert!(ip("x").is_err());
    }
}
