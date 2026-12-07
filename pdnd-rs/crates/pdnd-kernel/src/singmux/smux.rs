//! smux 会话（协议版本 1，同 sing-mux 用的缺省配置：不发心跳、没有按流的窗口）。
//!
//! 帧：`版本(1) | 命令 | 长度(u16 小端) | 流号(u32 小端) | 数据`。命令 0 开流、1 关流、2 数据、3 空操作。
//! 版本 1 没有流量控制，收端靠整条会话共用的一份缓冲额度（4 MiB）：读一帧扣一帧，子流把数据交出去后归还，
//! 额度用完就先不读外层（同 Go 版 smux 的 bucket）。

use std::collections::HashMap;
use std::io;
use std::sync::Arc;

use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::sync::{Semaphore, mpsc};
use tokio::task::JoinSet;

use super::{CHUNK, Ctx, MAX_STREAMS, OUT_QUEUE, PIPE};

const VERSION: u8 = 1;
const CMD_SYN: u8 = 0;
const CMD_FIN: u8 = 1;
const CMD_PSH: u8 = 2;
const CMD_NOP: u8 = 3;
/// 整条会话的收端缓冲额度（smux 缺省 `MaxReceiveBuffer`）。
const RECV_BUDGET: usize = 4 * 1024 * 1024;

pub(super) fn frame(cmd: u8, sid: u32, data: &[u8]) -> Vec<u8> {
    let mut f = Vec::with_capacity(8 + data.len());
    f.push(VERSION);
    f.push(cmd);
    f.extend_from_slice(&u16::try_from(data.len()).unwrap_or(u16::MAX).to_le_bytes());
    f.extend_from_slice(&sid.to_le_bytes());
    f.extend_from_slice(data);
    f
}

pub(super) async fn serve<S>(s: S, ctx: Arc<Ctx>)
where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let (r, mut w) = tokio::io::split(s);
    let (out, out_rx) = mpsc::channel(OUT_QUEUE);
    tokio::select! {
        r = read(r, out, ctx) => if let Err(e) = r {
            tracing::debug!(err = %e, "smux 会话结束");
        },
        _ = super::write_frames(&mut w, out_rx) => {}
    }
}

async fn read<R: AsyncRead + Unpin>(
    mut r: R,
    out: mpsc::Sender<Vec<u8>>,
    ctx: Arc<Ctx>,
) -> io::Result<()> {
    let tokens = Arc::new(Semaphore::new(RECV_BUDGET));
    let mut streams: HashMap<u32, mpsc::UnboundedSender<Vec<u8>>> = HashMap::new();
    let mut tasks = JoinSet::new();
    let mut hdr = [0u8; 8];
    loop {
        r.read_exact(&mut hdr).await?;
        if hdr[0] != VERSION {
            return Err(io::Error::new(io::ErrorKind::InvalidData, "smux 版本不对"));
        }
        let len = u16::from_le_bytes([hdr[2], hdr[3]]);
        let sid = u32::from_le_bytes([hdr[4], hdr[5], hdr[6], hdr[7]]);
        match hdr[1] {
            CMD_SYN => {
                while tasks.try_join_next().is_some() {}
                streams.retain(|_, t| !t.is_closed());
                if streams.contains_key(&sid) {
                    continue;
                }
                if streams.len() >= MAX_STREAMS {
                    let _ = out.send(frame(CMD_FIN, sid, &[])).await;
                    continue;
                }
                let (tx, rx) = mpsc::unbounded_channel();
                streams.insert(sid, tx);
                tasks.spawn(run(sid, rx, out.clone(), tokens.clone(), ctx.clone()));
            }
            CMD_FIN => {
                streams.remove(&sid);
            }
            CMD_PSH => {
                if len == 0 {
                    continue;
                }
                if let Ok(p) = tokens.acquire_many(u32::from(len)).await {
                    p.forget();
                }
                let mut d = vec![0u8; usize::from(len)];
                r.read_exact(&mut d).await?;
                // 流已关或不存在：数据丢掉，额度当场归还
                if !streams.get(&sid).is_some_and(|t| t.send(d).is_ok()) {
                    tokens.add_permits(usize::from(len));
                }
            }
            CMD_NOP => {}
            _ => {
                return Err(io::Error::new(
                    io::ErrorKind::InvalidData,
                    "smux 命令不认识",
                ));
            }
        }
    }
}

/// 一条子流：外层来的数据经内存管道交给处理函数，处理函数写出的数据封成帧排进外层写队列。
async fn run(
    sid: u32,
    mut rx: mpsc::UnboundedReceiver<Vec<u8>>,
    out: mpsc::Sender<Vec<u8>>,
    tokens: Arc<Semaphore>,
    ctx: Arc<Ctx>,
) {
    {
        let (app, mine) = tokio::io::duplex(PIPE);
        let (mut mr, mut mw) = tokio::io::split(mine);
        let inbound = async {
            while let Some(d) = rx.recv().await {
                let r = mw.write_all(&d).await;
                tokens.add_permits(d.len());
                if r.is_err() {
                    break;
                }
            }
            // 客户端关了这条流：处理函数读到 EOF 后自己收尾
            let _ = mw.shutdown().await;
            std::future::pending::<()>().await;
        };
        let outbound = async {
            let mut buf = vec![0u8; CHUNK];
            loop {
                match mr.read(&mut buf).await {
                    Ok(0) | Err(_) => return,
                    Ok(n) => {
                        if out.send(frame(CMD_PSH, sid, &buf[..n])).await.is_err() {
                            return;
                        }
                    }
                }
            }
        };
        let handler = super::stream(app, &ctx);
        tokio::pin!(inbound, outbound, handler);
        tokio::select! {
            // 处理函数结束后把它已写进管道的数据发完
            () = &mut handler => outbound.await,
            () = &mut outbound => {}
            () = &mut inbound => {}
        }
    }
    let _ = out.send(frame(CMD_FIN, sid, &[])).await;
    rx.close();
    while let Ok(d) = rx.try_recv() {
        tokens.add_permits(d.len());
    }
}
