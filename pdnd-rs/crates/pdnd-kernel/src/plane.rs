//! 一个入站的统一出口：按分流规则选出站再拨号（Go 版 `kernel/runtime.go`、`kernel/outbound_group.go`、
//! `kernel/udp_route_guard.go` 与 `outbound/` 同口径）。
//!
//! 配置文档里的分流键：`outbounds`（每项 `tag`、`type`、`settings`）、`routes`（每项 `outbound`、`matcher`、`audit`）、
//! `final`、`rule_sets`（`{名字: 摘要}`）。三个键都不给 = 没配分流（直出）。内建出站 `direct` 与 `block` 总是在。
//! 任何一处写错整表拒绝（不认识的出站类型、规则指向不存在的出站、匹配器写错、规则集缺内容）。
//!
//! 已有的出站类型：`direct`、`block`、`socks` / `socks5`、`http`（可带 TLS，见 [`tlsout`]）、`shadowsocks`、`group`。
//! `hy3`（见 [`hy3out`]）、`fless`（见 [`flessout`]）。UDP 走 `direct`、`socks`（UDP ASSOCIATE）、`shadowsocks`、`hy3` 与 `fless`，
//! 见 [`udpout`]；`http` 没有 UDP。
//! `fraw` 出站同 Go 节点：配置照 Go 校验，合法也建不起来（节点没有 WebRTC 网络，见 [`frawout`]），整表拒绝。
//! 与 Go 版的差别（都按「整表拒绝」处理，不会静默直出）：
//! 入口链式组的别名账号带着成员编号进分流（`chain_code` 匹配器），别名的展开见 [`crate::chain`]。

use std::collections::{HashMap, HashSet};
use std::io;
use std::net::{IpAddr, SocketAddr};
use std::sync::{Arc, Mutex, RwLock};
use std::time::Duration;

use serde_json::{Map, Value};
use tokio::io::{AsyncReadExt, AsyncWriteExt};

use tokio::task::JoinHandle;

use crate::access::AccessSink;
use crate::audit::AuditSink;
use crate::limit::NodeBandwidth;
use crate::lock;
use crate::outbound::{Direct, Strategy};
use crate::route::{Engine, Meta, RawRule, RuleSet};
use crate::target::Target;

type Raw = Map<String, Value>;

mod anytlsc;
mod flessout;
mod frawout;
mod group;
mod hy3out;
mod lazy;
mod proxy;
mod ssout;
mod ssudp;
mod tlsout;
mod udp;
mod udpout;
mod upstream;
use group::{Group, Health, Probe};
use proxy::{Proxy, http_connect, proto_err, socks5_handshake};
pub(crate) use udp::{Admit, UdpGate};
pub(crate) use udpout::UdpUp;
pub(crate) use upstream::Upstream;

const DIRECT: &str = "direct";
const BLOCK: &str = "block";
const GROUP: &str = "group";
const HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(15);
const PROBE_TIMEOUT: Duration = Duration::from_secs(5);

/// 本机已有的规则集内容，按摘要（64 位小写 hex）存；同一摘要只编译一次。
static RULE_SETS: Mutex<Option<HashMap<String, Arc<RuleSet>>>> = Mutex::new(None);

fn is_digest(s: &str) -> bool {
    s.len() == 64 && s.bytes().all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'))
}

/// 登记一份规则集内容（面板按摘要下发的原字节）。摘要由调用方核对。
///
/// # Errors
/// 摘要不是 64 位小写 hex，或内容不是合法的规则集。
pub fn put_rule_set(digest: &str, content: &[u8]) -> Result<(), String> {
    if !is_digest(digest) {
        return Err(format!("规则集摘要 {digest:?} 不是 64 位小写 hex"));
    }
    let rs = Arc::new(RuleSet::compile(content)?);
    lock(&RULE_SETS)
        .get_or_insert_default()
        .insert(digest.to_owned(), rs);
    Ok(())
}

