//! 直连出站，默认拒绝回环、内网与保留地址（Go 版 `outbound/private_guard.go` 同一张表）。

use std::io;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr};
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::Duration;

use tokio::net::{TcpStream, UdpSocket};

use crate::target::Target;

static BLOCK_PRIVATE: AtomicBool = AtomicBool::new(true);
const DIAL_TIMEOUT: Duration = Duration::from_secs(10);

/// 是否拦私网目标（缺省拦；本机验收与测试里关掉）。
pub fn set_block_private_destinations(block: bool) {
    BLOCK_PRIVATE.store(block, Ordering::Relaxed);
}

fn in_v4(ip: Ipv4Addr, net: [u8; 4], bits: u32) -> bool {
    let mask = if bits == 0 {
        0
    } else {
        u32::MAX << (32 - bits)
    };
    u32::from(ip) & mask == u32::from(Ipv4Addr::from(net)) & mask
}

fn in_v6(ip: Ipv6Addr, net: Ipv6Addr, bits: u32) -> bool {
    let mask = if bits == 0 {
        0
    } else {
        u128::MAX << (128 - bits)
    };
    u128::from(ip) & mask == u128::from(net) & mask
}

fn is_private(ip: IpAddr) -> bool {
    const V4: [([u8; 4], u32); 14] = [
        ([0, 0, 0, 0], 8),
        ([10, 0, 0, 0], 8),
        ([100, 64, 0, 0], 10),
        ([127, 0, 0, 0], 8),
        ([169, 254, 0, 0], 16),
        ([172, 16, 0, 0], 12),
        ([192, 0, 0, 0], 24),
        ([192, 0, 2, 0], 24),
        ([192, 88, 99, 0], 24),
        ([192, 168, 0, 0], 16),
        ([198, 18, 0, 0], 15),
        ([198, 51, 100, 0], 24),
        ([203, 0, 113, 0], 24),
        ([224, 0, 0, 0], 3),
    ];
    match ip {
        IpAddr::V4(v4) => V4.iter().any(|&(n, b)| in_v4(v4, n, b)),
        IpAddr::V6(v6) => {
            if let Some(v4) = v6.to_ipv4_mapped() {
                return is_private(IpAddr::V4(v4));
            }
            in_v6(v6, Ipv6Addr::UNSPECIFIED, 127)
                || in_v6(v6, "fc00::".parse().expect("常量"), 7)
                || in_v6(v6, "fe80::".parse().expect("常量"), 10)
                || in_v6(v6, "ff00::".parse().expect("常量"), 8)
        }
    }
}

pub(crate) fn blocked(addr: &SocketAddr) -> bool {
    BLOCK_PRIVATE.load(Ordering::Relaxed) && is_private(addr.ip())
}

fn private_err() -> io::Error {
    io::Error::new(
        io::ErrorKind::PermissionDenied,
        "目标是回环、内网或保留地址，默认拒绝",
    )
}

/// 域名解析策略（出站 settings 的 `domain_strategy`）。缺省先 IPv4：有 v6 的机器上系统常先给 v6，
/// 入口是 v4、出口却成了 v6，有些站点对 v6 段的判定不同。prefer 系是先试一族、不通再试另一族；only 系是硬性限定。
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub(crate) enum Strategy {
    #[default]
    PreferV4,
    PreferV6,
    V4Only,
    V6Only,
}

impl Strategy {
    pub(crate) fn parse(s: &str) -> Result<Self, String> {
        match s.to_ascii_lowercase().as_str() {
            "" | "prefer_ipv4" => Ok(Self::PreferV4),
            "prefer_ipv6" => Ok(Self::PreferV6),
            "ipv4_only" => Ok(Self::V4Only),
            "ipv6_only" => Ok(Self::V6Only),
            other => Err(format!("不认识的 domain_strategy {other:?}")),
        }
    }
}

/// 直连拨号的参数：解析策略与绑定的源 IP（`send_through`）。
/// 绑了源 IP 只按它的地址族拨：域名只留这一族的地址，IP 目标族不同直接报错。
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub(crate) struct Direct {
    pub(crate) strategy: Strategy,
    pub(crate) source: Option<IpAddr>,
}

fn is_v4(ip: IpAddr) -> bool {
    ip.to_canonical().is_ipv4()
}

