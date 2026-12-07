//! sing UDP over TCP（UoT）服务端，与 Go 版 `kernel/uot_serve.go` 同口径：
//! TCP 请求目标是魔术地址 `sp.v2.udp-over-tcp.arpa`（v2）或 `sp.udp-over-tcp.arpa`（v1）时进这里。
//!
//! 线格式（sing `common/uot`）：
//! - v2 先读请求头 `isConnect(1) | SOCKS 地址(ATYP 1/3/4)`；isConnect 时之后每包 `u16 长度 | 数据`，目标固定；
//! - 否则（v2 非 connect 与 v1）每包 `地址 | u16 长度 | 数据`，地址 ATYP 为 0 IPv4 / 1 IPv6 / 2 域名；
//! - 回包同格式（非 connect 时地址是回包来源）。
//!
//! 与 Go 版的差别：Go 每个目标一个上游 socket（按目标选出站、各占一个 UDP 会话名额）；
//! Rust 版还没有路由（D 阶段），一条 UoT 流一个上游 socket，按一条连接占名额（调用方已占）。

use std::io;
use std::net::{IpAddr, SocketAddr};
use std::sync::atomic::Ordering;

use crate::plane::UdpUp;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};

use crate::connerr::{self, Category};
use crate::idle::Activity;
use crate::limit::Bucket;
use crate::outbound;
use crate::plane::UdpGate;
use crate::stats::Counter;
use crate::target::Target;

pub(crate) const MAGIC_V2: &str = "sp.v2.udp-over-tcp.arpa";
pub(crate) const MAGIC_V1: &str = "sp.udp-over-tcp.arpa";
const UDP_MAX: usize = 65535;

/// 目标是 UoT 魔术地址时返回是不是 v2。
pub(crate) fn magic(t: &Target) -> Option<bool> {
    match t {
        Target::Domain(h, _) if h == MAGIC_V2 => Some(true),
        Target::Domain(h, _) if h == MAGIC_V1 => Some(false),
        _ => None,
    }
}

/// 地址的两种 ATYP 编法。
#[derive(Clone, Copy)]
pub(crate) enum Fmt {
    /// SOCKS：1 IPv4、3 域名、4 IPv6（v2 请求头）。
    Socks,
    /// UoT 包：0 IPv4、1 IPv6、2 域名。
    Uot,
}

pub(crate) async fn read_addr<R: AsyncRead + Unpin>(r: &mut R, fmt: Fmt) -> io::Result<Target> {
    let bad = || io::Error::new(io::ErrorKind::InvalidData, "UoT 地址不合法");
    let atyp = r.read_u8().await?;
    let (v4, v6, dom) = match fmt {
        Fmt::Socks => (1, 4, 3),
        Fmt::Uot => (0, 1, 2),
    };
    let ip = if atyp == v4 {
        let mut b = [0u8; 4];
        r.read_exact(&mut b).await?;
        IpAddr::from(b)
    } else if atyp == v6 {
        let mut b = [0u8; 16];
        r.read_exact(&mut b).await?;
        IpAddr::from(b)
    } else if atyp == dom {
        let len = usize::from(r.read_u8().await?);
        let mut b = vec![0u8; len];
        r.read_exact(&mut b).await?;
        let host = String::from_utf8(b).map_err(|_| bad())?;
        if host.is_empty() {
            return Err(bad());
        }
        let port = r.read_u16().await?;
        return Ok(Target::Domain(host, port));
    } else {
        return Err(bad());
    };
    let port = r.read_u16().await?;
    Ok(Target::Ip(SocketAddr::new(ip, port)))
}

fn write_uot_addr(a: SocketAddr, out: &mut Vec<u8>) {
    let ip = match a.ip() {
        IpAddr::V6(v6) => v6.to_ipv4_mapped().map_or(IpAddr::V6(v6), IpAddr::V4),
        v4 => v4,
    };
    match ip {
        IpAddr::V4(v4) => {
            out.push(0);
            out.extend_from_slice(&v4.octets());
        }
        IpAddr::V6(v6) => {
            out.push(1);
            out.extend_from_slice(&v6.octets());
        }
    }
    out.extend_from_slice(&a.port().to_be_bytes());
}

/// 上游那头的失败（建 socket、路由拒绝、解析、连接）归 upstream，同 Go 的 DialTCP / ListenUDP。
fn upstream(e: io::Error) -> io::Error {
    connerr::mark(Category::Upstream, e)
}

