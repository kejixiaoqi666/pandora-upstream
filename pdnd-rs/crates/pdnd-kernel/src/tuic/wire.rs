//! TUIC v5 线格式：命令头、地址、UDP 包的编解码、分片与重组（同 Go `internal/nativewire/tuic`）。

use std::io;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr};

use bytes::Bytes;
use tokio::io::{AsyncRead, AsyncReadExt};

use crate::target::Target;

pub(crate) const VERSION: u8 = 5;
pub(crate) const CMD_AUTHENTICATE: u8 = 0;
pub(crate) const CMD_CONNECT: u8 = 1;
pub(crate) const CMD_PACKET: u8 = 2;
pub(crate) const CMD_DISSOCIATE: u8 = 3;
pub(crate) const CMD_HEARTBEAT: u8 = 4;

/// 认证命令在头两字节之后的长度：UUID 16 + token 32。
pub(crate) const AUTH_BODY: usize = 16 + 32;

const ADDR_DOMAIN: u8 = 0x00;
const ADDR_V4: u8 = 0x01;
const ADDR_V6: u8 = 0x02;
const ADDR_NONE: u8 = 0xff;

/// UDP 包在地址之前的定长部分：VER CMD ASSOC(2) PKT(2) TOTAL FRAG SIZE(2)。
const PACKET_FIXED: usize = 10;
/// 单向流上一个 UDP 包的最大长度（定长头 + 最长域名地址 + 最大负载）。
pub(crate) const STREAM_PACKET_MAX: usize = PACKET_FIXED + 2 + 255 + 2 + 65535;
/// 重组器同时记的包数（同 Go）。
const DEFRAG_SLOTS: usize = 16;

/// 16 字节 UUID → 带连字符的小写写法（用户表的键，也是 token 的口令）。
pub(crate) fn uuid_str(b: &[u8; 16]) -> String {
    use std::fmt::Write;
    let mut s = String::with_capacity(36);
    for (i, x) in b.iter().enumerate() {
        if matches!(i, 4 | 6 | 8 | 10) {
            s.push('-');
        }
        let _ = write!(s, "{x:02x}");
    }
    s
}

/// 域名字面是 IP 的按 IP 算；IPv6 里的 4in6 拆成 IPv4。
fn ip_target(ip: IpAddr, port: u16) -> Target {
    Target::Ip(SocketAddr::new(ip.to_canonical(), port))
}

fn domain_target(host: &[u8], port: u16) -> Option<Target> {
    let host = std::str::from_utf8(host).ok()?;
    Some(match host.parse::<IpAddr>() {
        Ok(ip) => ip_target(ip, port),
        Err(_) => Target::Domain(host.to_owned(), port),
    })
}

/// 解析 buf 开头的地址，返回（目标，占用字节数）。目标为 None 表示「无地址」（0xff）或空域名（都不带端口）。
/// 外层 None 是格式错或长度不够。
pub(crate) fn parse_addr(buf: &[u8]) -> Option<(Option<Target>, usize)> {
    let port = |b: &[u8]| u16::from_be_bytes([b[0], b[1]]);
    match *buf.first()? {
        ADDR_NONE => Some((None, 1)),
        ADDR_DOMAIN => {
            let len = usize::from(*buf.get(1)?);
            if len == 0 {
                return Some((None, 2));
            }
            let b = buf.get(2..2 + len + 2)?;
            Some((domain_target(&b[..len], port(&b[len..])), 2 + len + 2))
        }
        ADDR_V4 => {
            let b = buf.get(1..7)?;
            let ip = Ipv4Addr::new(b[0], b[1], b[2], b[3]);
            Some((Some(ip_target(ip.into(), port(&b[4..]))), 7))
        }
        ADDR_V6 => {
            let b = buf.get(1..19)?;
            let mut a = [0u8; 16];
            a.copy_from_slice(&b[..16]);
            Some((
                Some(ip_target(Ipv6Addr::from(a).into(), port(&b[16..]))),
                19,
            ))
        }
        _ => None,
    }
}

/// 从流上读一个地址（Connect 请求用）。
pub(crate) async fn read_addr<R: AsyncRead + Unpin>(r: &mut R) -> io::Result<Option<Target>> {
    let bad = || io::Error::new(io::ErrorKind::InvalidData, "tuic 地址类型不认识");
    let mut buf = [0u8; 2 + 255 + 2];
    buf[0] = r.read_u8().await?;
    let n = match buf[0] {
        ADDR_NONE => 1,
        ADDR_V4 => 7,
        ADDR_V6 => 19,
        ADDR_DOMAIN => {
            buf[1] = r.read_u8().await?;
            match usize::from(buf[1]) {
                0 => 2,
                len => {
                    r.read_exact(&mut buf[2..2 + len + 2]).await?;
                    2 + len + 2
                }
            }
        }
        _ => return Err(bad()),
    };
    if buf[0] != ADDR_DOMAIN && n > 1 {
        r.read_exact(&mut buf[1..n]).await?;
    }
    parse_addr(&buf[..n]).map(|(t, _)| t).ok_or_else(bad)
}