/// 只留 keep 认可的规则集（编排层在流断开或冷启动后清理不再引用的）。已编译进入站的不受影响。
pub fn retain_rule_sets(keep: &dyn Fn(&str) -> bool) {
    if let Some(m) = lock(&RULE_SETS).as_mut() {
        m.retain(|sha, _| keep(sha));
    }
}

fn blocked_err() -> io::Error {
    io::Error::new(io::ErrorKind::PermissionDenied, "目标被规则拒绝")
}

fn no_udp() -> io::Error {
    io::Error::new(io::ErrorKind::Unsupported, "该出站不支持 UDP")
}

fn text(m: &Raw, key: &str) -> String {
    m.get(key)
        .and_then(Value::as_str)
        .map(|s| s.trim().to_owned())
        .unwrap_or_default()
}

/// 读 `send_through`：IP 字面量（IPv4 映射地址按 IPv4），不收通配、组播。
fn send_through(m: &Raw) -> Result<Option<IpAddr>, String> {
    let s = match m.get("send_through") {
        None | Some(Value::Null) => return Ok(None),
        Some(Value::String(s)) => s.trim(),
        Some(_) => return Err("send_through 必须是字符串".into()),
    };
    if s.is_empty() {
        return Ok(None);
    }
    let ip: IpAddr = s
        .parse()
        .map_err(|_| format!("send_through 不是 IP 地址: {s:?}"))?;
    let ip = ip.to_canonical();
    if ip.is_unspecified() || ip.is_multicast() {
        return Err(format!("send_through 不能是通配或组播地址: {s:?}"));
    }
    Ok(Some(ip))
}

/// 一个普通出站。
enum Out {
    Direct(Direct),
    Block,
    Socks(Proxy),
    /// 第二项是 HTTPS 代理的 TLS（没开为 None）
    Http(Proxy, Option<tlsout::TlsOut>),
    Ss(ssout::SsOut),
    Hy3(Arc<hy3out::Hy3Out>),
    Fless(Arc<flessout::FlessOut>),
}

impl Out {
    fn new(kind: &str, settings: &Raw, tag: &str) -> Result<Self, String> {
        match kind.to_ascii_lowercase().as_str() {
            "direct" => Ok(Self::Direct(Direct {
                strategy: Strategy::parse(&text(settings, "domain_strategy"))?,
                source: send_through(settings)?,
            })),
            "block" => Ok(Self::Block),
            "socks" | "socks5" => Ok(Self::Socks(Proxy::parse(settings)?)),
            "http" => {
                let p = Proxy::parse(settings)?;
                let tls = tlsout::TlsOut::parse(settings, &p.server)?;
                Ok(Self::Http(p, tls))
            }
            "shadowsocks" | "ss" => Ok(Self::Ss(ssout::SsOut::parse(settings)?)),
            k @ ("hy3" | "fless" | "fraw") => {
                // Go `upstreamDialer`：send_through 由运行时拿走、换成绑了源 IP 的直连当上游拨号器，
                // 这几类出站自己的严格解析看不到这个键
                let via = Direct {
                    strategy: Strategy::default(),
                    source: send_through(settings)?,
                };
                let mut m = settings.clone();
                m.remove("send_through");
                match k {
                    "hy3" => Ok(Self::Hy3(hy3out::Hy3Out::parse(&m, via)?)),
                    "fless" => Ok(Self::Fless(flessout::FlessOut::parse(&m, via)?)),
                    _ => Err(frawout::reject(&m)),
                }
            }
            "" => Err(format!("出站 {tag:?} 没有指定类型")),
            other => Err(format!(
                "不支持的出站类型 {other:?}（已支持：block、direct、fless、group、http、hy3、shadowsocks、socks、socks5）"
            )),
        }
    }

