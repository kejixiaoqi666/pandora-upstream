//! Trojan 请求头与 UDP 帧，同 Go 版 `kernel/trojan.go`、`trojan_fallback.go`、`trojan_udp.go`：
//!
//! - 口令就是用户 UUID 原文，表里只存 `hex(SHA-224(口令))`，按摘要直接查表；
//! - 请求 `摘要(56) | CRLF | CMD(1 TCP / 3 UDP) | ATYP(1 / 3 / 4) | 地址 | 端口(≠0) | CRLF`，
//!   没有 SOCKS5 的 VER / RSV 字节，服务端也不回响应头；
//! - 口令行逐字节校验，一出现不可能属于口令的字节就判失败（交给回落），不等凑满 58 字节；
//! - UDP 每帧自带地址：`ATYP | 地址 | 端口 | 长度(u16) | CRLF | 数据`，按目的地址各建一条上游。

use std::collections::HashMap;
use std::io;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr};
use std::sync::Arc;
use std::sync::atomic::Ordering;
use std::time::Duration;

use crate::plane::UdpUp;
use sha2::{Digest, Sha224};
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::sync::{mpsc, watch};
use tokio::task::AbortHandle;

use super::conn::{Step, connect_udp, pump};
use super::request::{CMD_TCP, CMD_UDP, Request};
use super::{Shared, UserEntry};
use crate::idle::Activity;
use crate::limit::Bucket;
use crate::plane::UdpGate;
use crate::target::Target;

/// 口令摘要长度（SHA-224 的十六进制）。
const PROOF_LEN: usize = 56;
/// Trojan 的 UDP ASSOCIATE 命令字。
const TROJAN_CMD_UDP: u8 = 3;
/// 认证前读超时，同 Go 版 10 秒。
pub(super) const HEADER_TIMEOUT: Duration = Duration::from_secs(10);
/// 单个 UDP 包上限，同 Go 版 `trojanUDPMaxPacket`。
const UDP_MAX: usize = 8192;
const BUF: usize = 16 * 1024;

/// 口令 → 查表键（小写十六进制 SHA-224）。
pub(super) fn proof(password: &str) -> Vec<u8> {
    Sha224::digest(password.as_bytes())
        .iter()
        .flat_map(|b| {
            let h = |n: u8| b"0123456789abcdef"[usize::from(n)];
            [h(b >> 4), h(b & 15)]
        })
        .collect()
}

/// 判定已读到的请求头。认证判定之前格式不对或口令不在册 → `Rejected`（交回落）；
/// 认证之后的格式错误 → `Err`（直接断开）。
pub(super) fn judge(b: &[u8], sh: &Shared) -> Result<Step, String> {
    let line_ok = b
        .iter()
        .take(PROOF_LEN + 2)
        .enumerate()
        .all(|(i, &c)| match i {
            0..PROOF_LEN => c.is_ascii_digit() || (b'a'..=b'f').contains(&c),
            PROOF_LEN => c == b'\r',
            _ => c == b'\n',
        });
    if !line_ok {
        let e = std::io::Error::other("trojan password proof malformed");
        return Ok(Step::Rejected(e));
    }
    if b.len() < PROOF_LEN + 2 {
        return Ok(Step::More);
    }
    let Some(user) = sh.lookup(&b[..PROOF_LEN]) else {
        let e = crate::connerr::mark(crate::connerr::Category::Auth, "trojan user proof rejected");
        return Ok(Step::Rejected(e));
    };
    let rest = &b[PROOF_LEN + 2..];
    let Some(&cmd) = rest.first() else {
        return Ok(Step::More);
    };
    let cmd = match cmd {
        CMD_TCP => CMD_TCP,
        TROJAN_CMD_UDP => CMD_UDP,
        _ => return Err("trojan supports TCP CONNECT and UDP ASSOCIATE".into()),
    };
    let Some((target, n)) = parse_addr(&rest[1..])? else {
        return Ok(Step::More);
    };
    let end = 1 + n;
    match rest.get(end..end + 2) {
        None => Ok(Step::More),
        Some(b"\r\n") => Ok(Step::Accepted(
            Request {
                uuid: [0; 16],
                vision: false,
                cmd,
                target: Some(target),
                vmess: None,
                reply: Vec::new(),
            },
            user,
            PROOF_LEN + 2 + end + 2,
        )),
        Some(_) => Err("trojan request terminator invalid".into()),
    }
}

