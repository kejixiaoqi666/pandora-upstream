//! 一条 mKCP 连接：同 Go 版 `connection.go` 与 `state.go`。
//! 接收窗口拼装、发送窗口重传、拥塞窗口给额度、RTT 给超时；后台按 TTI 定时推进
//! （重传、回 ACK、心跳、走关闭流程），有数据要写时立即推进一次。

use std::io;
use std::pin::Pin;
use std::sync::{Arc, Mutex, MutexGuard};
use std::task::{Context, Poll, Waker};
use std::time::Instant;

use bytes::{Buf, BytesMut};
use tokio::io::{AsyncRead, AsyncWrite, ReadBuf};

use super::Config;
use super::segment::{CMD_PING, CMD_TERMINATE, Cmd, Data, OPT_CLOSE, Segment};
use super::window::{
    AckList, Congestion, PacketWriter, Receiving, RoundTrip, Sending, Sink as _, after,
};

/// 各状态的兜底超时（毫秒），对端不配合时也要能收场。
const IDLE_TIMEOUT: u32 = 30_000;
const TERMINATING_TIMEOUT: u32 = 8_000;
const PEER_TERMINATING_TIMEOUT: u32 = 4_000;
const READY_TO_CLOSE_TIMEOUT: u32 = 15_000;
const PING_INTERVAL: u32 = 3_000;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(super) enum State {
    Active,
    /// 本地关了：不再收新写入，把没发完的发完。
    ReadyToClose,
    /// 对端关了写：读不到头（尾部数据可能还在重传），我们还能写。
    PeerClosed,
    /// 本地要销毁，反复告知对端。
    Terminating,
    /// 对端要销毁，给它一点时间收尾；此时才 EOF（对端只在数据全被确认后才发 Terminate）。
    PeerTerminating,
    Terminated,
}

impl State {
    fn closed_for_read(self) -> bool {
        matches!(
            self,
            Self::ReadyToClose | Self::PeerTerminating | Self::Terminating | Self::Terminated
        )
    }

    fn closed_for_write(self) -> bool {
        !matches!(self, Self::Active)
    }

    pub(super) fn on_local_close(self) -> Option<Self> {
        match self {
            Self::Active => Some(Self::ReadyToClose),
            Self::PeerClosed => Some(Self::Terminating),
            Self::PeerTerminating => Some(Self::Terminated),
            _ => None,
        }
    }

    pub(super) fn on_peer_terminate(self) -> Option<Self> {
        match self {
            Self::Active | Self::PeerClosed => Some(Self::PeerTerminating),
            Self::ReadyToClose => Some(Self::Terminating),
            // 双方都在销毁，可以收工
            Self::Terminating => Some(Self::Terminated),
            _ => None,
        }
    }

    pub(super) fn on_peer_close(self) -> Option<Self> {
        match self {
            Self::Active => Some(Self::PeerClosed),
            Self::ReadyToClose => Some(Self::Terminating),
            _ => None,
        }
    }
}

struct Inner {
    state: State,
    state_since: u32,
    last_incoming: u32,
    last_ping: u32,
    sending: Sending,
    receiving: Receiving,
    acks: AckList,
    rtt: RoundTrip,
    cwnd: Congestion,
    next_number: u32,
    /// 对端告知的「ReceivingNext + 接收窗口」，算还能塞多少段。
    peer_limit: u32,
    read_buf: BytesMut,
    read_waker: Option<Waker>,
    write_waker: Option<Waker>,
    pw: PacketWriter,
    terminated: bool,
}

/// 发包出口：监听器的 socket + 对端地址（+ 掩码）。
pub(super) type Send = Box<dyn Fn(Vec<Vec<u8>>) + std::marker::Send + Sync>;
/// 终态时调一次，监听器据此删会话表项。
pub(super) type OnClose = Box<dyn FnOnce() + std::marker::Send>;

pub(super) struct Shared {
    st: Mutex<Inner>,
    conv: u16,
    cfg: Arc<Config>,
    since: Instant,
    send: Send,
    on_close: Mutex<Option<OnClose>>,
}

impl Shared {
    pub(super) fn new(conv: u16, cfg: Arc<Config>, send: Send, on_close: OnClose) -> Arc<Self> {
        let mss = cfg.mss();
        let sh = Arc::new(Self {
            st: Mutex::new(Inner {
                state: State::Active,
                state_since: 0,
                last_incoming: 0,
                last_ping: 0,
                sending: Sending::default(),
                receiving: Receiving::new(cfg.rcv_wnd),
                acks: AckList::new(mss),
                rtt: RoundTrip::default(),
                cwnd: Congestion::new(cfg.in_flight, cfg.congestion),
                next_number: 0,
                peer_limit: cfg.in_flight,
                read_buf: BytesMut::new(),
                read_waker: None,
                write_waker: None,
                pw: PacketWriter::new(cfg.mtu as usize),
                terminated: false,
            }),
            conv,
            cfg,
            since: Instant::now(),
            send,
            on_close: Mutex::new(Some(on_close)),
        });
        tokio::spawn(update_loop(sh.clone()));
        sh
    }

