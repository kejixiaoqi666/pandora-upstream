//! mieru 会话里的 socks5 请求（同 Go 版 `core/mieru` 的 handle）：没有方法协商，直接是
//! `05 | CMD | 00 | ATYP 地址 端口`。CONNECT 回 `05 00 00 | 目标连接的本地地址` 后双向转发；
//! UDP ASSOCIATE 回 `05 00 00 01 0.0.0.0:0`，之后流上每个数据报是 `00 | 长度(2) | socks5 UDP 报文 | ff`。

use std::collections::HashMap;
use std::io;
use std::net::SocketAddr;
use std::sync::Arc;
use std::sync::atomic::Ordering;
use std::time::Duration;

use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};

use super::{Shared, UserEntry};
use crate::connerr::{self, Category, Stage};
use crate::idle::Activity;
use crate::limit::Bucket;
use crate::outbound;
use crate::target::Target;

/// 读请求的截止（同 Go `requestHeaderTimeout`）。
const REQUEST_TIMEOUT: Duration = Duration::from_secs(10);
const COPY_BUF: usize = 32 * 1024;
const UDP_MAX: usize = 65535;

const CMD_CONNECT: u8 = 1;
const CMD_UDP: u8 = 3;

fn invalid(msg: impl Into<Box<dyn std::error::Error + Send + Sync>>) -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, msg)
}

/// 读 `05 | CMD | 00 | ATYP 地址 端口`。分段同 Go（mieru `Request.ReadFromSocks5`）：每段 io.ReadFull，
/// 段首就关算正常关闭、读了半截算截断；错误文案同 Go。
async fn read_request<S: AsyncRead + Unpin>(s: &mut S) -> io::Result<(u8, Target)> {
    let mut head = [0u8; 3];
    connerr::read_full(s, &mut head).await?;
    if head[0] != 5 {
        return Err(invalid(format!("invalid version: {}", head[0])));
    }
    let mut addr = vec![0u8];
    connerr::read_full(s, &mut addr).await?;
    let len = match addr[0] {
        1 => 4,
        4 => 16,
        3 => {
            let mut n = [0u8; 1];
            connerr::read_full(s, &mut n).await?;
            addr.push(n[0]);
            usize::from(n[0])
        }
        _ => return Err(invalid("unrecognized address type")),
    };
    let at = addr.len();
    addr.resize(at + len + 2, 0);
    connerr::read_full(s, &mut addr[at..at + len]).await?;
    connerr::read_full(s, &mut addr[at + len..]).await?;
    // 空域名、非 UTF-8 域名在这里就拒（Go 到拨号才失败）
    let (target, _) =
        Target::parse(&addr).ok_or_else(|| invalid("mieru socks5 address is invalid"))?;
    Ok((head[1], target))
}

/// 处理一个会话的明文流。失败点与文案同 Go `core/mieru` 的 reportConnError（session 阶段）。
pub(crate) async fn serve<S>(mut s: S, sh: &Shared, user: &Arc<UserEntry>, peer: SocketAddr)
where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let report = |e: io::Error| sh.stats.report(Stage::Session, peer, &e);
    let (cmd, target) = match tokio::time::timeout(REQUEST_TIMEOUT, read_request(&mut s)).await {
        Ok(Ok(r)) => r,
        Ok(Err(e)) => return report(connerr::cause("mieru socks5 request", e)),
        Err(_) => return report(connerr::timed_out("mieru socks5 request: i/o timeout")),
    };
    // 请求读完才复核名单（同 Go：会话建起来之后用户才被移除的那种）
    if user.retired() {
        return report(connerr::mark(
            Category::Auth,
            "mieru user is no longer active",
        ));
    }
    let Some(_online) = sh.stats.enter(user.id, peer.ip(), user.caps.device_limit()) else {
        return report(sh.stats.device_limit());
    };
    let Some(_conn) = user.caps.conn_permit(user.id) else {
        return report(connerr::conn_limit());
    };
    if cmd != CMD_CONNECT && cmd != CMD_UDP {
        return report(invalid(format!("mieru socks5 command {cmd} unsupported")));
    }
    let limiter = sh.limiter(user);
    let lim = limiter.as_deref();
    let act = Activity::new();
    let fut = async {
        let r = if cmd == CMD_CONNECT {
            connect(s, (peer, &target), user, lim, &act).await
        } else {
            udp(s, user, peer, lim, &act).await
        };
        if let Err(e) = r {
            report(e);
        }
    };
    tokio::select! {
        () = fut => {}
        () = act.idle() => {}
    }
}

