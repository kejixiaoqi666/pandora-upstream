//! 面板防御规则包的线格式（同 Go 版 `nodeapi/defrules/format.go`）。
//!
//! 面板编码并签名，节点严格解码：只认已知的操作与级别，条数、字节数、前缀宽度与 TTL 都有上限，
//! 任何一处不合规就整包拒绝（旧表原样保留）。
//!
//! 线格式（大端，v1）：
//! - 头（36 字节）：`"PDRB"` | 版本 u8=1 | 种类 u8（1 快照 / 2 增量）| 保留 u16=0 | seq u64 | base_seq u64 | 签发时间 u64 | 条数 u32
//! - 每条规则：操作 u8 | 级别 u8 | 地址族 u8（4/6）| 前缀长度 u8 | ttl 秒 u32 | 规则 id u64 | 原因 u16 | 地址 4 或 16 字节（主机位必须为 0）
//! - 尾（32 字节）：前面所有字节的 SHA-256
//!
//! 签名不在包里：面板用 Ed25519 对「域前缀 + 整个包」签名，经 `DefenseRules.signature` 单独带（[`super::rules_table::verify`]）。

use std::collections::HashSet;
use std::fmt;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr};
use std::time::Duration;

use sha2::{Digest, Sha256};

pub(crate) const VERSION: u8 = 1;
/// 整包字节数上限。
pub(crate) const MAX_BUNDLE: usize = 4 << 20;
/// 单个包的规则条数上限。
pub(crate) const MAX_RULES: usize = 100_000;
const MIN_TTL: u64 = 60;
/// 没有永久规则，最长 30 天。
const MAX_TTL: u64 = 30 * 24 * 3600;
/// 灰名单只能把来源放在 L2 / L3，TTL 最长一天（面板每次编译都会重新断言）。
const MAX_GREY_TTL: u64 = 24 * 3600;
const MIN_PREFIX4: u8 = 8;
const MIN_PREFIX6: u8 = 16;
const HEADER: usize = 36;
const TRAILER: usize = 32;
const RECORD_FIXED: usize = 18;
const MAGIC: &[u8; 4] = b"PDRB";

/// L2 降级（灰名单）。
pub(crate) const LEVEL_DEGRADE: u8 = 2;
/// L3 拖延（灰名单）。
pub(crate) const LEVEL_TARPIT: u8 = 3;
/// L4 临时丢弃。
pub(crate) const LEVEL_TEMP: u8 = 4;
/// L5 长期封禁。
pub(crate) const LEVEL_LONG: u8 = 5;

/// 原因的最高位：只观察，命中时按 monitor 处理（只记「本来会丢」），不管该级开关是不是 enforce。
pub(crate) const REASON_OBSERVE: u16 = 1 << 15;

/// 包的种类。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum Kind {
    /// 完整规则集：整个替换该面板的规则。
    Snapshot,
    /// 在 `base_seq` 对应的规则集上加删。
    Delta,
    /// 不认识的种类（解码后在整包校验里拒绝，先后同 Go）。
    Unknown(u8),
}

impl Kind {
    #[cfg(test)]
    fn code(self) -> u8 {
        match self {
            Self::Snapshot => 1,
            Self::Delta => 2,
            Self::Unknown(k) => k,
        }
    }
}

/// 规则的操作。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum Op {
    /// 加一条丢弃规则（同 id 已有则覆盖）。
    Deny,
    /// 删掉 id 对应的规则，只在增量里出现。
    Remove,
    /// 加一条灰名单规则：命中的来源被抬到 L2 或 L3，不丢弃。
    Grey,
    /// 不认识的操作（在规则校验里拒绝）。
    Unknown(u8),
}

impl Op {
    #[cfg(test)]
    fn code(self) -> u8 {
        match self {
            Self::Deny => 1,
            Self::Remove => 2,
            Self::Grey => 3,
            Self::Unknown(c) => c,
        }
    }
}

/// 一个地址前缀（不做 v4 映射归一：线格式里出现映射写法就是不合规）。
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub(crate) struct Prefix {
    pub(crate) addr: IpAddr,
    pub(crate) bits: u8,
}

impl Prefix {
    fn max_bits(&self) -> u8 {
        if self.addr.is_ipv4() { 32 } else { 128 }
    }