    async fn dial_tcp(&self, dest: &Target) -> io::Result<Upstream> {
        let (p, socks) = match self {
            Self::Direct(d) => return d.dial(dest, true).await.map(Upstream::Tcp),
            Self::Ss(o) => return o.dial(dest).await,
            Self::Hy3(h) => return h.dial_tcp(dest).await,
            Self::Fless(f) => return f.dial_tcp(dest).await,
            Self::Block => return Err(blocked_err()),
            Self::Http(p, Some(tls)) => return https_dial(p, tls, dest).await,
            Self::Socks(p) => (p, true),
            Self::Http(p, None) => (p, false),
        };
        let what = if socks { "socks5" } else { "http" };
        let mut s = p.connect(what).await?;
        // 握手没有自己的超时：上游半死不活时会卡到系统 TCP 超时（分钟级）
        let hs = async {
            if socks {
                socks5_handshake(&mut s, p, 1, dest)
                    .await
                    .map(drop)
                    .map_err(|e| io::Error::new(e.kind(), format!("socks5 握手: {e}")))
            } else {
                http_connect(&mut s, p, dest).await
            }
        };
        match tokio::time::timeout(HANDSHAKE_TIMEOUT, hs).await {
            Ok(Ok(())) => Ok(Upstream::Tcp(s)),
            Ok(Err(e)) => Err(e),
            Err(_) => Err(io::Error::new(
                io::ErrorKind::TimedOut,
                format!("{what} 握手超时"),
            )),
        }
    }

    /// UDP 会话能不能走这个出站（HTTP 代理协议本身没有 UDP）。
    fn udp(&self) -> io::Result<()> {
        match self {
            Self::Direct(_) | Self::Socks(_) | Self::Ss(_) | Self::Hy3(_) | Self::Fless(_) => {
                Ok(())
            }
            Self::Block => Err(blocked_err()),
            Self::Http(..) => Err(no_udp()),
        }
    }
}

/// HTTPS 代理：连上游、TLS 握手、在 TLS 里发 CONNECT；整段握手同一个超时。
async fn https_dial(p: &Proxy, tls: &tlsout::TlsOut, dest: &Target) -> io::Result<Upstream> {
    let s = p.connect("http").await?;
    let hs = async {
        let mut s = tls.connect(s).await?;
        http_connect(&mut s, p, dest).await?;
        Ok(Upstream::Tls(Box::new(s)))
    };
    tokio::time::timeout(HANDSHAKE_TIMEOUT, hs)
        .await
        .unwrap_or_else(|_| Err(io::Error::new(io::ErrorKind::TimedOut, "http 握手超时")))
}

fn truthy(v: &Value) -> bool {
    match v {
        Value::Bool(b) => *b,
        Value::Number(n) => n.as_f64().is_some_and(|f| f != 0.0),
        Value::String(s) => matches!(s.trim().to_ascii_lowercase().as_str(), "true" | "1"),
        _ => false,
    }
}
/// 发起连接的账号：用户号与入口链式成员编号（普通账号为 0）。
#[derive(Debug, Clone, Copy)]
pub(crate) struct Who {
    pub(crate) id: i64,
    pub(crate) chain: i64,
}

impl From<i64> for Who {
    fn from(id: i64) -> Self {
        Self { id, chain: 0 }
    }
}

/// 编译好的一代分流：规则表、出站表、出站组。
struct Core {
    engine: Engine,
    outs: HashMap<String, Out>,
    groups: HashMap<String, Group>,
    /// 配置里组的顺序。
    group_order: Vec<String>,
}

impl Core {
    async fn dial_tcp(&self, tag: &str, user: i64, dest: &Target) -> io::Result<Upstream> {
        let Some(g) = self.groups.get(tag) else {
            return self.outs[tag].dial_tcp(dest).await;
        };
        let mut last = None;
        for (member, health) in g.order(user) {
            // 拨号失败立刻换下一个成员：这时还没发过数据，重试安全
            match self.outs[member].dial_tcp(dest).await {
                Ok(s) => {
                    health.report(true);
                    return Ok(s);
                }
                Err(e) => {
                    health.report(false);
                    last = Some(e);
                }
            }
        }
        Err(last.unwrap_or_else(|| io::Error::other("出站组没有成员")))
    }

