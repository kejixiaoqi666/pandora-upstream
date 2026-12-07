//! HY3 tcp-fallback（同 Go 版 `hy3wire/tcpframe.go`、`kernel/hysteria2_tcpfallback.go`）：UDP 被封或严重限速时的保底通路。
//!
//! 同一个端口听 TCP：先做 TLS 1.3（与 QUIC 同一张证书，ALPN 按普通 Web 站点给 h2 / http/1.1），客户端再发
//! 8 字节前言 [`PREFACE`]，之后两个方向都是「长度 u16 ‖ QUIC 包」一帧接一帧。各条 TCP 连接汇成一个虚拟的
//! UDP socket（[`Mux`]），上面再起一个 QUIC 端点：认证、流、DATAGRAM、限速与计量是同一套代码。
//! 前言不对（浏览器、扫描器）按普通 HTTPS 站点回中性 404。
//!
//! 与 Go 版的差别：Go 的写出在待写超过 48KB 时阻塞发送方；这里每条连接的待写队列满了就丢包（QUIC 当丢包重传），
//! 因为 quinn 的可写通知不分目的地，一条慢连接不该拖住同端点的其他连接。

use std::collections::HashMap;
use std::fmt;
use std::io::{self, IoSliceMut};
use std::net::SocketAddr;
use std::pin::Pin;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::task::{Context, Poll};
use std::time::Duration;

use bytes::Bytes;
use pdnd_reality::setup_tls_server_stream_observed;
use quinn::udp::{RecvMeta, Transmit};
use quinn::{AsyncUdpSocket, UdpPoller};
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt, BufReader};
use tokio::net::{TcpListener, TcpStream};
use tokio::sync::mpsc;
use tokio::task::JoinSet;

use super::socket::{ResetKey, is_version_negotiation};
use super::{Shared, Spec};
use crate::connerr::{self, Category, Stage};
use crate::{Current, fallback, lock};

/// TLS 之后客户端发的前 8 个字节。
pub(crate) const PREFACE: &[u8; 8] = b"HY3TCP/1";
/// 一帧的上限（够装任何 QUIC 包）。
pub(crate) const FRAME_MAX: usize = 1 << 14;
/// 一条回落连接这么久没有任何帧就关（QUIC 自己有保活，10 秒一次）。
const IDLE: Duration = Duration::from_secs(90);
/// TLS 握手、读前言各自的截止（Go 版 `inboundHandshakeTimeout`）。
const HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(10);
/// 收到、还没被 QUIC 端点取走的包数上限；满了读方等着（TCP 自己背压）。
const INBOUND_QUEUE: usize = 256;
/// 每条连接待写的包数上限；满了丢包。
const OUTBOUND_QUEUE: usize = 256;
/// 一次写出攒的字节上限：每个包单独写会各占一条 TLS 记录加一次系统调用。
const WRITE_BATCH: usize = 48 << 10;
const READ_BUF: usize = 64 << 10;
/// 前言读不出或不对时的上报文案（同 Go `errHY3TCPPreface`）。
const NOT_HY3: &str = "hysteria2 tcp-fallback: not an hy3 client";

/// 把多条回落连接汇成一个 QUIC 端点用的 socket；每条连接的对端地址就是它在 QUIC 眼里的地址。
pub(crate) struct Mux {
    local: SocketAddr,
    tx: mpsc::Sender<(SocketAddr, Bytes)>,
    rx: Mutex<mpsc::Receiver<(SocketAddr, Bytes)>>,
    /// 对端地址 → (登记序号, 待写队列)。
    conns: Mutex<HashMap<SocketAddr, (u64, mpsc::Sender<Bytes>)>>,
    serial: AtomicU64,
    reset: Arc<ResetKey>,
}

impl fmt::Debug for Mux {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("hysteria2::tcpmux::Mux")
            .field("local", &self.local)
            .finish()
    }
}

/// 连接结束时从表里摘掉自己（同地址已被新连接顶替的不动）。
struct Registered<'a> {
    mux: &'a Mux,
    peer: SocketAddr,
    id: u64,
}

impl Drop for Registered<'_> {
    fn drop(&mut self) {
        let mut conns = lock(&self.mux.conns);
        if conns.get(&self.peer).is_some_and(|c| c.0 == self.id) {
            conns.remove(&self.peer);
        }
    }
}

impl Mux {
    pub(super) fn new(local: SocketAddr, reset: Arc<ResetKey>) -> Arc<Self> {
        let (tx, rx) = mpsc::channel(INBOUND_QUEUE);
        Arc::new(Self {
            local,
            tx,
            rx: Mutex::new(rx),
            conns: Mutex::default(),
            serial: AtomicU64::new(0),
            reset,
        })
    }

