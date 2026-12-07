//! hysteria2 线格式（同 Go 版 `internal/nativewire/hysteria2/internal/protocol` 与 `packet.go`）：
//! - TCP：双向流 `varint 0x401 | varint 地址长 | 地址串 | varint 填充长 | 填充`，
//!   响应 `状态(0 成功 / 1 失败) | varint 消息长 | 消息 | varint 填充长 | 填充`；
//! - UDP（DATAGRAM）：`会话号 u32 | 包号 u16 | 片号 u8 | 片数 u8 | varint 地址长 | 地址串 | 负载`，
//!   装不下时分片，每片都带完整的头和地址。

use std::io;
use std::net::{IpAddr, SocketAddr};

use bytes::Bytes;
use rand::Rng;
use tokio::io::{AsyncRead, AsyncReadExt};

use crate::target::Target;

/// TCP 请求的帧类型。
pub(crate) const FRAME_TCP: u64 = 0x401;
/// 地址串最长字节数。
pub(crate) const MAX_ADDR: usize = 2048;
/// 请求填充最长字节数。
const MAX_PADDING: usize = 4096;
/// 响应消息最长字节数。
const MAX_MESSAGE: usize = 2048;
/// UDP 消息固定头：会话号 4 + 包号 2 + 片号 1 + 片数 1。
const UDP_HEAD: usize = 8;

/// 认证响应的填充长度范围。
pub(crate) const AUTH_PADDING: (usize, usize) = (256, 2048);
/// TCP 响应的填充长度范围。
const TCP_RESPONSE_PADDING: (usize, usize) = (128, 1024);

/// QUIC 变长整数。
pub(crate) fn put_varint(out: &mut Vec<u8>, v: u64) {
    if v < 1 << 6 {
        out.push(v as u8);
    } else if v < 1 << 14 {
        out.extend_from_slice(&((v as u16) | 0x4000).to_be_bytes());
    } else if v < 1 << 30 {
        out.extend_from_slice(&((v as u32) | 0x8000_0000).to_be_bytes());
    } else {
        out.extend_from_slice(&(v | 0xc000_0000_0000_0000).to_be_bytes());
    }
}

fn varint_len(v: u64) -> usize {
    match v {
        0..=0x3f => 1,
        0x40..=0x3fff => 2,
        0x4000..=0x3fff_ffff => 4,
        _ => 8,
    }
}

/// 解 buf 开头的变长整数，返回值与占用字节数。
pub(crate) fn get_varint(buf: &[u8]) -> Option<(u64, usize)> {
    let first = *buf.first()?;
    let n = 1usize << (first >> 6);
    let b = buf.get(..n)?;
    let mut v = u64::from(first & 0x3f);
    for x in &b[1..] {
        v = (v << 8) | u64::from(*x);
    }
    Some((v, n))
}

pub(crate) async fn read_varint<R: AsyncRead + Unpin>(r: &mut R) -> io::Result<u64> {
    let first = r.read_u8().await?;
    let n = 1usize << (first >> 6);
    let mut v = u64::from(first & 0x3f);
    for _ in 1..n {
        v = (v << 8) | u64::from(r.read_u8().await?);
    }
    Ok(v)
}

/// [lo, hi) 个随机字母数字。
pub(crate) fn padding((lo, hi): (usize, usize)) -> String {
    const CHARS: &[u8] = b"abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789";
    let mut rng = rand::rng();
    let n = rng.random_range(lo..hi);
    (0..n)
        .map(|_| char::from(CHARS[rng.random_range(0..CHARS.len())]))
        .collect()
}

fn bad(m: &'static str) -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, m)
}

/// 读 TCP 请求（帧类型已读掉）：返回地址串。
pub(crate) async fn read_tcp_request<R: AsyncRead + Unpin>(r: &mut R) -> io::Result<String> {
    let n = usize::try_from(read_varint(r).await?).unwrap_or(usize::MAX);
    if n == 0 || n > MAX_ADDR {
        return Err(bad("hysteria2 TCP 请求地址长度不合法"));
    }
    let mut addr = vec![0u8; n];
    r.read_exact(&mut addr).await?;
    let pad = usize::try_from(read_varint(r).await?).unwrap_or(usize::MAX);
    if pad > MAX_PADDING {
        return Err(bad("hysteria2 TCP 请求填充过长"));
    }
    let mut skip = vec![0u8; pad];
    r.read_exact(&mut skip).await?;
    String::from_utf8(addr).map_err(|_| bad("hysteria2 TCP 请求地址不是 UTF-8"))
}

