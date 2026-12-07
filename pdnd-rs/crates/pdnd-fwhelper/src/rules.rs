//! 规则文件的格式、严格解析与校验规整（同 Go `fwhelper/rules.go`）。
//!
//! 规则文件不是 nft 语法：助手只认这个固定的 JSON 结构，数值与前缀全部经过解析再由助手自己格式化，
//! 文件里的任何字符串都不会原样进入 nft 脚本。

use std::collections::BTreeSet;
use std::fmt;
use std::time::Duration;

use serde::{Deserialize, Deserializer, Serialize};
use time::OffsetDateTime;

use crate::prefix::{self, Prefix};

/// 规则文件的格式版本；助手不认识的版本一律拒绝。
pub const VERSION: i64 = 1;
/// 规则文件大小上限。
pub const MAX_FILE_BYTES: usize = 16 << 20;
/// 服务端口条数上限。
pub const MAX_SERVED_PORTS: usize = 4096;
/// never-block 条数上限。
pub const MAX_NEVER_BLOCK: usize = 8192;
/// deny 条数上限。
pub const MAX_DENY: usize = 200_000;
/// 规整（嵌套前缀拆开）之后允许写进内核的 deny 元素总数。
pub(crate) const MAX_DENY_ELEMENTS: usize = 400_000;
/// IPv4 丢弃前缀不宽于 /8：一条 0.0.0.0/0 不能把全世界封掉。
const MIN_BITS4: u8 = 8;
/// IPv6 丢弃前缀不宽于 /16。
const MIN_BITS6: u8 = 16;
/// deny 有效期上限 30 天。
pub(crate) const MAX_DENY_TTL: Duration = Duration::from_secs(30 * 24 * 3600);

/// null 当作缺省值（Go 的 JSON 解码对 null 什么都不做）。
fn nullable<'de, D: Deserializer<'de>, T: Default + Deserialize<'de>>(d: D) -> Result<T, D::Error> {
    Ok(Option::<T>::deserialize(d)?.unwrap_or_default())
}

/// 规则文件的内容。
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Rules {
    #[serde(default)]
    pub version: i64,
    /// 由节点单调递增，只用于状态回报与排障。
    #[serde(default)]
    pub seq: u64,
    /// 为 false 时助手把整张表删掉（节点关掉内核层）。
    #[serde(default)]
    pub enabled: bool,
    /// 节点自己监听的 TCP 端口；助手还会并上本机所有处于监听状态的 TCP 端口。
    #[serde(default, deserialize_with = "nullable")]
    pub served_ports: Vec<i64>,
    #[serde(default, deserialize_with = "nullable")]
    pub scan: Scan,
    /// 内核里先放行的前缀（面板、探针、管理员出口、已认证来源的豁免等）。
    #[serde(default, deserialize_with = "nullable")]
    pub never_block: Vec<String>,
    /// 内核丢弃集合：带到期时刻的前缀。只丢新连接的 SYN，已建立的连接不动。
    #[serde(default, deserialize_with = "nullable")]
    pub deny: Vec<Deny>,
}

/// 端口扫描判定参数：对没有监听的端口的 SYN，按来源地址限速，超过就标记；`drop` 为假时只标记不丢弃（monitor）。
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Scan {
    #[serde(default)]
    pub enabled: bool,
    /// 每秒
    #[serde(default)]
    pub fast_rate: i64,
    #[serde(default)]
    pub fast_burst: i64,
    /// 每分钟
    #[serde(default)]
    pub slow_per_min: i64,
    #[serde(default)]
    pub slow_burst: i64,
    /// 标记保留多久（秒）
    #[serde(default)]
    pub ttl_sec: i64,
    #[serde(default)]
    pub drop: bool,
}

impl Scan {
    /// ADR-001 的第一版参数（Go `DefaultScan`）。
    #[must_use]
    pub fn default_params() -> Self {
        Self {
            enabled: true,
            fast_rate: 10,
            fast_burst: 20,
            slow_per_min: 20,
            slow_burst: 20,
            ttl_sec: 600,
            drop: false,
        }
    }

    fn check(&self) -> Result<(), BadRules> {
        if !self.enabled {
            return Ok(());
        }
        let fields = [
            ("fast_rate", self.fast_rate, 1, 10_000),
            ("fast_burst", self.fast_burst, 1, 10_000),
            ("slow_per_min", self.slow_per_min, 1, 100_000),
            ("slow_burst", self.slow_burst, 1, 10_000),
            ("ttl_sec", self.ttl_sec, 60, 86_400),
        ];
        for (name, v, lo, hi) in fields {
            if !(lo..=hi).contains(&v) {
                return Err(BadRules(format!("scan.{name}={v} 不在 {lo}..{hi} 之内")));
            }
        }
        Ok(())
    }
}

/// 一条丢弃前缀。到期时刻写绝对的 Unix 秒：助手每次重新应用都按「到期时刻减现在」重算剩余时间，
/// 规则不会因为被重新应用而活得更久。已经到期的条目直接跳过；超过 30 天的按 30 天算。
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Deny {
    #[serde(default)]
    pub prefix: String,
    #[serde(default)]
    pub expires_unix: i64,
}