    /// UDP 会话走 `tag` 时要依次尝试的成员；组按健康顺序，不承载 UDP 的成员跳过，不算故障。
    fn udp(self: &Arc<Self>, tag: &str, user: i64) -> io::Result<udpout::Choice> {
        let members = match self.groups.get(tag) {
            None => {
                self.outs[tag].udp()?;
                vec![(tag.to_owned(), None)]
            }
            Some(g) => {
                let mut last = no_udp();
                let mut v = Vec::new();
                for (member, health) in g.order(user) {
                    match self.outs[member].udp() {
                        Ok(()) => v.push((member.clone(), Some(health.clone()))),
                        Err(e) => last = e,
                    }
                }
                if v.is_empty() {
                    return Err(last);
                }
                v
            }
        };
        Ok(udpout::Choice {
            core: self.clone(),
            members,
        })
    }

    async fn probe_once(&self, member: &str, p: &Probe) -> bool {
        let run = async {
            let mut s = self.outs[member].dial_tcp(&p.dest).await.ok()?;
            let req = format!(
                "GET {} HTTP/1.1\r\nHost: {}\r\nUser-Agent: pdnd-probe\r\nConnection: close\r\n\r\n",
                p.path, p.host
            );
            s.write_all(req.as_bytes()).await.ok()?;
            let mut head = [0u8; 12];
            s.read_exact(&mut head).await.ok()?;
            // 收到 204 才算好
            Some(head.starts_with(b"HTTP/1.") && &head[8..12] == b" 204")
        };
        matches!(
            tokio::time::timeout(PROBE_TIMEOUT, run).await,
            Ok(Some(true))
        )
    }
}

/// 一代分流连同它的主动检查任务；丢弃时停掉检查。
struct Runtime {
    /// 入站协议名（`protocol` 匹配器看它）。
    protocol: String,
    core: Arc<Core>,
    probes: Vec<JoinHandle<()>>,
    /// 审计命中计到哪个入站；None 不计（测试与没挂内核的出口）。
    audit: Option<AuditSink>,
    /// 访问留证记到哪个入站；None 不记（没开留证、测试与没挂内核的出口）。
    access: Option<AccessSink>,
}

impl Drop for Runtime {
    fn drop(&mut self) {
        for p in &self.probes {
            p.abort();
        }
    }
}

fn array<'a>(raw: &'a Raw, key: &str) -> Result<&'a [Value], String> {
    match raw.get(key) {
        None => Ok(&[]),
        Some(Value::Array(a)) => Ok(a),
        Some(_) => Err(format!("{key} 必须是数组")),
    }
}

fn rule_sets(raw: &Raw) -> Result<HashMap<String, Arc<RuleSet>>, String> {
    let m = match raw.get("rule_sets") {
        None => return Ok(HashMap::new()),
        Some(Value::Object(m)) => m,
        Some(_) => return Err("rule_sets 必须是对象".into()),
    };
    let store = lock(&RULE_SETS);
    let mut out = HashMap::with_capacity(m.len());
    for (name, v) in m {
        let sha = v
            .as_str()
            .filter(|s| is_digest(s) && !name.trim().is_empty());
        let Some(sha) = sha else {
            return Err(format!(
                "rule_sets 的 {name:?} 必须是规则集摘要（64 位小写 hex）"
            ));
        };
        let rs = store
            .as_ref()
            .and_then(|s| s.get(sha))
            .ok_or_else(|| format!("规则集 {name:?}（{}）的内容还没有下发", &sha[..12]))?;
        out.insert(name.clone(), rs.clone());
    }
    Ok(out)
}

