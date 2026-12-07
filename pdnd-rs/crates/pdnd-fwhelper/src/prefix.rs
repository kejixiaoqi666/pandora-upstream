//! 地址前缀与 deny 规整（同 Go `fwhelper/prefix.go`）。
//!
//! nft 的区间集合里元素不能互相重叠，而节点给的前缀可能嵌套（手工 /24 里有自动 /32）。
//! 这里把它们规整成互不相交的集合，且不改变「哪个地址封多久」的语义。

use std::collections::HashMap;
use std::fmt;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr};
use std::time::Duration;

use crate::rules::{BadRules, DenyElem, MAX_DENY_ELEMENTS};

/// 一个地址前缀；地址按族存在 u128 里（IPv4 用低 32 位）。
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub struct Prefix {
    v6: bool,
    addr: u128,
    bits: u8,
}

impl Prefix {
    /// 用地址和位数构造，主机位清零；位数超过地址宽度时返回 None。
    #[must_use]
    pub fn new(ip: IpAddr, bits: u8) -> Option<Self> {
        let (v6, addr) = match ip {
            IpAddr::V4(a) => (false, u128::from(u32::from(a))),
            IpAddr::V6(a) => (true, u128::from(a)),
        };
        let p = Self { v6, addr, bits };
        (bits <= p.width()).then(|| p.masked())
    }

    fn width(self) -> u8 {
        if self.v6 { 128 } else { 32 }
    }

    /// 前缀长度。
    #[must_use]
    pub fn bits(self) -> u8 {
        self.bits
    }

    /// 是否 IPv4。
    #[must_use]
    pub fn is_v4(self) -> bool {
        !self.v6
    }

    /// 网络地址。
    #[must_use]
    pub fn addr(self) -> IpAddr {
        if self.v6 {
            IpAddr::V6(Ipv6Addr::from(self.addr))
        } else {
            // 低 32 位就是 IPv4 地址
            IpAddr::V4(Ipv4Addr::from(u32::try_from(self.addr).unwrap_or(0)))
        }
    }

    fn mask(self) -> u128 {
        let full = if self.v6 {
            u128::MAX
        } else {
            u128::from(u32::MAX)
        };
        let host = full.checked_shr(u32::from(self.bits)).unwrap_or(0);
        full & !host
    }

    fn masked(self) -> Self {
        Self {
            addr: self.addr & self.mask(),
            ..self
        }
    }

    fn with_bits(self, bits: u8) -> Self {
        Self { bits, ..self }.masked()
    }

    /// 前缀是否包含某个地址（族不同不包含）。
    #[must_use]
    pub fn contains(self, ip: IpAddr) -> bool {
        Self::new(ip, self.width())
            .is_some_and(|a| a.v6 == self.v6 && a.addr & self.mask() == self.addr)
    }

    /// 地址先、长度后的顺序（Go `byAddrThenWidth`；IPv4 排在 IPv6 前面）。
    pub(crate) fn addr_key(self) -> (bool, u128, u8) {
        (self.v6, self.addr, self.bits)
    }

    /// 长度先、地址后的顺序（Go `byWidthThenAddr`）。
    fn width_key(self) -> (u8, bool, u128) {
        (self.bits, self.v6, self.addr)
    }

    /// 翻转从最高位起数第 `bit` 位（0 起）。
    pub(crate) fn flip_bit(self, bit: u8) -> Self {
        let shift = u32::from(self.width() - 1 - bit);
        Self {
            addr: self.addr ^ (1u128 << shift),
            ..self
        }
    }
}

impl fmt::Display for Prefix {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{}/{}", self.addr(), self.bits)
    }
}