/// 写一个 IP 地址（回程包的来源）；4in6 写成 IPv4。
pub(crate) fn put_addr(out: &mut Vec<u8>, a: SocketAddr) {
    match a.ip().to_canonical() {
        IpAddr::V4(ip) => {
            out.push(ADDR_V4);
            out.extend_from_slice(&ip.octets());
        }
        IpAddr::V6(ip) => {
            out.push(ADDR_V6);
            out.extend_from_slice(&ip.octets());
        }
    }
    out.extend_from_slice(&a.port().to_be_bytes());
}

fn addr_len(a: SocketAddr) -> usize {
    match a.ip().to_canonical() {
        IpAddr::V4(_) => 7,
        IpAddr::V6(_) => 19,
    }
}

/// 一个 UDP 包（或它的一片）。
#[derive(Debug, PartialEq, Eq)]
pub(crate) struct Packet {
    pub(crate) assoc: u16,
    pub(crate) pkt: u16,
    pub(crate) total: u8,
    pub(crate) frag: u8,
    /// 只有第 0 片带目标。
    pub(crate) addr: Option<Target>,
    pub(crate) data: Vec<u8>,
}

/// 解析 UDP 包在命令头两字节之后的部分。`exact`：DATAGRAM 里 SIZE 必须正好等于剩余长度；
/// 单向流上只取 SIZE 那么多。
pub(crate) fn decode_packet(b: &[u8], exact: bool) -> Option<Packet> {
    let fixed = b.get(..PACKET_FIXED - 2)?;
    let size = usize::from(u16::from_be_bytes([fixed[6], fixed[7]]));
    let rest = &b[PACKET_FIXED - 2..];
    let (addr, n) = parse_addr(rest)?;
    let data = &rest[n..];
    if data.len() < size || (exact && data.len() != size) {
        return None;
    }
    Some(Packet {
        assoc: u16::from_be_bytes([fixed[0], fixed[1]]),
        pkt: u16::from_be_bytes([fixed[2], fixed[3]]),
        total: fixed[4],
        frag: fixed[5],
        addr,
        data: data[..size].to_vec(),
    })
}

fn put_packet_head(
    out: &mut Vec<u8>,
    assoc: u16,
    pkt: u16,
    total: u8,
    frag: u8,
    from: Option<SocketAddr>,
    data: &[u8],
) {
    out.extend_from_slice(&[VERSION, CMD_PACKET]);
    out.extend_from_slice(&assoc.to_be_bytes());
    out.extend_from_slice(&pkt.to_be_bytes());
    out.extend_from_slice(&[total, frag]);
    out.extend_from_slice(&(data.len() as u16).to_be_bytes());
    match from {
        Some(a) => put_addr(out, a),
        None => out.push(ADDR_NONE),
    }
    out.extend_from_slice(data);
}

/// 整包不分片的写法（单向流模式）；负载超过 65535 返回 None。
pub(crate) fn encode_whole(assoc: u16, pkt: u16, from: SocketAddr, data: &[u8]) -> Option<Vec<u8>> {
    if data.len() > usize::from(u16::MAX) {
        return None;
    }
    let mut out = Vec::with_capacity(PACKET_FIXED + addr_len(from) + data.len());
    put_packet_head(&mut out, assoc, pkt, 1, 0, Some(from), data);
    Some(out)
}

/// 按 DATAGRAM 上限 `max` 分片（同 Go）：每片可装 `max - 头长(带完整地址)`，第 0 片带地址，其余写「无地址」。
/// 上限装不下头，或要超过 255 片，就整包丢（返回 false）。
pub(crate) fn frag_packet(
    assoc: u16,
    pkt: u16,
    from: SocketAddr,
    data: &[u8],
    max: usize,
    mut emit: impl FnMut(Bytes),
) -> bool {
    let head = PACKET_FIXED + addr_len(from);
    if max <= head || data.len() > usize::from(u16::MAX) {
        return false;
    }
    let per = max - head;
    let total = data.len().div_ceil(per).max(1);
    let Ok(total) = u8::try_from(total) else {
        return false;
    };
    let mut chunks = data.chunks(per);
    for i in 0..total {
        let chunk = chunks.next().unwrap_or_default();
        let mut out = Vec::with_capacity(head + chunk.len());
        put_packet_head(
            &mut out,
            assoc,
            pkt,
            total,
            i,
            (i == 0).then_some(from),
            chunk,
        );
        emit(out.into());
    }
    true
}