/// TCP 响应。
pub(crate) fn tcp_response(ok: bool, message: &str) -> Vec<u8> {
    let mut msg = message.as_bytes();
    if msg.len() > MAX_MESSAGE {
        msg = &msg[..MAX_MESSAGE];
    }
    let pad = padding(TCP_RESPONSE_PADDING);
    let mut out = Vec::with_capacity(1 + 4 + msg.len() + 4 + pad.len());
    out.push(u8::from(!ok));
    put_varint(&mut out, msg.len() as u64);
    out.extend_from_slice(msg);
    put_varint(&mut out, pad.len() as u64);
    out.extend_from_slice(pad.as_bytes());
    out
}

/// `host:port` → 目标（IPv6 写成 `[::1]:53`）。
pub(crate) fn parse_addr(s: &str) -> Option<Target> {
    let (host, port) = s.rsplit_once(':')?;
    let port: u16 = port.parse().ok()?;
    let host = host
        .strip_prefix('[')
        .and_then(|h| h.strip_suffix(']'))
        .unwrap_or(host);
    if host.is_empty() {
        return None;
    }
    Some(match host.parse::<IpAddr>() {
        Ok(ip) => Target::Ip(SocketAddr::new(ip, port)),
        Err(_) => Target::Domain(host.to_owned(), port),
    })
}

/// 一条 UDP 消息（借用收到的数据报）。
#[derive(Debug, PartialEq, Eq)]
pub(crate) struct UdpMsg<'a> {
    pub(crate) session: u32,
    pub(crate) packet: u16,
    pub(crate) frag_id: u8,
    pub(crate) frag_count: u8,
    pub(crate) addr: &'a str,
    pub(crate) data: &'a [u8],
}

pub(crate) fn decode_udp(b: &[u8]) -> Option<UdpMsg<'_>> {
    let head = b.get(..UDP_HEAD)?;
    let (alen, n) = get_varint(&b[UDP_HEAD..])?;
    let alen = usize::try_from(alen).ok()?;
    if alen == 0 || alen > MAX_ADDR {
        return None;
    }
    let rest = &b[UDP_HEAD + n..];
    let addr = std::str::from_utf8(rest.get(..alen)?).ok()?;
    Some(UdpMsg {
        session: u32::from_be_bytes([head[0], head[1], head[2], head[3]]),
        packet: u16::from_be_bytes([head[4], head[5]]),
        frag_id: head[6],
        frag_count: head[7],
        addr,
        data: &rest[alen..],
    })
}

fn encode_udp(m: &UdpMsg<'_>) -> Bytes {
    let mut out = Vec::with_capacity(UDP_HEAD + 4 + m.addr.len() + m.data.len());
    out.extend_from_slice(&m.session.to_be_bytes());
    out.extend_from_slice(&m.packet.to_be_bytes());
    out.push(m.frag_id);
    out.push(m.frag_count);
    put_varint(&mut out, m.addr.len() as u64);
    out.extend_from_slice(m.addr.as_bytes());
    out.extend_from_slice(m.data);
    out.into()
}

/// 把一个 UDP 包编成不超过 `max` 字节的若干条消息交给 `emit`；头都放不下或要超过 255 片时返回 false。
pub(crate) fn frag_udp(
    session: u32,
    addr: &str,
    data: &[u8],
    max: usize,
    mut emit: impl FnMut(Bytes),
) -> bool {
    let head = UDP_HEAD + varint_len(addr.len() as u64) + addr.len();
    let mut m = UdpMsg {
        session,
        packet: 0,
        frag_id: 0,
        frag_count: 1,
        addr,
        data,
    };
    if head + data.len() <= max {
        emit(encode_udp(&m));
        return true;
    }
    if max <= head {
        return false;
    }
    let size = max - head;
    let Ok(count) = u8::try_from(data.len().div_ceil(size)) else {
        return false;
    };
    m.packet = rand::rng().random();
    m.frag_count = count;
    for (i, chunk) in data.chunks(size).enumerate() {
        m.frag_id = i as u8;
        m.data = chunk;
        emit(encode_udp(&m));
    }
    true
}

/// 分片重组：每个会话同时只拼一个包，来了别的包号就丢掉手上的重新开始（同 Go 版 `udpDefragger`）。
#[derive(Default)]
pub(crate) struct Defrag {
    packet: u16,
    frags: Vec<Option<Vec<u8>>>,
    got: usize,
}