    /// 收一条已经读过前言的连接，读到出错（对端关、空闲超时、坏帧）或写出错为止。
    pub(crate) async fn serve<S>(&self, s: S, peer: SocketAddr)
    where
        S: AsyncRead + AsyncWrite + Unpin,
    {
        let (tx, mut rx) = mpsc::channel::<Bytes>(OUTBOUND_QUEUE);
        let id = self.serial.fetch_add(1, Ordering::Relaxed);
        lock(&self.conns).insert(peer, (id, tx));
        let _registered = Registered {
            mux: self,
            peer,
            id,
        };
        let (r, mut w) = tokio::io::split(s);
        let read = async {
            let mut r = BufReader::with_capacity(READ_BUF, r);
            loop {
                let Ok(Ok(Some(p))) = tokio::time::timeout(IDLE, read_frame(&mut r)).await else {
                    return;
                };
                if !p.is_empty() && self.tx.send((peer, p)).await.is_err() {
                    return;
                }
            }
        };
        let write = async {
            let mut buf = Vec::new();
            while let Some(p) = rx.recv().await {
                buf.clear();
                push_frame(&mut buf, &p);
                // 上一块还在写的时候后到的包并进这一块；空闲时一个包也立刻发
                while buf.len() < WRITE_BATCH {
                    let Ok(p) = rx.try_recv() else { break };
                    push_frame(&mut buf, &p);
                }
                if w.write_all(&buf).await.is_err() || w.flush().await.is_err() {
                    return;
                }
            }
        };
        tokio::select! {
            () = read => {}
            () = write => {}
        }
    }
}

fn push_frame(buf: &mut Vec<u8>, p: &[u8]) {
    buf.extend_from_slice(&(p.len() as u16).to_be_bytes());
    buf.extend_from_slice(p);
}

/// 读一帧；超过 [`FRAME_MAX`] 返回 None（调用方关连接）。空帧返回空包，调用方跳过。
async fn read_frame<R: AsyncRead + Unpin>(r: &mut R) -> io::Result<Option<Bytes>> {
    let mut hdr = [0u8; 2];
    r.read_exact(&mut hdr).await?;
    let n = usize::from(u16::from_be_bytes(hdr));
    if n > FRAME_MAX {
        return Ok(None);
    }
    let mut p = vec![0u8; n];
    r.read_exact(&mut p).await?;
    Ok(Some(p.into()))
}

/// 写出不经可写通知：队列满了当丢包。
#[derive(Debug)]
struct AlwaysWritable;

impl UdpPoller for AlwaysWritable {
    fn poll_writable(self: Pin<&mut Self>, _: &mut Context<'_>) -> Poll<io::Result<()>> {
        Poll::Ready(Ok(()))
    }
}

impl AsyncUdpSocket for Mux {
    fn create_io_poller(self: Arc<Self>) -> Pin<Box<dyn UdpPoller>> {
        Box::pin(AlwaysWritable)
    }

    fn try_send(&self, t: &Transmit<'_>) -> io::Result<()> {
        let p = t.contents;
        // 同 Go 版：这一路不回版本协商、不发无状态重置
        if p.is_empty()
            || p.len() > FRAME_MAX
            || is_version_negotiation(p)
            || self.reset.is_reset(p)
        {
            return Ok(());
        }
        // 连接已经断了、或待写满了：当成丢包（QUIC 自己会处理）
        if let Some((_, tx)) = lock(&self.conns).get(&t.destination) {
            let _ = tx.try_send(Bytes::copy_from_slice(p));
        }
        Ok(())
    }

