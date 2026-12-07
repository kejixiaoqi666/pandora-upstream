//! 目标地址（SOCKS 编码，ATYP 1 / 3 / 4），ss2022 与 VLESS 共用。

use std::net::{IpAddr, SocketAddr};

/// SOCKS 地址（ATYP 1 / 3 / 4）。
#[derive(Debug, Clone, PartialEq, Eq, Hash)]
pub(crate) enum Target {
    Ip(SocketAddr),
    Domain(String, u16),
}

impl Target {
    /// 目标端口。
    pub(crate) fn port(&self) -> u16 {
        match self {
            Self::Ip(a) => a.port(),
            Self::Domain(_, p) => *p,
        }
    }

    /// 解析 buf 开头的地址，返回目标与占用字节数。
    pub(crate) fn parse(buf: &[u8]) -> Option<(Self, usize)> {
        let atyp = *buf.first()?;
        let (t, n) = match atyp {
            1 => {
                let b = buf.get(1..7)?;
                let ip = IpAddr::from([b[0], b[1], b[2], b[3]]);
                (
                    Self::Ip(SocketAddr::new(ip, u16::from_be_bytes([b[4], b[5]]))),
                    7,
                )
            }
            4 => {
                let b = buf.get(1..19)?;
                let mut a = [0u8; 16];
                a.copy_from_slice(&b[..16]);
                let port = u16::from_be_bytes([b[16], b[17]]);
                (Self::Ip(SocketAddr::new(IpAddr::from(a), port)), 19)
            }
            3 => {
                let len = usize::from(*buf.get(1)?);
                let b = buf.get(2..2 + len + 2)?;
                let host = std::str::from_utf8(&b[..len]).ok()?.to_owned();
                if host.is_empty() {
                    return None;
                }
                let port = u16::from_be_bytes([b[len], b[len + 1]]);
                (Self::Domain(host, port), 2 + len + 2)
            }
            _ => return None,
        };
        Some((t, n))
    }

    /// 写成 SOCKS 地址（IP 来源，v4 映射的写成 ATYP 1）。
    pub(crate) fn write_addr(addr: SocketAddr, out: &mut Vec<u8>) {
        let ip = match addr.ip() {
            IpAddr::V6(v6) => v6.to_ipv4_mapped().map_or(IpAddr::V6(v6), IpAddr::V4),
            v4 => v4,
        };
        match ip {
            IpAddr::V4(v4) => {
                out.push(1);
                out.extend_from_slice(&v4.octets());
            }
            IpAddr::V6(v6) => {
                out.push(4);
                out.extend_from_slice(&v6.octets());
            }
        }
        out.extend_from_slice(&addr.port().to_be_bytes());
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn targets() {
        let (t, n) = Target::parse(&[1, 1, 2, 3, 4, 0, 80, 9]).unwrap();
        assert_eq!((t, n), (Target::Ip("1.2.3.4:80".parse().unwrap()), 7));
        let (t, n) = Target::parse(&[3, 1, b'a', 1, 187]).unwrap();
        assert_eq!((t, n), (Target::Domain("a".into(), 443), 5));
        assert!(Target::parse(&[3, 0, 0, 80]).is_none());
        assert!(Target::parse(&[4, 0]).is_none());
        let mut out = Vec::new();
        Target::write_addr("[::ffff:1.2.3.4]:53".parse().unwrap(), &mut out);
        assert_eq!(out, [1, 1, 2, 3, 4, 0, 53]);
    }
}
