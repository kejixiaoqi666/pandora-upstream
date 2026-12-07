//! Fless 的子流：AnyTLS 子流里再套一层「目标确认 + 分帧 + 方向 FIN」（见 `crate::streamframe`），
//! 同 Go 版 `kernel/fless_session.go`。与普通 AnyTLS 子流的差别：
//!
//! - 目标拨通后除了 AnyTLS 的 SYNACK，还在子流里发 `[1, 0]`；拒绝时发 `[1, 1]`，不带原因；
//! - 两个方向各自有 FIN，可以半关闭；底层子流在 FIN 之前结束算截断；
//! - UDP 只认 UoT v2 的魔术地址。

use std::io;
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::Duration;

use tokio::io::{AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::sync::{Notify, mpsc};

use crate::connerr::{self, Category, Stage};
use crate::idle::Activity;
use crate::limit::Bucket;
use crate::streamframe::{self, Decoder};
use crate::vless::anytls::{CMD_PSH, CMD_SYNACK, Ctx, frame, read_target, send};
use crate::{uot, wait_true};

/// 子流开头读目标地址的时限（同 Go 版 `StreamHeaderTimeout`）。
const HEADER_TIMEOUT: Duration = Duration::from_secs(10);
/// 拨目标的时限。
const DIAL_TIMEOUT: Duration = Duration::from_secs(15);

fn truncated() -> io::Error {
    io::Error::new(io::ErrorKind::UnexpectedEof, "fless 子流在 FIN 之前结束")
}

fn invalid(_: streamframe::Invalid) -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, "fless 子流帧不合法")
}

/// 子流里发一段字节（封成 AnyTLS 的 PSH 帧）。
async fn psh(ctx: &Ctx, sid: u32, data: &[u8]) -> io::Result<()> {
    send(&ctx.frames, frame(CMD_PSH, sid, data)).await
}

/// 上行的去向：写到哪、要不要限速与记账。
struct Sink<'a, W> {
    w: W,
    lim: Option<&'a Bucket>,
    counter: Option<&'a AtomicU64>,
    act: &'a Activity,
}

impl<W: AsyncWrite + Unpin> Sink<'_, W> {
    async fn data(&mut self, d: &[u8]) -> io::Result<()> {
        self.act.touch();
        if let Some(l) = self.lim {
            l.wait(d.len()).await;
        }
        self.w.write_all(d).await?;
        if let Some(c) = self.counter {
            c.fetch_add(d.len() as u64, Ordering::Relaxed);
        }
        Ok(())
    }
}

/// 上行：解帧后把载荷写给 `sink`；收到 FIN 时半关 `sink` 并通知 `fin`，之后再有数据算违规。
/// 只在出错或客户端关掉子流时返回。
async fn uplink<W: AsyncWrite + Unpin>(
    rx: &mut mpsc::Receiver<Vec<u8>>,
    rest: Vec<u8>,
    fin: &Notify,
    mut sink: Sink<'_, W>,
) -> io::Result<()> {
    let mut dec = Decoder::default();
    let mut out = Vec::new();
    let mut next = Some(rest);
    loop {
        let chunk = match next.take() {
            Some(c) => c,
            None => match rx.recv().await {
                Some(c) => c,
                // FIN 之后客户端关子流是正常收尾
                None if dec.finished() => return Ok(()),
                None => return Err(truncated()),
            },
        };
        let was = dec.finished();
        out.clear();
        let done = dec.feed(&chunk, &mut out).map_err(invalid)?;
        if !out.is_empty() {
            sink.data(&out).await?;
        }
        if done && !was {
            // 客户端上行结束：半关对端，下行照常
            sink.w.shutdown().await?;
            fin.notify_one();
        }
    }
}

