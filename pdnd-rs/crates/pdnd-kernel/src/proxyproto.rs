//! 可信前置的 PROXY protocol（自家中转入口 → 节点；D6，同 Go 版 `kernel/accept_proxyproto.go`）。
//!
//! 中转入口把所有客户端的连接折成入口自己的地址，节点的防御、设备数、路由来源看到的都是入口。入口端在每条
//! 转发的 TCP 连接前面带一个 PROXY 头（v1 文本或 v2 二进制），节点在这里读出真实客户端地址，之后整条连接的
//! 来源就是真实地址，下游按来源判定的逻辑一行不改。
//!
//! 安全边界（同 Go）：
//! - 只对 `defense.json` 的 `proxy_protocol.from` 网段读头，其他来源的字节一律当协议数据，谁也伪造不了来源；
//! - 可信来源没带头（过渡期）按入口自己的地址照常服务；头非法关连接；
//! - 读头在连接自己的任务里、限时 [`HEADER_TIMEOUT`]，accept 循环不等；同时等头的连接数有上限 [`PENDING_MAX`]。
//!
//! 只有 TCP：UDP 类入口不带 PROXY 头。解析规则对齐 go-proxyproto v0.16.0（Go 版所用）。
//! 与 Go 的差别：用 `peek` 判头，头只按自身长度读走，不需要 Go 的带缓冲包装连接；没带头时一个字节都不消费。

use std::io;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr};
use std::sync::Arc;
use std::sync::atomic::{AtomicU64, AtomicUsize, Ordering};
use std::time::Duration;

use tokio::io::AsyncReadExt;
use tokio::net::TcpStream;

use crate::defense::Guard;
use crate::stats::Stats;

/// 等 PROXY 头的时限：入口一建连就发头，5 秒还不到就是坏掉了。
const HEADER_TIMEOUT: Duration = Duration::from_secs(5);
/// 同时在等头的连接数上限。
const PENDING_MAX: usize = 1024;
/// v2 头地址块加 TLV 的长度上限（go-proxyproto `MaxV2HeaderSize`）。
const V2_MAX_LEN: usize = 4096;
/// v1 头最长 107 字节（含 CRLF）。
const V1_MAX: usize = 107;
/// 头不全时再看一次的间隔（`peek` 对已到的数据立即返回，不睡会空转）。
const PARTIAL_RETRY: Duration = Duration::from_millis(10);

const SIG_V1: &[u8] = b"PROXY";
const SIG_V2: &[u8] = b"\r\n\r\n\0\r\nQUIT\n";

static PENDING: AtomicUsize = AtomicUsize::new(0);
static HEADER_ERRORS: AtomicU64 = AtomicU64::new(0);
static MISSING_LOG: AtomicU64 = AtomicU64::new(0);

