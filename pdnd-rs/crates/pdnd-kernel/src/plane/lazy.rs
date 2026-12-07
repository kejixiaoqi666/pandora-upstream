//! 按需嗅探的懒拨号（Go 版 `kernel/sniff_conn.go`）。
//!
//! 目标没有域名、而分流规则用得上域名或应用层协议时（`Engine::needs_sniff`），不立即拨号：
//! 先攒客户端最先写来的字节，认出 TLS SNI / HTTP Host / BitTorrent 后按嗅探结果选出站、拨号，
//! 再把攒的字节写出去。嗅探结果只用于选出站，拨的仍是客户端给的目标地址；审计命中也按嗅探后的结果计。
//!
//! 服务端先说话的协议（SMTP、SSH 等）客户端不先发数据：等满嗅探超时就按原信息拨号。
//! 代价：拨号推迟到首批数据之后，拨号失败不能再在入站握手阶段回给客户端，表现为连接建立后立即断开。
//!
//! 与 Go 的差异：调用方拿到的是本进程内的管道，嗅探后的数据一直经桥接任务转一手（Go 拨号后交出
//! 上游连接）。

use std::io;
use std::net::{Ipv4Addr, SocketAddr};
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::Duration;

use tokio::io::{AsyncReadExt, AsyncWriteExt, DuplexStream};
use tokio::time::Instant;

use super::{Runtime, Upstream};
use crate::route::Meta;
use crate::sniff;
use crate::target::Target;

/// 嗅探后拨号的上限。
const DIAL_TIMEOUT: Duration = Duration::from_secs(15);
const PIPE: usize = 64 * 1024;
/// 上行已结束（调用方半关或已丢弃连接）后，下行最多再空等这么久。
const LINGER: Duration = Duration::from_secs(120);
const LINGER_TICK: Duration = Duration::from_secs(15);

pub(super) fn dial(rt: Arc<Runtime>, user: i64, m: Meta, dest: Target) -> Upstream {
    // 上行、下行各一条管道：调用方丢掉哪一半，桥接任务就看到那个方向结束
    let (up_w, up_r) = tokio::io::duplex(PIPE);
    let (down_w, down_r) = tokio::io::duplex(PIPE);
    tokio::spawn(async move {
        if let Err(e) = run(&rt, user, m, &dest, up_r, down_w).await {
            tracing::debug!(err = %e, "嗅探后的连接结束");
        }
    });
    Upstream::Pipe {
        rd: down_r,
        wr: up_w,
        // 还没拨号，没有本机地址
        local: SocketAddr::from((Ipv4Addr::UNSPECIFIED, 0)),
    }
}

/// 攒首批数据到能下结论为止：认全、攒满、超时或客户端半关。返回（嗅探结果, 攒的字节, 上行是否已结束）。
async fn collect(lr: &mut DuplexStream) -> io::Result<(sniff::Sniffed, Vec<u8>, bool)> {
    let mut buf = Vec::with_capacity(2048);
    let deadline = Instant::now() + sniff::timeout();
    let mut eof = false;
    loop {
        let (found, done) = sniff::sniff(&buf);
        if done || eof || buf.len() >= sniff::MAX_BYTES {
            return Ok((found, buf, eof));
        }
        match tokio::time::timeout_at(deadline, lr.read_buf(&mut buf)).await {
            Ok(Ok(0)) => eof = true,
            Ok(Ok(_)) => {}
            Ok(Err(e)) => return Err(e),
            Err(_) => return Ok((found, buf, eof)),
        }
    }
}

async fn run(
    rt: &Runtime,
    user: i64,
    mut m: Meta,
    dest: &Target,
    mut lr: DuplexStream,
    mut lw: DuplexStream,
) -> io::Result<()> {
    let (found, buf, eof) = collect(&mut lr).await?;
    m.app_protocol = found.protocol;
    if m.domain.is_empty() {
        m.domain = found.domain;
    }
    let tag = rt.core.engine.select(&m).to_owned();
    rt.count_audit(user, &m);
    let up = tokio::time::timeout(DIAL_TIMEOUT, rt.core.dial_tcp(&tag, user, dest))
        .await
        .unwrap_or_else(|_| Err(io::Error::new(io::ErrorKind::TimedOut, "嗅探后拨号超时")));
    rt.record_access(user, &m, up.is_err());
    let up = up?;
    let (mut ur, mut uw) = up.into_split();
    let up_done = AtomicBool::new(false);
    let uplink = async {
        let res = async {
            uw.write_all(&buf).await?;
            if !eof {
                tokio::io::copy(&mut lr, &mut uw).await?;
            }
            uw.shutdown().await
        }
        .await;
        up_done.store(true, Ordering::Relaxed);
        res
    };
    let downlink = async {
        let mut chunk = vec![0u8; 32 * 1024];
        let mut idle = Duration::ZERO;
        loop {
            match tokio::time::timeout(LINGER_TICK, ur.read(&mut chunk)).await {
                Ok(Ok(0)) => return lw.shutdown().await,
                Ok(Ok(n)) => {
                    idle = Duration::ZERO;
                    lw.write_all(&chunk[..n]).await?;
                }
                Ok(Err(e)) => return Err(e),
                Err(_) if up_done.load(Ordering::Relaxed) => {
                    idle += LINGER_TICK;
                    if idle > LINGER {
                        return Err(io::Error::new(
                            io::ErrorKind::TimedOut,
                            "上行结束后下行迟迟没有数据",
                        ));
                    }
                }
                Err(_) => {}
            }
        }
    };
    tokio::try_join!(uplink, downlink).map(|_| ())
}
