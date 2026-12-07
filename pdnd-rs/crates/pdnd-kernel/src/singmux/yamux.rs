//! yamux 会话（hashicorp/yamux 的线格式，服务端一侧）。
//!
//! 帧头 12 字节：`版本(0) | 类型 | 标志(u16) | 流号(u32) | 长度(u32)`，都是大端。
//! 类型 0 数据、1 窗口更新、2 Ping、3 GoAway；标志 1 SYN、2 ACK、4 FIN、8 RST。
//! 每条流两个方向各有 256 KiB 的窗口：收端把数据交出去累计过半个窗口就发一次窗口更新，
//! 发端窗口用完就等对端的更新。
//!
//! 与 Go 版的差别：服务端不主动发心跳 Ping（客户端的 Ping 照常应答）。

use std::collections::HashMap;
use std::io;
use std::sync::atomic::{AtomicU32, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::sync::{Notify, mpsc};
use tokio::task::{AbortHandle, JoinSet};

use super::{CHUNK, Ctx, MAX_STREAMS, OUT_QUEUE, PIPE};
use crate::lock;

const TYPE_DATA: u8 = 0;
const TYPE_WINDOW: u8 = 1;
const TYPE_PING: u8 = 2;
const TYPE_GOAWAY: u8 = 3;
const FLAG_SYN: u16 = 1;
const FLAG_ACK: u16 = 2;
const FLAG_FIN: u16 = 4;
const FLAG_RST: u16 = 8;
/// 每条流每个方向的初始窗口。
const WINDOW: u32 = 256 * 1024;
/// 本端关流后等对端也关的时间，过了就发 RST（sing-mux 的 `StreamCloseTimeout`）。
const CLOSE_TIMEOUT: Duration = Duration::from_secs(5);

pub(super) fn header(typ: u8, flags: u16, sid: u32, len: u32) -> Vec<u8> {
    let mut h = Vec::with_capacity(12);
    h.push(0);
    h.push(typ);
    h.extend_from_slice(&flags.to_be_bytes());
    h.extend_from_slice(&sid.to_be_bytes());
    h.extend_from_slice(&len.to_be_bytes());
    h
}

/// 本端往对端发数据的窗口。
#[derive(Default)]
struct SendWindow {
    avail: Mutex<u32>,
    notify: Notify,
}

impl SendWindow {
    fn add(&self, n: u32) {
        let mut a = lock(&self.avail);
        *a = a.saturating_add(n);
        drop(a);
        self.notify.notify_one();
    }

    /// 取至多 `max` 字节的额度；窗口为空就等对端的窗口更新。
    async fn take(&self, max: usize) -> usize {
        loop {
            {
                let mut a = lock(&self.avail);
                if *a > 0 {
                    let k = (*a as usize).min(max);
                    *a -= u32::try_from(k).unwrap_or(*a);
                    return k;
                }
            }
            self.notify.notified().await;
        }
    }
}

struct Handle {
    /// 对端发 FIN 后置 None：子流读到 EOF。
    tx: Option<mpsc::UnboundedSender<Vec<u8>>>,
    send: Arc<SendWindow>,
    /// 对端还能发多少（收窗口余量）。
    recv: Arc<AtomicU32>,
    task: AbortHandle,
}

pub(super) async fn serve<S>(s: S, ctx: Arc<Ctx>)
where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let (r, mut w) = tokio::io::split(s);
    let (out, out_rx) = mpsc::channel(OUT_QUEUE);
    tokio::select! {
        r = read(r, out, ctx) => if let Err(e) = r {
            tracing::debug!(err = %e, "yamux 会话结束");
        },
        _ = super::write_frames(&mut w, out_rx) => {}
    }
}

fn invalid(what: &'static str) -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, what)
}

