//! VLESS 请求头：`ver(0) | uuid[16] | addons_len | addons | cmd | port | atyp | addr`，
//! 与 Go 版 `kernel/vless_request.go`、`vless_flow.go` 同口径。

use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr};

use crate::target::Target;

pub(crate) const CMD_TCP: u8 = 1;
pub(crate) const CMD_UDP: u8 = 2;
pub(crate) const CMD_MUX: u8 = 3;

const FLOW_VISION: &str = "xtls-rprx-vision";
const FLOW_VISION_UDP443: &str = "xtls-rprx-vision-udp443";
const MAX_FLOW_LEN: usize = 64;
/// 请求头上限：1+16+1+255+1+2+1+1+255。
pub(crate) const MAX_HEADER: usize = 600;

pub(crate) struct Request {
    pub(crate) uuid: [u8; 16],
    pub(crate) vision: bool,
    pub(crate) cmd: u8,
    /// mux 没有目标地址。
    pub(crate) target: Option<Target>,
    /// VMess 已认证请求的 body 参数（vless / trojan 为 None）。
    pub(crate) vmess: Option<Box<super::vmess::Body>>,
    /// 拨通目标后先回给客户端的应答（socks / http 代理用；其他协议为空）。
    pub(crate) reply: Vec<u8>,
}

/// 解析结果：`Ok(None)` 表示还要再读。
pub(crate) fn parse(b: &[u8]) -> Result<Option<(Request, usize)>, String> {
    let need = |n: usize| b.len() < n;
    if need(18) {
        return Ok(None);
    }
    if b[0] != 0 {
        return Err(format!("vless 版本 {} 不支持", b[0]));
    }
    let uuid: [u8; 16] = b[1..17].try_into().expect("16 字节");
    let alen = usize::from(b[17]);
    let mut i = 18 + alen;
    if need(i + 1) {
        return Ok(None);
    }
    let flow = parse_flow(&b[18..i])?;
    let vision = match flow.as_str() {
        "" => false,
        FLOW_VISION | FLOW_VISION_UDP443 => true,
        "xtls-rprx-direct" | "xtls-rprx-splice" => {
            return Err(format!(
                "vless flow {flow:?} 是已废弃的 XTLS 早期方案，请改用 {FLOW_VISION}"
            ));
        }
        other => return Err(format!("vless flow {other:?} 不支持")),
    };
    let cmd = b[i];
    i += 1;
    let target = match cmd {
        CMD_MUX => None,
        CMD_TCP | CMD_UDP => match parse_addr(&b[i..])? {
            None => return Ok(None),
            Some((t, n)) => {
                i += n;
                Some(t)
            }
        },
        other => return Err(format!("vless 命令 {other} 不支持")),
    };
    Ok(Some((
        Request {
            uuid,
            vision,
            cmd,
            target,
            vmess: None,
            reply: Vec::new(),
        },
        i,
    )))
}

/// VLESS / mux 地址：`port(u16) | atyp(1 v4 / 2 域名 / 3 v6) | addr`，返回目标与占用字节；`Ok(None)` 表示还要再读。
pub(crate) fn parse_addr(b: &[u8]) -> Result<Option<(Target, usize)>, String> {
    let need = |n: usize| b.len() < n;
    if need(3) {
        return Ok(None);
    }
    let port = u16::from_be_bytes([b[0], b[1]]);
    let t = match b[2] {
        1 => {
            if need(7) {
                return Ok(None);
            }
            let ip: [u8; 4] = b[3..7].try_into().expect("4 字节");
            (
                Target::Ip(SocketAddr::new(Ipv4Addr::from(ip).into(), port)),
                7,
            )
        }
        3 => {
            if need(19) {
                return Ok(None);
            }
            let ip: [u8; 16] = b[3..19].try_into().expect("16 字节");
            (
                Target::Ip(SocketAddr::new(Ipv6Addr::from(ip).into(), port)),
                19,
            )
        }
        2 => {
            if need(4) {
                return Ok(None);
            }
            let n = usize::from(b[3]);
            if need(4 + n) {
                return Ok(None);
            }
            let host =
                std::str::from_utf8(&b[4..4 + n]).map_err(|_| "vless 域名不是 UTF-8".to_owned())?;
            if host.is_empty() {
                return Err("vless 域名为空".into());
            }
            // 域名里是 IP 字面量时按 IP 走（同 Go 版）
            let t = match host.parse() {
                Ok(ip) => Target::Ip(SocketAddr::new(ip, port)),
                Err(_) => Target::Domain(host.to_owned(), port),
            };
            (t, 4 + n)
        }
        other => return Err(format!("vless 地址类型 {other} 不支持")),
    };
    Ok(Some(t))
}

