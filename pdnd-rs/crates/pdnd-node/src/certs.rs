//! 入站证书自动申请的编排（Go 版 `node/certs.go` 与 `core/cert.go` 的共用类型）。
//!
//! 编排层（这里）、数据面与证书管理（pdnd-kernel 的 `acme`）都只认这里的类型。
//! 配置文档 cert_mode=acme 的节点：装入站之前先看证书到没到，没到报 cert_pending、不碰内核（旧配置继续服务）；
//! 证书一到（管理器的更新通知）立刻重装因它 cert_pending 的节点；心跳报 `NodeRuntime.cert` 与 cert_expired。

use std::collections::{BTreeMap, HashSet};
use std::sync::Arc;
use std::time::SystemTime;

use pdnd_panel::nodev1::{self, NodeConfig};
use serde_json::{Map, Value};

use crate::config::ApplyErr;
use crate::server::{Node, Server};

/// 证书还没申请到：入站没装（旧配置在的话继续服务）。
pub const REASON_CERT_PENDING: &str = "cert_pending";
/// 入站在服务，但证书已过期（续期一直失败）。
pub const REASON_CERT_EXPIRED: &str = "cert_expired";

/// 证书还没申请到时的报错前缀（内核兜底报错与编排层预检同一句，据此认 cert_pending）。
pub const CERT_PENDING_PREFIX: &str = "等待自动申请的证书（";

type Doc = Map<String, Value>;

/// DNS-01 设置：托管商名与凭据（只在内存，不落盘、不进日志与上报）。
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct DnsChallenge {
    pub provider: String,
    pub env: BTreeMap<String, String>,
}

/// 想要的一张证书；`dns` 为 None 走 HTTP-01。
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct CertWant {
    pub identifier: String,
    pub dns: Option<DnsChallenge>,
}

/// 一张证书的当前状况（上报面板用，同 Go `core.CertStatus`）。
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct CertStatus {
    pub identifier: String,
    pub not_after: Option<SystemTime>,
    pub error_code: String,
    pub error_detail: String,
    pub next_attempt: Option<SystemTime>,
}

/// 编排层要的证书管理（pdnd-kernel `acme::Manager` 实现）。没有时 acme 节点一律 cert_pending。
/// 更新通知（换上了新证书的标识符）经 `Options::cert_updates` 交进来。
pub trait CertManager: Send + Sync {
    /// 这个标识符现在有没有可用的证书。
    fn has_certificate(&self, identifier: &str) -> bool;
    /// 整体替换想要的证书集合，不阻塞。
    fn want(&self, wants: Vec<CertWant>);
    fn status(&self, identifier: &str) -> CertStatus;
    /// 删掉账户与全部证书（Tombstone）。
    fn purge(&self) -> Result<(), String>;
}

/// 拼 cert_pending 报错：`等待自动申请的证书（id）[：detail]`。
pub fn pending_error(id: &str, detail: &str) -> String {
    let mut s = format!("{CERT_PENDING_PREFIX}{id}）");
    if !detail.is_empty() {
        s.push('：');
        s.push_str(detail);
    }
    s
}

/// 报错是否“证书还没到”。
pub fn is_cert_pending(err: &str) -> bool {
    err.starts_with(CERT_PENDING_PREFIX)
}

/// 标识符规整（同 Go `core.NormalizeCertIdentifier`）：去空白与方括号；IP 规范化；域名小写去尾点。
pub fn normalize_identifier(id: &str) -> String {
    let id = id.trim();
    let id = id.strip_prefix('[').unwrap_or(id);
    let id = id.strip_suffix(']').unwrap_or(id);
    if let Ok(ip) = id.parse::<std::net::IpAddr>() {
        return match ip {
            std::net::IpAddr::V6(v6) => v6
                .to_ipv4_mapped()
                .map_or_else(|| v6.to_string(), |v4| v4.to_string()),
            v4 => v4.to_string(),
        };
    }
    let lower = id.to_ascii_lowercase();
    lower.strip_suffix('.').map_or(lower.clone(), str::to_owned)
}

/// 入站配置的 cert_mode 是否 acme（大小写不敏感，同 Go `core.InboundCertMode`）。
pub fn is_acme(raw: &Doc) -> bool {
    raw.get("cert_mode")
        .and_then(Value::as_str)
        .is_some_and(|m| m.trim().eq_ignore_ascii_case("acme"))
}