    /// 掩掉主机位后的前缀。
    pub(crate) fn masked(&self) -> Self {
        let addr = match self.addr {
            IpAddr::V4(v) => {
                let m = u32::MAX.checked_shl(32 - u32::from(self.bits)).unwrap_or(0);
                IpAddr::V4((u32::from(v) & m).into())
            }
            IpAddr::V6(v) => {
                let m = u128::MAX
                    .checked_shl(128 - u32::from(self.bits))
                    .unwrap_or(0);
                IpAddr::V6((u128::from(v) & m).into())
            }
        };
        Self {
            addr,
            bits: self.bits,
        }
    }
}

impl fmt::Display for Prefix {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{}/{}", self.addr, self.bits)
    }
}

/// 一条规则。`Remove` 只用 id。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) struct Rule {
    pub(crate) op: Op,
    pub(crate) level: u8,
    pub(crate) prefix: Prefix,
    /// 相对节点收到包的时刻起算。
    pub(crate) ttl: Duration,
    pub(crate) id: u64,
    pub(crate) reason: u16,
}

/// 一个规则包。
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) struct Bundle {
    pub(crate) kind: Kind,
    pub(crate) seq: u64,
    pub(crate) base_seq: u64,
    /// 签发时间（Unix 秒，只记日志用）。
    pub(crate) issued: u64,
    pub(crate) rules: Vec<Rule>,
}

/// 解码与应用的拒绝原因；文案同 Go。
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) enum RulesErr {
    TooLarge,
    Malformed(String),
    Checksum,
    BadSignature,
    Stale,
    NeedSnapshot,
    TableFull,
    /// 断路器拒收：命中数、来源数、命中来源样例（至多 3 个）。
    Breaker(usize, usize, Vec<IpAddr>),
    /// 公钥钉住与 key_id 校验的错误（文案已带前缀）。
    Key(String),
}

impl fmt::Display for RulesErr {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::TooLarge => f.write_str("defrules: 规则包超过大小上限"),
            Self::Malformed(d) => write!(f, "defrules: 规则包格式不对: {d}"),
            Self::Checksum => f.write_str("defrules: 规则包校验和不符"),
            Self::BadSignature => f.write_str("defrules: 规则包签名无效"),
            Self::Stale => f.write_str("defrules: 规则包 seq 不比当前的新"),
            Self::NeedSnapshot => {
                f.write_str("defrules: 增量的 base_seq 与当前版本对不上，需要快照")
            }
            Self::TableFull => f.write_str("defrules: 合并后的规则数超过节点上限"),
            Self::Breaker(hits, sources, sample) => {
                write!(
                    f,
                    "defrules: 断路器拒收：规则会命中 {hits} 个近期认证成功的来源（共 {sources} 个）"
                )?;
                if !sample.is_empty() {
                    let ips: Vec<String> = sample.iter().map(ToString::to_string).collect();
                    write!(f, "，例如 {}", ips.join("、"))?;
                }
                Ok(())
            }
            Self::Key(m) => f.write_str(m),
        }
    }
}

/// Go `time.Duration` 的 `%v` 写法（只到整秒）：`1m0s`、`720h0m0s`、`30s`。
fn go_dur(d: Duration) -> String {
    let secs = d.as_secs();
    let (h, m, s) = (secs / 3600, secs % 3600 / 60, secs % 60);
    let frac = d.subsec_nanos();
    let tail = if frac == 0 {
        format!("{s}s")
    } else {
        // 只在不合规的 ttl 文案里出现，按 Go 去掉尾随 0
        let f = format!("{frac:09}");
        format!("{s}.{}s", f.trim_end_matches('0'))
    };
    if h > 0 {
        format!("{h}h{m}m{tail}")
    } else if m > 0 {
        format!("{m}m{tail}")
    } else {
        tail
    }
}

fn check_ttl(ttl: Duration, max: u64, grey: bool) -> Result<(), String> {
    let (lo, hi) = (Duration::from_secs(MIN_TTL), Duration::from_secs(max));
    if ttl < lo || ttl > hi {
        let what = if grey { "灰名单 ttl" } else { "ttl" };
        return Err(format!(
            "{what} 必须在 {} 到 {} 之间，得 {}",
            go_dur(lo),
            go_dur(hi),
            go_dur(ttl)
        ));
    }
    if ttl.subsec_nanos() != 0 {
        return Err("ttl 只精确到秒".into());
    }
    Ok(())
}