/// 规整后的一条丢弃元素。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct DenyElem {
    pub prefix: Prefix,
    pub ttl: Duration,
}

/// 校验与规整后的规则，渲染只认它。
#[derive(Debug, Clone, Default)]
pub struct Compiled {
    pub seq: u64,
    pub enabled: bool,
    pub scan: Scan,
    pub served: Vec<u16>,
    pub never4: Vec<Prefix>,
    pub never6: Vec<Prefix>,
    pub deny4: Vec<DenyElem>,
    pub deny6: Vec<DenyElem>,
}

/// 规则文件不合规（Go `ErrBadRules`）；助手保留上一份内核规则不动。
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct BadRules(pub String);

impl fmt::Display for BadRules {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "fwhelper: 规则文件不合规: {}", self.0)
    }
}

impl std::error::Error for BadRules {}

/// 严格解析规则文件：大小上限、不认识的字段拒绝、后面不许跟多余内容。
///
/// # Errors
/// 内容不合规时返回 [`BadRules`]。
pub fn parse(data: &[u8]) -> Result<Rules, BadRules> {
    if data.len() > MAX_FILE_BYTES {
        return Err(BadRules(format!(
            "大小 {} 超过 {MAX_FILE_BYTES}",
            data.len()
        )));
    }
    serde_json::from_slice(data).map_err(|e| BadRules(format!("JSON：{e}")))
}

impl Rules {
    /// 校验并规整；`now` 用来把 deny 的到期时刻换算成剩余时间。校验失败不产生任何部分结果。
    ///
    /// # Errors
    /// 规则不合规时返回 [`BadRules`]。
    pub fn compile(&self, now: OffsetDateTime) -> Result<Compiled, BadRules> {
        if self.version != VERSION {
            return Err(BadRules(format!(
                "版本 {} 不认识（只认 {VERSION}）",
                self.version
            )));
        }
        let mut c = Compiled {
            seq: self.seq,
            enabled: self.enabled,
            scan: self.scan,
            ..Compiled::default()
        };
        if !self.enabled {
            return Ok(c);
        }
        if self.served_ports.len() > MAX_SERVED_PORTS
            || self.never_block.len() > MAX_NEVER_BLOCK
            || self.deny.len() > MAX_DENY
        {
            return Err(BadRules(format!(
                "条目数超过上限（端口 {}、never-block {}、deny {}）",
                self.served_ports.len(),
                self.never_block.len(),
                self.deny.len()
            )));
        }
        let mut ports = BTreeSet::new();
        for &p in &self.served_ports {
            let port = u16::try_from(p)
                .ok()
                .filter(|&v| v >= 1)
                .ok_or_else(|| BadRules(format!("端口 {p} 越界")))?;
            ports.insert(port);
        }
        c.served = ports.into_iter().collect();
        self.scan.check()?;
        if self.scan.enabled && c.served.is_empty() {
            // 服务端口集合为空时每个 SYN 都算「打到没监听的端口」，会把所有人标成扫描器
            return Err(BadRules("开了端口扫描判定但没有服务端口".into()));
        }
        let mut never = Vec::with_capacity(self.never_block.len());
        for s in &self.never_block {
            never.push(
                parse_prefix(s, true).map_err(|e| BadRules(format!("never_block {s:?}：{e}")))?,
            );
        }
        (c.never4, c.never6) = prefix::merge(&never).into_iter().partition(|p| p.is_v4());
        let now_ns = now.unix_timestamp_nanos();
        let mut deny = Vec::with_capacity(self.deny.len());
        for d in &self.deny {
            let p = parse_prefix(&d.prefix, false)
                .map_err(|e| BadRules(format!("deny {:?}：{e}", d.prefix)))?;
            if d.expires_unix < 1 {
                return Err(BadRules(format!("deny {:?} 缺少 expires_unix", d.prefix)));
            }
            // 剩余时间按秒向零截断（同 Go `Sub(now).Truncate(time.Second)`）
            let left = (i128::from(d.expires_unix) * 1_000_000_000 - now_ns) / 1_000_000_000;
            if left < 1 {
                continue; // 已经到期
            }
            let secs = u64::try_from(left).unwrap_or(u64::MAX);
            deny.push(DenyElem {
                prefix: p,
                ttl: Duration::from_secs(secs).min(MAX_DENY_TTL),
            });
        }
        (c.deny4, c.deny6) = prefix::disjoint_deny(&deny)?
            .into_iter()
            .partition(|e| e.prefix.is_v4());
        Ok(c)
    }
}

/// 规范写法的前缀；丢弃前缀另有宽度下限，放行前缀（`wide`）不设下限：放得再宽也只会让内核少丢东西，
/// 而 IPv6 的唯一本地地址段 fc00::/7 本来就比下限宽。
fn parse_prefix(s: &str, wide: bool) -> Result<Prefix, String> {
    let p = prefix::parse(s)?;
    match () {
        () if wide => Ok(p),
        () if p.is_v4() && p.bits() < MIN_BITS4 => Err(format!("IPv4 前缀不得宽于 /{MIN_BITS4}")),
        () if !p.is_v4() && p.bits() < MIN_BITS6 => Err(format!("IPv6 前缀不得宽于 /{MIN_BITS6}")),
        () => Ok(p),
    }
}
