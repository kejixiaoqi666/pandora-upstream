//! fraw 的一条数据通道（同 Go `handleFrawStream` + `frawwire.ReadRequest` + `streamframe`）：
//!
//! 1. 10 秒内读请求头 `[1, cmd]` + SOCKS 地址（cmd 1 = TCP、2 = UDP）；
//! 2. 用户仍是当前（没被删、没换口令），否则回 `[1, 1]`；
//! 3. TCP：15 秒内拨目标，成功回 `[1, 0]`，失败回 `[1, 1]`；UDP：回 `[1, 0]` 后走 UoT v2；
//! 4. 之后两个方向都是 `streamframe` 分帧，各自有 FIN，可以半关闭。
//!
//! 热路径：上行读通道（驱动挂进来的消息按需切走）→ 解帧 → 写上游；下行读上游 → 分帧 → 写通道（有界缓冲，
//! 驱动按通道待办发出）。每条流两块 16 KiB 缓冲、一块分帧缓冲，循环里不再分配；`tokio::io::split`
//! 的内部锁只在同一任务里两个方向交替持有，无争用。

use std::io;
use std::net::{IpAddr, Ipv4Addr, SocketAddr};
use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::Duration;

use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::sync::Notify;

use super::chan::Stream;
use crate::connerr::{self, Category, Stage};
use crate::idle::Activity;
use crate::limit::Bucket;
use crate::streamframe::{self, Decoder};
use crate::target::Target;
use crate::vless::{Shared, UserEntry};
use crate::{uot, wait_true};

/// 读请求头的时限（同 Go `ReadRequest` 的 10 秒）。
const HEADER_TIMEOUT: Duration = Duration::from_secs(10);
/// 拨目标的时限（同 Go 15 秒）。
const DIAL_TIMEOUT: Duration = Duration::from_secs(15);
const CMD_TCP: u8 = 1;
const CMD_UDP: u8 = 2;
/// 请求头最长：2 + 1 + 1 + 255 + 2。
const MAX_HEADER: usize = 261;

fn bad() -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, "fraw 通道请求不合法")
}

fn truncated() -> io::Error {
    io::Error::new(io::ErrorKind::UnexpectedEof, "fraw 通道在 FIN 之前结束")
}

/// 已读字节里认请求头：Ok(None) 要再读；成功给命令、目标与头长。
fn parse_request(b: &[u8]) -> io::Result<Option<(u8, Target, usize)>> {
    if b.len() < 3 {
        return Ok(None);
    }
    let cmd = b[1];
    if b[0] != 1 || !matches!(cmd, CMD_TCP | CMD_UDP) || !matches!(b[2], 1 | 3 | 4) {
        return Err(bad());
    }
    let any = Target::Ip(SocketAddr::new(IpAddr::V4(Ipv4Addr::UNSPECIFIED), 0));
    // 空域名（sing 写法里没有初始目标）：只有 UDP 关联且端口 0 认作 0.0.0.0:0
    let (target, n) = if b[2] == 3 && b.get(3) == Some(&0) {
        let Some(p) = b.get(4..6) else {
            return Ok(None);
        };
        let port = u16::from_be_bytes([p[0], p[1]]);
        if cmd != CMD_UDP || port != 0 {
            return Err(bad());
        }
        (any.clone(), 4)
    } else {
        match Target::parse(&b[2..]) {
            Some(t) => t,
            None if b.len() >= MAX_HEADER => return Err(bad()),
            None => return Ok(None),
        }
    };
    // 同 Go：TCP 端口非 0；UDP 用 `UDPAssociationDestination`（未指定地址 + 端口 0 规范成 0.0.0.0:0）
    let ok = match (&target, cmd) {
        (_, CMD_TCP) => target.port() != 0,
        (Target::Ip(a), _) => {
            (a.port() == 0 && a.ip().is_unspecified())
                || (a.port() != 0 && !a.ip().is_unspecified())
        }
        (Target::Domain(_, p), _) => *p != 0,
    };
    if !ok {
        return Err(bad());
    }
    Ok(Some((cmd, target, 2 + n)))
}