/// 写成 VLESS / mux 地址（端口在前；v4 映射的写成 v4）。
pub(crate) fn write_addr(addr: SocketAddr, out: &mut Vec<u8>) {
    out.extend_from_slice(&addr.port().to_be_bytes());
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
            out.push(3);
            out.extend_from_slice(&v6.octets());
        }
    }
}

/// addons（protobuf）里取 Flow（字段 1）；Seed 与未知字段跳过。
fn parse_flow(mut b: &[u8]) -> Result<String, String> {
    let mut flow = String::new();
    while !b.is_empty() {
        let (tag, n) = varint(b).ok_or("vless addons 截断")?;
        b = &b[n..];
        if tag & 7 != 2 {
            return Err(format!(
                "vless addons 字段 {} 线型 {} 不支持",
                tag >> 3,
                tag & 7
            ));
        }
        let (len, n) = varint(b).ok_or("vless addons 截断")?;
        b = &b[n..];
        let len = usize::try_from(len)
            .ok()
            .filter(|l| *l <= b.len())
            .ok_or("vless addons 截断")?;
        let (v, rest) = b.split_at(len);
        b = rest;
        if tag >> 3 == 1 {
            if v.len() > MAX_FLOW_LEN {
                return Err(format!("vless flow 过长（{} 字节）", v.len()));
            }
            flow = std::str::from_utf8(v)
                .map_err(|_| "vless flow 不是合法 UTF-8".to_owned())?
                .to_owned();
        }
    }
    Ok(flow)
}

fn varint(b: &[u8]) -> Option<(u64, usize)> {
    let mut v = 0u64;
    for (i, x) in b.iter().enumerate().take(10) {
        v |= u64::from(x & 0x7f) << (7 * i);
        if x & 0x80 == 0 {
            return Some((v, i + 1));
        }
    }
    None
}

#[cfg(test)]
mod tests {
    use super::*;

    fn header(addons: &[u8], cmd: u8, addr: &[u8]) -> Vec<u8> {
        let mut b = vec![0u8];
        b.extend_from_slice(&[7u8; 16]);
        b.push(u8::try_from(addons.len()).unwrap());
        b.extend_from_slice(addons);
        b.push(cmd);
        b.extend_from_slice(addr);
        b
    }

    #[test]
    fn parses() {
        let mut flow = vec![0x0a, 16];
        flow.extend_from_slice(FLOW_VISION.as_bytes());
        let mut h = header(
            &flow,
            CMD_TCP,
            &[1, 187, 2, 7, b'a', b'.', b'c', b'o', b'm', b'.', b'x'],
        );
        h.extend_from_slice(b"rest");
        // 逐字节喂：不够就要求再读
        for n in 0..h.len() - 4 {
            assert!(parse(&h[..n]).unwrap().is_none(), "前 {n} 字节");
        }
        let (r, used) = parse(&h).unwrap().unwrap();
        assert!(r.vision);
        assert_eq!(r.uuid, [7; 16]);
        assert_eq!(&h[used..], b"rest");
        assert!(matches!(r.target, Some(Target::Domain(ref d, 443)) if d == "a.com.x"));

        let (r, _) = parse(&header(&[], CMD_UDP, &[0, 53, 1, 8, 8, 8, 8]))
            .unwrap()
            .unwrap();
        assert!(!r.vision && r.cmd == CMD_UDP);
        assert!(matches!(r.target, Some(Target::Ip(a)) if a == "8.8.8.8:53".parse().unwrap()));

        let mut a = Vec::new();
        write_addr("[::ffff:8.8.4.4]:53".parse().unwrap(), &mut a);
        assert_eq!(a, [0, 53, 1, 8, 8, 4, 4]);
        a.clear();
        write_addr("[2001:db8::1]:443".parse().unwrap(), &mut a);
        let (t, n) = parse_addr(&a).unwrap().unwrap();
        assert_eq!(
            (t, n),
            (Target::Ip("[2001:db8::1]:443".parse().unwrap()), 19)
        );

        let (r, used) = parse(&header(&[], CMD_MUX, &[])).unwrap().unwrap();
        assert!(r.target.is_none() && used == 19);

        assert!(
            parse(&header(
                &[0x0a, 3, b'b', b'a', b'd'],
                CMD_TCP,
                &[0, 1, 1, 1, 1, 1, 1]
            ))
            .is_err()
        );
        assert!(parse(&header(&[0x08, 1], CMD_TCP, &[0, 1, 1, 1, 1, 1, 1])).is_err());
        assert!(parse(&header(&[], 9, &[])).is_err());
        assert!(parse(&[1; 20]).is_err());
    }
}
