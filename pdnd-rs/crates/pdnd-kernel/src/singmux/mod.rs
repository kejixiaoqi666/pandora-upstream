//! sing-mux 多路复用服务端（sing-box 的 multiplex、mihomo 的 smux），与 Go 版 `kernel/singmux.go` 同口径。
//!
//! 客户端把一个复用会话当作一条到 `sp.mux.sing-box.arpa:444` 的普通 TCP 代理请求发出；
//! VLESS / VMess / Trojan / Shadowsocks 在认证、登记在线设备之后见到这个目标就交到 [`serve`]。
//!
//! 会话请求头：`版本(0|1) | 协议(0 smux、1 yamux、2 h2mux)`，版本 1 再跟 `填充开关(1)`，
//! 开了填充还有 `填充长(u16) | 填充`，之后外层两个方向各自的前 16 次读写带填充（见 [`padding`]）。
//! 子流请求头：`标志(u16) | SOCKS 地址`，标志第 0 位 UDP、第 1 位每包带地址。
//! 服务端在第一次往回写时先写一字节状态 0；拨不通时写 `1 | 变长长度 | 原因` 后关流。
//!
//! 口径（同 Go 版）：
//! - 带不带填充都收；不开 TCP Brutal，客户端问起时回「未启用」。
//! - 外层连接是一个用户会话：吊销用户或换代关外层，里面的子流跟着断；子流共用该用户的限速桶，
//!   流量记在该用户头上；每条子流各占一个连接数名额（外层会话本身不占）。
//! - 子流没有半关闭：一侧结束即两端全关。
//!
//! 与 Go 版的差别：UDP 子流一条流一个上游 socket（Go 每个目标一个，并按目标数计 UDP 会话名额），
//! 同 [`crate::uot`]；一条会话里同时存在的子流上限 1024（Go 不设）。

mod h2mux;
mod padding;
mod smux;
#[cfg(test)]
mod tests;
mod yamux;

use std::io;
use std::net::SocketAddr;
use std::sync::Arc;
use std::sync::atomic::Ordering;

use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::sync::{mpsc, watch};

use crate::connerr::{self, Category, Stage};
use crate::idle::Activity;
use crate::limit::Bucket;
use crate::quota::UserCaps;
use crate::stats::Counter;
use crate::target::Target;
use crate::uot::{self, Fmt};
use crate::wait_true;

const HOST: &str = "sp.mux.sing-box.arpa";
const PORT: u16 = 444;
const BRUTAL_HOST: &str = "_BrutalBwExchange";
const PROTO_SMUX: u8 = 0;
const PROTO_YAMUX: u8 = 1;
const PROTO_H2MUX: u8 = 2;
const FLAG_UDP: u16 = 1;
const FLAG_ADDR: u16 = 2;
/// 一条会话里同时存在的子流上限。
const MAX_STREAMS: usize = 1024;
/// 发往客户端的帧队列。
const OUT_QUEUE: usize = 64;
/// 子流与会话之间的内存管道容量。
const PIPE: usize = 64 * 1024;
const CHUNK: usize = 16 * 1024;

/// 请求目标是不是 sing-mux 约定的复用地址。
pub(crate) fn is_dest(t: &Target) -> bool {
    matches!(t, Target::Domain(h, PORT) if h == HOST)
}

/// 各协议的用户记录里复用会话要用的那部分。
pub(crate) trait MuxUser: Send + Sync + 'static {
    fn id(&self) -> i64;
    fn counter(&self) -> &Counter;
    fn caps(&self) -> &UserCaps;
}

macro_rules! mux_user {
    ($t:ty) => {
        impl crate::singmux::MuxUser for $t {
            fn id(&self) -> i64 {
                self.id
            }
            fn counter(&self) -> &crate::stats::Counter {
                &self.counter
            }
            fn caps(&self) -> &crate::quota::UserCaps {
                &self.caps
            }
        }
    };
}
pub(crate) use mux_user;

