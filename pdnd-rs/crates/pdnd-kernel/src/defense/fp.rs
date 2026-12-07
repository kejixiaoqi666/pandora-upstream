//! ClientHello 指纹信号（Go 版 `internal/tlsfp` + `kernel/defense_fp.go`，DEF-601）。
//!
//! REALITY 与 TCP 直连类 TLS 入站在握手前都能拿到 ClientHello 原文：这里算 JA4 风格指纹，判断是否来自已知扫描工具
//! （nmap 实测向量，加两条保守的形状规则），命中就发一条 scanner_fp 信号。信号只进来源评分，不直接丢连接。
//! 输入来自不可信对端：全部按剩余字节检查，不按声明长度分配，任何不合规输入只返回 None，绝不 panic。
//!
//! JA4（FoxIO，TCP 上的 TLS）：
//! a = "t" + 版本两位 + SNI 标志（d / i）+ 套件数两位 + 扩展数两位 + ALPN 首尾字符；
//! b = SHA-256(排序后的套件，4 位小写十六进制，逗号分隔) 前 12 位；
//! c = SHA-256(排序后的扩展（不含 SNI、ALPN）+ "_" + 原顺序签名算法) 前 12 位。GREASE 一律忽略。

use std::fmt::Write as _;
use std::net::SocketAddr;

use sha2::{Digest, Sha256};

use super::config::Mode;
use super::guard::Guard;
use super::signal::Scenario;

const EXT_SERVER_NAME: u16 = 0x0000;
const EXT_ALPN: u16 = 0x0010;
const EXT_SIG_ALGS: u16 = 0x000d;
const EXT_SUPPORTED_VERSIONS: u16 = 0x002b;
const RECORD_HEADER: usize = 5;
const MAX_RECORD: usize = 1 << 14;
/// 拼接跨记录 ClientHello 的上限（同 rustls 的握手消息上限量级）。
const MAX_HELLO: usize = 1 << 16;

const TOOL_NMAP: &str = "nmap";
const TOOL_ENUM: &str = "cipher-enum";
const TOOL_LEGACY: &str = "legacy-probe";
const ENUM_MIN_CIPHERS: usize = 40;
const ENUM_MAX_EXTS: usize = 3;
/// TLS 1.1：协商上限不超过它的 ClientHello 今天只来自探测工具或极老设备。
const LEGACY_MAX_VERSION: u16 = 0x0302;

/// nmap 7.94 实测、形状规则覆盖不到的 ClientHello 的 JA4（向量与 Go 版 testdata 相同）。全都没有 SNI 和 ALPN，
/// 与任何浏览器、sing-box、mihomo、v2ray 一类客户端不会相同。
const KNOWN_SCANNERS: [(&str, &str); 4] = [
    ("t13i130500_f6a34bea2645_193c2c6852e3", TOOL_NMAP),
    ("t13i781000_ab95583b6d39_d41ae481755e", TOOL_NMAP),
    ("t12i050100_7f27215065b1_e5744cedd59f", TOOL_NMAP),
    ("t12i040300_058957366436_c54f48fd7c65", TOOL_NMAP),
];

/// JA4 需要的 ClientHello 字段。
#[derive(Debug, Default)]
pub(crate) struct Hello {
    /// 算上 supported_versions 之后的有效最高版本。
    pub(crate) version: u16,
    pub(crate) has_sni: bool,
    pub(crate) ciphers: Vec<u16>,
    pub(crate) exts: Vec<u16>,
    pub(crate) sig_algs: Vec<u16>,
    /// 第一个 ALPN 协议名原文。
    pub(crate) alpn: Option<Vec<u8>>,
}

struct Reader<'a>(&'a [u8]);

impl<'a> Reader<'a> {
    fn empty(&self) -> bool {
        self.0.is_empty()
    }
    fn take(&mut self, n: usize) -> Option<&'a [u8]> {
        let (a, b) = (self.0.get(..n)?, self.0.get(n..)?);
        self.0 = b;
        Some(a)
    }
    fn u8(&mut self) -> Option<u8> {
        self.take(1).map(|b| b[0])
    }
    fn u16(&mut self) -> Option<u16> {
        self.take(2).map(|b| u16::from_be_bytes([b[0], b[1]]))
    }
    fn vec8(&mut self) -> Option<&'a [u8]> {
        let n = self.u8()?;
        self.take(usize::from(n))
    }
    fn vec16(&mut self) -> Option<&'a [u8]> {
        let n = self.u16()?;
        self.take(usize::from(n))
    }
}