/// 入站配置要的证书（同 Go `core.InboundCertWant`）：`cert_identifier`，
/// `cert_challenge=dns` 时带 `dns_provider`（小写）与 `dns_env`（只取字符串值）。
pub fn inbound_cert_want(raw: &Doc) -> CertWant {
    let s = |k: &str| raw.get(k).and_then(Value::as_str).unwrap_or_default();
    let mut want = CertWant {
        identifier: normalize_identifier(s("cert_identifier")),
        dns: None,
    };
    if !s("cert_challenge").trim().eq_ignore_ascii_case("dns") {
        return want;
    }
    let mut dns = DnsChallenge {
        provider: s("dns_provider").trim().to_ascii_lowercase(),
        env: BTreeMap::new(),
    };
    if let Some(env) = raw.get("dns_env").and_then(Value::as_object) {
        for (k, v) in env {
            if let Some(t) = v.as_str() {
                dns.env.insert(k.clone(), t.to_owned());
            }
        }
    }
    want.dns = Some(dns);
    want
}

/// 配置文档要的自动申请证书：cert_mode 是 acme 且标识符非空时返回规整后的需求，否则 None。
pub(crate) fn acme_want(cfg: &Doc) -> Option<CertWant> {
    if !is_acme(cfg) {
        return None;
    }
    Some(inbound_cert_want(cfg)).filter(|w| !w.identifier.is_empty())
}

pub(crate) fn acme_identifier(cfg: &Doc) -> String {
    acme_want(cfg).map(|w| w.identifier).unwrap_or_default()
}

/// 从 NodeConfig 的原始 JSON 取 acme 需求（解码失败当没有）。
fn config_acme_want(nc: &NodeConfig) -> Option<CertWant> {
    match serde_json::from_slice::<Value>(&nc.config_json) {
        Ok(Value::Object(m)) => acme_want(&m),
        _ => None,
    }
}

pub(crate) fn config_acme_identifier(nc: &NodeConfig) -> String {
    config_acme_want(nc)
        .map(|w| w.identifier)
        .unwrap_or_default()
}

/// file 模式配置里 cert_path 指向的 PEM，取第一张证书的到期时间（读不到、不是证书都当没有）。
pub(crate) fn file_cert_not_after(cfg: &Doc) -> Option<SystemTime> {
    if is_acme(cfg) {
        return None;
    }
    let path = cfg.get("cert_path").and_then(Value::as_str)?.trim();
    if path.is_empty() {
        return None;
    }
    let body = std::fs::read(path).ok()?;
    for pem in x509_parser::pem::Pem::iter_from_buffer(&body) {
        let pem = pem.ok()?;
        if pem.label != "CERTIFICATE" {
            continue;
        }
        let cert = pem.parse_x509().ok()?;
        let secs = u64::try_from(cert.validity().not_after.timestamp()).ok()?;
        return Some(SystemTime::UNIX_EPOCH + std::time::Duration::from_secs(secs));
    }
    None
}

fn unix(t: Option<SystemTime>) -> i64 {
    t.and_then(|t| t.duration_since(SystemTime::UNIX_EPOCH).ok())
        .map_or(0, |d| d.as_secs() as i64)
}

/// 证书管理报的状态转成心跳字段：没有的时间报 0；标识符以配置文档里的为准。
fn status_proto(id: &str, st: CertStatus) -> nodev1::CertStatus {
    nodev1::CertStatus {
        identifier: id.to_owned(),
        error_code: st.error_code,
        error_detail: st.error_detail,
        not_after_unix: unix(st.not_after),
        next_attempt_unix: unix(st.next_attempt),
    }
}

impl Server {
    /// 装入站之前：acme 节点的证书还没到时返回 cert_pending（不碰内核）；detail 取证书管理最近一次失败。
    pub(crate) fn cert_precheck(&self, cfg: &Doc) -> Result<(), ApplyErr> {
        let id = acme_identifier(cfg);
        if id.is_empty() {
            return Ok(());
        }
        let Some(certs) = &self.certs else {
            return Err(ApplyErr::cert_pending(pending_error(&id, "")));
        };
        if certs.has_certificate(&id) {
            return Ok(());
        }
        let st = certs.status(&id);
        let detail = match (st.error_code.is_empty(), st.error_detail.is_empty()) {
            (false, false) => format!("{}: {}", st.error_code, st.error_detail),
            (false, true) => st.error_code,
            _ => st.error_detail,
        };
        Err(ApplyErr::cert_pending(pending_error(&id, &detail)))
    }