/// 一个入站交给复用会话的东西。
pub(crate) struct Ctx {
    pub(crate) user: Arc<dyn MuxUser>,
    pub(crate) limiter: Option<Arc<Bucket>>,
    pub(crate) kick: watch::Receiver<bool>,
    pub(crate) closed: watch::Receiver<bool>,
    pub(crate) peer: SocketAddr,
    /// 日志里的协议名，与外层一致。
    pub(crate) proto: &'static str,
    /// 失败上报口（与外层入站同一份）。
    pub(crate) stats: Arc<crate::stats::Stats>,
}

/// 在已认证的明文流上跑复用会话，直到客户端关闭、会话出错、用户被吊销或入站换代。
/// `initial` 是请求头之后已经读到的字节。
pub(crate) async fn serve<S>(s: S, initial: Vec<u8>, ctx: Ctx)
where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let mut s = padding::Outer::new(s, initial);
    let (kick, closed) = (ctx.kick.clone(), ctx.closed.clone());
    let ctx = Arc::new(ctx);
    let session = async {
        let proto = match request(&mut s).await {
            Ok((proto, pad)) => {
                s.pad = pad;
                proto
            }
            Err(e) => {
                tracing::debug!(peer = %ctx.peer, proto = ctx.proto, err = %e, "sing-mux 请求头不对");
                return;
            }
        };
        match proto {
            PROTO_SMUX => smux::serve(s, ctx.clone()).await,
            PROTO_YAMUX => yamux::serve(s, ctx.clone()).await,
            _ => h2mux::serve(s, ctx.clone()).await,
        }
    };
    tokio::select! {
        () = session => {}
        () = wait_true(kick) => {}
        () = wait_true(closed) => {}
    }
}

fn invalid(what: &'static str) -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, what)
}

/// 读会话请求头，返回复用协议与是否带填充。
async fn request<R: AsyncRead + Unpin>(r: &mut R) -> io::Result<(u8, bool)> {
    let version = r.read_u8().await?;
    if version > 1 {
        return Err(invalid("版本不支持"));
    }
    let proto = r.read_u8().await?;
    if !matches!(proto, PROTO_SMUX | PROTO_YAMUX | PROTO_H2MUX) {
        return Err(invalid("复用协议不认识"));
    }
    let mut pad = false;
    if version == 1 {
        pad = r.read_u8().await? != 0;
        if pad {
            let len = r.read_u16().await?;
            let mut skip = r.take(u64::from(len));
            if tokio::io::copy(&mut skip, &mut tokio::io::sink()).await? != u64::from(len) {
                return Err(io::ErrorKind::UnexpectedEof.into());
            }
        }
    }
    Ok((proto, pad))
}

/// 把排队的帧写到外层；攒到队列空再冲刷一次。
async fn write_frames<W: AsyncWrite + Unpin>(
    w: &mut W,
    mut rx: mpsc::Receiver<Vec<u8>>,
) -> io::Result<()> {
    while let Some(f) = rx.recv().await {
        w.write_all(&f).await?;
        while let Ok(f) = rx.try_recv() {
            w.write_all(&f).await?;
        }
        w.flush().await?;
    }
    Ok(())
}

fn put_uvarint(mut v: usize, out: &mut Vec<u8>) {
    while v >= 0x80 {
        out.push((v & 0x7f) as u8 | 0x80);
        v >>= 7;
    }
    out.push(v as u8);
}

/// 子流拨不通：`1 | 变长长度 | 原因`。
async fn fail<W: AsyncWrite + Unpin>(w: &mut W, why: &str) {
    let mut out = vec![1u8];
    put_uvarint(why.len(), &mut out);
    out.extend_from_slice(why.as_bytes());
    let _ = w.write_all(&out).await;
    let _ = w.flush().await;
}

/// 一条子流：读请求头、按 TCP / UDP 转发，结束时关写端。
async fn stream<S: AsyncRead + AsyncWrite + Unpin>(s: S, ctx: &Ctx) {
    let (mut r, mut w) = tokio::io::split(s);
    serve_stream(&mut r, &mut w, ctx).await;
    let _ = w.shutdown().await;
}

