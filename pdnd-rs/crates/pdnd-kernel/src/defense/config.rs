//! 防御层的本地配置与总开关（同 Go 版 `kernel/defense_config.go`）。
//!
//! 总开关 mode 是上限：各级状态取总开关与该级状态里较小的一个。缺省保持 Go 已上线行为：
//! 总开关 enforce、L2 enforce、L3–L5 monitor。配置文件坏了保留上一份有效配置（同一种错误只记一次）。

use std::collections::BTreeMap;
use std::fmt;
use std::net::IpAddr;
use std::path::Path;
use std::sync::Arc;
use std::time::{Duration, SystemTime};

use serde::Deserialize;

use super::guard::Guard;

/// 三态开关，越大越激进，生效状态取较小值。
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, PartialOrd, Ord)]
pub enum Mode {
    #[default]
    Off,
    Monitor,
    Enforce,
}

impl Mode {
    #[must_use]
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Off => "off",
            Self::Monitor => "monitor",
            Self::Enforce => "enforce",
        }
    }

    fn parse(s: &str) -> Result<Self, String> {
        match s {
            "off" => Ok(Self::Off),
            "monitor" => Ok(Self::Monitor),
            "enforce" => Ok(Self::Enforce),
            _ => Err(format!("mode {s:?} must be off, monitor or enforce")),
        }
    }
}

pub(crate) const L2: usize = 2;
pub(crate) const L3: usize = 3;
pub(crate) const L4: usize = 4;
pub(crate) const L5: usize = 5;

/// 来源表条目上限的缺省（Go `sourceGuardMaxEntries`）。
pub(crate) const MAX_ENTRIES: usize = 1 << 16;
/// never_block、infrastructure、proxy_protocol.from 各自的条数上限。
const MAX_PREFIXES: usize = 256;

/// 一个网段（单个地址按整地址网段），存的是掩过的地址。
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub struct Net {
    addr: IpAddr,
    bits: u8,
}

impl Net {
    pub(crate) fn parse(s: &str) -> Option<Self> {
        let (a, bits) = match s.split_once('/') {
            Some((a, b)) => (a, Some(b.parse::<u8>().ok()?)),
            None => (s, None),
        };
        let addr: IpAddr = a.parse().ok()?;
        Self::new(addr, bits.unwrap_or(if addr.is_ipv4() { 32 } else { 128 }))
    }

    /// 由地址与前缀长度建网段（掩掉主机位）。IPv4 映射地址且前缀覆盖到 IPv4 部分（≥96）时按 IPv4 存。
    pub(crate) fn new(addr: IpAddr, bits: u8) -> Option<Self> {
        let (addr, bits) = match addr {
            IpAddr::V6(v6) if (96..=128).contains(&bits) => v6
                .to_ipv4_mapped()
                .map_or((addr, bits), |v4| (IpAddr::V4(v4), bits - 96)),
            _ => (addr, bits),
        };
        let max = if addr.is_ipv4() { 32 } else { 128 };
        (bits <= max).then(|| Self {
            addr: mask(addr, bits),
            bits,
        })
    }

    pub(crate) fn contains(&self, ip: IpAddr) -> bool {
        let ip = unmap(ip);
        ip.is_ipv4() == self.addr.is_ipv4() && mask(ip, self.bits) == self.addr
    }
}

fn unmap(ip: IpAddr) -> IpAddr {
    match ip {
        IpAddr::V6(v6) => v6.to_ipv4_mapped().map_or(ip, IpAddr::V4),
        v4 @ IpAddr::V4(_) => v4,
    }
}

/// 掩掉主机位；调用方保证 bits 不超过该地址族的位数。
fn mask(ip: IpAddr, bits: u8) -> IpAddr {
    match ip {
        IpAddr::V4(v) => {
            let m = u32::MAX.checked_shl(32 - u32::from(bits)).unwrap_or(0);
            IpAddr::V4((u32::from(v) & m).into())
        }
        IpAddr::V6(v) => {
            let m = u128::MAX.checked_shl(128 - u32::from(bits)).unwrap_or(0);
            IpAddr::V6((u128::from(v) & m).into())
        }
    }
}

impl fmt::Display for Net {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{}/{}", self.addr, self.bits)
    }
}

/// 生效中的防御配置，只读快照，整体替换。
#[derive(Debug, Clone, PartialEq)]
pub struct Config {
    pub master: Mode,
    /// 下标是级别（0..5），L0/L1 只计数，不看这里。
    pub levels: [Mode; 6],
    pub max_sources: usize,
    pub max_tarpit_total: usize,
    pub max_tarpit_per: usize,
    pub tarpit_delay: Duration,
    /// 基础设施网段：不计分、不进来源表。
    pub infrastructure: Vec<Net>,
    /// 允许发 PROXY protocol 头的可信前置，同时视为基础设施。
    pub proxy_protocol_from: Vec<Net>,
    /// 内核层永不拦截的网段（只给内核层助手的放行名单用）。
    pub never_block: Vec<Net>,
    /// 是否让内核层助手参与（还要 L4 或 L5 没关）。
    pub kernel_fw: bool,
}

