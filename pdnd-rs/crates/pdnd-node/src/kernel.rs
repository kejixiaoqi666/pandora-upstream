//! 编排层看到的内核（Go 版 `core.Core` 里第一阶段用到的那部分）。发布物里背后是各协议入站，测试里换成假的。

use std::collections::{BTreeMap, BTreeSet};
use std::fmt;

/// 一个用户（面板名单里的一条）。
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct User {
    /// 用户号（订阅的 node_uid）。
    pub id: i64,
    /// 凭据（vless 的 uuid、ss2022 的用户密钥等）。
    pub uuid: String,
    pub speed_limit_kbps: u32,
    pub device_limit: u32,
    /// 连接数上限，0 = 不限。
    pub conn_limit: u32,
    /// 入口链式成员编号：内核按入站的 `chain` 段展开的别名账号才非 0（编排层给的都是 0），分流的 `chain_code` 匹配器看它。
    pub chain_code: i64,
}

/// 内核取出的一个用户的流量增量（取出即清零）。
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct UserTraffic {
    pub id: i64,
    pub upload: i64,
    pub download: i64,
}

/// 出站组一个成员的健康（Go `core.GroupMemberHealth`）。同一成员被多个组引用时健康共用一份，各组各出一行。
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct GroupMemberHealth {
    pub group: String,
    pub member: String,
    pub up: bool,
}

/// 一个账号命中一条审计规则的次数（批 1e，取出即清零）。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct AuditHit {
    pub uid: i64,
    /// 面板登记的审计编号（配置文档 `routes[].audit`）。
    pub audit_id: i64,
    pub hits: u64,
}

/// 要装的入站。
#[derive(Debug, Clone)]
pub struct InboundConfig {
    /// 内核里的入站标识，就用节点 id。
    pub tag: String,
    /// 监听地址；空串是全部地址。
    pub listen: String,
    pub protocol: String,
    pub port: u16,
    /// 面板下发的整份配置文档。
    pub raw: serde_json::Map<String, serde_json::Value>,
}

/// 内核报的错。
#[derive(Debug, Clone, Default)]
pub struct KernelError {
    pub message: String,
    /// 机器可读原因（如 `port_in_use:443/tcp:<节点 id 或 other>`），心跳与回执用。
    pub runtime_reason: Option<String>,
    /// 换配置失败、旧入站原样保留（不用回滚装回）。
    pub previous_preserved: bool,
    /// 入站已起来、随入站一起装的名单没装上（内核用户表是空的）。
    pub users_preload_failed: bool,
}

impl KernelError {
    pub fn msg(message: impl Into<String>) -> Self {
        Self {
            message: message.into(),
            ..Self::default()
        }
    }
}

impl fmt::Display for KernelError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.message)
    }
}

impl std::error::Error for KernelError {}

pub type KResult<T = ()> = Result<T, KernelError>;

/// 防御层一个窗口的聚合（Go `core.DefenseWindow`）：取出即开始下一个窗口。时间都是 Unix 毫秒。
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct DefenseWindow {
    pub start_ms: i64,
    pub end_ms: i64,
    /// 按计数从大到小（再按来源、场景、入站、细分原因）排好。
    pub buckets: Vec<DefenseBucket>,
    /// 窗口满了被丢弃的桶数。
    pub dropped: u64,
    pub stats: DefenseStats,
}

/// 一个 (来源, 场景, 入站, 细分原因) 桶（Go `core.DefenseBucket`）。
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct DefenseBucket {
    /// 来源键：IPv4 地址、IPv6 /64 网络地址；基础设施来源是所在网段的网络地址。
    pub source: String,
    pub scenario: u8,
    pub count: u32,
    pub first_ms: i64,
    pub last_ms: i64,
    pub inbound: String,
    pub level: u8,
    pub authenticated: bool,
    pub observe_only: bool,
    pub port_pairs: u32,
    pub port_same: u32,
    pub port_seq: u32,
    pub detail: u8,
    pub distinct_credentials: u8,
    pub infrastructure: bool,
}

/// 防御层累计计数与当前状态（Go `core.DefenseStats`）。
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct DefenseStats {
    pub throttled_handshakes: u64,
    pub refused_fallbacks: u64,
    pub tarpitted: u64,
    pub udp_observed: u64,
    pub would_degrade: u64,
    pub would_tarpit: u64,
    pub degraded_events: u64,
    pub tracked_sources: u32,
    pub mode: String,
    pub panics: u64,
    pub tripped: bool,
    pub effective_levels: String,
    pub applied_settings_revision: u64,
    pub applied_rules_seq: u64,
    pub rules_active: u32,
    pub rules_rejected: u64,
    pub breaker_trips: u64,
    pub rule_drops: u64,
    pub would_rule_drop: u64,
    pub grey_applied: u64,
    pub would_grey: u64,
    pub kernel_fw: String,
    pub kernel_fw_scan_flags: u64,
}

