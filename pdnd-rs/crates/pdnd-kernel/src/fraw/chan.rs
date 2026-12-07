//! 一条数据通道 = 一条字节流（同 Go `channelConn`）：驱动任务与流处理任务之间只经每通道一把短锁交接，
//! 锁里不 await；不为每包跨任务发消息。
//!
//! - 收：驱动把 str0m 交出的 `Vec<u8>` 原样挂进队列（不再拷贝），读端按需切走；全对端未读字节计入
//!   [`Shared::unread`]，超过上限驱动暂停读 UDP（同 pion 的 1 MiB 接收缓冲语义：对端整体背压）；
//! - 发：写端把数据追加进有界的 `tx`，通道第一次有活时登记进对端的待办表并唤醒驱动；驱动按 ≤ 16 KiB
//!   一块写进 str0m，写不进（SCTP 发送缓冲满）就挂到阻塞表，等 ACK 回来再试；
//! - 关：`poll_shutdown` / drop 都是「发完再关」；对端关通道或整条会话断开 → 读到 EOF、写报错。

use std::collections::VecDeque;
use std::io;
use std::pin::Pin;
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::task::{Context, Poll, Waker};

use bytes::{Buf, BytesMut};
use tokio::io::{AsyncRead, AsyncWrite, ReadBuf};
use tokio::sync::Notify;

/// 单通道发送缓冲上限：写端最多先行这么多字节（外加 str0m 里 SCTP 的在途数据）。
pub(crate) const TX_CAP: usize = 256 << 10;
/// 全对端未读上限（同 Go `SetSCTPMaxReceiveBufferSize(1 << 20)`）。
pub(crate) const RX_CAP: usize = 1 << 20;

/// 一个对端的共享状态（驱动与它的所有流共用）。
#[derive(Default)]
pub(crate) struct Shared {
    /// 唤醒驱动：有通道要发 / 要关，或未读回落到可以继续收。
    pub(crate) notify: Notify,
    /// 有活的通道下标（去重靠 [`State::queued`]）。
    pub(crate) dirty: Mutex<Vec<u16>>,
    /// 全对端未读字节。
    pub(crate) unread: AtomicUsize,
    /// 驱动是否因未读超限暂停了收包。
    pub(crate) paused: AtomicBool,
    /// 外部要求关闭整个对端。
    pub(crate) kill: AtomicBool,
    /// 读端读完的收包缓冲，交回驱动在它自己的线程上释放：缓冲是驱动分配的，发布构建链入的 libc 分配器
    /// 把释放的块挂在释放方线程的空闲表上、分配时只多查一个邻居，读端线程释放会让驱动那边不停新映射
    /// （回环实测上传窗口 RSS 一次涨 50–150 MB）。
    pub(crate) spent: Mutex<Vec<Vec<u8>>>,
}

impl Shared {
    fn mark(&self, idx: u16, st: &mut State) {
        if !st.queued {
            st.queued = true;
            crate::lock(&self.dirty).push(idx);
            self.notify.notify_one();
        }
    }
}

/// 通道状态（每通道一把锁）。
#[derive(Default)]
pub(crate) struct State {
    pub(crate) rx: VecDeque<Vec<u8>>,
    /// `rx` 队头已读掉的字节数。
    pub(crate) rx_off: usize,
    pub(crate) tx: BytesMut,
    /// 不会再有新数据：对端关了通道或会话断了。
    pub(crate) eof: bool,
    /// 不能再写：通道已关或会话断了。
    pub(crate) broken: bool,
    /// 本端要求关闭（发完再关）。
    pub(crate) closing: bool,
    /// 读端已丢弃（不必再收）。
    pub(crate) reader_gone: bool,
    /// 已在待办表里。
    pub(crate) queued: bool,
    pub(crate) read_waker: Option<Waker>,
    pub(crate) write_waker: Option<Waker>,
}

impl State {
    /// 驱动收到数据：挂进队列，返回是否要留（读端已丢就丢掉）。
    pub(crate) fn push_rx(&mut self, data: Vec<u8>) -> bool {
        if self.reader_gone || data.is_empty() {
            return false;
        }
        self.rx.push_back(data);
        if let Some(w) = self.read_waker.take() {
            w.wake();
        }
        true
    }