/// 读请求头；多读到的字节（客户端紧跟着发的上行帧）一并交回。
async fn read_request(s: &mut Stream) -> io::Result<(u8, Target, Vec<u8>)> {
    let mut buf = Vec::with_capacity(MAX_HEADER);
    let mut chunk = [0u8; 512];
    loop {
        if let Some((cmd, t, n)) = parse_request(&buf)? {
            return Ok((cmd, t, buf.split_off(n)));
        }
        let n = s.read(&mut chunk).await?;
        if n == 0 {
            return Err(if buf.is_empty() {
                pdnd_reality::clean_eof("EOF")
            } else {
                truncated()
            });
        }
        buf.extend_from_slice(&chunk[..n]);
    }
}

/// 上行的去向：写到哪、要不要限速与记账。
struct Sink<'a, W> {
    w: W,
    lim: Option<&'a Bucket>,
    counter: Option<&'a AtomicU64>,
    act: &'a Activity,
}

/// 上行：解帧写给 `sink`；收到 FIN 半关 `sink` 并通知 `fin`。只在出错或客户端关通道时返回。
async fn uplink<R, W>(
    r: &mut R,
    rest: Vec<u8>,
    fin: &Notify,
    mut sink: Sink<'_, W>,
) -> io::Result<()>
where
    R: AsyncRead + Unpin,
    W: AsyncWrite + Unpin,
{
    let mut dec = Decoder::default();
    let mut out = Vec::new();
    let mut buf = vec![0u8; streamframe::MAX_PAYLOAD.max(rest.len())];
    // 先处理请求头之后预读到的字节
    let mut n = rest.len();
    buf[..n].copy_from_slice(&rest);
    loop {
        if n > 0 {
            let was = dec.finished();
            out.clear();
            let done = dec.feed(&buf[..n], &mut out).map_err(|_| bad())?;
            if !out.is_empty() {
                sink.act.touch();
                if let Some(l) = sink.lim {
                    l.wait(out.len()).await;
                }
                sink.w.write_all(&out).await?;
                if let Some(c) = sink.counter {
                    c.fetch_add(out.len() as u64, Ordering::Relaxed);
                }
            }
            if done && !was {
                // 客户端上行结束：半关对端，下行照常
                sink.w.shutdown().await?;
                fin.notify_one();
            }
        }
        n = r.read(&mut buf).await?;
        if n == 0 {
            // FIN 之后客户端关通道是正常收尾
            return if dec.finished() {
                Ok(())
            } else {
                Err(truncated())
            };
        }
    }
}

/// 下行：读 `r` 分帧写给通道；`r` 结束发 FIN。
async fn downlink<R, W>(
    r: &mut R,
    w: &mut W,
    lim: Option<&Bucket>,
    counter: Option<&AtomicU64>,
    act: &Activity,
) -> io::Result<()>
where
    R: AsyncRead + Unpin,
    W: AsyncWrite + Unpin,
{
    let mut buf = vec![0u8; streamframe::MAX_PAYLOAD];
    let mut f = Vec::with_capacity(streamframe::MAX_PAYLOAD + 3);
    loop {
        let n = r.read(&mut buf).await?;
        if n == 0 {
            w.write_all(&streamframe::FIN).await?;
            return w.flush().await;
        }
        act.touch();
        if let Some(l) = lim {
            l.wait(n).await;
        }
        f.clear();
        streamframe::encode(&buf[..n], &mut f);
        w.write_all(&f).await?;
        if let Some(c) = counter {
            c.fetch_add(n as u64, Ordering::Relaxed);
        }
    }
}

