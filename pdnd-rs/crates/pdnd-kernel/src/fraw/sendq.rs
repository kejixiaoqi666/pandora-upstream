//! 对端的发包队列与发送任务：驱动（str0m）只把包交进队列，每包的 sendto 系统调用由同一对端的发送任务做，
//! 不占驱动这一核（回环实测驱动的一核里约一半是内核发包开销，单对端吞吐被它封顶）。
//!
//! 内存：发布构建链入的 libc 分配器（Zig SmpAllocator）把释放的块挂在释放方线程的空闲表上，分配时只查自己
//! 和一个邻居，查不到就新映射。所以这里稳态下不在两个线程之间「一边分配、一边释放」：
//! - 队列是两块预分配的 `VecDeque` 来回交换（不用 tokio mpsc：它每 32 个元素分配一块、由接收方释放，
//!   回环实测 fraw 每轮压测 RSS 涨约 25 MB）；
//! - 发完的包交回驱动（[`SendQ::push`] 顺带取回），由分配它的驱动线程释放。

use std::collections::VecDeque;
use std::net::SocketAddr;
use std::sync::{Arc, Mutex};

use tokio::net::UdpSocket;
use tokio::sync::Notify;

/// 队列上限（包数）：满了就丢，同内核发送缓冲满（WouldBlock）时丢，SCTP / ICE 自己重传。
pub(crate) const SEND_QUEUE: usize = 1024;

/// 一个包：内容与目的地址。
pub(crate) type Packet = (Vec<u8>, SocketAddr);

/// 驱动与发送任务共享的队列。
pub(crate) struct SendQ {
    inner: Mutex<Inner>,
    /// 队列由空变非空、或要求关闭时唤醒发送任务。
    notify: Notify,
}

struct Inner {
    out: VecDeque<Packet>,
    /// 发完待驱动释放的包。
    spent: Vec<Vec<u8>>,
    /// 驱动已结束：发完剩下的就退出。
    closed: bool,
}

impl SendQ {
    pub(crate) fn new() -> Arc<Self> {
        Arc::new(Self {
            inner: Mutex::new(Inner {
                out: VecDeque::with_capacity(SEND_QUEUE),
                spent: Vec::new(),
                closed: false,
            }),
            notify: Notify::new(),
        })
    }

    /// 驱动：把 `pending` 交进队列（放不下的留在 `pending` 里由调用方丢），同时把发完的包换到 `spent`
    /// （`spent` 进来时须为空，出去后由调用方在本线程清掉）。
    pub(crate) fn push(&self, pending: &mut Vec<Packet>, spent: &mut Vec<Vec<u8>>) {
        let mut g = crate::lock(&self.inner);
        std::mem::swap(&mut g.spent, spent);
        if pending.is_empty() {
            return;
        }
        let was_empty = g.out.is_empty();
        let n = pending.len().min(SEND_QUEUE - g.out.len());
        g.out.extend(pending.drain(..n));
        drop(g);
        if was_empty && n > 0 {
            self.notify.notify_one();
        }
    }

    /// 驱动结束：发送任务发完剩下的就退出。
    pub(crate) fn close(&self) {
        crate::lock(&self.inner).closed = true;
        self.notify.notify_one();
    }
}

/// 发送任务：按序把队列里的包写进 socket；内核发送缓冲满就等可写。
pub(crate) async fn run(q: Arc<SendQ>, sock: Arc<UdpSocket>) {
    let mut batch: VecDeque<Packet> = VecDeque::with_capacity(SEND_QUEUE);
    let mut done: Vec<Vec<u8>> = Vec::with_capacity(SEND_QUEUE);
    loop {
        {
            let mut g = crate::lock(&q.inner);
            g.spent.append(&mut done);
            if !g.out.is_empty() {
                std::mem::swap(&mut g.out, &mut batch);
            } else if g.closed {
                return;
            }
        }
        if batch.is_empty() {
            q.notify.notified().await;
            continue;
        }
        for (b, to) in batch.drain(..) {
            loop {
                match sock.try_send_to(&b, to) {
                    Err(e) if e.kind() == std::io::ErrorKind::WouldBlock => {
                        if sock.writable().await.is_err() {
                            return;
                        }
                    }
                    // 其余错误（对端不可达等）丢掉这一包
                    _ => break,
                }
            }
            done.push(b);
        }
    }
}