impl Direct {
    /// 解析并按策略排序。`guard` 为真时去掉私网地址（用户给的目标），全被拦就报错。
    pub(crate) async fn addrs(&self, t: &Target, guard: bool) -> io::Result<Vec<SocketAddr>> {
        let all: Vec<SocketAddr> = match t {
            Target::Ip(a) => {
                if let Some(src) = self.source
                    && is_v4(src) != is_v4(a.ip())
                {
                    return Err(io::Error::other(format!(
                        "源 IP {src} 与目标 {} 的地址族不同",
                        a.ip()
                    )));
                }
                vec![*a]
            }
            Target::Domain(h, p) => {
                let only = match (self.source, self.strategy) {
                    (Some(src), _) => Some(is_v4(src)),
                    (None, Strategy::V4Only) => Some(true),
                    (None, Strategy::V6Only) => Some(false),
                    (None, _) => None,
                };
                let found: Vec<SocketAddr> = tokio::net::lookup_host((h.as_str(), *p))
                    .await?
                    .filter(|a| only.is_none_or(|v4| is_v4(a.ip()) == v4))
                    .collect();
                // 稳定分组而不是排序：同一族内保持解析返回的顺序
                let first_v4 = self.strategy != Strategy::PreferV6;
                let (mut first, second): (Vec<_>, Vec<_>) =
                    found.into_iter().partition(|a| is_v4(a.ip()) == first_v4);
                first.extend(second);
                first
            }
        };
        let ok: Vec<SocketAddr> = if guard {
            all.iter().copied().filter(|a| !blocked(a)).collect()
        } else {
            all.clone()
        };
        if ok.is_empty() {
            return Err(if all.is_empty() {
                io::Error::new(io::ErrorKind::NotFound, "解析不到地址")
            } else {
                private_err()
            });
        }
        Ok(ok)
    }

    async fn connect(&self, a: SocketAddr) -> io::Result<TcpStream> {
        let Some(src) = self.source else {
            return TcpStream::connect(a).await;
        };
        let sock = if a.is_ipv4() {
            tokio::net::TcpSocket::new_v4()?
        } else {
            tokio::net::TcpSocket::new_v6()?
        };
        let src = match (src.to_canonical(), a.is_ipv4()) {
            // 目标是映射地址的 v6 socket：源也写成映射地址
            (IpAddr::V4(v4), false) => IpAddr::V6(v4.to_ipv6_mapped()),
            (ip, _) => ip,
        };
        sock.bind(SocketAddr::new(src, 0))?;
        sock.connect(a).await
    }

    /// 直连 TCP：按顺序逐个试（多 A 记录里恰好有一个坏的是常态）。
    pub(crate) async fn dial(&self, t: &Target, guard: bool) -> io::Result<TcpStream> {
        let mut last = None;
        for a in self.addrs(t, guard).await? {
            match tokio::time::timeout(DIAL_TIMEOUT, self.connect(a)).await {
                Ok(Ok(s)) => {
                    let _ = s.set_nodelay(true);
                    return Ok(s);
                }
                Ok(Err(e)) => last = Some(e),
                Err(_) => last = Some(io::Error::new(io::ErrorKind::TimedOut, "连接超时")),
            }
        }
        Err(last.unwrap_or_else(|| io::Error::other("无地址可连")))
    }
}

/// 不经分流的直连 TCP（回落站、握手服务器这类管理员配的地址以外的内部用途）。
pub(crate) async fn dial_tcp(t: &Target) -> io::Result<TcpStream> {
    Direct::default().dial(t, true).await
}

/// 绑一个双栈的上游 socket（IPv4 目标按映射地址发）。
pub(crate) fn bind_upstream() -> io::Result<UdpSocket> {
    let s = socket2::Socket::new(
        socket2::Domain::IPV6,
        socket2::Type::DGRAM,
        Some(socket2::Protocol::UDP),
    )?;
    s.set_only_v6(false)?;
    s.set_nonblocking(true)?;
    s.bind(&SocketAddr::new(IpAddr::V6(Ipv6Addr::UNSPECIFIED), 0).into())?;
    UdpSocket::from_std(s.into())
}

/// IPv4 目标换成映射地址（双栈上游 socket 发送用）。
pub(crate) fn to_v6(a: SocketAddr) -> SocketAddr {
    match a.ip() {
        IpAddr::V4(v4) => SocketAddr::new(IpAddr::V6(v4.to_ipv6_mapped()), a.port()),
        IpAddr::V6(_) => a,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn private_table() {
        for s in [
            "127.0.0.1",
            "10.1.1.1",
            "172.31.0.1",
            "192.168.1.1",
            "100.64.0.1",
            "::1",
            "::",
            "fd00::1",
            "fe80::1",
            "::ffff:10.0.0.1",
            "224.0.0.1",
        ] {
            assert!(is_private(s.parse().unwrap()), "{s}");
        }
        for s in [
            "1.1.1.1",
            "8.8.8.8",
            "172.32.0.1",
            "2001:4860::8888",
            "::ffff:1.1.1.1",
        ] {
            assert!(!is_private(s.parse().unwrap()), "{s}");
        }
    }
}
