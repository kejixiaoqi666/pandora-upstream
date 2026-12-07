//! VLESS mux（Mux.Cool / XUDP，命令 3），与 Go 版 `kernel/vless_mux.go` 同口径。
//!
//! 帧：`metaLen(u16) | id(u16) | status | option | 额外元数据 | [len(u16) | data]`，
//! metaLen 含 id、status、option 四字节；New 帧的额外元数据是 `network | 地址（端口在前）`，
//! XUDP 客户端还会在地址后带 8 字节 GlobalID（计入 metaLen，这里不用）。option 第 0 位表示带数据。
//! UDP 子流的 Keep 帧带地址时按包换目标；服务端回 UDP 包一律带来源地址。

use std::collections::HashMap;
use std::io;
use std::net::SocketAddr;
use std::sync::Arc;
use std::sync::atomic::Ordering;

use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt, BufReader};
use tokio::sync::{mpsc, watch};
use tokio::task::{AbortHandle, JoinSet};

use super::UserEntry;
use super::request::{parse_addr, write_addr};
use crate::connerr::{self, Category, Stage};
use crate::idle::Activity;
use crate::limit::Bucket;
use crate::stats::Stats;
use crate::target::Target;
use crate::{outbound, wait_true};

const STATUS_NEW: u8 = 1;
const STATUS_KEEP: u8 = 2;
const STATUS_END: u8 = 3;
const STATUS_KEEP_ALIVE: u8 = 4;
const OPTION_DATA: u8 = 1;
const OPTION_ERROR: u8 = 2;
const NETWORK_TCP: u8 = 1;
const NETWORK_UDP: u8 = 2;
const MAX_META: usize = 4096;
/// 一条外层连接上同时存在的子流上限。
const MAX_STREAMS: usize = 128;
/// UDP 子流上行队列长度，满了丢包（同 Go 版 `vlessMuxUDPQueue`）。
const UDP_QUEUE: usize = 128;
/// 发往客户端的帧队列。
const OUT_QUEUE: usize = 64;
const TCP_BUF: usize = 16 * 1024;
const UDP_MAX: usize = 65535;

type Frame = Vec<u8>;

/// 子流的上行入口；任务由会话的 JoinSet 持有，会话结束一并取消。
enum Stream {
    Tcp(mpsc::Sender<Vec<u8>>, AbortHandle),
    Udp(mpsc::Sender<(Target, Vec<u8>)>, AbortHandle, Target),
}

impl Stream {
    fn abort(&self) {
        match self {
            Self::Tcp(_, h) | Self::Udp(_, h, _) => h.abort(),
        }
    }

    fn finished(&self) -> bool {
        match self {
            Self::Tcp(_, h) | Self::Udp(_, h, _) => h.is_finished(),
        }
    }
}

/// 一个子流任务要用的东西。
#[derive(Clone)]
struct Ctx {
    out: mpsc::Sender<Frame>,
    user: Arc<UserEntry>,
    /// 客户端地址（分流的来源条件看它）。
    peer: SocketAddr,
    lim: Option<Arc<Bucket>>,
    act: Arc<Activity>,
    /// 失败上报口（与外层入站同一份）。
    stats: Arc<Stats>,
}

/// mux 会话：读帧分发到子流，子流的回程经帧队列统一写回。跑到外层断开、出错、被踢或换代。
pub(super) async fn serve<S>(
    s: S,
    initial: Vec<u8>,
    (user, peer, stats): (Arc<UserEntry>, SocketAddr, Arc<Stats>),
    lim: Option<Arc<Bucket>>,
    kick: watch::Receiver<bool>,
    closed: watch::Receiver<bool>,
) where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let (r, w) = tokio::io::split(s);
    let (out, out_rx) = mpsc::channel(OUT_QUEUE);
    let act = Arc::new(Activity::new());
    let ctx = Ctx {
        out,
        user,
        peer,
        lim,
        act: act.clone(),
        stats,
    };
    let mut tasks = JoinSet::new();
    let reader = read_loop(
        BufReader::new(io::Cursor::new(initial).chain(r)),
        &ctx,
        &mut tasks,
    );
    let writer = write_loop(w, out_rx);
    tokio::select! {
        r = reader => if let Err(e) = r { tracing::debug!(err = %e, "vless mux 结束") },
        _ = writer => {}
        () = wait_true(kick) => {}
        () = wait_true(closed) => {}
        () = act.idle() => {}
    }
    tasks.abort_all();
}