#[derive(Default)]
struct Slot {
    used: bool,
    pkt: u16,
    addr: Option<Target>,
    parts: Vec<Option<Vec<u8>>>,
    got: usize,
}

/// 一个 UDP 会话的重组器：16 个槽的环，按包号找；槽满时新包挤掉最旧的。
#[derive(Default)]
pub(crate) struct Defrag {
    slots: [Slot; DEFRAG_SLOTS],
    next: usize,
}

impl Defrag {
    /// 喂一片；凑齐时返回（目标，整包）。没有目标或总长为 0 的包丢掉。
    pub(crate) fn feed(&mut self, p: Packet) -> Option<(Target, Vec<u8>)> {
        if p.total == 0 || p.frag >= p.total {
            return None;
        }
        if p.total == 1 {
            return p.addr.filter(|_| !p.data.is_empty()).map(|a| (a, p.data));
        }
        let total = usize::from(p.total);
        let i = match self
            .slots
            .iter()
            .position(|s| s.used && s.pkt == p.pkt && s.parts.len() == total)
        {
            Some(i) => i,
            None => {
                let i = self.next;
                self.next = (self.next + 1) % DEFRAG_SLOTS;
                self.slots[i] = Slot {
                    used: true,
                    pkt: p.pkt,
                    addr: None,
                    parts: vec![None; total],
                    got: 0,
                };
                i
            }
        };
        let s = &mut self.slots[i];
        let part = &mut s.parts[usize::from(p.frag)];
        if part.is_none() {
            s.got += 1;
        }
        *part = Some(p.data);
        if p.frag == 0 {
            s.addr = p.addr;
        }
        if s.got < total {
            return None;
        }
        let done = std::mem::take(s);
        let data: Vec<u8> = done.parts.into_iter().flatten().flatten().collect();
        done.addr.filter(|_| !data.is_empty()).map(|a| (a, data))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn v4(port: u16) -> SocketAddr {
        SocketAddr::from(([192, 0, 2, 7], port))
    }

    #[test]
    fn uuid_text() {
        let b = crate::vless::parse_uuid("A1B2C3D4-0000-4000-8000-0123456789ab").unwrap();
        assert_eq!(uuid_str(&b), "a1b2c3d4-0000-4000-8000-0123456789ab");
    }

    #[test]
    fn addresses() {
        assert_eq!(parse_addr(&[0xff, 9]), Some((None, 1)));
        // 空域名：无效地址，不带端口
        assert_eq!(parse_addr(&[0, 0, 1, 2]), Some((None, 2)));
        let mut d = vec![0, 11];
        d.extend_from_slice(b"example.com");
        d.extend_from_slice(&443u16.to_be_bytes());
        assert_eq!(
            parse_addr(&d),
            Some((Some(Target::Domain("example.com".into(), 443)), d.len()))
        );
        // 域名字面是 IP 的按 IP 算
        let mut d = vec![0, 9];
        d.extend_from_slice(b"192.0.2.7");
        d.extend_from_slice(&53u16.to_be_bytes());
        assert_eq!(parse_addr(&d).unwrap().0, Some(Target::Ip(v4(53))));
        let mut out = Vec::new();
        put_addr(&mut out, v4(53));
        assert_eq!(out, [1, 192, 0, 2, 7, 0, 53]);
        assert_eq!(parse_addr(&out), Some((Some(Target::Ip(v4(53))), 7)));
        // 4in6 两个方向都拆成 IPv4
        let mapped = SocketAddr::new(Ipv4Addr::new(192, 0, 2, 7).to_ipv6_mapped().into(), 53);
        let mut out6 = Vec::new();
        put_addr(&mut out6, mapped);
        assert_eq!(out6, out);
        let mut raw6 = vec![2];
        raw6.extend_from_slice(&Ipv4Addr::new(192, 0, 2, 7).to_ipv6_mapped().octets());
        raw6.extend_from_slice(&53u16.to_be_bytes());
        assert_eq!(parse_addr(&raw6), Some((Some(Target::Ip(v4(53))), 19)));
        let v6: SocketAddr = "[2001:db8::1]:8443".parse().unwrap();
        let mut o = Vec::new();
        put_addr(&mut o, v6);
        assert_eq!(parse_addr(&o), Some((Some(Target::Ip(v6)), 19)));
        // 截断与未知类型
        assert_eq!(parse_addr(&out[..6]), None);
        assert_eq!(parse_addr(&[3, 0, 0]), None);
        assert_eq!(parse_addr(&[]), None);
    }

    #[tokio::test]
    async fn stream_address() {
        for raw in [
            vec![0xff],
            vec![0, 0],
            vec![1, 192, 0, 2, 7, 0, 53],
            vec![0, 3, b'a', b'.', b'b', 1, 187],
        ] {
            let mut tail = raw.clone();
            tail.extend_from_slice(b"rest");
            let mut r = &tail[..];
            assert_eq!(
                read_addr(&mut r).await.unwrap(),
                parse_addr(&raw).unwrap().0
            );
            assert_eq!(r, b"rest");
        }
        assert!(read_addr(&mut &[7u8, 1][..]).await.is_err());
        assert!(read_addr(&mut &[1u8, 1][..]).await.is_err());
    }

    #[test]
    fn packet_codec() {
        let whole = encode_whole(7, 9, v4(53), b"hello").unwrap();
        assert_eq!(&whole[..2], [VERSION, CMD_PACKET]);
        let p = decode_packet(&whole[2..], true).unwrap();
        assert_eq!(
            p,
            Packet {
                assoc: 7,
                pkt: 9,
                total: 1,
                frag: 0,
                addr: Some(Target::Ip(v4(53))),
                data: b"hello".to_vec()
            }
        );
        // DATAGRAM 里 SIZE 必须等于剩余长度；流上只取 SIZE
        let mut long = whole.clone();
        long.push(0);
        assert!(decode_packet(&long[2..], true).is_none());
        assert_eq!(decode_packet(&long[2..], false).unwrap().data, b"hello");
        assert!(decode_packet(&whole[2..whole.len() - 1], false).is_none());
        assert!(decode_packet(&whole[2..8], true).is_none());
        assert!(encode_whole(1, 1, v4(1), &vec![0; 65536]).is_none());
    }

    #[test]
    fn fragments_and_reassembly() {
        let data: Vec<u8> = (0..3000u32).map(|i| (i % 251) as u8).collect();
        let mut frags = Vec::new();
        assert!(frag_packet(3, 40, v4(53), &data, 517, |b| frags.push(b)));
        // 每片装 517 - 17 = 500 字节
        assert_eq!(frags.len(), 6);
        assert!(frags.iter().all(|f| f.len() <= 517));
        let pkts: Vec<Packet> = frags
            .iter()
            .map(|f| decode_packet(&f[2..], true).unwrap())
            .collect();
        assert!(pkts[0].addr.is_some() && pkts[1..].iter().all(|p| p.addr.is_none()));
        // 乱序喂：最后一片到齐才出包
        let mut d = Defrag::default();
        let mut out = None;
        for p in pkts.into_iter().rev() {
            assert!(out.is_none());
            out = d.feed(p);
        }
        assert_eq!(out, Some((Target::Ip(v4(53)), data.clone())));
        // 上限装不下头、超过 255 片：丢
        assert!(!frag_packet(3, 41, v4(53), &data, 17, |_| panic!("不该发")));
        assert!(!frag_packet(3, 41, v4(53), &data, 28, |_| panic!("不该发")));
        // 空包也发一片
        let mut n = 0;
        assert!(frag_packet(3, 42, v4(53), b"", 100, |_| n += 1));
        assert_eq!(n, 1);
    }

    fn part(pkt: u16, total: u8, frag: u8, data: &[u8]) -> Packet {
        Packet {
            assoc: 1,
            pkt,
            total,
            frag,
            addr: (frag == 0).then(|| Target::Ip(v4(53))),
            data: data.to_vec(),
        }
    }

    #[test]
    fn defrag_edges() {
        let mut d = Defrag::default();
        // 片号越界、总数为 0、空包、没有目标：丢
        assert!(d.feed(part(1, 2, 2, b"x")).is_none());
        assert!(d.feed(part(1, 0, 0, b"x")).is_none());
        assert!(d.feed(part(1, 1, 0, b"")).is_none());
        let mut no_addr = part(1, 1, 0, b"x");
        no_addr.addr = None;
        assert!(d.feed(no_addr).is_none());
        assert_eq!(d.feed(part(1, 1, 0, b"x")).unwrap().1, b"x");
        // 重复的片不算数
        assert!(d.feed(part(2, 2, 0, b"a")).is_none());
        assert!(d.feed(part(2, 2, 0, b"a")).is_none());
        assert_eq!(d.feed(part(2, 2, 1, b"b")).unwrap().1, b"ab");
        // 16 个槽占满后，再来的新包挤掉最旧的
        let mut d = Defrag::default();
        for pkt in 0..=16u16 {
            assert!(d.feed(part(pkt, 2, 0, b"a")).is_none());
        }
        assert!(d.feed(part(0, 2, 1, b"b")).is_none(), "最旧的已被挤掉");
        assert_eq!(d.feed(part(16, 2, 1, b"b")).unwrap().1, b"ab");
    }
}