impl Runtime {
    /// 严格编译配置文档里的分流；`rt` 用来挂出站组的主动检查。
    fn build(
        protocol: &str,
        raw: &Raw,
        rt: Option<&tokio::runtime::Handle>,
    ) -> Result<Self, String> {
        let mut outs: HashMap<String, Out> = HashMap::new();
        outs.insert(DIRECT.to_owned(), Out::Direct(Direct::default()));
        outs.insert(BLOCK.to_owned(), Out::Block);
        let empty = Raw::new();
        let mut group_items = Vec::new();
        for (i, item) in array(raw, "outbounds")?.iter().enumerate() {
            let m = item
                .as_object()
                .ok_or_else(|| format!("outbounds[{i}] 必须是对象"))?;
            let (tag, kind) = (text(m, "tag"), text(m, "type"));
            if tag.is_empty() || kind.is_empty() {
                return Err(format!("outbounds[{i}] 缺少 tag/type"));
            }
            let settings = match m.get("settings") {
                None => &empty,
                Some(Value::Object(s)) => s,
                Some(_) => return Err(format!("outbounds[{i}].settings 必须是对象")),
            };
            if outs.contains_key(&tag) {
                return Err(format!("出站标签 {tag:?} 重复或覆盖内建出站"));
            }
            if kind.eq_ignore_ascii_case(GROUP) {
                // 组要等全部普通出站建好后再解析成员
                group_items.push((tag, settings));
                continue;
            }
            let out =
                Out::new(&kind, settings, &tag).map_err(|e| format!("创建出站 {tag:?}: {e}"))?;
            outs.insert(tag, out);
        }
        let mut health: HashMap<String, Arc<Health>> = HashMap::new();
        let mut groups = HashMap::new();
        let mut group_order = Vec::new();
        for (tag, settings) in group_items {
            if groups.contains_key(&tag) {
                return Err(format!("出站标签 {tag:?} 重复"));
            }
            let g = Group::parse(
                &tag,
                settings,
                |m| outs.contains_key(m),
                |m| health.entry(m.to_owned()).or_default().clone(),
            )?;
            group_order.push(tag.clone());
            groups.insert(tag, g);
        }

        let mut rules = Vec::new();
        for (i, item) in array(raw, "routes")?.iter().enumerate() {
            let m = item
                .as_object()
                .ok_or_else(|| format!("routes[{i}] 必须是对象"))?;
            let outbound = m
                .get("outbound")
                .and_then(Value::as_str)
                .map_or("", str::trim);
            if outbound.is_empty() {
                return Err(format!("routes[{i}] 缺少 outbound"));
            }
            let matcher = match m.get("matcher") {
                None => None,
                Some(Value::Object(o)) => Some(o),
                Some(_) => return Err(format!("routes[{i}].matcher 必须是对象")),
            };
            let audit = match m.get("audit") {
                None => 0,
                Some(v) => match v.as_i64().or_else(|| v.as_str()?.trim().parse().ok()) {
                    Some(n) if n > 0 => n,
                    _ => return Err(format!("routes[{i}].audit 必须是正整数")),
                },
            };
            rules.push(RawRule {
                matcher,
                outbound,
                audit,
            });
        }
        let final_tag = match raw.get("final") {
            None => DIRECT.to_owned(),
            Some(Value::String(s)) if s.trim().is_empty() => DIRECT.to_owned(),
            Some(Value::String(s)) => s.trim().to_owned(),
            Some(_) => return Err("final 必须是字符串".into()),
        };
        let tags: HashSet<String> = outs.keys().chain(groups.keys()).cloned().collect();
        let engine = Engine::compile(&rules, &tags, &final_tag, &rule_sets(raw)?)
            .map_err(|e| format!("严格编译路由: {e}"))?;
        let core = Arc::new(Core {
            engine,
            outs,
            groups,
            group_order,
        });
        let probes = rt.map_or_else(Vec::new, |rt| start_probes(&core, rt));
        Ok(Self {
            protocol: protocol.to_owned(),
            core,
            probes,
            audit: None,
            access: None,
        })
    }