    fn now(&self) -> u32 {
        self.since.elapsed().as_millis() as u32
    }

    fn lock(&self) -> MutexGuard<'_, Inner> {
        self.st.lock().unwrap_or_else(|e| e.into_inner())
    }

    /// 放锁后发出攒好的包；到终态则收尾。
    fn finish(&self, mut g: MutexGuard<'_, Inner>) {
        let pkts = std::mem::take(&mut g.pw.ready);
        let done = g.state == State::Terminated && !g.terminated;
        if done {
            g.terminated = true;
            wake(&mut g);
        }
        drop(g);
        if !pkts.is_empty() {
            (self.send)(pkts);
        }
        if done {
            let f = self
                .on_close
                .lock()
                .unwrap_or_else(|e| e.into_inner())
                .take();
            if let Some(f) = f {
                f();
            }
        }
    }

    /// 收到一批段（监听器收包循环调用）。
    pub(super) fn input(&self, segs: Vec<Segment>) {
        let now = self.now();
        let mut g = self.lock();
        g.last_incoming = now;
        for s in segs {
            if s.conv() != self.conv {
                continue;
            }
            match s {
                Segment::Data(d) => g.on_data(d),
                Segment::Ack(a) => {
                    g.sending.clear(a.receiving_next);
                    g.peer_limit = a.receiving_next.wrapping_add(a.receiving_window);
                    for &n in &a.numbers {
                        // 只有确实在窗口里的段贡献 RTT 样本
                        if g.sending.remove(n) && after(now, a.ts) {
                            g.rtt.update(now.wrapping_sub(a.ts), now);
                        }
                    }
                    if let Some(&last) = a.numbers.last() {
                        let rto = g.rtt.timeout();
                        g.sending.fast_ack(last, rto);
                    }
                }
                Segment::Cmd(c) => {
                    g.sending.clear(c.receiving_next);
                    g.acks.clear(c.sending_next);
                    g.rtt.update_peer(c.peer_rto, now);
                    let next = if c.cmd == CMD_TERMINATE {
                        g.state.on_peer_terminate()
                    } else if c.opt == OPT_CLOSE {
                        g.state.on_peer_close()
                    } else {
                        None
                    };
                    if let Some(s) = next {
                        g.set_state(s, now);
                    }
                }
            }
        }
        wake(&mut g);
        self.finish(g);
    }

    /// 本地关闭（上层 shutdown 或丢弃）。
    pub(super) fn close(&self) {
        let now = self.now();
        let mut g = self.lock();
        if let Some(s) = g.state.on_local_close() {
            g.set_state(s, now);
            // 立刻把关闭意图发出去，对端早一点释放会话
            g.ping(now, CMD_PING, self.conv);
            g.pw.flush();
        }
        wake(&mut g);
        self.finish(g);
    }
}

fn wake(g: &mut Inner) {
    if let Some(w) = g.read_waker.take() {
        w.wake();
    }
    if let Some(w) = g.write_waker.take() {
        w.wake();
    }
}

impl Inner {
    fn set_state(&mut self, s: State, now: u32) {
        if self.state != s {
            self.state = s;
            self.state_since = now;
        }
    }

    /// 发送方的最早未确认序号；窗口空时就是下一个要分配的序号。
    fn sending_next(&self) -> u32 {
        if self.sending.is_empty() {
            self.next_number
        } else {
            self.sending.first()
        }
    }

    fn on_data(&mut self, d: Data) {
        // 已交付过的重传也要回 ACK：对端就是没收到上次的 ACK 才重传
        if self.receiving.is_stale(d.number) {
            self.acks.add(d.number, d.ts);
            return;
        }
        let (n, ts, snext) = (d.number, d.ts, d.sending_next);
        // 超出窗口不回 ACK，回了对端就不重传了
        if !self.receiving.accept(d) {
            return;
        }
        self.acks.add(n, ts);
        self.acks.clear(snext);
        self.receiving.drain_into(&mut self.read_buf);
    }

    fn ping(&mut self, now: u32, cmd: u8, conv: u16) {
        let seg = Segment::Cmd(Cmd {
            conv,
            cmd,
            opt: if self.state == State::ReadyToClose {
                OPT_CLOSE
            } else {
                0
            },
            sending_next: self.sending_next(),
            receiving_next: self.receiving.next,
            peer_rto: self.rtt.timeout(),
        });
        self.pw.write(&seg);
        self.last_ping = now;
    }

    /// 接收侧还能收多少段：乱序缓存的空位再扣掉上层没读走的数据，慢读者给对端背压。
    fn receive_room(&self, mss: usize) -> u32 {
        let unread = (self.read_buf.len() / mss.max(1)) as u32;
        self.receiving.remaining().saturating_sub(unread)
    }