/// 一条 UoT 流的环境：流量记在用户计数上（只记 UDP 负载，帧头不算）。
pub(crate) struct Env<'a> {
    pub(crate) counter: &'a Counter,
    pub(crate) limiter: Option<&'a Bucket>,
    pub(crate) act: &'a Activity,
    /// 这条流的路由闸门。
    pub(crate) gate: UdpGate,
}

/// 把一条已鉴权的 UoT 流桥到 UDP，直到客户端关流或出错。kick / 关入站 / 空闲由调用方 select。
pub(crate) async fn serve<R, W>(mut r: R, mut w: W, v2: bool, env: Env<'_>) -> io::Result<()>
where
    R: AsyncRead + Unpin,
    W: AsyncWrite + Unpin,
{
    let mut fixed = None;
    if v2 {
        let connect = r.read_u8().await? != 0;
        let dest = read_addr(&mut r, Fmt::Socks).await?;
        let port = match &dest {
            Target::Ip(a) => a.port(),
            Target::Domain(_, p) => *p,
        };
        if port == 0 {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "UoT 请求目标端口为 0",
            ));
        }
        if connect {
            fixed = Some(dest);
        }
    }
    let mode = Mode {
        fixed,
        fmt: Fmt::Uot,
        status: false,
    };
    bridge(&mut r, &mut w, mode, env).await
}