/// 帧队列 → 客户端；攒到队列空再冲刷一次。
async fn write_loop<W: AsyncWrite + Unpin>(
    mut w: W,
    mut rx: mpsc::Receiver<Frame>,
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

async fn read_loop<R: AsyncRead + Unpin>(
    mut r: R,
    ctx: &Ctx,
    tasks: &mut JoinSet<()>,
) -> io::Result<()> {
    let bad = |m: String| io::Error::new(io::ErrorKind::InvalidData, m);
    let mut streams: HashMap<u16, Stream> = HashMap::new();
    let mut meta = vec![0u8; MAX_META];
    loop {
        let meta_len = match r.read_u16().await {
            Ok(n) => usize::from(n),
            Err(e) if e.kind() == io::ErrorKind::UnexpectedEof => return Ok(()),
            Err(e) => return Err(e),
        };
        if !(4..=MAX_META).contains(&meta_len) {
            return Err(bad(format!("vless mux 元数据长度 {meta_len} 不合法")));
        }
        let m = &mut meta[..meta_len];
        r.read_exact(m).await?;
        let id = u16::from_be_bytes([m[0], m[1]]);
        let (status, option) = (m[2], m[3]);
        let extra = &m[4..];
        let data = if option & OPTION_DATA != 0 {
            let n = usize::from(r.read_u16().await?);
            let mut d = vec![0u8; n];
            r.read_exact(&mut d).await?;
            d
        } else {
            Vec::new()
        };
        ctx.act.touch();
        match status {
            STATUS_NEW => {
                if streams.get(&id).is_some_and(|s| !s.finished()) {
                    return Err(bad(format!("vless mux 子流 {id} 重复")));
                }
                if streams.len() >= MAX_STREAMS {
                    streams.retain(|_, s| !s.finished());
                }
                let Some((network, target)) = new_meta(extra).map_err(bad)? else {
                    send(ctx, end_frame(id, true)).await;
                    continue;
                };
                if streams.len() >= MAX_STREAMS {
                    send(ctx, end_frame(id, true)).await;
                    continue;
                }
                let st = if network == NETWORK_TCP {
                    let (tx, rx) = mpsc::channel(8);
                    let h = tasks.spawn(tcp_stream(id, target, data, rx, ctx.clone()));
                    Stream::Tcp(tx, h)
                } else {
                    let (tx, rx) = mpsc::channel(UDP_QUEUE);
                    if !data.is_empty() {
                        let _ = tx.try_send((target.clone(), data));
                    }
                    let h = tasks.spawn(udp_stream(id, rx, ctx.clone()));
                    Stream::Udp(tx, h, target)
                };
                streams.insert(id, st);
            }
            STATUS_KEEP => match streams.get(&id) {
                None => send(ctx, end_frame(id, true)).await,
                Some(_) if data.is_empty() => {}
                Some(Stream::Tcp(tx, _)) => {
                    // 子流已收尾时发送失败，丢弃即可
                    let _ = tx.send(data).await;
                }
                Some(Stream::Udp(tx, _, fixed)) => {
                    let dest = match keep_dest(extra).map_err(bad)? {
                        Some(t) => t,
                        None => fixed.clone(),
                    };
                    let _ = tx.try_send((dest, data));
                }
            },
            STATUS_END => {
                if let Some(s) = streams.remove(&id) {
                    s.abort();
                }
            }
            STATUS_KEEP_ALIVE => {}
            other => return Err(bad(format!("vless mux 帧状态 {other} 不支持"))),
        }
    }
}

/// New 帧元数据：网络与目标；网络不是 TCP / UDP 或缺地址时 `Ok(None)`（回 End）。
fn new_meta(extra: &[u8]) -> Result<Option<(u8, Target)>, String> {
    let Some((&network, rest)) = extra.split_first() else {
        return Ok(None);
    };
    if network != NETWORK_TCP && network != NETWORK_UDP {
        return Ok(None);
    }
    Ok(parse_addr(rest)?.map(|(t, _)| (network, t)))
}

/// UDP 子流 Keep 帧的按包目标（没有就用 New 时的）。
fn keep_dest(extra: &[u8]) -> Result<Option<Target>, String> {
    if extra.len() < 2 {
        return Ok(None);
    }
    Ok(parse_addr(&extra[1..])?.map(|(t, _)| t))
}

async fn send(ctx: &Ctx, f: Frame) {
    let _ = ctx.out.send(f).await;
}

fn end_frame(id: u16, error: bool) -> Frame {
    let [a, b] = id.to_be_bytes();
    vec![0, 4, a, b, STATUS_END, if error { OPTION_ERROR } else { 0 }]
}

fn data_frame(id: u16, data: &[u8]) -> Frame {
    let mut f = Vec::with_capacity(8 + data.len());
    f.extend_from_slice(&[0, 4]);
    f.extend_from_slice(&id.to_be_bytes());
    f.extend_from_slice(&[STATUS_KEEP, OPTION_DATA]);
    f.extend_from_slice(&u16::try_from(data.len()).unwrap_or(u16::MAX).to_be_bytes());
    f.extend_from_slice(data);
    f
}

fn udp_frame(id: u16, from: SocketAddr, data: &[u8]) -> Frame {
    let mut meta = vec![NETWORK_UDP];
    write_addr(from, &mut meta);
    let mut f = Vec::with_capacity(10 + meta.len() + data.len());
    f.extend_from_slice(&u16::try_from(4 + meta.len()).unwrap_or(0).to_be_bytes());
    f.extend_from_slice(&id.to_be_bytes());
    f.extend_from_slice(&[STATUS_KEEP, OPTION_DATA]);
    f.extend_from_slice(&meta);
    f.extend_from_slice(&u16::try_from(data.len()).unwrap_or(u16::MAX).to_be_bytes());
    f.extend_from_slice(data);
    f
}

async fn tcp_stream(
    id: u16,
    target: Target,
    first: Vec<u8>,
    mut rx: mpsc::Receiver<Vec<u8>>,
    ctx: Ctx,
) {
    let Some(_conn) = ctx.user.caps.conn_permit(ctx.user.id) else {
        tracing::debug!(id = ctx.user.id, "vless mux 连接数已达上限，拒绝子流");
        send(&ctx, end_frame(id, true)).await;
        return;
    };
    let up = match ctx.user.caps.dial_tcp(ctx.user.id, ctx.peer, &target).await {
        Ok(u) => u,
        Err(e) => {
            tracing::debug!(?target, err = %e, "vless mux 连不上目标");
            send(&ctx, end_frame(id, true)).await;
            return;
        }
    };
    let (mut ur, mut uw) = up.into_split();
    let lim = ctx.lim.as_deref();
    let uplink = async {
        let mut next = Some(first);
        while let Some(d) = next {
            if !d.is_empty() {
                if let Some(l) = lim {
                    l.wait(d.len()).await;
                }
                uw.write_all(&d).await?;
                ctx.user
                    .counter
                    .up
                    .fetch_add(d.len() as u64, Ordering::Relaxed);
            }
            next = rx.recv().await;
        }
        uw.shutdown().await
    };
    let downlink = async {
        let mut buf = vec![0u8; TCP_BUF];
        loop {
            let n = ur.read(&mut buf).await?;
            if n == 0 {
                return Ok::<_, io::Error>(());
            }
            ctx.act.touch();
            if let Some(l) = lim {
                l.wait(n).await;
            }
            if ctx.out.send(data_frame(id, &buf[..n])).await.is_err() {
                return Ok(());
            }
            ctx.user.counter.down.fetch_add(n as u64, Ordering::Relaxed);
        }
    };
    tokio::pin!(uplink, downlink);
    let mut up_done = false;
    let ok = loop {
        tokio::select! {
            r = &mut uplink, if !up_done => {
                if r.is_err() { break false; }
                up_done = true;
            }
            r = &mut downlink => break r.is_ok(),
        }
    };
    send(&ctx, end_frame(id, !ok)).await;
}

/// UDP 子流：一个上游 socket，按包发往各目标；回包带来源地址写回。
async fn udp_stream(id: u16, mut rx: mpsc::Receiver<(Target, Vec<u8>)>, ctx: Ctx) {
    // 同 Go：mux 的 UDP 子流失败上报（Go 经 onDrop 报），TCP 子流拨号失败不报
    let Some(_conn) = ctx.user.caps.conn_permit(ctx.user.id) else {
        ctx.stats
            .report(Stage::Session, ctx.peer, &connerr::conn_limit());
        send(&ctx, end_frame(id, true)).await;
        return;
    };
    let gate = ctx.user.caps.udp_gate(ctx.user.id, ctx.peer);
    let sock = match gate.upstream() {
        Ok(s) => s,
        Err(e) => {
            let e = connerr::mark(Category::Upstream, e);
            ctx.stats.report(Stage::Session, ctx.peer, &e);
            send(&ctx, end_frame(id, true)).await;
            return;
        }
    };
    let lim = ctx.lim.as_deref();
    let uplink = async {
        // 域名目标解析一次后复用
        let mut last: Option<(Target, SocketAddr)> = None;
        while let Some((t, data)) = rx.recv().await {
            let out = gate.admit(&t, &data);
            if out.is_empty() {
                continue;
            }
            let to = match (&t, &last) {
                (Target::Ip(a), _) => *a,
                (_, Some((lt, la))) if *lt == t => *la,
                _ => match sock.resolve(&t).await {
                    Ok(addrs) => {
                        last = Some((t, addrs[0]));
                        addrs[0]
                    }
                    Err(_) => continue,
                },
            };
            if outbound::blocked(&to) {
                continue;
            }
            for p in out.iter() {
                if let Some(l) = lim {
                    l.wait(p.len()).await;
                }
                // 单包发送失败（目标不可达等）不断子流
                if sock.send_to(p, outbound::to_v6(to)).await.is_ok() {
                    ctx.user
                        .counter
                        .up
                        .fetch_add(p.len() as u64, Ordering::Relaxed);
                }
            }
        }
    };
    let downlink = async {
        let mut buf = vec![0u8; UDP_MAX];
        loop {
            let (n, from) = match sock.recv_from(&mut buf).await {
                Ok(v) => v,
                Err(e) if e.kind() == io::ErrorKind::ConnectionRefused => continue,
                Err(_) => return,
            };
            ctx.act.touch();
            if let Some(l) = lim {
                l.wait(n).await;
            }
            if ctx.out.send(udp_frame(id, from, &buf[..n])).await.is_err() {
                return;
            }
            ctx.user.counter.down.fetch_add(n as u64, Ordering::Relaxed);
        }
    };
    tokio::select! {
        () = uplink => {}
        () = downlink => {}
    }
    send(&ctx, end_frame(id, false)).await;
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn frames() {
        assert_eq!(
            end_frame(0x0102, true),
            [0, 4, 1, 2, STATUS_END, OPTION_ERROR]
        );
        assert_eq!(data_frame(7, b"hi"), [0, 4, 0, 7, 2, 1, 0, 2, b'h', b'i']);
        let f = udp_frame(0, "[::ffff:8.8.8.8]:53".parse().unwrap(), b"x");
        assert_eq!(f, [0, 12, 0, 0, 2, 1, 2, 0, 53, 1, 8, 8, 8, 8, 0, 1, b'x']);
        // New 帧：UDP + 地址 + 8 字节 GlobalID
        let mut extra = vec![NETWORK_UDP, 0, 53, 1, 1, 1, 1, 1];
        extra.extend_from_slice(&[9; 8]);
        let (n, t) = new_meta(&extra).unwrap().unwrap();
        assert_eq!(
            (n, t),
            (NETWORK_UDP, Target::Ip("1.1.1.1:53".parse().unwrap()))
        );
        assert!(new_meta(&[]).unwrap().is_none());
        assert!(new_meta(&[3, 0, 53, 1, 1, 1, 1, 1]).unwrap().is_none());
        assert!(keep_dest(&[]).unwrap().is_none());
        assert!(keep_dest(&[NETWORK_UDP, 0, 53, 9]).is_err());
    }

    /// TCP 子流：New 带首段数据 → 回显 → 再发 Keep → 客户端 End；未知子流的 Keep 回 End+Error。
    #[tokio::test]
    async fn tcp_stream_echo() {
        crate::outbound::set_block_private_destinations(false);
        let l = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let echo = l.local_addr().unwrap();
        tokio::spawn(async move {
            while let Ok((mut c, _)) = l.accept().await {
                tokio::spawn(async move {
                    let (mut r, mut w) = c.split();
                    let _ = tokio::io::copy(&mut r, &mut w).await;
                });
            }
        });
        let user = Arc::new(UserEntry {
            id: 1,
            counter: Arc::default(),
            caps: crate::quota::UserCaps::new(
                &pdnd_node::User::default(),
                Arc::default(),
                Arc::default(),
            ),
            kick: watch::Sender::new(false),
            vmess: None,
        });
        let (client, server) = tokio::io::duplex(1 << 16);
        let (kick, closed) = (user.kick.subscribe(), watch::Sender::new(false));
        tokio::spawn(serve(
            server,
            Vec::new(),
            (user.clone(), "127.0.0.1:9".parse().unwrap(), Arc::default()),
            None,
            kick,
            closed.subscribe(),
        ));
        let (mut r, mut w) = tokio::io::split(client);

        let mut meta = vec![0, 5, STATUS_NEW, OPTION_DATA, NETWORK_TCP];
        write_addr(echo, &mut meta);
        let mut f = u16::try_from(meta.len()).unwrap().to_be_bytes().to_vec();
        f.extend_from_slice(&meta);
        f.extend_from_slice(&[0, 3]);
        f.extend_from_slice(b"abc");
        f.extend_from_slice(&data_frame(5, b"defg"));
        w.write_all(&f).await.unwrap();
        let mut got = Vec::new();
        while got.len() < 7 {
            let mut h = [0u8; 8];
            r.read_exact(&mut h).await.unwrap();
            assert_eq!(&h[..6], &[0, 4, 0, 5, STATUS_KEEP, OPTION_DATA]);
            let mut d = vec![0u8; usize::from(u16::from_be_bytes([h[6], h[7]]))];
            r.read_exact(&mut d).await.unwrap();
            got.extend_from_slice(&d);
        }
        assert_eq!(got, b"abcdefg");
        assert_eq!(user.counter.up.load(Ordering::Relaxed), 7);
        assert_eq!(user.counter.down.load(Ordering::Relaxed), 7);

        w.write_all(&end_frame(5, false)).await.unwrap();
        w.write_all(&data_frame(9, b"x")).await.unwrap();
        let mut h = [0u8; 6];
        r.read_exact(&mut h).await.unwrap();
        assert_eq!(h, *end_frame(9, true));
    }

    /// 连接数上限按子流数：上限 1 时第二个子流回 End+Error，第一个结束后新子流能开。
    #[tokio::test]
    async fn sub_streams_count_against_conn_limit() {
        crate::outbound::set_block_private_destinations(false);
        let l = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let echo = l.local_addr().unwrap();
        tokio::spawn(async move {
            while let Ok((mut c, _)) = l.accept().await {
                tokio::spawn(async move {
                    let (mut r, mut w) = c.split();
                    let _ = tokio::io::copy(&mut r, &mut w).await;
                });
            }
        });
        let caps = pdnd_node::User {
            conn_limit: 1,
            ..pdnd_node::User::default()
        };
        let user = Arc::new(UserEntry {
            id: 1,
            counter: Arc::default(),
            caps: crate::quota::UserCaps::new(&caps, Arc::default(), Arc::default()),
            kick: watch::Sender::new(false),
            vmess: None,
        });
        let (client, server) = tokio::io::duplex(1 << 16);
        let (kick, closed) = (user.kick.subscribe(), watch::Sender::new(false));
        tokio::spawn(serve(
            server,
            Vec::new(),
            (user.clone(), "127.0.0.1:9".parse().unwrap(), Arc::default()),
            None,
            kick,
            closed.subscribe(),
        ));
        let (mut r, mut w) = tokio::io::split(client);
        let new_frame = |id: u16| {
            let mut meta = id.to_be_bytes().to_vec();
            meta.extend_from_slice(&[STATUS_NEW, OPTION_DATA, NETWORK_TCP]);
            write_addr(echo, &mut meta);
            let mut f = u16::try_from(meta.len()).unwrap().to_be_bytes().to_vec();
            f.extend_from_slice(&meta);
            f.extend_from_slice(&[0, 1, b'z']);
            f
        };
        // 读一帧：返回 (子流号, 状态, 数据)
        async fn frame<R: AsyncRead + Unpin>(r: &mut R) -> (u16, u8, Vec<u8>) {
            let mut h = [0u8; 6];
            r.read_exact(&mut h).await.unwrap();
            let mut d = Vec::new();
            if h[5] & OPTION_DATA != 0 {
                let mut n = [0u8; 2];
                r.read_exact(&mut n).await.unwrap();
                d = vec![0u8; usize::from(u16::from_be_bytes(n))];
                r.read_exact(&mut d).await.unwrap();
            }
            (u16::from_be_bytes([h[2], h[3]]), h[4], d)
        }
        w.write_all(&new_frame(5)).await.unwrap();
        assert_eq!(frame(&mut r).await, (5, STATUS_KEEP, b"z".to_vec()));
        w.write_all(&new_frame(6)).await.unwrap();
        let (id, st, _) = frame(&mut r).await;
        assert_eq!((id, st), (6, STATUS_END), "第二个子流应被拒");
        w.write_all(&end_frame(5, false)).await.unwrap();
        tokio::time::sleep(std::time::Duration::from_millis(200)).await;
        w.write_all(&new_frame(7)).await.unwrap();
        // 子流 5 收尾可能还会回一个 End，跳过
        let got = tokio::time::timeout(std::time::Duration::from_secs(5), async {
            loop {
                let f = frame(&mut r).await;
                if f.0 == 7 {
                    break f;
                }
            }
        })
        .await
        .expect("子流 7 没有回包");
        assert_eq!(got, (7, STATUS_KEEP, b"z".to_vec()));
    }
}