async fn read<R: AsyncRead + Unpin>(
    mut r: R,
    out: mpsc::Sender<Vec<u8>>,
    ctx: Arc<Ctx>,
) -> io::Result<()> {
    let mut streams: HashMap<u32, Handle> = HashMap::new();
    let mut tasks = JoinSet::new();
    let mut h = [0u8; 12];
    loop {
        r.read_exact(&mut h).await?;
        if h[0] != 0 {
            return Err(invalid("yamux 版本不对"));
        }
        let flags = u16::from_be_bytes([h[2], h[3]]);
        let sid = u32::from_be_bytes([h[4], h[5], h[6], h[7]]);
        let len = u32::from_be_bytes([h[8], h[9], h[10], h[11]]);
        match h[1] {
            TYPE_DATA | TYPE_WINDOW => {}
            TYPE_PING => {
                if flags & FLAG_SYN != 0 {
                    let _ = out.send(header(TYPE_PING, FLAG_ACK, 0, len)).await;
                }
                continue;
            }
            // 对端不再开新流；连接由它自己关
            TYPE_GOAWAY => continue,
            _ => return Err(invalid("yamux 帧类型不认识")),
        }
        let data = h[1] == TYPE_DATA;
        if flags & FLAG_SYN != 0 {
            while tasks.try_join_next().is_some() {}
            streams.retain(|_, s| !s.task.is_finished());
            // 客户端开的流号是奇数
            if sid % 2 == 0 || streams.contains_key(&sid) {
                return Err(invalid("yamux 流号重复或不合法"));
            }
            if streams.len() >= MAX_STREAMS {
                let _ = out.send(header(TYPE_WINDOW, FLAG_RST, sid, 0)).await;
            } else {
                let (tx, rx) = mpsc::unbounded_channel();
                let send = Arc::new(SendWindow::default());
                send.add(WINDOW);
                let recv = Arc::new(AtomicU32::new(WINDOW));
                let task = tasks.spawn(run(
                    sid,
                    rx,
                    out.clone(),
                    send.clone(),
                    recv.clone(),
                    ctx.clone(),
                ));
                streams.insert(
                    sid,
                    Handle {
                        tx: Some(tx),
                        send,
                        recv,
                        task,
                    },
                );
            }
        }
        let Some(st) = streams.get_mut(&sid) else {
            // 已经关掉的流上迟到的数据：读走丢掉
            if data {
                let mut left = (&mut r).take(u64::from(len));
                tokio::io::copy(&mut left, &mut tokio::io::sink()).await?;
            }
            continue;
        };
        if !data {
            st.send.add(len);
        } else if len > 0 {
            if len > st.recv.load(Ordering::Relaxed) {
                return Err(invalid("yamux 对端超出收窗口"));
            }
            st.recv.fetch_sub(len, Ordering::Relaxed);
            let mut d = vec![0u8; len as usize];
            r.read_exact(&mut d).await?;
            if let Some(tx) = &st.tx {
                let _ = tx.send(d);
            }
        }
        if flags & FLAG_RST != 0 {
            st.task.abort();
            streams.remove(&sid);
        } else if flags & FLAG_FIN != 0 {
            st.tx = None;
        }
    }
}

async fn run(
    sid: u32,
    mut rx: mpsc::UnboundedReceiver<Vec<u8>>,
    out: mpsc::Sender<Vec<u8>>,
    send: Arc<SendWindow>,
    recv: Arc<AtomicU32>,
    ctx: Arc<Ctx>,
) {
    if out
        .send(header(TYPE_WINDOW, FLAG_ACK, sid, 0))
        .await
        .is_err()
    {
        return;
    }
    {
        let (app, mine) = tokio::io::duplex(PIPE);
        let (mut mr, mut mw) = tokio::io::split(mine);
        let inbound = async {
            let mut consumed = 0u32;
            while let Some(d) = rx.recv().await {
                if mw.write_all(&d).await.is_err() {
                    break;
                }
                consumed += u32::try_from(d.len()).unwrap_or(0);
                if consumed >= WINDOW / 2 {
                    recv.fetch_add(consumed, Ordering::Relaxed);
                    let update = header(TYPE_WINDOW, 0, sid, consumed);
                    if out.send(update).await.is_err() {
                        break;
                    }
                    consumed = 0;
                }
            }
            let _ = mw.shutdown().await;
            std::future::pending::<()>().await;
        };
        let outbound = async {
            let mut buf = vec![0u8; CHUNK];
            loop {
                let n = match mr.read(&mut buf).await {
                    Ok(0) | Err(_) => return,
                    Ok(n) => n,
                };
                let mut off = 0;
                while off < n {
                    let k = send.take(n - off).await;
                    let mut f = header(TYPE_DATA, 0, sid, u32::try_from(k).unwrap_or(0));
                    f.extend_from_slice(&buf[off..off + k]);
                    if out.send(f).await.is_err() {
                        return;
                    }
                    off += k;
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
    let _ = out.send(header(TYPE_WINDOW, FLAG_FIN, sid, 0)).await;
    // 等对端也关（它还在发的数据丢掉）；等不到就重置
    let peer_closed = async { while rx.recv().await.is_some() {} };
    if tokio::time::timeout(CLOSE_TIMEOUT, peer_closed)
        .await
        .is_err()
    {
        let _ = out.send(header(TYPE_WINDOW, FLAG_RST, sid, 0)).await;
    }
}