impl Default for Config {
    fn default() -> Self {
        let mut levels = [Mode::Off; 6];
        levels[L2] = Mode::Enforce;
        levels[L3] = Mode::Monitor;
        levels[L4] = Mode::Monitor;
        levels[L5] = Mode::Monitor;
        Self {
            master: Mode::Enforce,
            levels,
            max_sources: MAX_ENTRIES,
            max_tarpit_total: 2048,
            max_tarpit_per: 4,
            tarpit_delay: Duration::from_secs(3),
            infrastructure: Vec::new(),
            proxy_protocol_from: Vec::new(),
            never_block: Vec::new(),
            kernel_fw: false,
        }
    }
}

impl Config {
    /// 某一级实际生效的状态：总开关与该级状态取较小值。
    #[must_use]
    pub fn effective(&self, level: usize) -> Mode {
        self.levels
            .get(level)
            .map_or(Mode::Off, |&m| m.min(self.master))
    }

    /// 来源落在基础设施网段（含 PROXY 可信前置）里时返回该网段的网络地址（Go `infrastructurePrefix`，按列表顺序取第一个）。
    pub(crate) fn infrastructure(&self, ip: IpAddr) -> Option<IpAddr> {
        self.infrastructure
            .iter()
            .chain(&self.proxy_protocol_from)
            .find(|n| n.contains(ip))
            .map(|n| n.addr)
    }

    /// 生效的各级状态（Go `effectiveLevelsString`），上报用。
    pub(crate) fn effective_levels(&self) -> String {
        format!(
            "L2={},L3={},L4={},L5={}",
            self.effective(L2).as_str(),
            self.effective(L3).as_str(),
            self.effective(L4).as_str(),
            self.effective(L5).as_str()
        )
    }

    /// 合并本机配置与各面板设置（Go `recomputeDefenseLocked`）：有面板设置时总开关取本机与各面板中最小的，
    /// L2–L5 取各面板中最小的（替换本机的级别）；其余字段照本机。
    pub(crate) fn merged<'a>(&self, panels: impl IntoIterator<Item = &'a PanelDefense>) -> Self {
        let mut c = self.clone();
        let mut levels: Option<[Mode; 6]> = None;
        for p in panels {
            c.master = c.master.min(p.master);
            let lv = levels.get_or_insert(p.levels);
            for (m, &q) in lv[L2..=L5].iter_mut().zip(&p.levels[L2..=L5]) {
                *m = (*m).min(q);
            }
        }
        if let Some(lv) = levels {
            c.levels[L2..=L5].copy_from_slice(&lv[L2..=L5]);
        }
        c
    }
}

/// 面板下发的防御开关（Go `PanelDefense`），只在内存里。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) struct PanelDefense {
    pub(crate) revision: u64,
    pub(crate) master: Mode,
    pub(crate) levels: [Mode; 6],
}

impl PanelDefense {
    /// 严格解析（Go `ParsePanelDefense`），文案同 Go。
    pub(crate) fn parse(revision: u64, mode: &str, l: [&str; 4]) -> Result<Self, String> {
        let master = Mode::parse(mode).map_err(|e| format!("panel defense: {e}"))?;
        let mut levels = [Mode::Off; 6];
        for (i, v) in l.iter().enumerate() {
            let lvl = L2 + i;
            levels[lvl] =
                Mode::parse(v).map_err(|e| format!("panel defense: level L{lvl}: {e}"))?;
        }
        Ok(Self {
            revision,
            master,
            levels,
        })
    }
}

#[derive(Deserialize, Default)]
#[serde(deny_unknown_fields)]
struct File {
    #[serde(default)]
    mode: String,
    #[serde(default)]
    levels: Option<BTreeMap<String, String>>,
    #[serde(default)]
    limits: Limits,
    #[serde(default)]
    never_block: Option<Vec<String>>,
    #[serde(default)]
    infrastructure: Option<Vec<String>>,
    #[serde(default)]
    proxy_protocol: ProxyProtocol,
    #[serde(default)]
    kernel_fw: KernelFw,
}

#[derive(Deserialize, Default)]
#[serde(deny_unknown_fields)]
struct Limits {
    #[serde(default)]
    max_sources: i64,
    #[serde(default)]
    max_tarpit_total: i64,
    #[serde(default)]
    max_tarpit_per_source: i64,
    #[serde(default)]
    tarpit_delay_ms: i64,
}

#[derive(Deserialize, Default)]
#[serde(deny_unknown_fields)]
struct ProxyProtocol {
    #[serde(default)]
    from: Option<Vec<String>>,
}

#[derive(Deserialize, Default)]
#[serde(deny_unknown_fields)]
struct KernelFw {
    #[serde(default)]
    enabled: bool,
}

fn prefixes(field: &str, raw: Option<Vec<String>>) -> Result<Vec<Net>, String> {
    let raw = raw.unwrap_or_default();
    if raw.len() > MAX_PREFIXES {
        return Err(format!("defense config: {field} 最多 {MAX_PREFIXES} 条"));
    }
    raw.iter()
        .map(|s| {
            Net::parse(s)
                .ok_or_else(|| format!("defense config: {field} {s:?} 不是合法的地址或网段"))
        })
        .collect()
}