async fn serve_stream<R, W>(r: &mut R, w: &mut W, ctx: &Ctx)
where
    R: AsyncRead + Unpin,
    W: AsyncWrite + Unpin,
{
    let peer = ctx.peer;
    let head = async {
        let flags = r.read_u16().await?;
        io::Result::Ok((flags, uot::read_addr(r, Fmt::Socks).await?))
    };
    let (flags, dest) = match head.await {
        Ok(x) => x,
        Err(e) => {
            tracing::debug!(%peer, proto = ctx.proto, err = %e, "sing-mux 子流请求头读不出");
            return;
        }
    };
    let user = &*ctx.user;
    let lim = ctx.limiter.as_deref();
    if flags & FLAG_UDP == 0 && matches!(&dest, Target::Domain(h, _) if h == BRUTAL_HOST) {
        // TCP Brutal 协商：读走客户端报的收速，回「未启用」
        if r.read_u64().await.is_ok() {
            let why = "brutal is not enabled by the server";
            let mut out = vec![0u8, 0];
            put_uvarint(why.len(), &mut out);
            out.extend_from_slice(why.as_bytes());
            let _ = w.write_all(&out).await;
        }
        return;
    }
    let Some(_conn) = user.caps().conn_permit(user.id()) else {
        ctx.stats
            .report(Stage::Session, peer, &connerr::conn_limit());
        return fail(w, "已达连接数上限").await;
    };
    let act = Activity::new();
    if flags & FLAG_UDP != 0 {
        let mode = uot::Mode {
            fixed: (flags & FLAG_ADDR == 0).then_some(dest),
            fmt: Fmt::Socks,
            status: true,
        };
        let env = uot::Env {
            counter: user.counter(),
            limiter: lim,
            act: &act,
            gate: user.caps().udp_gate(user.id(), peer),
        };
        tokio::select! {
            r = uot::bridge(r, w, mode, env) => if let Err(e) = r {
                // 同 Go：只报上游那头的失败（Go 经 onDrop 报），客户端那头断开不报
                if connerr::classify(Stage::Session, &e) == Category::Upstream {
                    ctx.stats.report(Stage::Session, peer, &e);
                } else {
                    tracing::debug!(%peer, proto = ctx.proto, err = %e, "sing-mux UDP 子流结束");
                }
            },
            () = act.idle() => {}
        }
        return;
    }
    let up = match user.caps().dial_tcp(user.id(), peer, &dest).await {
        Ok(u) => u,
        Err(e) => {
            ctx.stats.report(Stage::Session, peer, &e);
            return fail(w, &e.to_string()).await;
        }
    };
    let (mut ur, mut uw) = up.into_split();
    let counter = user.counter();
    let upload = async {
        let mut buf = vec![0u8; CHUNK];
        loop {
            let n = r.read(&mut buf).await?;
            if n == 0 {
                return io::Result::Ok(());
            }
            act.touch();
            if let Some(l) = lim {
                l.wait(n).await;
            }
            uw.write_all(&buf[..n]).await?;
            counter.up.fetch_add(n as u64, Ordering::Relaxed);
        }
    };
    let download = async {
        // 第一次往回写时带上成功状态
        let mut buf = vec![0u8; 1 + CHUNK];
        let mut head = 1;
        loop {
            let n = ur.read(&mut buf[head..]).await?;
            if n == 0 {
                return io::Result::Ok(());
            }
            act.touch();
            if let Some(l) = lim {
                l.wait(n).await;
            }
            w.write_all(&buf[..head + n]).await?;
            w.flush().await?;
            head = 0;
            counter.down.fetch_add(n as u64, Ordering::Relaxed);
        }
    };
    // 子流没有半关闭：一侧结束两端全关（同 Go 版 NoHalfClose）
    tokio::select! {
        _ = upload => {}
        _ = download => {}
        () = act.idle() => {}
    }
}