impl Rule {
    /// 检查一条规则（Go `Rule.validate`）。
    fn validate(&self, kind: Kind) -> Result<(), String> {
        if self.id == 0 {
            return Err("规则 id 不能为 0".into());
        }
        match self.op {
            Op::Deny => {
                if self.level != LEVEL_TEMP && self.level != LEVEL_LONG {
                    return Err(format!("丢弃规则的级别只能是 L4 或 L5，得 {}", self.level));
                }
                check_ttl(self.ttl, MAX_TTL, false)?;
            }
            Op::Grey => {
                if self.level != LEVEL_DEGRADE && self.level != LEVEL_TARPIT {
                    return Err(format!(
                        "灰名单规则的级别只能是 L2 或 L3，得 {}",
                        self.level
                    ));
                }
                check_ttl(self.ttl, MAX_GREY_TTL, true)?;
            }
            Op::Remove => {
                if kind != Kind::Delta {
                    return Err("删除操作只能出现在增量包里".into());
                }
                if self.level != 0 || !self.ttl.is_zero() || self.reason != 0 {
                    return Err("删除操作不带级别、ttl、原因".into());
                }
                return Ok(());
            }
            Op::Unknown(c) => return Err(format!("未知的操作 {c}")),
        }
        let p = self.prefix;
        if p.bits > p.max_bits() {
            return Err("前缀无效".into());
        }
        if let IpAddr::V6(v6) = p.addr
            && v6.to_ipv4_mapped().is_some()
        {
            return Err("前缀必须是纯 IPv4 或 IPv6，不能是 v4 映射写法或带 zone".into());
        }
        if p.masked() != p {
            return Err("前缀的主机位必须为 0".into());
        }
        let wide = match p.addr {
            IpAddr::V4(_) => p.bits < MIN_PREFIX4,
            IpAddr::V6(_) => p.bits < MIN_PREFIX6,
        };
        if wide {
            return Err(format!("前缀太宽：{p}"));
        }
        Ok(())
    }
}

impl Bundle {
    /// 整包校验（Go `Bundle.validate`）。
    fn validate(&self) -> Result<(), RulesErr> {
        if self.rules.len() > MAX_RULES {
            return Err(RulesErr::TooLarge);
        }
        let bad = |s: &str| RulesErr::Malformed(s.to_owned());
        if self.seq == 0 {
            return Err(bad("seq 必须大于 0"));
        }
        match self.kind {
            Kind::Snapshot if self.base_seq != 0 => return Err(bad("快照的 base_seq 必须为 0")),
            Kind::Delta if self.base_seq == 0 || self.base_seq >= self.seq => {
                return Err(bad("增量的 base_seq 必须大于 0 且小于 seq"));
            }
            Kind::Unknown(k) => return Err(RulesErr::Malformed(format!("未知的包种类 {k}"))),
            _ => {}
        }
        let mut seen = HashSet::with_capacity(self.rules.len());
        for (i, r) in self.rules.iter().enumerate() {
            r.validate(self.kind)
                .map_err(|e| RulesErr::Malformed(format!("第 {i} 条规则：{e}")))?;
            if !seen.insert(r.id) {
                return Err(RulesErr::Malformed(format!(
                    "第 {i} 条规则：id {} 重复",
                    r.id
                )));
            }
        }
        Ok(())
    }
}

fn be64(b: &[u8]) -> u64 {
    b.iter().take(8).fold(0, |v, &c| (v << 8) | u64::from(c))
}

fn be32(b: &[u8]) -> u32 {
    b.iter().take(4).fold(0, |v, &c| (v << 8) | u32::from(c))
}

fn malformed(s: String) -> RulesErr {
    RulesErr::Malformed(s)
}