/// `ATYP | 地址 | 端口`，返回目标与占用字节；`Ok(None)` 表示还要再读。
fn parse_addr(b: &[u8]) -> Result<Option<(Target, usize)>, String> {
    let Some(&atyp) = b.first() else {
        return Ok(None);
    };
    let (host_end, ip) = match atyp {
        1 => {
            let Some(a) = b.get(1..5) else {
                return Ok(None);
            };
            (5, Some(IpAddr::V4(Ipv4Addr::new(a[0], a[1], a[2], a[3]))))
        }
        4 => {
            let Some(a) = b.get(1..17) else {
                return Ok(None);
            };
            let a: [u8; 16] = a.try_into().expect("16 字节");
            (17, Some(IpAddr::V6(Ipv6Addr::from(a))))
        }
        3 => {
            let Some(&len) = b.get(1) else {
                return Ok(None);
            };
            if len == 0 || len > 253 {
                return Err("trojan domain length invalid".into());
            }
            (2 + usize::from(len), None)
        }
        other => return Err(format!("trojan address type {other} unsupported")),
    };
    let Some(p) = b.get(host_end..host_end + 2) else {
        return Ok(None);
    };
    let port = u16::from_be_bytes([p[0], p[1]]);
    if port == 0 {
        return Err("trojan destination port invalid".into());
    }
    let target = match ip {
        Some(ip) => Target::Ip(SocketAddr::new(ip, port)),
        None => {
            let host = std::str::from_utf8(&b[2..host_end])
                .map_err(|_| "trojan domain is not UTF-8".to_owned())?;
            Target::Domain(host.to_owned(), port)
        }
    };
    Ok(Some((target, host_end + 2)))
}

/// 目标写成 Trojan 地址（回包地址恒为建路由时的目的地址）。
fn write_addr(t: &Target, out: &mut Vec<u8>) {
    match t {
        Target::Ip(a) => Target::write_addr(*a, out),
        Target::Domain(h, p) => {
            out.push(3);
            out.push(u8::try_from(h.len()).unwrap_or(u8::MAX));
            out.extend_from_slice(h.as_bytes());
            out.extend_from_slice(&p.to_be_bytes());
        }
    }
}

/// 一帧 UDP：`Ok(Some((目标, 数据起点, 数据长度)))`；`Ok(None)` 表示还要再读。
fn parse_packet(b: &[u8]) -> Result<Option<(Target, usize, usize)>, String> {
    let Some((target, n)) = parse_addr(b)? else {
        return Ok(None);
    };
    let Some(h) = b.get(n..n + 4) else {
        return Ok(None);
    };
    let len = usize::from(u16::from_be_bytes([h[0], h[1]]));
    if len > UDP_MAX {
        return Err(format!("trojan udp packet length {len} exceeds limit"));
    }
    if &h[2..4] != b"\r\n" {
        return Err("trojan udp packet terminator invalid".into());
    }
    let start = n + 4;
    Ok((b.len() >= start + len).then_some((target, start, len)))
}

/// 本条连接按目的地址各一条上游；会话结束时收掉各条的读协程。
#[derive(Default)]
struct Routes(HashMap<Target, (Arc<UdpUp>, AbortHandle)>);

impl Drop for Routes {
    fn drop(&mut self) {
        for (_, a) in self.0.values() {
            a.abort();
        }
    }
}

/// UDP ASSOCIATE：请求头里的目的地址不参与转发，每帧自带地址（同 Go 版）。
pub(super) async fn udp<S>(
    s: S,
    initial: Vec<u8>,
    (user, gate): (&UserEntry, &UdpGate),
    lim: Option<&Bucket>,
    kick: watch::Receiver<bool>,
    closed: watch::Receiver<bool>,
) where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let act = Activity::new();
    let (r, w) = tokio::io::split(s);
    let (tx, rx) = mpsc::channel(32);
    let up = uplink(r, initial, tx, (user, gate), &act, lim);
    let down = downlink(rx, w, user, &act, lim);
    pump(up, down, kick, closed, &act).await;
}

async fn uplink<R: AsyncRead + Unpin>(
    mut r: R,
    mut pending: Vec<u8>,
    tx: mpsc::Sender<(Target, Vec<u8>)>,
    (user, gate): (&UserEntry, &UdpGate),
    act: &Activity,
    lim: Option<&Bucket>,
) -> io::Result<()> {
    let bad = |m: String| io::Error::new(io::ErrorKind::InvalidData, m);
    let mut routes = Routes::default();
    let mut chunk = vec![0u8; BUF];
    loop {
        while let Some((target, start, len)) = parse_packet(&pending).map_err(bad)? {
            if let Some(l) = lim {
                l.wait(len).await;
            }
            let out = gate.admit(&target, &pending[start..start + len]);
            if !out.is_empty()
                && let Some(sock) = route(&mut routes, gate, &target, &tx).await
            {
                // 单包发送失败（目标不可达等）不断整条连接
                for p in out.iter() {
                    let _ = sock.send(p).await;
                    user.counter.up.fetch_add(p.len() as u64, Ordering::Relaxed);
                }
            }
            pending.drain(..start + len);
        }
        let n = r.read(&mut chunk).await?;
        if n == 0 {
            return Ok(());
        }
        act.touch();
        pending.extend_from_slice(&chunk[..n]);
    }
}