/// fless / fraw 子流上的 UoT v2（Go `relayStreamUOT` + `streamframe.UDPAssociationDestination`）：
/// 非 connect 的关联可以不预指定目标（`0.0.0.0:0` / `[::]:0`，fless 出站就这么发）；
/// 其余目标须有端口、不能是未指定地址；connect 必须带真实目标。
pub(crate) async fn serve_stream<R, W>(mut r: R, mut w: W, env: Env<'_>) -> io::Result<()>
where
    R: AsyncRead + Unpin,
    W: AsyncWrite + Unpin,
{
    let connect = r.read_u8().await? != 0;
    let dest = read_addr(&mut r, Fmt::Socks).await?;
    let bad = || io::Error::new(io::ErrorKind::InvalidData, "UoT 请求目标不合法");
    let any = matches!(&dest, Target::Ip(a) if a.port() == 0 && a.ip().is_unspecified());
    let fixed = if any {
        if connect {
            return Err(bad());
        }
        None
    } else {
        match &dest {
            Target::Ip(a) if a.port() == 0 || a.ip().is_unspecified() => return Err(bad()),
            Target::Domain(_, 0) => return Err(bad()),
            _ => {}
        }
        connect.then_some(dest)
    };
    let mode = Mode {
        fixed,
        fmt: Fmt::Uot,
        status: false,
    };
    bridge(&mut r, &mut w, mode, env).await
}

/// 一条 UDP 流的包格式：UoT 与 sing-mux 的 UDP 子流共用同一座桥。
pub(crate) struct Mode {
    /// 目标固定时每包只有 `u16 长度 | 数据`；否则每包前带地址。
    pub(crate) fixed: Option<Target>,
    /// 每包地址的编法（目标固定时不用）。
    pub(crate) fmt: Fmt,
    /// 第一个回包前先写一字节成功状态（sing-mux 子流的响应）。
    pub(crate) status: bool,
}

/// 把一条包流桥到一个上游 UDP socket，直到客户端关流或出错。
pub(crate) async fn bridge<R, W>(r: &mut R, w: &mut W, mode: Mode, env: Env<'_>) -> io::Result<()>
where
    R: AsyncRead + Unpin,
    W: AsyncWrite + Unpin,
{
    let up = env.gate.upstream().map_err(upstream)?;
    // 目标固定：解析一次、只收它的回包
    if let Some(t) = &mode.fixed {
        if !env.gate.allows(t) {
            return Err(upstream(io::Error::new(
                io::ErrorKind::PermissionDenied,
                "目标被规则拒绝",
            )));
        }
        let a = *up
            .resolve(t)
            .await
            .map_err(upstream)?
            .first()
            .ok_or_else(|| upstream(io::Error::other("无地址可连")))?;
        up.connect(outbound::to_v6(a)).await.map_err(upstream)?;
    }
    let fmt = mode.fixed.is_none().then_some(mode.fmt);
    let upl = uplink(r, &up, fmt, mode.fixed.as_ref(), &env);
    let down = downlink(&up, w, fmt, mode.status, &env);
    tokio::pin!(upl, down);
    tokio::select! {
        r = &mut upl => r,
        r = &mut down => r,
    }
}

async fn uplink<R: AsyncRead + Unpin>(
    r: &mut R,
    up: &UdpUp,
    fmt: Option<Fmt>,
    fixed: Option<&Target>,
    env: &Env<'_>,
) -> io::Result<()> {
    let mut buf = vec![0u8; UDP_MAX];
    // 最近一次解析的域名（同一域名连续发包不重复解析）
    let mut cache: Option<(Target, SocketAddr)> = None;
    loop {
        let dest = match fmt {
            None => None,
            Some(f) => match read_addr(r, f).await {
                Ok(t) => Some(t),
                Err(e) if e.kind() == io::ErrorKind::UnexpectedEof => return Ok(()),
                Err(e) => return Err(e),
            },
        };
        let len = match r.read_u16().await {
            Ok(n) => usize::from(n),
            Err(e) if e.kind() == io::ErrorKind::UnexpectedEof => return Ok(()),
            Err(e) => return Err(e),
        };
        r.read_exact(&mut buf[..len]).await?;
        env.act.touch();
        if let Some(l) = env.limiter {
            l.wait(len).await;
        }
        // 目标固定时每包都发往它（socket 已连上）
        let Some(target) = dest.as_ref().or(fixed) else {
            continue;
        };
        let out = env.gate.admit(target, &buf[..len]);
        if out.is_empty() {
            continue;
        }
        let to = match dest {
            None => None,
            Some(t) => {
                let to = match (&t, &cache) {
                    (Target::Ip(a), _) => Some(*a),
                    (_, Some((ct, a))) if *ct == t => Some(*a),
                    _ => match up.resolve(&t).await {
                        Ok(v) => {
                            cache = Some((t.clone(), v[0]));
                            Some(v[0])
                        }
                        // 解析不了、被拦：只丢这个包
                        Err(_) => None,
                    },
                };
                match to {
                    Some(a) if !outbound::blocked(&a) => Some(outbound::to_v6(a)),
                    _ => continue,
                }
            }
        };
        for p in out.iter() {
            let sent = match to {
                None => up.send(p).await.is_ok(),
                Some(a) => up.send_to(p, a).await.is_ok(),
            };
            if sent {
                env.counter.up.fetch_add(p.len() as u64, Ordering::Relaxed);
            }
        }
    }
}

async fn downlink<W: AsyncWrite + Unpin>(
    up: &UdpUp,
    w: &mut W,
    fmt: Option<Fmt>,
    mut status: bool,
    env: &Env<'_>,
) -> io::Result<()> {
    let mut buf = vec![0u8; UDP_MAX];
    let mut out = Vec::with_capacity(UDP_MAX + 32);
    loop {
        let (n, src) = match up.recv_from(&mut buf).await {
            Ok(x) => x,
            Err(e) if e.kind() == io::ErrorKind::ConnectionRefused => continue,
            Err(e) => return Err(e),
        };
        env.act.touch();
        if let Some(l) = env.limiter {
            l.wait(n).await;
        }
        out.clear();
        if std::mem::take(&mut status) {
            out.push(0);
        }
        match fmt {
            Some(Fmt::Uot) => write_uot_addr(src, &mut out),
            Some(Fmt::Socks) => Target::write_addr(src, &mut out),
            None => {}
        }
        out.extend_from_slice(&u16::try_from(n).unwrap_or(u16::MAX).to_be_bytes());
        out.extend_from_slice(&buf[..n]);
        w.write_all(&out).await?;
        w.flush().await?;
        env.counter.down.fetch_add(n as u64, Ordering::Relaxed);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[tokio::test]
    async fn addr_formats() {
        let mut r: &[u8] = &[0, 1, 2, 3, 4, 0, 53];
        assert_eq!(
            read_addr(&mut r, Fmt::Uot).await.unwrap(),
            Target::Ip("1.2.3.4:53".parse().unwrap())
        );
        let mut r: &[u8] = &[2, 1, b'a', 0, 80];
        assert_eq!(
            read_addr(&mut r, Fmt::Uot).await.unwrap(),
            Target::Domain("a".into(), 80)
        );
        let mut r: &[u8] = &[3, 1, b'a', 0, 80];
        assert_eq!(
            read_addr(&mut r, Fmt::Socks).await.unwrap(),
            Target::Domain("a".into(), 80)
        );
        let mut r: &[u8] = &[3, 0];
        assert!(read_addr(&mut r, Fmt::Uot).await.is_err());
        let mut out = Vec::new();
        write_uot_addr("[::ffff:1.2.3.4]:53".parse().unwrap(), &mut out);
        assert_eq!(out, [0, 1, 2, 3, 4, 0, 53]);
        assert_eq!(magic(&Target::Domain(MAGIC_V2.into(), 0)), Some(true));
        assert_eq!(magic(&Target::Domain(MAGIC_V1.into(), 0)), Some(false));
    }
}