/// RFC 8701 的 GREASE 值（0x0a0a、0x1a1a … 0xfafa）。
pub(crate) fn is_grease(v: u16) -> bool {
    v & 0x0f0f == 0x0a0a && v >> 8 == v & 0xff
}

fn u16_pairs(b: &[u8]) -> impl Iterator<Item = u16> + '_ {
    b.chunks_exact(2).map(|c| u16::from_be_bytes([c[0], c[1]]))
}

/// 从原始字节解析：开头是若干条连续的握手记录（5 字节头），把记录体拼起来再解析 ClientHello。
pub(crate) fn parse_records(raw: &[u8]) -> Option<Hello> {
    let mut r = Reader(raw);
    let mut hs: Vec<u8> = Vec::new();
    loop {
        let head = r.take(RECORD_HEADER)?;
        if head[0] != 0x16 || head[1] != 0x03 {
            return None;
        }
        let n = usize::from(u16::from_be_bytes([head[3], head[4]]));
        if n == 0 || n > MAX_RECORD || hs.len() + n > MAX_HELLO {
            return None;
        }
        hs.extend_from_slice(r.take(n)?);
        // 握手消息头里的长度够了就停
        if hs.len() >= 4 {
            let want =
                4 + (usize::from(hs[1]) << 16 | usize::from(hs[2]) << 8 | usize::from(hs[3]));
            if hs.len() >= want {
                return parse_handshake(&hs);
            }
        }
    }
}

/// 解析一条不带记录头的握手消息（类型 1 + 长度 3 + ClientHello 体）。
pub(crate) fn parse_handshake(b: &[u8]) -> Option<Hello> {
    let mut r = Reader(b);
    if r.u8()? != 1 {
        return None;
    }
    let l = r.take(3)?;
    let n = usize::from(l[0]) << 16 | usize::from(l[1]) << 8 | usize::from(l[2]);
    let mut r = Reader(r.take(n)?);
    let legacy = r.u16()?;
    r.take(32)?;
    if r.vec8()?.len() > 32 {
        return None;
    }
    let suites = r.vec16()?;
    if suites.is_empty() || suites.len() % 2 != 0 {
        return None;
    }
    if r.vec8()?.is_empty() {
        return None;
    }
    let mut h = Hello {
        version: legacy,
        ciphers: u16_pairs(suites).collect(),
        ..Hello::default()
    };
    if r.empty() {
        return Some(h);
    }
    let exts = r.vec16()?;
    if !r.empty() {
        return None;
    }
    let mut er = Reader(exts);
    let mut highest = 0u16;
    while !er.empty() {
        let typ = er.u16()?;
        let data = er.vec16()?;
        h.exts.push(typ);
        match typ {
            EXT_SERVER_NAME => h.has_sni = true,
            EXT_ALPN if h.alpn.is_none() => h.alpn = first_alpn(data),
            EXT_SIG_ALGS if h.sig_algs.is_empty() => h.sig_algs = u16_list(data),
            EXT_SUPPORTED_VERSIONS => highest = highest_version(data, highest),
            _ => {}
        }
    }
    if highest != 0 {
        h.version = highest;
    }
    Some(h)
}

fn first_alpn(data: &[u8]) -> Option<Vec<u8>> {
    let mut r = Reader(data);
    let list = r.vec16()?;
    if !r.empty() {
        return None;
    }
    let name = Reader(list).vec8()?;
    (!name.is_empty()).then(|| name.to_vec())
}

fn u16_list(data: &[u8]) -> Vec<u16> {
    let mut r = Reader(data);
    match r.vec16() {
        Some(l) if l.len() % 2 == 0 => u16_pairs(l).collect(),
        _ => Vec::new(),
    }
}

fn highest_version(data: &[u8], cur: u16) -> u16 {
    let mut r = Reader(data);
    match r.vec8() {
        Some(l) if r.empty() && l.len() % 2 == 0 => {
            u16_pairs(l).filter(|v| !is_grease(*v)).fold(cur, u16::max)
        }
        _ => cur,
    }
}

fn version_str(v: u16) -> &'static str {
    match v {
        0x0304 => "13",
        0x0303 => "12",
        0x0302 => "11",
        0x0301 => "10",
        0x0300 => "s3",
        0x0002 => "s2",
        0xfeff => "d1",
        0xfefd => "d2",
        0xfefc => "d3",
        _ => "00",
    }
}