/// 一段已到字节的解析结果。
#[derive(Debug, PartialEq, Eq)]
enum Parse {
    /// 不是 PROXY 头：字节原样当协议数据。
    NoHeader,
    /// 还不够判定，等更多字节。
    Need,
    /// 完整的头：长度与真实来源（LOCAL / UNKNOWN / UDP / UNIX 没有可用的 TCP 来源，为 None）。
    Done(usize, Option<SocketAddr>),
    /// 头非法：关连接。
    Bad(&'static str),
}

/// 判断来源是否落在可信前置网段里（`list` 元素按 `地址/前缀` 显示，即防御配置的网段）。
fn trusted_in<N: std::fmt::Display>(ip: IpAddr, list: &[N]) -> bool {
    let ip = ip.to_canonical();
    list.iter().any(|n| {
        let s = n.to_string();
        let Some((a, b)) = s.split_once('/') else {
            return false;
        };
        let (Ok(a), Ok(bits)) = (a.parse::<IpAddr>(), b.parse::<u32>()) else {
            return false;
        };
        match (ip, a) {
            (IpAddr::V4(x), IpAddr::V4(y)) if bits <= 32 => {
                let m = u32::MAX.checked_shl(32 - bits).unwrap_or(0);
                u32::from(x) & m == u32::from(y) & m
            }
            (IpAddr::V6(x), IpAddr::V6(y)) if bits <= 128 => {
                let m = u128::MAX.checked_shl(128 - bits).unwrap_or(0);
                u128::from(x) & m == u128::from(y) & m
            }
            _ => false,
        }
    })
}

/// 来源是否是可信前置（防御层没接或名单为空时都不是）。
fn trusted(peer: SocketAddr, guard: Option<&Guard>) -> bool {
    guard.is_some_and(|g| trusted_in(peer.ip(), &g.config().proxy_protocol_from))
}

/// 新连接进入入站之前调：可信前置的连接读 PROXY 头换成真实来源，其他来源原样返回。
/// `None` 表示连接已关（头非法、超时、等头的连接太多）。要在连接自己的任务里调。
pub(crate) async fn resolve(
    c: TcpStream,
    peer: SocketAddr,
    stats: &Stats,
) -> Option<(TcpStream, SocketAddr)> {
    resolve_with(c, peer, stats.guard()).await
}

async fn resolve_with(
    mut c: TcpStream,
    peer: SocketAddr,
    guard: Option<Arc<Guard>>,
) -> Option<(TcpStream, SocketAddr)> {
    if !trusted(peer, guard.as_deref()) {
        return Some((c, peer));
    }
    let _pending = Pending::take()?;
    match tokio::time::timeout(HEADER_TIMEOUT, read_header(&mut c)).await {
        Ok(Ok(Some(real))) => Some((c, real)),
        Ok(Ok(None)) => Some((c, peer)),
        Ok(Err(e)) => {
            let n = HEADER_ERRORS.fetch_add(1, Ordering::Relaxed) + 1;
            tracing::debug!(err = %e, 累计 = n, "PROXY 头非法，关连接");
            None
        }
        Err(_) => {
            HEADER_ERRORS.fetch_add(1, Ordering::Relaxed);
            tracing::debug!("等 PROXY 头超时，关连接");
            None
        }
    }
}

/// 等头连接的名额，丢弃时归还。
struct Pending;

impl Pending {
    fn take() -> Option<Self> {
        if PENDING.fetch_add(1, Ordering::AcqRel) >= PENDING_MAX {
            PENDING.fetch_sub(1, Ordering::AcqRel);
            return None;
        }
        Some(Self)
    }
}

impl Drop for Pending {
    fn drop(&mut self) {
        PENDING.fetch_sub(1, Ordering::AcqRel);
    }
}

/// 看头、读走头。`Ok(Some)` 是真实来源，`Ok(None)` 是没带头或头里没有客户端地址（按前置地址服务）。
async fn read_header(c: &mut TcpStream) -> io::Result<Option<SocketAddr>> {
    let mut buf = vec![0u8; 16 + V2_MAX_LEN];
    loop {
        let n = c.peek(&mut buf).await?;
        if n == 0 {
            // 对端没说话就关了：同 Go（Peek 读到 EOF 当没带头），交给下游按普通连接收尾
            return Ok(None);
        }
        match parse(&buf[..n]) {
            Parse::NoHeader => {
                warn_missing();
                return Ok(None);
            }
            Parse::Need => tokio::time::sleep(PARTIAL_RETRY).await,
            Parse::Done(len, src) => {
                c.read_exact(&mut buf[..len]).await?;
                return Ok(src);
            }
            Parse::Bad(why) => return Err(io::Error::new(io::ErrorKind::InvalidData, why)),
        }
    }
}

fn warn_missing() {
    let n = MISSING_LOG.fetch_add(1, Ordering::Relaxed) + 1;
    if n == 1 || n % 1000 == 0 {
        tracing::warn!(
            累计 = n,
            "可信前置的连接没带 PROXY 头，按前置自己的地址服务"
        );
    }
}

/// 解析已到的字节（同 go-proxyproto `Read`：首字节不是 `P` / `\r` 直接判没带头）。
fn parse(b: &[u8]) -> Parse {
    match b.first() {
        Some(b'P' | b'\r') => {}
        Some(_) => return Parse::NoHeader,
        None => return Parse::Need,
    }
    if b[0] == b'P' {
        if b.len() < SIG_V1.len() {
            return prefix_or_no(b, SIG_V1);
        }
        if b.starts_with(SIG_V1) {
            return parse_v1(b);
        }
        return Parse::NoHeader;
    }
    if b.len() < SIG_V2.len() {
        return prefix_or_no(b, SIG_V2);
    }
    if b.starts_with(SIG_V2) {
        return parse_v2(b);
    }
    Parse::NoHeader
}

/// 字节还不够签名长：是签名前缀就等，否则已经能判定没带头。
fn prefix_or_no(b: &[u8], sig: &[u8]) -> Parse {
    if sig.starts_with(b) {
        Parse::Need
    } else {
        Parse::NoHeader
    }
}

fn parse_v1(b: &[u8]) -> Parse {
    let window = &b[..b.len().min(V1_MAX)];
    let Some(lf) = window.iter().position(|&x| x == b'\n') else {
        return if b.len() >= V1_MAX {
            Parse::Bad("PROXY v1 header too long")
        } else {
            Parse::Need
        };
    };
    let len = lf + 1;
    if lf == 0 || b[lf - 1] != b'\r' {
        return Parse::Bad("PROXY v1 header must end with CRLF");
    }
    let Ok(line) = std::str::from_utf8(&b[..lf - 1]) else {
        return Parse::Bad("PROXY v1 header is not text");
    };
    let tokens: Vec<&str> = line.split(' ').collect();
    if tokens[0] != "PROXY" {
        return Parse::Bad("PROXY v1 bad signature");
    }
    let v6 = match tokens.get(1) {
        Some(&"TCP4") => false,
        Some(&"TCP6") => true,
        // UNKNOWN：前置自己的连接，之后到 CRLF 的内容一律忽略
        Some(&"UNKNOWN") => return Parse::Done(len, None),
        _ => return Parse::Bad("PROXY v1 bad address family"),
    };
    if tokens.len() != 6 {
        return Parse::Bad("PROXY v1 bad address family");
    }
    let (Some(src), Some(_dst)) = (v1_ip(tokens[2], v6), v1_ip(tokens[3], v6)) else {
        return Parse::Bad("PROXY v1 invalid address");
    };
    let (Some(sport), Some(_dport)) = (v1_port(tokens[4]), v1_port(tokens[5])) else {
        return Parse::Bad("PROXY v1 invalid port");
    };
    Parse::Done(len, Some(SocketAddr::new(src.to_canonical(), sport)))
}

/// v1 地址：TCP4 只认 IPv4，TCP6 只认 IPv6 写法（含 `::ffff:` 映射；不带 zone，std 本就不认）。
fn v1_ip(s: &str, v6: bool) -> Option<IpAddr> {
    if v6 {
        s.parse::<Ipv6Addr>().ok().map(IpAddr::V6)
    } else {
        s.parse::<Ipv4Addr>().ok().map(IpAddr::V4)
    }
}

/// v1 端口：1–5 位十进制，不带符号与前导零。
fn v1_port(s: &str) -> Option<u16> {
    if s.is_empty() || !s.bytes().all(|c| c.is_ascii_digit()) || (s.len() > 1 && s.starts_with('0'))
    {
        return None;
    }
    s.parse().ok()
}

fn parse_v2(b: &[u8]) -> Parse {
    if b.len() < 16 {
        return Parse::Need;
    }
    let local = match b[12] {
        0x20 => true,
        0x21 => false,
        _ => return Parse::Bad("PROXY v2 unsupported version or command"),
    };
    let fam = b[13];
    // 规范 2.2 列出的组合：UNSPEC、TCP/UDP over IPv4/IPv6、UNIX stream/dgram
    if !matches!(fam, 0x00 | 0x11 | 0x12 | 0x21 | 0x22 | 0x31 | 0x32) {
        return Parse::Bad("PROXY v2 unsupported address family");
    }
    if fam == 0x00 && !local {
        return Parse::Bad("PROXY v2 unsupported address family");
    }
    let len = usize::from(u16::from_be_bytes([b[14], b[15]]));
    let min = match fam >> 4 {
        1 => 12,
        2 => 36,
        3 => 216,
        _ => 0,
    };
    if len > V2_MAX_LEN {
        return Parse::Bad("PROXY v2 invalid length");
    }
    if len < min && !local {
        return Parse::Bad("PROXY v2 invalid length");
    }
    if b.len() < 16 + len {
        return Parse::Need;
    }
    if local || len < min {
        // LOCAL：前置自己发起的连接（健康检查），地址块只是信息，不能当客户端地址
        return Parse::Done(16 + len, None);
    }
    let a = &b[16..];
    let src = match fam {
        0x11 => {
            let ip = Ipv4Addr::new(a[0], a[1], a[2], a[3]);
            Some(SocketAddr::new(
                IpAddr::V4(ip),
                u16::from_be_bytes([a[8], a[9]]),
            ))
        }
        0x21 => {
            let mut o = [0u8; 16];
            o.copy_from_slice(&a[..16]);
            let ip = IpAddr::V6(Ipv6Addr::from(o)).to_canonical();
            Some(SocketAddr::new(ip, u16::from_be_bytes([a[32], a[33]])))
        }
        // UDP 与 UNIX 族：Go 版只认 TCP 地址，按前置地址服务
        _ => None,
    };
    Parse::Done(16 + len, src)
}

#[cfg(test)]
#[path = "proxyproto_tests.rs"]
mod tests;