    fn poll_recv(
        &self,
        cx: &mut Context<'_>,
        bufs: &mut [IoSliceMut<'_>],
        meta: &mut [RecvMeta],
    ) -> Poll<io::Result<usize>> {
        let mut rx = lock(&self.rx);
        let mut n = 0;
        while n < bufs.len().min(meta.len()) {
            match rx.poll_recv(cx) {
                Poll::Ready(Some((addr, p))) => {
                    // 比接收缓冲大的包丢弃（缓冲按最大包长给，正常不会有）
                    if p.len() > bufs[n].len() {
                        continue;
                    }
                    bufs[n][..p.len()].copy_from_slice(&p);
                    let mut m = RecvMeta::default();
                    (m.addr, m.len, m.stride) = (addr, p.len(), p.len());
                    meta[n] = m;
                    n += 1;
                }
                Poll::Ready(None) => {
                    return Poll::Ready(Err(io::Error::from(io::ErrorKind::BrokenPipe)));
                }
                Poll::Pending => break,
            }
        }
        if n == 0 {
            Poll::Pending
        } else {
            Poll::Ready(Ok(n))
        }
    }

    fn local_addr(&self) -> io::Result<SocketAddr> {
        Ok(self.local)
    }
}

/// 在已绑好的 TCP 监听上起回落这一路：返回汇聚 socket 与它上面的 QUIC 端点。须在 tokio 运行时内调用。
pub(crate) fn endpoint(local: SocketAddr, spec: &Spec) -> io::Result<(Arc<Mux>, quinn::Endpoint)> {
    let key = Arc::new(ResetKey::new());
    let mut cfg = quinn::EndpointConfig::default();
    cfg.reset_key(key.clone());
    let mux = Mux::new(local, key);
    let ep = quinn::Endpoint::new_with_abstract_socket(
        cfg,
        Some(spec.server_config(Arc::default())),
        mux.clone(),
        Arc::new(quinn::TokioRuntime),
    )?;
    Ok((mux, ep))
}

/// TCP 的 accept 循环：每条新连接按当时那一代的证书握手。循环被取消时名下连接一起断。
pub(crate) async fn serve(listener: TcpListener, mux: Arc<Mux>, current: Current<Shared>) {
    let mut conns = JoinSet::new();
    loop {
        tokio::select! {
            Some(_) = conns.join_next(), if !conns.is_empty() => {}
            r = listener.accept() => match r {
                Ok((c, peer)) => {
                    let sh = crate::load(&current);
                    if crate::defense::deny_by_rules(&sh.stats, peer) {
                        continue;
                    }
                    let _ = c.set_nodelay(true);
                    let mux = mux.clone();
                    conns.spawn(async move {
                        // 可信前置先读 PROXY 头换成真实来源（D6），换了来源再按封禁规则判一次（同 Go acceptProxyProtocol）
                        if let Some((c, real)) = crate::proxyproto::resolve(c, peer, &sh.stats).await {
                            if real.ip() != peer.ip() && crate::defense::deny_by_rules(&sh.stats, real) {
                                return;
                            }
                            handle(c, real, mux, sh).await;
                        }
                    });
                }
                Err(e) => {
                    tracing::debug!(err = %e, "hysteria2 tcp-fallback accept 失败");
                    tokio::time::sleep(Duration::from_millis(50)).await;
                }
            },
        }
    }
}

async fn handle(c: TcpStream, peer: SocketAddr, mux: Arc<Mux>, sh: Arc<Shared>) {
    let Some(tls) = sh.spec.tcp_tls.clone() else {
        return;
    };
    let closed = sh.closed.subscribe();
    let run = async {
        let Ok(slot) = crate::defense::admit(&sh.stats, peer, &closed).await else {
            return;
        };
        let hs = setup_tls_server_stream_observed(
            c,
            |raw| crate::defense::observe_hello(&sh.stats, peer, raw),
            |hello| tls.pick(hello),
        );
        let hs = tokio::time::timeout(HANDSHAKE_TIMEOUT, hs).await;
        drop(slot);
        let mut s = match hs {
            Ok(Ok(s)) => s,
            Ok(Err(e)) => return sh.stats.report(Stage::Tls, peer, &e),
            Err(_) => {
                let e = connerr::timed_out("TLS 握手超时");
                return sh.stats.report(Stage::Tls, peer, &e);
            }
        };
        s.allow_streaming_reads();
        let mut preface = [0u8; PREFACE.len()];
        let read = tokio::time::timeout(HANDSHAKE_TIMEOUT, s.read_exact(&mut preface)).await;
        let full = matches!(read, Ok(Ok(_)));
        if full && &preface == PREFACE {
            return mux.serve(s, peer).await;
        }
        // 同 Go：前言读不出（含对端关、超时）或不对都报这一条，归 protocol
        let e = connerr::mark(Category::Protocol, NOT_HY3);
        sh.stats.report(Stage::Session, peer, &e);
        if full {
            // 浏览器、扫描器：已读的字节交给中性站点
            let h2 = s.alpn_protocol() == Some(b"h2");
            let src = crate::defense::Source::of(&sh.stats, peer);
            fallback::serve(s, preface.to_vec(), h2, None, &src).await;
        }
    };
    tokio::select! {
        () = run => {}
        () = crate::wait_true(closed.clone()) => {}
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[tokio::test]
    async fn frames() {
        let mut buf = Vec::new();
        push_frame(&mut buf, b"abc");
        push_frame(&mut buf, b"");
        push_frame(&mut buf, &[7u8; FRAME_MAX]);
        let mut r = &buf[..];
        assert_eq!(read_frame(&mut r).await.unwrap().unwrap(), &b"abc"[..]);
        assert!(read_frame(&mut r).await.unwrap().unwrap().is_empty());
        assert_eq!(read_frame(&mut r).await.unwrap().unwrap().len(), FRAME_MAX);
        // 读完了：再读是 EOF
        assert!(read_frame(&mut r).await.is_err());
        // 超过上限：关连接
        let over = ((FRAME_MAX + 1) as u16).to_be_bytes();
        assert!(read_frame(&mut &over[..]).await.unwrap().is_none());
        // 半帧
        assert!(read_frame(&mut &[0u8, 5, 1, 2][..]).await.is_err());
    }
}