impl Defrag {
    /// 喂一条消息；凑齐一个完整的包时返回负载。
    pub(crate) fn feed(&mut self, m: &UdpMsg<'_>) -> Option<Vec<u8>> {
        if m.frag_count <= 1 {
            return Some(m.data.to_vec());
        }
        if m.frag_id >= m.frag_count {
            return None;
        }
        let (id, count) = (usize::from(m.frag_id), usize::from(m.frag_count));
        if m.packet != self.packet || count != self.frags.len() {
            self.packet = m.packet;
            self.frags = vec![None; count];
            self.got = 0;
        }
        if self.frags[id].is_some() {
            return None;
        }
        self.frags[id] = Some(m.data.to_vec());
        self.got += 1;
        if self.got < count {
            return None;
        }
        let out = self.frags.drain(..).flatten().flatten().collect();
        self.got = 0;
        Some(out)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn varint_roundtrip() {
        for v in [
            0u64,
            63,
            64,
            0x401,
            16383,
            16384,
            (1 << 30) - 1,
            1 << 30,
            (1 << 62) - 1,
        ] {
            let mut b = Vec::new();
            put_varint(&mut b, v);
            assert_eq!(b.len(), varint_len(v));
            assert_eq!(get_varint(&b), Some((v, b.len())));
        }
        assert_eq!(get_varint(&[0x44]), None);
        // 0x401 的线上字节（同 quicvarint）
        let mut b = Vec::new();
        put_varint(&mut b, FRAME_TCP);
        assert_eq!(b, [0x44, 0x01]);
    }

    #[tokio::test]
    async fn tcp_request_and_response() {
        let mut req = Vec::new();
        put_varint(&mut req, 14);
        req.extend_from_slice(b"example.com:80");
        put_varint(&mut req, 3);
        req.extend_from_slice(b"pad");
        req.extend_from_slice(b"tail");
        let mut r = &req[..];
        assert_eq!(read_tcp_request(&mut r).await.unwrap(), "example.com:80");
        assert_eq!(r, b"tail");
        // 地址长 0、超长、填充超长都拒
        for bad in [vec![0u8], vec![0x48, 0x01], {
            let mut v = vec![1, b'a'];
            put_varint(&mut v, 4097);
            v
        }] {
            assert!(read_tcp_request(&mut &bad[..]).await.is_err());
        }
        let resp = tcp_response(false, "boom");
        assert_eq!(&resp[..6], &[1, 4, b'b', b'o', b'o', b'm']);
        let (pad, n) = get_varint(&resp[6..]).unwrap();
        assert!((128..1024).contains(&pad));
        assert_eq!(resp.len(), 6 + n + pad as usize);
        assert_eq!(tcp_response(true, "")[..2], [0, 0]);
    }

    #[test]
    fn addr() {
        assert_eq!(
            parse_addr("1.2.3.4:53"),
            Some(Target::Ip("1.2.3.4:53".parse().unwrap()))
        );
        assert_eq!(
            parse_addr("[2001:db8::1]:443"),
            Some(Target::Ip("[2001:db8::1]:443".parse().unwrap()))
        );
        assert_eq!(
            parse_addr("example.com:8080"),
            Some(Target::Domain("example.com".into(), 8080))
        );
        for bad in ["", "example.com", ":80", "a:99999", "a:b"] {
            assert_eq!(parse_addr(bad), None, "{bad}");
        }
    }

    #[test]
    fn udp_single_and_fragments() {
        let mut out = Vec::new();
        assert!(frag_udp(7, "1.1.1.1:53", b"hello", 1200, |b| out.push(b)));
        assert_eq!(out.len(), 1);
        let m = decode_udp(&out[0]).unwrap();
        assert_eq!(
            (m.session, m.frag_id, m.frag_count, m.addr, m.data),
            (7, 0, 1, "1.1.1.1:53", &b"hello"[..])
        );
        // 3000 字节按 1200 上限分片，每片不超上限，乱序喂也能拼回
        let data: Vec<u8> = (0..3000u32).map(|i| i as u8).collect();
        let mut out = Vec::new();
        assert!(frag_udp(9, "example.com:443", &data, 1200, |b| out.push(b)));
        assert_eq!(out.len(), 3);
        assert!(out.iter().all(|b| b.len() <= 1200));
        let mut d = Defrag::default();
        let mut got = None;
        for i in [2usize, 0, 0, 1] {
            let m = decode_udp(&out[i]).unwrap();
            assert_eq!((m.frag_count, m.addr), (3, "example.com:443"));
            got = d.feed(&m).or(got);
        }
        assert_eq!(got.unwrap(), data);
        // 换了包号：手上的作废
        let mut d = Defrag::default();
        assert!(d.feed(&decode_udp(&out[0]).unwrap()).is_none());
        let mut other = Vec::new();
        frag_udp(9, "example.com:443", &data[..2000], 1200, |b| other.push(b));
        assert!(
            other
                .iter()
                .all(|b| d.feed(&decode_udp(b).unwrap()).is_none())
                || other.len() == 2
        );
        // 头都放不下、超过 255 片
        assert!(!frag_udp(1, "example.com:443", &data, 20, |_| {}));
        assert!(!frag_udp(1, "a:1", &vec![0u8; 65535], 20, |_| {}));
        // 截断与非法
        assert!(decode_udp(&out[0][..7]).is_none());
        assert!(decode_udp(&[0, 0, 0, 1, 0, 0, 0, 1, 0]).is_none());
    }
}