    /// 建上游处调（Go `countAudit`）：账号已知、首条命中规则带审计编号时计一次，不论之后拨号成败。
    fn count_audit(&self, user: i64, m: &Meta) {
        if let Some(a) = &self.audit
            && user > 0
        {
            let id = self.core.engine.audit_of(m);
            if id > 0 {
                a.add(user, id);
            }
        }
    }

    /// 拿到上游拨号结果后调（Go `recordAccess`）：failed 为没拨通或被拦。
    fn record_access(&self, user: i64, m: &Meta, failed: bool) {
        if let Some(a) = &self.access {
            a.record(user, m, failed);
        }
    }
}

/// 给被组引用的每个成员起一个主动检查循环（同一成员在多个组里取最短间隔）。
fn start_probes(core: &Arc<Core>, rt: &tokio::runtime::Handle) -> Vec<JoinHandle<()>> {
    let mut plans: HashMap<&str, (&str, Duration, &Arc<Health>)> = HashMap::new();
    for tag in &core.group_order {
        let g = &core.groups[tag];
        for (member, health) in &g.members {
            let p = plans
                .entry(member.as_str())
                .or_insert((tag.as_str(), g.interval, health));
            p.1 = p.1.min(g.interval);
        }
    }
    plans
        .into_iter()
        .map(|(member, (group, interval, health))| {
            let (core, member, group, health) = (
                core.clone(),
                member.to_owned(),
                group.to_owned(),
                health.clone(),
            );
            rt.spawn(async move {
                let mut tick = tokio::time::interval(interval);
                loop {
                    tick.tick().await;
                    let ok = core.probe_once(&member, &core.groups[&group].probe).await;
                    health.report(ok);
                }
            })
        })
        .collect()
}

/// 分流键：只有它们变了时入站不用重建。
const ROUTING_KEYS: [&str; 5] = ["outbounds", "routes", "final", "chain", "rule_sets"];

/// 两份配置文档只差在分流键上：这时原地换分流就够，入站与在用的连接都不动。
pub(crate) fn only_routing_differs(old: &Raw, new: &Raw) -> bool {
    let strip = |raw: &Raw| {
        let mut m = raw.clone();
        for k in ROUTING_KEYS {
            m.remove(k);
        }
        m
    };
    old != new && strip(old) == strip(new)
}

/// 编译通过、还没挂上的一代分流。
pub(crate) struct Routing(Arc<Runtime>);

impl Routing {
    /// 严格编译配置文档里的分流；出站组的主动检查挂在 `rt` 上，审计命中计到 `audit`，访问留证记到 `access`。
    pub(crate) fn build(
        protocol: &str,
        raw: &Raw,
        rt: &tokio::runtime::Handle,
        audit: AuditSink,
        access: Option<AccessSink>,
    ) -> Result<Self, String> {
        let mut r = Runtime::build(protocol, raw, Some(rt))?;
        r.audit = Some(audit);
        r.access = access;
        Ok(Self(Arc::new(r)))
    }
}

/// 一个入站的出口。分流热换时原地换一代，在用的连接不受影响。
pub(crate) struct Plane {
    current: RwLock<Arc<Runtime>>,
    /// 入站总带宽桶（D9，`bandwidth_limit_mbps`）；None = 不限。
    bandwidth: RwLock<Option<Arc<NodeBandwidth>>>,
}

impl Default for Plane {
    /// 没配分流：全部直出。
    fn default() -> Self {
        let rt = Runtime::build("", &Raw::new(), None).expect("空配置编译不会失败");
        Self {
            current: RwLock::new(Arc::new(rt)),
            bandwidth: RwLock::new(None),
        }
    }
}

