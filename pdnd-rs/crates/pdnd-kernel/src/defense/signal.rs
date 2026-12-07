//! 信号目录（同 Go 版 `kernel/defense_signal.go`）。
//!
//! 每个入站的连接失败都经过 [`crate::connerr::Sink::report`] 这一个漏斗，信号在那里统一产生，
//! 各协议不另写按 IP 的计数。场景编号固定（写进上报协议后只能追加），权重集中在这里。

use std::error::Error;
use std::fmt;
use std::io;
use std::net::{IpAddr, Ipv6Addr};

use crate::connerr::{self, Category, Stage};

/// 信号场景，编号同 Go `Scenario`。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum Scenario {
    /// REALITY 认证判定前被拒（探测、错 SNI、错公钥、明文 HTTP）。
    RealityReject = 1,
    /// TLS 握手失败、第一条记录不像 TLS。
    TlsGarbage,
    /// 握手中途被对端重置或截断。
    HandshakeReset,
    /// 握手超时。
    SlowHandshake,
    /// 握手之后协议层读不出合法请求。
    ProtocolGarbage,
    /// 凭据不对（UUID、密码、PSK、token）。
    AuthFail,
    /// 重放过滤命中。
    ReplayHit,
    /// 回落通道撞上字节上限。
    FallbackAbuse,
    /// 同一来源在短时间内对多个入站失败。
    MultiPort,
    /// 握手并发超限被拒（记录处置本身，不加分）。
    HandshakeThrottled,
    /// 内核层助手判定的端口扫描来源。
    SynScan = 11,
    /// ClientHello 指纹像已知扫描器。
    ScannerFp = 12,
}

/// 场景个数（含编号 0 的 none，计数数组按 Go 的编号开）。
pub(crate) const SCENARIOS: usize = 13;

impl Scenario {
    /// 一次信号加多少分（Go `scenarioWeights`）。
    pub(crate) fn weight(self) -> f64 {
        match self {
            Self::RealityReject | Self::TlsGarbage | Self::ProtocolGarbage => 1.0,
            Self::HandshakeReset | Self::SlowHandshake => 0.5,
            Self::AuthFail => 2.0,
            Self::ReplayHit => 5.0,
            Self::FallbackAbuse => 10.0,
            Self::MultiPort => 15.0,
            Self::HandshakeThrottled => 0.0,
            Self::SynScan => 30.0,
            Self::ScannerFp => 15.0,
        }
    }
}

/// 把一条连接失败映射成场景（Go `scenarioFor`）。不是敌意行为的（名额已满、上游不通）返回 None。
pub(crate) fn scenario_for(stage: Stage, cat: Category, err: &io::Error) -> Option<Scenario> {
    // 转给 dest 的（RealityRejected）和读 ClientHello 就失败的（REALITY 侧挂了子原因）都算（同 Go 的 RejectedError）
    if connerr::find::<RealityRejected>(err) || connerr::find::<pdnd_reality::Rejected>(err) {
        return Some(Scenario::RealityReject);
    }
    if connerr::find::<Throttled>(err) {
        return Some(Scenario::HandshakeThrottled);
    }
    Some(match cat {
        Category::Limit | Category::Upstream => return None,
        Category::Auth if connerr::find::<Replayed>(err) => Scenario::ReplayHit,
        Category::Auth => Scenario::AuthFail,
        Category::Timeout => Scenario::SlowHandshake,
        Category::Reset | Category::Truncated => Scenario::HandshakeReset,
        _ if stage == Stage::Tls => Scenario::TlsGarbage,
        _ => Scenario::ProtocolGarbage,
    })
}

/// 来源键：IPv4（含映射地址）单地址、IPv6 取 /64（与设备口径一致）。
pub(crate) fn key(ip: IpAddr) -> IpAddr {
    match ip.to_canonical() {
        IpAddr::V6(v6) => {
            let s = v6.segments();
            IpAddr::V6(Ipv6Addr::new(s[0], s[1], s[2], s[3], 0, 0, 0, 0))
        }
        v4 @ IpAddr::V4(_) => v4,
    }
}

/// 入站标签的 FNV-1a（Go `tagHash`），用来数「碰了几个不同入站」。
pub(crate) fn tag_hash(tag: &str) -> u32 {
    tag.bytes().fold(2_166_136_261u32, |h, c| {
        (h ^ u32::from(c)).wrapping_mul(16_777_619)
    })
}

/// 重放命中（Go `base.MarkReplay`）：文本不变、仍归 auth，漏斗按类型认成 replay_hit。
#[derive(Debug)]
struct Replayed(&'static str);

impl fmt::Display for Replayed {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.0)
    }
}

impl Error for Replayed {}

/// 重放过滤命中的认证失败。
pub(crate) fn replayed(msg: &'static str) -> io::Error {
    connerr::mark(Category::Auth, Replayed(msg))
}

/// REALITY 认证判定前被拒（Go `reality.RejectedError`）：文本、kind 与错误链照旧，归类看里层。
#[derive(Debug)]
struct RealityRejected(io::Error);

impl fmt::Display for RealityRejected {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        fmt::Display::fmt(&self.0, f)
    }
}

impl Error for RealityRejected {
    fn source(&self) -> Option<&(dyn Error + 'static)> {
        Some(&self.0)
    }
}

/// 把 REALITY 转去 dest 的原因标成 reality_reject。
pub(crate) fn reality_reject(why: io::Error) -> io::Error {
    io::Error::new(why.kind(), RealityRejected(why))
}

/// 握手并发超限（Go `errSourceThrottled`）。
#[derive(Debug)]
struct Throttled;

impl fmt::Display for Throttled {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("source throttled: too many concurrent handshakes")
    }
}

impl Error for Throttled {}

/// 握手名额超限时上报的错误；调用方照常关连接。
pub(crate) fn throttled() -> io::Error {
    io::Error::other(Throttled)
}