/// CONNECT；连不上目标的错误交给调用方上报（写应答失败同 Go 不报）。
async fn connect<S>(
    mut s: S,
    (peer, target): (SocketAddr, &Target),
    user: &UserEntry,
    lim: Option<&Bucket>,
    act: &Activity,
) -> io::Result<()>
where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let up = user
        .caps
        .dial_tcp(user.id, peer, target)
        .await
        .map_err(|e| connerr::cause("mieru dial target", e))?;
    let mut reply = vec![5, 0, 0];
    match up.local_addr() {
        Ok(a) => Target::write_addr(a, &mut reply),
        Err(_) => reply.extend_from_slice(&[1, 0, 0, 0, 0, 0, 0]),
    }
    if s.write_all(&reply).await.is_err() {
        return Ok(());
    }
    let (mut cr, mut cw) = tokio::io::split(s);
    let (mut ur, mut uw) = up.into_split();
    let uplink = async {
        let mut buf = vec![0u8; COPY_BUF];
        loop {
            let n = match cr.read(&mut buf).await {
                Ok(0) | Err(_) => break,
                Ok(n) => n,
            };
            act.touch();
            if let Some(l) = lim {
                l.wait(n).await;
            }
            if uw.write_all(&buf[..n]).await.is_err() {
                break;
            }
            user.counter.up.fetch_add(n as u64, Ordering::Relaxed);
        }
    };
    let downlink = async {
        let mut buf = vec![0u8; COPY_BUF];
        loop {
            let n = match ur.read(&mut buf).await {
                Ok(0) | Err(_) => break,
                Ok(n) => n,
            };
            act.touch();
            if let Some(l) = lim {
                l.wait(n).await;
            }
            if cw.write_all(&buf[..n]).await.is_err() {
                break;
            }
            user.counter.down.fetch_add(n as u64, Ordering::Relaxed);
        }
    };
    // 会话没有半关：任一方向结束就整个结束（同 Go 版）
    tokio::select! {
        () = uplink => {}
        () = downlink => {}
    }
    Ok(())
}

/// 读流上的一个数据报：`00 | 长度(2) | 数据 | ff`。
async fn read_packet<R: AsyncRead + Unpin>(r: &mut R, buf: &mut Vec<u8>) -> io::Result<()> {
    let bad = |m| io::Error::new(io::ErrorKind::InvalidData, m);
    let mut head = [0u8; 3];
    r.read_exact(&mut head).await?;
    if head[0] != 0 {
        return Err(bad("mieru UDP 封包前缀不对"));
    }
    buf.resize(usize::from(u16::from_be_bytes([head[1], head[2]])), 0);
    r.read_exact(buf).await?;
    if r.read_u8().await? != 0xff {
        return Err(bad("mieru UDP 封包后缀不对"));
    }
    Ok(())
}

/// UDP ASSOCIATE；绑不上上游 socket 交给调用方按 upstream 上报，之后逐包的错误不报（同 Go）。
async fn udp<S>(
    mut s: S,
    user: &UserEntry,
    peer: SocketAddr,
    lim: Option<&Bucket>,
    act: &Activity,
) -> io::Result<()>
where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let gate = user.caps.udp_gate(user.id, peer);
    let up = gate
        .upstream()
        .map_err(|e| connerr::mark(Category::Upstream, e))?;
    if s.write_all(&[5, 0, 0, 1, 0, 0, 0, 0, 0, 0]).await.is_err() {
        return Ok(());
    }
    act.touch();
    let (mut cr, mut cw) = tokio::io::split(s);
    let uplink = async {
        let mut buf = Vec::with_capacity(2048);
        // 域名目标在本次关联内只解析一次
        let mut resolved: HashMap<Target, SocketAddr> = HashMap::new();
        loop {
            if read_packet(&mut cr, &mut buf).await.is_err() {
                break;
            }
            // socks5 UDP 报文：保留(2) | 分片(1) | 地址 | 负载；长度不够或前三字节非 0 即结束
            if buf.len() <= 6 || buf[..3] != [0, 0, 0] {
                break;
            }
            let Some((target, n)) = Target::parse(&buf[3..]) else {
                break;
            };
            let out = gate.admit(&target, &buf[3 + n..]);
            if out.is_empty() {
                continue;
            }
            let addr = match resolved.get(&target) {
                Some(a) => *a,
                None => {
                    let Some(a) = up
                        .resolve(&target)
                        .await
                        .ok()
                        .and_then(|v| v.first().copied())
                    else {
                        break;
                    };
                    resolved.insert(target, a);
                    a
                }
            };
            act.touch();
            for p in out.iter() {
                if let Some(l) = lim {
                    l.wait(p.len()).await;
                }
                if up.send_to(p, outbound::to_v6(addr)).await.is_ok() {
                    user.counter.up.fetch_add(p.len() as u64, Ordering::Relaxed);
                }
            }
        }
    };
    let downlink = async {
        let mut buf = vec![0u8; UDP_MAX];
        let mut out = Vec::with_capacity(2048);
        loop {
            let (n, from) = match up.recv_from(&mut buf).await {
                Ok(v) => v,
                Err(e) if e.kind() == io::ErrorKind::ConnectionRefused => continue,
                Err(_) => break,
            };
            act.touch();
            if let Some(l) = lim {
                l.wait(n).await;
            }
            out.clear();
            out.extend_from_slice(&[0, 0, 0, 0, 0, 0]);
            Target::write_addr(from, &mut out);
            out.extend_from_slice(&buf[..n]);
            // 长度字段只有 2 字节，装不下的丢掉
            let Ok(len) = u16::try_from(out.len() - 3) else {
                continue;
            };
            out[1..3].copy_from_slice(&len.to_be_bytes());
            out.push(0xff);
            if cw.write_all(&out).await.is_err() {
                break;
            }
            user.counter.down.fetch_add(n as u64, Ordering::Relaxed);
        }
    };
    tokio::select! {
        () = uplink => {}
        () = downlink => {}
    }
    Ok(())
}