/// 解析规范写法的前缀（同 Go `netip.ParsePrefix` 加 `parsePrefix` 的检查）：必须带 `/位数`、位数是不带前导零的十进制、
/// 不是 IPv4 映射的 IPv6、主机位为 0。宽度下限由调用方检查。
pub(crate) fn parse(s: &str) -> Result<Prefix, String> {
    let (a, b) = s
        .split_once('/')
        .ok_or_else(|| format!("netip.ParsePrefix({s:?}): no '/'"))?;
    let digits_ok =
        !b.is_empty() && b.bytes().all(|c| c.is_ascii_digit()) && (b == "0" || !b.starts_with('0'));
    let bits: u8 = digits_ok
        .then(|| b.parse().ok())
        .flatten()
        .ok_or_else(|| format!("netip.ParsePrefix({s:?}): bad bits after slash: {b:?}"))?;
    let ip: IpAddr = a
        .parse()
        .map_err(|_| format!("netip.ParsePrefix({s:?}): ParseAddr({a:?}): 地址不合法"))?;
    if let IpAddr::V6(v6) = ip
        && v6.to_ipv4_mapped().is_some()
    {
        return Err("不许用 IPv4 映射的 IPv6 写法".into());
    }
    let raw = match ip {
        IpAddr::V4(a) => Prefix {
            v6: false,
            addr: u128::from(u32::from(a)),
            bits,
        },
        IpAddr::V6(a) => Prefix {
            v6: true,
            addr: u128::from(a),
            bits,
        },
    };
    if bits > raw.width() {
        return Err(format!(
            "netip.ParsePrefix({s:?}): prefix length out of range"
        ));
    }
    if raw != raw.masked() {
        return Err("主机位必须为 0".into());
    }
    Ok(raw)
}

/// 在 kept 里找包含 p（含相等）的那一个前缀；kept 内部互不相交，所以至多一个。
fn ancestor_of<V>(kept: &HashMap<Prefix, V>, p: Prefix) -> Option<Prefix> {
    (0..=p.bits)
        .rev()
        .map(|b| p.with_bits(b))
        .find(|q| kept.contains_key(q))
}

/// 去重并丢掉被别的前缀包含的前缀（并集语义），结果按地址排序。
pub(crate) fn merge(input: &[Prefix]) -> Vec<Prefix> {
    let mut sorted = input.to_vec();
    sorted.sort_by_key(|p| p.width_key());
    let mut kept: HashMap<Prefix, ()> = HashMap::new();
    for p in sorted {
        if ancestor_of(&kept, p).is_none() {
            kept.insert(p, ());
        }
    }
    let mut out: Vec<Prefix> = kept.into_keys().collect();
    out.sort_by_key(|p| p.addr_key());
    out
}

/// 把可能嵌套的丢弃前缀规整成互不相交的元素：每个地址的有效期取覆盖它的所有前缀里最长的。
/// 按宽度从宽到窄处理，所以后到的前缀只会落在已有前缀里面（或与之不相交）：被包含且有效期不更长的丢掉；
/// 有效期更长的，把外层前缀拆成「外层减去它」的若干段（保持外层的有效期）再放它自己。
pub(crate) fn disjoint_deny(input: &[DenyElem]) -> Result<Vec<DenyElem>, BadRules> {
    let mut sorted = input.to_vec();
    sorted.sort_by_key(|e| e.prefix.width_key());
    let mut kept: HashMap<Prefix, Duration> = HashMap::new();
    for e in sorted {
        match ancestor_of(&kept, e.prefix) {
            None => {
                kept.insert(e.prefix, e.ttl);
            }
            // 已被覆盖，且覆盖者封得不比它短
            Some(q) if kept[&q] >= e.ttl => {}
            Some(q) => {
                // 相同前缀也走这里：subtract(q, q) 什么都不剩，等于把有效期换成更长的
                let old = kept.remove(&q).unwrap_or_default();
                for piece in subtract(q, e.prefix) {
                    kept.insert(piece, old);
                }
                kept.insert(e.prefix, e.ttl);
            }
        }
        if kept.len() > MAX_DENY_ELEMENTS {
            return Err(BadRules(format!(
                "规整后的 deny 元素超过 {MAX_DENY_ELEMENTS}（嵌套前缀拆出的段太多）"
            )));
        }
    }
    let mut out: Vec<DenyElem> = kept
        .into_iter()
        .map(|(prefix, ttl)| DenyElem { prefix, ttl })
        .collect();
    out.sort_by_key(|e| e.prefix.addr_key());
    Ok(out)
}

/// outer 去掉 inner 之后剩下的前缀（inner 必须在 outer 里面且更窄）：沿着 inner 的路径从 outer 往下走，每一层留下另一半。
fn subtract(outer: Prefix, inner: Prefix) -> Vec<Prefix> {
    (outer.bits + 1..=inner.bits)
        .map(|b| inner.with_bits(b).flip_bit(b - 1))
        .collect()
}