/// 面板下发的防御开关（`DefenseSettings`）。
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct PanelDefenseSettings {
    pub revision: u64,
    pub mode: String,
    pub level2: String,
    pub level3: String,
    pub level4: String,
    pub level5: String,
}

/// 面板下发的规则包（`DefenseRules`）：签名单独带，公钥第一次收到时钉住。
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct PanelDefenseRules {
    pub bundle: Vec<u8>,
    pub signature: Vec<u8>,
    pub key_id: String,
    pub public_key: Vec<u8>,
}

/// 应用规则包的结果。
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct RulesResult {
    pub seq: u64,
    pub rules: usize,
    pub added: usize,
    pub removed: usize,
}

/// 规则包被拒的原因：编排层只需区分「不比当前的新」「要快照」与其余（文案给日志）。
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum RulesError {
    Stale,
    NeedSnapshot,
    Rejected(String),
}

/// 内核接口。全部在编排主循环里调用，不要在里面阻塞太久。
pub trait Kernel: Send {
    /// 登记入站归属：端口冲突时同一台服务器（同一 scope）的节点之间才写得出对方节点 id。
    fn set_inbound_owner(&mut self, tag: &str, scope: &str, node_id: &str);
    /// 整代装入站（已有同 tag 的就原地重建）：先装名单、再开 accept。
    fn apply_inbound_with_users(&mut self, cfg: &InboundConfig, users: &[User]) -> KResult;
    /// 只装入站（回滚装回旧配置时用，名单随后 `add_users` 补回）。
    fn apply_inbound(&mut self, cfg: &InboundConfig) -> KResult;
    fn del_inbound(&mut self, tag: &str) -> KResult;
    fn add_users(&mut self, tag: &str, users: &[User]) -> KResult;
    /// 凭据不变、只改限速 / 设备数等（不断线）。
    fn upsert_users(&mut self, tag: &str, users: &[User]) -> KResult;
    /// 按凭据删，并断开这些用户号名下的连接。
    fn del_users(&mut self, tag: &str, credentials: &[String]) -> KResult;
    /// 取出并清零流量增量。
    fn get_traffic(&mut self, tag: &str) -> KResult<Vec<UserTraffic>>;
    /// 各用户在线的设备键（IPv4 按地址、IPv6 按 /64）。
    fn online_ips(&mut self, tag: &str) -> BTreeMap<i64, Vec<String>>;
    /// 入站是否已在接客。
    fn inbound_ready(&self, tag: &str) -> KResult;
    /// 登记一份分流规则集内容（摘要已由调用方核对）。内容不合法返回错误，不影响已有的。
    fn put_rule_set(&mut self, sha: &str, content: &[u8]) -> KResult;
    /// 只留 keep 里的规则集；已编译进入站的不受影响。
    fn retain_rule_sets(&mut self, keep: &BTreeSet<String>);
    /// tag 入站当前生效分流里出站组成员的健康，按组、成员在配置里的顺序（Go `GroupHealthSource`）；
    /// 没有组或入站不在时为空。内核不支持时为空。
    fn group_health(&self, _tag: &str) -> Vec<GroupMemberHealth> {
        Vec::new()
    }
    /// 取出并清零审计规则命中次数，按 (uid, 编号) 排序（批 1e）。
    fn take_audit_hits(&mut self, tag: &str) -> Vec<AuditHit>;
    /// 访问留证：取下一批待交付的窗口（至多 max_buckets 个桶、max_windows 个窗口，窗口不拆、至少一个）；没开留证为空。
    fn pending_access(&mut self, max_buckets: usize, max_windows: usize) -> crate::access::Pending;
    /// 面板已入库到这个游标：推进本地游标。
    fn ack_access(&mut self, cursor: &crate::access::Cursor) -> std::io::Result<()>;
    /// 留证记录器自进程启动起的累计计数（健康状况）。
    fn access_stats(&self) -> crate::access::Stats;
    /// 取走 consumer（面板）这一窗口的防御聚合并附上累计计数；consumer 第一次出现只登记、返回空窗口。
    /// 内核没有防御层时为 None。
    fn drain_defense(&mut self, _consumer: &str) -> Option<DefenseWindow> {
        None
    }
    /// 应用面板的防御开关；不合法返回原因、原设置不变。内核没有防御层时为 None。
    fn apply_panel_defense(
        &mut self,
        _consumer: &str,
        _s: &PanelDefenseSettings,
    ) -> Option<Result<(), String>> {
        None
    }
    /// 应用面板的规则包（验签、断路器、换表都在内核里）；任何失败旧规则不变。内核没有防御层时为 None。
    fn apply_panel_rules(
        &mut self,
        _consumer: &str,
        _r: &PanelDefenseRules,
    ) -> Option<Result<RulesResult, RulesError>> {
        None
    }
}