/// 非 0 时检查范围，返回 None 表示没给。
fn ranged(name: &str, v: i64, lo: i64, hi: i64) -> Result<Option<i64>, String> {
    match v {
        0 => Ok(None),
        v if (lo..=hi).contains(&v) => Ok(Some(v)),
        v => Err(format!(
            "defense config: limits.{name} {v} out of range [{lo}, {hi}]"
        )),
    }
}

/// 解析并严格校验配置文件内容：未知字段、未知级别、越界数值一律拒绝；空内容等于缺省。
///
/// # Errors
/// 内容不合法时返回原因（文案同 Go；JSON 语法错误的细节是 serde 的写法）。
pub fn parse(data: &[u8]) -> Result<Config, String> {
    let mut c = Config::default();
    if data.trim_ascii().is_empty() {
        return Ok(c);
    }
    let f: File = serde_json::from_slice(data).map_err(|e| format!("defense config: {e}"))?;
    if !f.mode.is_empty() {
        c.master = Mode::parse(&f.mode).map_err(|e| format!("defense config: {e}"))?;
    }
    for (k, v) in f.levels.unwrap_or_default() {
        let lvl = match k.as_str() {
            "L2" => L2,
            "L3" => L3,
            "L4" => L4,
            "L5" => L5,
            _ => {
                return Err(format!(
                    "defense config: unknown level {k:?} (allowed: L2, L3, L4, L5)"
                ));
            }
        };
        c.levels[lvl] = Mode::parse(&v).map_err(|e| format!("defense config: level {k}: {e}"))?;
    }
    let l = &f.limits;
    let to_usize = |v: i64| usize::try_from(v).unwrap_or(0);
    if let Some(v) = ranged("max_sources", l.max_sources, 1024, 4 << 20)? {
        c.max_sources = to_usize(v);
    }
    if let Some(v) = ranged("max_tarpit_total", l.max_tarpit_total, 1, 65536)? {
        c.max_tarpit_total = to_usize(v);
    }
    if let Some(v) = ranged("max_tarpit_per_source", l.max_tarpit_per_source, 1, 64)? {
        c.max_tarpit_per = to_usize(v);
    }
    if let Some(v) = ranged("tarpit_delay_ms", l.tarpit_delay_ms, 100, 30000)? {
        c.tarpit_delay = Duration::from_millis(v.unsigned_abs());
    }
    c.never_block = prefixes("never_block", f.never_block)?;
    c.infrastructure = prefixes("infrastructure", f.infrastructure)?;
    c.proxy_protocol_from = prefixes("proxy_protocol.from", f.proxy_protocol.from)?;
    c.kernel_fw = f.kernel_fw.enabled;
    Ok(c)
}

/// 文件上次的状态：修改时间与大小；`Missing` 表示上次看到的是文件不存在。
#[derive(PartialEq)]
enum Seen {
    Never,
    Missing,
    File(Option<SystemTime>, u64),
}

/// 读取并监视配置文件（同 Go `WatchDefenseConfig`）：启动读一次，之后每 `every` 比较修改时间与大小，
/// 变了才重读。文件不存在等于缺省；解析失败保留上一份有效配置，同一种错误只记一次。
pub(crate) async fn watch(path: &Path, every: Duration, guard: Arc<Guard>) {
    let mut seen = Seen::Never;
    let mut last_err = String::new();
    let mut tick = tokio::time::interval(every);
    loop {
        tick.tick().await;
        load(path, &mut seen, &mut last_err, &guard).await;
    }
}

async fn load(path: &Path, seen: &mut Seen, last_err: &mut String, guard: &Guard) {
    let shown = path.display();
    let meta = match tokio::fs::metadata(path).await {
        Ok(m) => m,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
            if *seen != Seen::Missing {
                *seen = Seen::Missing;
                guard.set_config(Config::default());
                tracing::info!(path = %shown, "防御配置文件不存在，使用缺省");
            }
            return;
        }
        Err(e) => {
            let msg = e.to_string();
            if msg != *last_err {
                tracing::warn!(path = %shown, err = %msg, "读不到防御配置，保留上一份有效配置");
                *last_err = msg;
            }
            return;
        }
    };
    let now = Seen::File(meta.modified().ok(), meta.len());
    if now == *seen {
        return;
    }
    let parsed = match tokio::fs::read(path).await {
        Ok(d) => parse(&d),
        Err(e) => Err(e.to_string()),
    };
    // 同一份坏文件不反复解析
    *seen = now;
    match parsed {
        Ok(c) => {
            last_err.clear();
            tracing::info!(
                总开关 = c.master.as_str(),
                L2 = c.effective(L2).as_str(),
                L3 = c.effective(L3).as_str(),
                "防御配置已加载"
            );
            guard.set_config(c);
        }
        Err(msg) => {
            if msg != *last_err {
                tracing::warn!(path = %shown, err = %msg, "防御配置无效，保留上一份有效配置");
                *last_err = msg;
            }
        }
    }
}