/// JA4_a 里 ALPN 的两个字符：首个协议名的首尾字符；没有为 "00"；首或尾不是字母数字时取整个名字十六进制的首尾字符。
fn alpn_code(alpn: Option<&[u8]>) -> String {
    let Some(a) = alpn.filter(|a| !a.is_empty()) else {
        return "00".into();
    };
    let (first, last) = (a[0], a[a.len() - 1]);
    if first.is_ascii_alphanumeric() && last.is_ascii_alphanumeric() {
        return format!("{}{}", first as char, last as char);
    }
    let x = hex_of(a);
    format!("{}{}", &x[..1], &x[x.len() - 1..])
}

fn hex_of(b: &[u8]) -> String {
    b.iter()
        .fold(String::with_capacity(b.len() * 2), |mut s, x| {
            let _ = write!(s, "{x:02x}");
            s
        })
}

fn hash12(s: &str) -> String {
    hex_of(&Sha256::digest(s.as_bytes()))[..12].to_string()
}

fn hex_list(vs: impl Iterator<Item = u16>) -> Vec<String> {
    vs.map(|v| format!("{v:04x}")).collect()
}

impl Hello {
    /// 完整 JA4，形如 t13d1516h2_8daaf6152771_02713d6af862。
    pub(crate) fn ja4(&self) -> String {
        let ciphers = hex_list(self.ciphers.iter().copied().filter(|v| !is_grease(*v)));
        let exts = self.exts.iter().filter(|v| !is_grease(**v)).count();
        let mut out = String::with_capacity(36);
        let _ = write!(
            out,
            "t{}{}{:02}{:02}{}_",
            version_str(self.version),
            if self.has_sni { 'd' } else { 'i' },
            ciphers.len().min(99),
            exts.min(99),
            alpn_code(self.alpn.as_deref())
        );
        if ciphers.is_empty() {
            out.push_str("000000000000");
        } else {
            let mut c = ciphers;
            c.sort();
            out.push_str(&hash12(&c.join(",")));
        }
        out.push('_');
        let mut hashed = hex_list(
            self.exts
                .iter()
                .copied()
                .filter(|v| !is_grease(*v) && *v != EXT_SERVER_NAME && *v != EXT_ALPN),
        );
        if hashed.is_empty() {
            out.push_str("000000000000");
        } else {
            hashed.sort();
            let mut s = hashed.join(",");
            if !self.sig_algs.is_empty() {
                s.push('_');
                s.push_str(&hex_list(self.sig_algs.iter().copied()).join(","));
            }
            out.push_str(&hash12(&s));
        }
        out
    }
}

/// 是否来自已知扫描工具：返回工具名。只命中显式列出的指纹或两条形状规则，宁可漏掉也不误伤真实用户。
pub(crate) fn classify(h: &Hello) -> Option<&'static str> {
    let ja4 = h.ja4();
    if let Some((_, tool)) = KNOWN_SCANNERS.iter().find(|(fp, _)| *fp == ja4) {
        return Some(tool);
    }
    structural(h)
}

/// 形状规则：无 SNI 无 ALPN 的套件枚举，以及协商上限不超过 TLS 1.1 的无 SNI 无 ALPN 的 hello。
pub(crate) fn structural(h: &Hello) -> Option<&'static str> {
    if h.has_sni || h.alpn.is_some() {
        return None;
    }
    let ciphers = h.ciphers.iter().filter(|v| !is_grease(**v)).count();
    let exts = h.exts.iter().filter(|v| !is_grease(**v)).count();
    if ciphers >= ENUM_MIN_CIPHERS && exts <= ENUM_MAX_EXTS {
        return Some(TOOL_ENUM);
    }
    if h.version <= LEGACY_MAX_VERSION && h.version != 0 {
        return Some(TOOL_LEGACY);
    }
    None
}

impl Guard {
    /// 看一眼 ClientHello 原文（含记录头）：总开关关着不解析；命中已知扫描工具就记一条 scanner_fp（同 Go observeHello，
    /// 入站标签为空）。观测不能让握手失败，解析失败一律当没看见。
    pub(crate) fn observe_hello(&self, peer: SocketAddr, raw: &[u8]) {
        if self.config().master == Mode::Off {
            return;
        }
        if parse_records(raw).as_ref().and_then(classify).is_some() {
            self.signal(peer, false, Scenario::ScannerFp, "");
        }
    }
}

#[cfg(test)]
#[path = "fp_tests.rs"]
mod tests;