/// 取或建目的地址对应的上游；解析不了就丢这一包（同 Go 版跳过）。
async fn route(
    routes: &mut Routes,
    gate: &UdpGate,
    target: &Target,
    tx: &mpsc::Sender<(Target, Vec<u8>)>,
) -> Option<Arc<UdpUp>> {
    if let Some((s, _)) = routes.0.get(target) {
        return Some(s.clone());
    }
    let sock = match connect_udp(gate, target).await {
        Ok(s) => Arc::new(s),
        Err(e) => {
            tracing::debug!(?target, err = %e, "trojan UDP 目标连不上，丢包");
            return None;
        }
    };
    let (s, t, tx) = (sock.clone(), target.clone(), tx.clone());
    let task = tokio::spawn(async move {
        let mut buf = vec![0u8; UDP_MAX];
        loop {
            let n = match s.recv(&mut buf).await {
                Ok(n) => n,
                // ICMP 不可达在部分系统上会作为下一次 recv 的错误报上来，忽略
                Err(e) if e.kind() == io::ErrorKind::ConnectionRefused => continue,
                Err(_) => return,
            };
            if tx.send((t.clone(), buf[..n].to_vec())).await.is_err() {
                return;
            }
        }
    });
    routes
        .0
        .insert(target.clone(), (sock.clone(), task.abort_handle()));
    Some(sock)
}

/// 各条上游的回包按其目的地址封帧写回客户端（本函数是连接唯一的写者）。
async fn downlink<W: AsyncWrite + Unpin>(
    mut rx: mpsc::Receiver<(Target, Vec<u8>)>,
    mut w: W,
    user: &UserEntry,
    act: &Activity,
    lim: Option<&Bucket>,
) -> io::Result<()> {
    let mut out = Vec::with_capacity(UDP_MAX + 300);
    while let Some((target, data)) = rx.recv().await {
        act.touch();
        if let Some(l) = lim {
            l.wait(data.len()).await;
        }
        out.clear();
        write_addr(&target, &mut out);
        out.extend_from_slice(&u16::try_from(data.len()).unwrap_or(u16::MAX).to_be_bytes());
        out.extend_from_slice(b"\r\n");
        out.extend_from_slice(&data);
        w.write_all(&out).await?;
        w.flush().await?;
        user.counter
            .down
            .fetch_add(data.len() as u64, Ordering::Relaxed);
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn proof_is_lower_hex_sha224() {
        // SHA-224("") 的公开测试向量
        assert_eq!(
            proof(""),
            b"d14a028c2a3a2bc9476102bb288234c415a2b01f828ea62ac5b3e42f"
        );
    }

    #[test]
    fn addrs_and_packets() {
        assert_eq!(parse_addr(&[1, 1, 2, 3]).unwrap(), None);
        let (t, n) = parse_addr(&[1, 1, 2, 3, 4, 0, 53, 9]).unwrap().unwrap();
        assert_eq!((t, n), (Target::Ip("1.2.3.4:53".parse().unwrap()), 7));
        let (t, n) = parse_addr(b"\x03\x01a\x01\xbb").unwrap().unwrap();
        assert_eq!((t, n), (Target::Domain("a".into(), 443), 5));
        assert!(parse_addr(&[3, 0]).unwrap_err().contains("length"));
        assert!(
            parse_addr(&[1, 1, 2, 3, 4, 0, 0])
                .unwrap_err()
                .contains("port")
        );
        assert!(parse_addr(&[2]).unwrap_err().contains("type"));
        let mut f = Vec::new();
        write_addr(&Target::Domain("ab".into(), 53), &mut f);
        f.extend_from_slice(&[0, 3, b'\r', b'\n', 7, 8]);
        assert_eq!(parse_packet(&f).unwrap(), None, "数据不够还要再读");
        f.push(9);
        let (t, start, len) = parse_packet(&f).unwrap().unwrap();
        assert_eq!(
            (t, &f[start..start + len]),
            (Target::Domain("ab".into(), 53), &[7u8, 8, 9][..])
        );
        f[8] = b'x';
        assert!(parse_packet(&f).unwrap_err().contains("terminator"));
    }
}