    /// 通道终止：已收的仍可读完，之后读到 EOF；写报错；唤醒两端。
    pub(crate) fn terminate(&mut self) {
        self.eof = true;
        self.broken = true;
        self.tx.clear();
        self.wake_all();
    }

    pub(crate) fn wake_all(&mut self) {
        if let Some(w) = self.read_waker.take() {
            w.wake();
        }
        if let Some(w) = self.write_waker.take() {
            w.wake();
        }
    }

    /// 发送缓冲腾出了地方：唤醒写端。
    pub(crate) fn wake_writer(&mut self) {
        if self.tx.len() < TX_CAP
            && let Some(w) = self.write_waker.take()
        {
            w.wake();
        }
    }

    /// 清掉未读，返回清掉的字节数。
    fn drop_rx(&mut self) -> usize {
        let n = self.rx.iter().map(Vec::len).sum::<usize>() - self.rx_off;
        self.rx.clear();
        self.rx_off = 0;
        n
    }
}

/// 通道槽：驱动与流共享。
#[derive(Default)]
pub(crate) struct Slot {
    pub(crate) st: Mutex<State>,
}

/// 数据通道上的字节流（交给内核按流处理）。
pub(crate) struct Stream {
    peer: Arc<Shared>,
    slot: Arc<Slot>,
    idx: u16,
}

impl Stream {
    pub(crate) fn new(peer: Arc<Shared>, slot: Arc<Slot>, idx: u16) -> Self {
        Self { peer, slot, idx }
    }

    /// 未读回落：减计数，若驱动因超限暂停且已回落到一半以下就唤醒它。
    fn consumed(&self, n: usize) {
        let before = self.peer.unread.fetch_sub(n, Ordering::AcqRel);
        if before - n < RX_CAP / 2 && self.peer.paused.load(Ordering::Acquire) {
            self.peer.notify.notify_one();
        }
    }
}

impl AsyncRead for Stream {
    fn poll_read(
        self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        let mut st = crate::lock(&self.slot.st);
        let mut n = 0;
        while buf.remaining() > 0 {
            let off = st.rx_off;
            let Some(front) = st.rx.front() else { break };
            let take = (front.len() - off).min(buf.remaining());
            buf.put_slice(&front[off..off + take]);
            n += take;
            if off + take == front.len() {
                if let Some(v) = st.rx.pop_front() {
                    crate::lock(&self.peer.spent).push(v);
                }
                st.rx_off = 0;
            } else {
                st.rx_off = off + take;
            }
        }
        if n > 0 {
            drop(st);
            self.consumed(n);
            return Poll::Ready(Ok(()));
        }
        if st.eof {
            return Poll::Ready(Ok(()));
        }
        st.read_waker = Some(cx.waker().clone());
        Poll::Pending
    }
}

impl AsyncWrite for Stream {
    fn poll_write(
        self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &[u8],
    ) -> Poll<io::Result<usize>> {
        let mut st = crate::lock(&self.slot.st);
        if st.broken || st.closing {
            return Poll::Ready(Err(io::ErrorKind::BrokenPipe.into()));
        }
        let room = TX_CAP.saturating_sub(st.tx.len());
        if room == 0 {
            st.write_waker = Some(cx.waker().clone());
            return Poll::Pending;
        }
        let n = room.min(buf.len());
        st.tx.extend_from_slice(&buf[..n]);
        self.peer.mark(self.idx, &mut st);
        Poll::Ready(Ok(n))
    }

    fn poll_flush(self: Pin<&mut Self>, _: &mut Context<'_>) -> Poll<io::Result<()>> {
        // 数据已进有界发送缓冲，由驱动按 SCTP 窗口送出；不在这里等对端确认
        Poll::Ready(Ok(()))
    }

    fn poll_shutdown(self: Pin<&mut Self>, _: &mut Context<'_>) -> Poll<io::Result<()>> {
        let mut st = crate::lock(&self.slot.st);
        if !st.closing {
            st.closing = true;
            self.peer.mark(self.idx, &mut st);
        }
        Poll::Ready(Ok(()))
    }
}