    /// 记下这批配置里全部 acme 证书需求（不论这次能不能装上），再交给证书管理。
    pub(crate) fn want_certs(&mut self, configs: &[NodeConfig]) {
        if self.certs.is_none() {
            return;
        }
        self.cert_wanted = configs.iter().filter_map(config_acme_want).collect();
        self.sync_cert_want();
    }

    /// 把「最近一份配置要的 ∪ 在服务的旧配置在用的」证书需求整体交给证书管理：新配置换了证书名字、
    /// 新证书还没到时旧配置继续服务，它的证书得照常续期、不进闲置回收。同一标识符新配置的在前。
    pub(crate) fn sync_cert_want(&self) {
        let Some(certs) = &self.certs else { return };
        let mut seen = HashSet::new();
        let serving = self
            .order
            .iter()
            .filter_map(|id| self.nodes.get(id))
            .filter(|n| n.started)
            .filter_map(|n| n.active.as_ref().and_then(acme_want));
        let wants = self
            .cert_wanted
            .iter()
            .cloned()
            .chain(serving)
            .filter(|w| seen.insert(w.identifier.clone()))
            .collect();
        certs.want(wants);
    }

    /// 证书管理换上了 id 的新证书：因它 cert_pending 的节点立刻重装（不等台账退避）。
    pub(crate) fn on_cert_ready(&mut self, id: &str) {
        for nid in self.order.clone() {
            let Some(mut n) = self.nodes.remove(&nid) else {
                continue;
            };
            let pending = n
                .last_apply_err
                .as_ref()
                .is_some_and(|e| e.runtime_reason.as_deref() == Some(REASON_CERT_PENDING));
            let cfg = n
                .failed
                .as_ref()
                .filter(|f| pending && config_acme_identifier(&f.cfg) == id)
                .map(|f| f.cfg.clone());
            if let Some(cfg) = cfg {
                tracing::info!(node = %nid, 证书 = %id, "证书已到，重装等证书的入站");
                self.try_install(&mut n, cfg);
                self.flush_users_ack(&mut n);
            }
            self.nodes.insert(nid, n);
        }
        self.publish_applied();
    }

    /// 心跳里这个节点的 `NodeRuntime.cert`。
    pub(crate) fn cert_status(&self, n: &Node) -> Option<nodev1::CertStatus> {
        let certs = self.certs.as_deref();
        let report = |id: String| {
            Some(certs.map_or_else(
                || nodev1::CertStatus {
                    identifier: id.clone(),
                    ..Default::default()
                },
                |c| status_proto(&id, c.status(&id)),
            ))
        };
        let pending = n
            .last_apply_err
            .as_ref()
            .is_some_and(|e| e.runtime_reason.as_deref() == Some(REASON_CERT_PENDING));
        if let Some(f) = n.failed.as_ref().filter(|_| pending) {
            let id = config_acme_identifier(&f.cfg);
            return if id.is_empty() { None } else { report(id) };
        }
        let active = n.active.as_ref().filter(|_| n.started)?;
        let id = acme_identifier(active);
        if !id.is_empty() {
            return report(id);
        }
        n.file_cert_not_after.map(|t| nodev1::CertStatus {
            not_after_unix: unix(Some(t)),
            ..Default::default()
        })
    }

    /// 节点在服务的证书是否已过期。
    pub(crate) fn cert_expired(&self, n: &Node, now: SystemTime) -> bool {
        let Some(active) = n.active.as_ref().filter(|_| n.started) else {
            return false;
        };
        let id = acme_identifier(active);
        let not_after = if id.is_empty() {
            n.file_cert_not_after
        } else {
            self.certs.as_ref().and_then(|c| c.status(&id).not_after)
        };
        not_after.is_some_and(|t| now >= t)
    }

    /// Tombstone：删掉自动申请的证书与 ACME 账户。
    pub(crate) fn purge_certs(&mut self) {
        self.cert_wanted.clear();
        if let Some(c) = &self.certs
            && let Err(e) = c.purge()
        {
            tracing::warn!(err = %e, "清空自动申请证书失败");
        }
    }
}

/// 给编排层的证书管理句柄。
pub type SharedCertManager = Arc<dyn CertManager>;