    /// 推进一次：状态兜底、回 ACK、重传、心跳。
    fn flush(&mut self, now: u32, conv: u16, mss: usize) {
        if self.state == State::Terminated {
            return;
        }
        let since = now.wrapping_sub(self.state_since);
        match self.state {
            // 对端消失：联系不上了，没必要再等数据发完
            State::Active if now.wrapping_sub(self.last_incoming) >= IDLE_TIMEOUT => {
                self.set_state(State::Terminating, now);
            }
            State::ReadyToClose if self.sending.is_empty() || since > READY_TO_CLOSE_TIMEOUT => {
                self.set_state(State::Terminating, now);
            }
            State::PeerTerminating if since > PEER_TERMINATING_TIMEOUT => {
                self.set_state(State::Terminating, now);
            }
            _ => {}
        }
        if self.state == State::Terminating {
            self.ping(now, CMD_TERMINATE, conv);
            if now.wrapping_sub(self.state_since) > TERMINATING_TIMEOUT {
                self.set_state(State::Terminated, now);
            }
            self.pw.flush();
            return;
        }
        let rto = self.rtt.timeout();
        let (rnext, room) = (self.receiving.next, self.receive_room(mss));
        self.acks.flush(&mut self.pw, now, rto, conv, rnext, room);
        // 在途额度取拥塞窗口与对端剩余接收空间的较小者
        let mut in_flight = self.cwnd.size();
        if !self.sending.is_empty() {
            in_flight = in_flight.min(self.peer_limit.wrapping_sub(self.sending.first()));
        }
        if let Some(rate) = self.sending.flush(&mut self.pw, now, rto, in_flight) {
            self.cwnd.on_loss(rate);
        }
        if now.wrapping_sub(self.last_ping) >= PING_INTERVAL {
            self.ping(now, CMD_PING, conv);
        }
        self.pw.flush();
    }
}

async fn update_loop(sh: Arc<Shared>) {
    let mut tick = tokio::time::interval(sh.cfg.tick());
    tick.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
    loop {
        tick.tick().await;
        let now = sh.now();
        let mut g = sh.lock();
        let before = g.state;
        g.flush(now, sh.conv, sh.cfg.mss());
        if g.state != before {
            wake(&mut g);
        }
        if g.state == State::Terminated {
            sh.finish(g);
            return;
        }
        sh.finish(g);
    }
}

/// 交给上层的流。丢弃即本地关闭，剩下的收尾由后台推进。
pub(crate) struct Conn(pub(super) Arc<Shared>);

impl Drop for Conn {
    fn drop(&mut self) {
        self.0.close();
    }
}

impl AsyncRead for Conn {
    fn poll_read(
        self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        let sh = &self.0;
        let mut g = sh.lock();
        if !g.read_buf.is_empty() {
            let n = g.read_buf.len().min(buf.remaining());
            buf.put_slice(&g.read_buf[..n]);
            g.read_buf.advance(n);
            // 腾出了接收空间：下一轮推进要把新窗口告诉对端，否则对端可能一直憋着
            g.acks.touch();
            drop(g);
            return Poll::Ready(Ok(()));
        }
        if g.state.closed_for_read() || g.terminated {
            return Poll::Ready(Ok(()));
        }
        g.read_waker = Some(cx.waker().clone());
        Poll::Pending
    }
}

impl AsyncWrite for Conn {
    fn poll_write(
        self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &[u8],
    ) -> Poll<io::Result<usize>> {
        let sh = &self.0;
        let mut g = sh.lock();
        if g.state.closed_for_write() || g.terminated {
            return Poll::Ready(Err(io::ErrorKind::BrokenPipe.into()));
        }
        let mut room = (sh.cfg.snd_wnd as usize).saturating_sub(g.sending.len());
        if room == 0 {
            // 发送缓冲满了就等，否则上层能无限塞
            g.write_waker = Some(cx.waker().clone());
            return Poll::Pending;
        }
        let mss = sh.cfg.mss();
        let mut n = 0;
        while n < buf.len() && room > 0 {
            let end = (n + mss).min(buf.len());
            let number = g.next_number;
            g.next_number = number.wrapping_add(1);
            g.sending.push(Data {
                conv: sh.conv,
                opt: 0,
                ts: 0,
                number,
                sending_next: 0,
                data: buf[n..end].to_vec(),
            });
            n = end;
            room -= 1;
        }
        let now = sh.now();
        g.flush(now, sh.conv, mss);
        sh.finish(g);
        Poll::Ready(Ok(n))
    }

    fn poll_flush(self: Pin<&mut Self>, _: &mut Context<'_>) -> Poll<io::Result<()>> {
        Poll::Ready(Ok(()))
    }

    fn poll_shutdown(self: Pin<&mut Self>, _: &mut Context<'_>) -> Poll<io::Result<()>> {
        self.0.close();
        Poll::Ready(Ok(()))
    }
}

impl pdnd_reality::AsyncPing for Conn {
    fn supports_ping(&self) -> bool {
        false
    }

    fn poll_write_ping(self: Pin<&mut Self>, _: &mut Context<'_>) -> Poll<io::Result<bool>> {
        Poll::Ready(Ok(false))
    }
}

impl pdnd_reality::AsyncStream for Conn {}

#[cfg(test)]
impl Conn {
    pub(super) fn state(&self) -> State {
        self.0.lock().state
    }
}