impl Plane {
    /// 换上一代分流；之后新建的连接与会话按它选路。整代重建时也先调它，新一代的用户记录从这里取出口——
    /// 绑定失败而旧入站还在时，节点会装回上一版配置把分流换回去。
    pub(crate) fn set(&self, next: Routing) {
        *self.current.write().unwrap_or_else(|e| e.into_inner()) = next.0;
    }

    /// 当前生效分流里全部出站组成员的健康，按组、成员在配置里的顺序（Go `Runtime.groupHealth`）。
    pub(crate) fn group_health(&self) -> Vec<pdnd_node::GroupMemberHealth> {
        let core = self.current().core.clone();
        core.group_order
            .iter()
            .flat_map(|tag| {
                core.groups[tag]
                    .members
                    .iter()
                    .map(|(m, h)| pdnd_node::GroupMemberHealth {
                        group: tag.clone(),
                        member: m.clone(),
                        up: !h.is_down(),
                    })
            })
            .collect()
    }

    /// 按配置文档的总带宽上限（Mbps，0 = 不限）换桶；值没变时留着原桶，在用的连接与新连接共用一份。
    /// 在用的连接拿着旧桶照用（同 Go：重建入站时新连接用新桶）。
    pub(crate) fn set_bandwidth(&self, mbps: u32) {
        let mut b = self.bandwidth.write().unwrap_or_else(|e| e.into_inner());
        if b.as_ref().map_or(0, |n| n.mbps()) != mbps {
            *b = NodeBandwidth::new(mbps).map(Arc::new);
        }
    }

    /// 入站总带宽桶；不限时为 None。
    pub(crate) fn bandwidth(&self) -> Option<Arc<NodeBandwidth>> {
        self.bandwidth
            .read()
            .unwrap_or_else(|e| e.into_inner())
            .clone()
    }

    fn current(&self) -> Arc<Runtime> {
        self.current
            .read()
            .unwrap_or_else(|e| e.into_inner())
            .clone()
    }

    /// 按分流规则选出站并连到 `dest`。
    pub(crate) async fn dial_tcp(
        &self,
        who: impl Into<Who>,
        peer: SocketAddr,
        dest: &Target,
    ) -> io::Result<Upstream> {
        let Who { id: user, chain } = who.into();
        let rt = self.current();
        let m = meta(&rt.protocol, peer, "tcp", dest, chain);
        // 规则用得上嗅探信息时先嗅探再拨号
        if rt.core.engine.needs_sniff(&m) {
            return Ok(lazy::dial(rt, user, m, dest.clone()));
        }
        let tag = rt.core.engine.select(&m).to_owned();
        rt.count_audit(user, &m);
        let up = rt.core.dial_tcp(&tag, user, dest).await;
        rt.record_access(user, &m, up.is_err());
        // 同 Go：拨上游失败（含路由拒绝）归 upstream
        up.map_err(|e| crate::connerr::mark(crate::connerr::Category::Upstream, e))
    }

    /// 一个 UDP 会话的路由闸门，见 [`UdpGate`]。
    pub(crate) fn udp_gate(self: &Arc<Self>, who: impl Into<Who>, peer: SocketAddr) -> UdpGate {
        UdpGate::new(self.clone(), who.into(), peer)
    }
}

fn meta(
    protocol: &str,
    peer: SocketAddr,
    network: &'static str,
    dest: &Target,
    chain: i64,
) -> Meta {
    let (domain, ip, port) = match dest {
        Target::Ip(a) => (String::new(), Some(a.ip().to_canonical()), a.port()),
        Target::Domain(h, p) => (h.clone(), None, *p),
    };
    Meta {
        domain,
        ip,
        port,
        source_ip: Some(peer.ip().to_canonical()),
        source_port: peer.port(),
        network,
        protocol: protocol.to_owned(),
        app_protocol: "",
        chain_code: chain,
    }
}

#[cfg(test)]
#[path = "plane_tests.rs"]
mod tests;