/// 子流主体，返回是否已确认目标（没确认的由调用方回拒绝）。
pub(crate) async fn handle(sid: u32, rx: &mut mpsc::Receiver<Vec<u8>>, ctx: &Ctx) -> bool {
    let peer = ctx.peer;
    // 同 Go：sing-anytls 读不出目标只写空日志器，不报
    let Ok(Some((target, rest))) = tokio::time::timeout(HEADER_TIMEOUT, read_target(rx)).await
    else {
        tracing::debug!(%peer, "fless 子流目标地址读不出");
        return false;
    };
    // 有了第一条目标子流，外层连接不再受认证后的空闲时限约束
    ctx.first.store(true, Ordering::Relaxed);
    let user = &ctx.user;
    let Some(_online) = ctx
        .stats
        .enter(user.id, peer.ip(), user.caps.device_limit())
    else {
        ctx.stats
            .report(Stage::Session, peer, &ctx.stats.device_limit());
        return false;
    };
    let Some(_conn) = user.caps.conn_permit(user.id) else {
        ctx.stats
            .report(Stage::Session, peer, &connerr::conn_limit());
        return false;
    };
    let act = Activity::new();
    let lim = ctx.limiter.as_deref();
    let fin = Notify::new();
    if uot::magic(&target) == Some(true) {
        if confirm(ctx, sid).await.is_err() {
            return true;
        }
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
        let feed = uplink(rx, rest, &fin, sink);
        let back = async {
            let mut buf = vec![0u8; streamframe::MAX_PAYLOAD];
            let mut f = Vec::with_capacity(streamframe::MAX_PAYLOAD + 3);
            loop {
                let n = ar.read(&mut buf).await?;
                if n == 0 {
                    return psh(ctx, sid, &streamframe::FIN).await;
                }
                act.touch();
                f.clear();
                streamframe::encode(&buf[..n], &mut f);
                psh(ctx, sid, &f).await?;
            }
        };
        let env = uot::Env {
            counter: &user.counter,
            limiter: lim,
            act: &act,
            gate: ctx.user.caps.udp_gate(ctx.user.id, ctx.peer),
        };
        tokio::select! {
            _ = feed => {}
            _ = back => {}
            r = uot::serve_stream(br, bw, env) => {
                if let Err(e) = r {
                    ctx.stats.report(Stage::Session, peer, &e);
                }
            }
            () = wait_true(ctx.kick.clone()) => {}
            () = wait_true(ctx.closed.clone()) => {}
            () = act.idle() => {}
        }
        return true;
    }
    let up = tokio::select! {
        r = tokio::time::timeout(DIAL_TIMEOUT, ctx.user.caps.dial_tcp(ctx.user.id, ctx.peer, &target)) => r,
        () = wait_true(ctx.kick.clone()) => return false,
        () = wait_true(ctx.closed.clone()) => return false,
    };
    // 同 Go：15 秒请求时限，DialTCP 错误一律归 upstream（dial_tcp 已打标）
    let up = match up {
        Ok(Ok(u)) => u,
        Ok(Err(e)) => {
            ctx.stats.report(Stage::Session, peer, &e);
            return false;
        }
        Err(_) => {
            let e = connerr::timed_out("fless dial target: i/o timeout");
            let e = connerr::mark(Category::Upstream, e);
            ctx.stats.report(Stage::Session, peer, &e);
            return false;
        }
    };
    if confirm(ctx, sid).await.is_err() {
        return true;
    }
    let (mut ur, uw) = up.into_split();
    let sink = Sink {
        w: uw,
        lim,
        counter: Some(&user.counter.up),
        act: &act,
    };
    let upload = uplink(rx, rest, &fin, sink);
    let download = async {
        let mut buf = vec![0u8; streamframe::MAX_PAYLOAD];
        let mut f = Vec::with_capacity(streamframe::MAX_PAYLOAD + 3);
        loop {
            let n = ur.read(&mut buf).await?;
            if n == 0 {
                // 上游下行结束：发本方向 FIN，上行照常
                return psh(ctx, sid, &streamframe::FIN).await;
            }
            act.touch();
            if let Some(l) = lim {
                l.wait(n).await;
            }
            f.clear();
            streamframe::encode(&buf[..n], &mut f);
            psh(ctx, sid, &f).await?;
            user.counter.down.fetch_add(n as u64, Ordering::Relaxed);
        }
    };
    tokio::pin!(upload, download);
    let (mut up_fin, mut down_done) = (false, false);
    // 两个方向都收尾才结束；任何一侧出错、客户端关子流、被踢、换代、空闲都立刻结束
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
            () = wait_true(ctx.kick.clone()) => break,
            () = wait_true(ctx.closed.clone()) => break,
            () = act.idle() => break,
        }
    }
    true
}

/// 目标已就绪：先回 AnyTLS 的 SYNACK（v2），再在子流里发确认。
async fn confirm(ctx: &Ctx, sid: u32) -> io::Result<()> {
    if ctx.v2 {
        send(&ctx.frames, frame(CMD_SYNACK, sid, &[])).await?;
    }
    psh(ctx, sid, &streamframe::ACCEPTED).await
}