impl Drop for Stream {
    fn drop(&mut self) {
        let mut st = crate::lock(&self.slot.st);
        st.reader_gone = true;
        let n = st.drop_rx();
        st.closing = true;
        self.peer.mark(self.idx, &mut st);
        drop(st);
        if n > 0 {
            self.consumed(n);
        }
    }
}

/// 驱动侧：把发送缓冲按块交给 `write`（返回 Ok(true) 收下、Ok(false) 满了、Err 通道坏了）。
/// 返回 `Some(true)` 已写空、`Some(false)` 被 SCTP 缓冲挡住、`None` 通道坏了。
pub(crate) fn drain_tx(
    st: &mut State,
    max_chunk: usize,
    mut write: impl FnMut(&[u8]) -> Result<bool, ()>,
) -> Option<bool> {
    while !st.tx.is_empty() {
        let n = st.tx.len().min(max_chunk);
        match write(&st.tx[..n]) {
            Ok(true) => st.tx.advance(n),
            Ok(false) => {
                st.wake_writer();
                return Some(false);
            }
            Err(()) => return None,
        }
    }
    st.wake_writer();
    Some(true)
}

#[cfg(test)]
mod tests {
    use super::*;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    fn pair() -> (Arc<Shared>, Arc<Slot>, Stream) {
        let sh = Arc::new(Shared::default());
        let slot = Arc::new(Slot::default());
        let s = Stream::new(sh.clone(), slot.clone(), 3);
        (sh, slot, s)
    }

    #[tokio::test]
    async fn read_splits_messages_and_counts_unread() {
        let (sh, slot, mut s) = pair();
        {
            let mut st = crate::lock(&slot.st);
            assert!(st.push_rx(b"hello".to_vec()));
            assert!(st.push_rx(b"world".to_vec()));
        }
        sh.unread.store(10, Ordering::Release);
        let mut b = [0u8; 3];
        s.read_exact(&mut b).await.unwrap();
        assert_eq!(&b, b"hel");
        let mut b = [0u8; 7];
        s.read_exact(&mut b).await.unwrap();
        assert_eq!(&b, b"loworld");
        assert_eq!(sh.unread.load(Ordering::Acquire), 0);
        crate::lock(&slot.st).terminate();
        assert_eq!(s.read(&mut b).await.unwrap(), 0);
    }

    #[tokio::test]
    async fn write_is_bounded_and_marks_dirty_once() {
        let (sh, slot, mut s) = pair();
        s.write_all(&[1u8; 1000]).await.unwrap();
        s.write_all(&[2u8; 1000]).await.unwrap();
        assert_eq!(*crate::lock(&sh.dirty), vec![3]);
        let big = vec![0u8; TX_CAP];
        let w = tokio::time::timeout(std::time::Duration::from_millis(50), s.write_all(&big)).await;
        assert!(w.is_err(), "发送缓冲满了应当挂起");
        // 驱动按 16 KiB 块写走，第 3 块时 SCTP 满
        let mut chunks = Vec::new();
        let r = drain_tx(&mut crate::lock(&slot.st), 16384, |c| {
            chunks.push(c.len());
            Ok(chunks.len() < 3)
        });
        assert_eq!(r, Some(false));
        assert_eq!(chunks, vec![16384, 16384, 16384]);
        assert_eq!(crate::lock(&slot.st).tx.len(), TX_CAP - 2 * 16384);
    }

    #[tokio::test]
    async fn shutdown_and_drop_request_close_after_flush() {
        let (sh, slot, mut s) = pair();
        s.write_all(b"x").await.unwrap();
        s.shutdown().await.unwrap();
        assert!(s.write_all(b"y").await.is_err());
        assert!(crate::lock(&slot.st).closing);
        crate::lock(&sh.dirty).clear();
        crate::lock(&slot.st).queued = false;
        crate::lock(&slot.st).push_rx(vec![0; 100]);
        sh.unread.store(100, Ordering::Release);
        drop(s);
        assert_eq!(sh.unread.load(Ordering::Acquire), 0);
        assert!(crate::lock(&slot.st).reader_gone);
        assert_eq!(*crate::lock(&sh.dirty), vec![3]);
    }
}