/// 严格解码（Go `Decode`）：先看大小与校验和，再逐字段验证，多余字节、保留位非零、重复 id、不合规规则都整包拒绝。
pub(crate) fn decode(data: &[u8]) -> Result<Bundle, RulesErr> {
    if data.len() > MAX_BUNDLE {
        return Err(RulesErr::TooLarge);
    }
    if data.len() < HEADER + TRAILER {
        return Err(malformed(format!("长度 {} 小于最小值", data.len())));
    }
    let (body, trailer) = data.split_at(data.len() - TRAILER);
    if Sha256::digest(body).as_slice() != trailer {
        return Err(RulesErr::Checksum);
    }
    if &body[..4] != MAGIC {
        return Err(malformed("魔数不对".into()));
    }
    if body[4] != VERSION {
        return Err(malformed(format!("不认识的版本 {}", body[4])));
    }
    if body[6] != 0 || body[7] != 0 {
        return Err(malformed("保留位非零".into()));
    }
    let kind = match body[5] {
        1 => Kind::Snapshot,
        2 => Kind::Delta,
        k => Kind::Unknown(k),
    };
    let n = be32(&body[32..36]) as usize;
    if n > MAX_RULES {
        return Err(RulesErr::TooLarge);
    }
    // 先按最小记录长度校验总长，再分配，免得声明百万条的小包撑内存
    if n * (RECORD_FIXED + 4) > body.len() - HEADER {
        return Err(malformed(format!("声明了 {n} 条规则但字节不够")));
    }
    let mut rules = Vec::with_capacity(n);
    let mut rest = &body[HEADER..];
    for i in 0..n {
        if rest.len() < RECORD_FIXED + 4 {
            return Err(malformed(format!("第 {i} 条规则被截断")));
        }
        let op = match rest[0] {
            1 => Op::Deny,
            2 => Op::Remove,
            3 => Op::Grey,
            c => Op::Unknown(c),
        };
        let (fam, bits) = (rest[2], rest[3]);
        let alen = match fam {
            4 => 4,
            6 => 16,
            _ => return Err(malformed(format!("第 {i} 条规则：地址族 {fam}"))),
        };
        if rest.len() < RECORD_FIXED + alen {
            return Err(malformed(format!("第 {i} 条规则被截断")));
        }
        let raw = &rest[RECORD_FIXED..RECORD_FIXED + alen];
        let addr = if alen == 4 {
            IpAddr::V4(Ipv4Addr::new(raw[0], raw[1], raw[2], raw[3]))
        } else {
            let mut b = [0u8; 16];
            b.copy_from_slice(raw);
            IpAddr::V6(Ipv6Addr::from(b))
        };
        let r = Rule {
            op,
            level: rest[1],
            prefix: Prefix { addr, bits },
            ttl: Duration::from_secs(u64::from(be32(&rest[4..8]))),
            id: be64(&rest[8..16]),
            reason: u16::from_be_bytes([rest[16], rest[17]]),
        };
        rest = &rest[RECORD_FIXED + alen..];
        if op == Op::Remove {
            if fam != 4 || bits != 0 || raw.iter().any(|&c| c != 0) {
                return Err(malformed(format!(
                    "第 {i} 条规则：删除操作的前缀字段必须是占位零"
                )));
            }
        } else if bits > r.prefix.max_bits() {
            return Err(malformed(format!("第 {i} 条规则：前缀长度 {bits}")));
        }
        rules.push(r);
    }
    if !rest.is_empty() {
        return Err(malformed(format!("尾部多出 {} 字节", rest.len())));
    }
    let b = Bundle {
        kind,
        seq: be64(&body[8..16]),
        base_seq: be64(&body[16..24]),
        issued: be64(&body[24..32]),
        rules,
    };
    b.validate()?;
    Ok(b)
}

/// 校验并编码（Go `Encode`），给测试造包用。
#[cfg(test)]
pub(crate) fn encode(b: &Bundle) -> Result<Vec<u8>, RulesErr> {
    b.validate()?;
    let mut out = Vec::new();
    out.extend_from_slice(MAGIC);
    out.extend_from_slice(&[VERSION, b.kind.code(), 0, 0]);
    out.extend_from_slice(&b.seq.to_be_bytes());
    out.extend_from_slice(&b.base_seq.to_be_bytes());
    out.extend_from_slice(&b.issued.to_be_bytes());
    out.extend_from_slice(&u32::try_from(b.rules.len()).unwrap_or(0).to_be_bytes());
    for r in &b.rules {
        let (fam, bits, addr): (u8, u8, Vec<u8>) = if r.op == Op::Remove {
            (4, 0, vec![0; 4])
        } else {
            match r.prefix.addr {
                IpAddr::V4(v) => (4, r.prefix.bits, v.octets().to_vec()),
                IpAddr::V6(v) => (6, r.prefix.bits, v.octets().to_vec()),
            }
        };
        out.extend_from_slice(&[r.op.code(), r.level, fam, bits]);
        out.extend_from_slice(&u32::try_from(r.ttl.as_secs()).unwrap_or(0).to_be_bytes());
        out.extend_from_slice(&r.id.to_be_bytes());
        out.extend_from_slice(&r.reason.to_be_bytes());
        out.extend_from_slice(&addr);
    }
    if out.len() + TRAILER > MAX_BUNDLE {
        return Err(RulesErr::TooLarge);
    }
    let sum = Sha256::digest(&out);
    out.extend_from_slice(&sum);
    Ok(out)
}

#[cfg(test)]
#[path = "rules_tests.rs"]
mod tests;