/// 一条通道的处理（每条一个任务）。
pub(crate) async fn handle(mut s: Stream, user: Arc<UserEntry>, sh: Arc<Shared>, peer: SocketAddr) {
    let report = |e: &io::Error| sh.stats.report(Stage::Session, peer, e);
    let (cmd, target, rest) = match tokio::time::timeout(HEADER_TIMEOUT, read_request(&mut s)).await
    {
        Ok(Ok(r)) => r,
        Ok(Err(e)) => return report(&e),
        Err(_) => return report(&connerr::timed_out("fraw 通道请求头超时")),
    };
    let (kick, closed) = (user.kick.subscribe(), sh.closed.subscribe());
    // 同 Go：用户被删或换了口令，已建的通道也不能再开新目标
    if *kick.borrow() || *closed.borrow() {
        let _ = s.write_all(&streamframe::REFUSED).await;
        return;
    }
    let Some(_conn) = user.caps.conn_permit(user.id) else {
        report(&connerr::conn_limit());
        let _ = s.write_all(&streamframe::REFUSED).await;
        return;
    };
    let limiter = sh.limiter(&user);
    let lim = limiter.as_deref();
    let act = Activity::new();
    let fin = Notify::new();
    if cmd == CMD_UDP {
        if s.write_all(&streamframe::ACCEPTED).await.is_err() {
            return;
        }
        let (mut sr, mut sw) = tokio::io::split(s);
        let (a, b) = tokio::io::duplex(64 * 1024);
        let (mut ar, aw) = tokio::io::split(a);
        let (br, bw) = tokio::io::split(b);
        // 限速与记账在 UoT 桥里按 UDP 载荷算
        let sink = Sink {
            w: aw,
            lim: None,
            counter: None,
            act: &act,
        };
        let env = uot::Env {
            counter: &user.counter,
            limiter: lim,
            act: &act,
            gate: user.caps.udp_gate(user.id, peer),
        };
        tokio::select! {
            _ = uplink(&mut sr, rest, &fin, sink) => {}
            _ = downlink(&mut ar, &mut sw, None, None, &act) => {}
            r = uot::serve_stream(br, bw, env) => {
                if let Err(e) = r {
                    report(&e);
                }
            }
            () = wait_true(kick) => {}
            () = wait_true(closed) => {}
            () = act.idle() => {}
        }
        return;
    }
    let up = tokio::select! {
        r = tokio::time::timeout(DIAL_TIMEOUT, user.caps.dial_tcp(user.id, peer, &target)) => r,
        () = wait_true(kick.clone()) => return,
        () = wait_true(closed.clone()) => return,
    };
    let up = match up {
        Ok(Ok(u)) => u,
        Ok(Err(e)) => {
            report(&e);
            let _ = s.write_all(&streamframe::REFUSED).await;
            return;
        }
        Err(_) => {
            let e = connerr::timed_out("fraw dial target: i/o timeout");
            report(&connerr::mark(Category::Upstream, e));
            let _ = s.write_all(&streamframe::REFUSED).await;
            return;
        }
    };
    if s.write_all(&streamframe::ACCEPTED).await.is_err() {
        return;
    }
    let (mut sr, mut sw) = tokio::io::split(s);
    let (mut ur, uw) = up.into_split();
    let sink = Sink {
        w: uw,
        lim,
        counter: Some(&user.counter.up),
        act: &act,
    };
    let upload = uplink(&mut sr, rest, &fin, sink);
    let download = downlink(&mut ur, &mut sw, lim, Some(&user.counter.down), &act);
    tokio::pin!(upload, download);
    let (mut up_fin, mut down_done) = (false, false);
    // 两个方向都收尾才结束；任何一侧出错、客户端关通道、被踢、换代、空闲都立刻结束
    while !(up_fin && down_done) {
        tokio::select! {
            _ = &mut upload => break,
            () = fin.notified(), if !up_fin => up_fin = true,
            r = &mut download, if !down_done => {
                if r.is_err() {
                    break;
                }
                down_done = true;
            }
            () = wait_true(kick.clone()) => break,
            () = wait_true(closed.clone()) => break,
            () = act.idle() => break,
        }
    }
}

#[cfg(test)]
#[path = "stream_tests.rs"]
mod tests;
