//! 一个对端 = 一个 str0m `Rtc` + 一个 UDP socket + 一个 tokio 任务（同 Go `Peer`，服务端一侧）。
//!
//! 驱动循环（sans-IO）：select 「流有活（Notify）/ socket 可读 / 定时器」→ 批量收包逐个喂 str0m →
//! 每次喂完把 `poll_output` 抽干（发包、事件）→ 把待办通道的发送缓冲写进 SCTP。
//! 发包交给同一对端的发送任务（`sendq.rs`）。
//!
//! 生命周期同 Go：建好前 15 秒限期；建好后通道数持续为 0 达 `idle` 就关；ICE 断开 5 秒没回来就关；
//! 对端关闭（DTLS / SCTP）即关。单对端最多 64 条通道；只收 `stream` 标签、`pandora-fraw/1` 协议、
//! 有序可靠的通道，其余立即关（客户端开的 `control` 通道就这么关掉，同 Go）。
//!
//! 媒体模式（`media.rs`）：str0m 走 RTP 模式只协商 VP8，SCTP 由本端自带的关联跑在 RTP 载荷里；
//! ICE/DTLS 通后再等 SCTP 握手（15 秒），通道事件经 `Media` 汇进同一套槽位与流。

use std::collections::HashMap;
use std::net::{IpAddr, SocketAddr};
use std::sync::Arc;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::time::{Duration, Instant};

use str0m::change::SdpOffer;
use str0m::channel::{ChannelData, ChannelId};
use str0m::net::{Protocol, Receive};
use str0m::{Candidate, Event, IceConnectionState, Input, Output, Rtc, RtcConfig};
use tokio::net::UdpSocket;
use tokio::sync::watch;

use super::chan::{self, RX_CAP, Shared, Slot, Stream};
use super::media::{self, Ev, Media};
use super::sdp;
use super::sendq::{self, Packet, SendQ};

/// 通道协议名与标签（同 Go `channelProtocol`、`"stream"`）。
pub(crate) const CHANNEL_PROTOCOL: &str = "pandora-fraw/1";
pub(crate) const CHANNEL_LABEL: &str = "stream";
/// 单对端通道上限（同 Go 64）。
pub(crate) const MAX_CHANNELS: usize = 64;
/// SCTP 单条消息上限（两端固定 16 KiB），也是写入分块大小。
pub(crate) const MAX_MESSAGE: usize = 16384;
/// 建立限期（同 Go 15 秒）。
pub(crate) const CONNECT_DEADLINE: Duration = Duration::from_secs(15);
/// ICE 断开后等待恢复的时长（Go 是 disconnected 5 秒 + failed 10 秒，这里 str0m 没有 failed，取 5 秒）。
const DISCONNECT_GRACE: Duration = Duration::from_secs(5);
/// SCTP 发送缓冲（整条关联共用，str0m 缺省 128 KiB；吞吐约等于它 / RTT）。
const SCTP_BUFFERED: usize = 1 << 20;
/// 一轮最多连收的包数（批量收，避免一个对端独占任务）。
const RECV_BATCH: usize = 64;
/// UDP 收包缓冲（WebRTC 包都在 MTU 内，留足余量）。
const RECV_BUF: usize = 2048;
/// 对端 UDP socket 的内核收发缓冲。驱动是单任务：一轮发完一大批 SCTP 数据才回来收包，
/// 缺省约 208 KiB 的收缓冲在这期间被 SACK / 上行数据挤满就丢（回环实测 8 并发下载每轮丢约 1.8 万包），
/// 丢了只能等 SCTP 重传、拥塞窗口减半。取同 hysteria2 / tuic 入站的量级。
const SOCKET_BUFFER: usize = 4 << 20;

/// 地址策略。
pub(crate) type Allow = Arc<dyn Fn(IpAddr) -> bool + Send + Sync>;
/// 新通道回调：交出一条流（宿主自己起任务处理）。
pub(crate) type OnStream = Arc<dyn Fn(Stream) + Send + Sync>;

pub(crate) struct Opts {
    /// 本端 UDP 绑定地址（信令连接的本地 IP）；也是唯一宣告的 host 候选。
    pub(crate) local_ip: IpAddr,
    /// 通道数为 0 持续多久关闭；`Duration::ZERO` 不回收。
    pub(crate) idle: Duration,
    /// 远端候选与来包地址策略。
    pub(crate) allow_remote: Allow,
    /// 媒体模式（VP8 over SRTP 承载 SCTP）。
    pub(crate) media: bool,
}

/// 对端阶段：未建好 / 已建好（ICE+DTLS+SCTP 全通）/ 已结束。
#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub(crate) enum Phase {
    Pending,
    Up,
    Done,
}

/// 对端句柄：宿主用来关、等建好、等结束、看通道数。
#[derive(Clone)]
pub(crate) struct Handle {
    shared: Arc<Shared>,
    phase: watch::Receiver<Phase>,
    channels: Arc<AtomicUsize>,
}

impl Handle {
    /// 新句柄与它的阶段发送端（驱动或预共享准备对象持有发送端）。
    pub(crate) fn new() -> (Self, watch::Sender<Phase>) {
        let (tx, phase) = watch::channel(Phase::Pending);
        let h = Self {
            shared: Arc::new(Shared::default()),
            phase,
            channels: Arc::default(),
        };
        (h, tx)
    }

    /// 要求关闭（异步生效）。
    pub(crate) fn close(&self) {
        self.shared.kill.store(true, Ordering::Release);
        self.shared.notify.notify_one();
    }

    /// 等对端结束。
    pub(crate) async fn done(&self) {
        let mut d = self.phase.clone();
        let _ = d.wait_for(|v| *v == Phase::Done).await;
    }

    /// 等对端建好；先结束了返回 false。
    pub(crate) async fn connected(&self) -> bool {
        let mut d = self.phase.clone();
        matches!(
            d.wait_for(|v| *v != Phase::Pending).await.as_deref(),
            Ok(Phase::Up)
        )
    }

    pub(crate) fn is_done(&self) -> bool {
        *self.phase.borrow() == Phase::Done
    }

    /// 已被要求关闭（准备中的预共享对端靠它提前退出）。
    pub(crate) fn killed(&self) -> bool {
        self.shared.kill.load(Ordering::Acquire)
    }

    /// 当前通道数。
    #[cfg(test)]
    pub(crate) fn channels(&self) -> usize {
        self.channels.load(Ordering::Acquire)
    }
}

/// 收 offer、出 answer 并起驱动任务（同 Go `Peer.Answer`，数据通道模式）。失败为 None。
pub(crate) async fn answer(
    offer: &str,
    opts: Opts,
    on_stream: OnStream,
) -> Option<(String, Handle)> {
    if offer.is_empty()
        || offer.len() > super::signal::MAX_SDP
        || !sdp::matches_mode(offer, opts.media)
    {
        return None;
    }
    let (sock, local) = bind(opts.local_ip).await?;
    let mut rtc = config(opts.media).build(Instant::now());
    rtc.add_local_candidate(Candidate::host(local, "udp").ok()?)?;
    let filtered = sdp::filter_candidates(offer, &*opts.allow_remote);
    let offer = SdpOffer::from_sdp_string(&filtered).ok()?;
    let answer = rtc.sdp_api().accept_offer(offer).ok()?.to_sdp_string();
    if answer.len() > super::signal::MAX_SDP {
        return None;
    }
    let (handle, phase) = Handle::new();
    spawn(Parts { rtc, sock, local }, &handle, phase, opts, on_stream);
    Some((answer, handle))
}

/// 两种建链方式共用的 str0m 配置；媒体模式只开 VP8 并走 RTP 模式（不做编解码与组帧）。
pub(crate) fn config(media: bool) -> RtcConfig {
    let c = Rtc::builder()
        .set_ice_lite(false)
        .set_sctp_max_message_size(MAX_MESSAGE as u32)
        .set_sctp_max_buffered_amount(SCTP_BUFFERED)
        .clear_codecs();
    if media {
        c.enable_vp8(true).set_rtp_mode(true)
    } else {
        c
    }
}

/// 在信令连接的本地 IP 上绑一个随机 UDP 端口，收发缓冲调大到 [`SOCKET_BUFFER`]（内核按 rmem_max / wmem_max 封顶）。
pub(crate) async fn bind(ip: IpAddr) -> Option<(UdpSocket, SocketAddr)> {
    use socket2::{Domain, Protocol, Socket, Type};
    let addr = SocketAddr::new(ip.to_canonical(), 0);
    let s = Socket::new(Domain::for_address(addr), Type::DGRAM, Some(Protocol::UDP)).ok()?;
    let _ = s.set_recv_buffer_size(SOCKET_BUFFER);
    let _ = s.set_send_buffer_size(SOCKET_BUFFER);
    s.set_nonblocking(true).ok()?;
    s.bind(&addr.into()).ok()?;
    let sock = UdpSocket::from_std(s.into()).ok()?;
    let local = sock.local_addr().ok()?;
    Some((sock, local))
}

/// 还没起驱动的一个对端。
pub(crate) struct Parts {
    pub(crate) rtc: Rtc,
    pub(crate) sock: UdpSocket,
    pub(crate) local: SocketAddr,
}

/// 起驱动任务（从此 15 秒内要建好）；任务结束时阶段置为结束。
pub(crate) fn spawn(
    p: Parts,
    handle: &Handle,
    phase: watch::Sender<Phase>,
    opts: Opts,
    on_stream: OnStream,
) {
    let now = Instant::now();
    let sock = Arc::new(p.sock);
    let sendq = SendQ::new();
    tokio::spawn(sendq::run(sendq.clone(), sock.clone()));
    let d = Driver {
        rtc: p.rtc,
        sock,
        sendq,
        pending: Vec::new(),
        spent: Vec::new(),
        rx_spent: Vec::new(),
        local: p.local,
        shared: handle.shared.clone(),
        channels: handle.channels.clone(),
        phase,
        on_stream,
        allow: opts.allow_remote,
        idle: opts.idle,
        slots: (0..MAX_CHANNELS).map(|_| None).collect(),
        by_id: HashMap::new(),
        blocked: Vec::new(),
        scratch: Vec::new(),
        connect_by: now + CONNECT_DEADLINE,
        connected: false,
        idle_since: None,
        lost_since: None,
        closed: false,
        next: now,
        media: opts.media.then(|| Media::new(now)),
        evs: Vec::new(),
    };
    tokio::spawn(d.run());
}

/// 通道键：数据通道模式是 str0m 的通道号，媒体模式是自带 SCTP 关联的流号。
#[derive(Clone, Copy, PartialEq, Eq, Hash)]
enum Key {
    Dc(ChannelId),
    Sctp(u16),
}

struct Entry {
    id: Key,
    slot: Arc<Slot>,
}

struct Driver {
    rtc: Rtc,
    sock: Arc<UdpSocket>,
    /// 与发送任务共享的发包队列。
    sendq: Arc<SendQ>,
    /// 这一轮抽干攒下、还没交进队列的包。
    pending: Vec<Packet>,
    /// 发送任务发完交回来的包，在驱动线程上释放（见 `sendq.rs`）。
    spent: Vec<Vec<u8>>,
    /// 交换读端读完的收包缓冲用的备用 Vec（见 [`Shared::spent`]）。
    rx_spent: Vec<Vec<u8>>,
    local: SocketAddr,
    shared: Arc<Shared>,
    channels: Arc<AtomicUsize>,
    phase: watch::Sender<Phase>,
    on_stream: OnStream,
    allow: Allow,
    idle: Duration,
    /// 通道槽，下标 = 流的 idx。
    slots: Vec<Option<Entry>>,
    by_id: HashMap<Key, u16>,
    /// 被 SCTP 发送缓冲挡住、等 ACK 再试的通道。
    blocked: Vec<u16>,
    /// 交换待办表用的备用 Vec（不每轮分配）。
    scratch: Vec<u16>,
    connect_by: Instant,
    connected: bool,
    idle_since: Option<Instant>,
    lost_since: Option<Instant>,
    closed: bool,
    /// str0m 要的下一次超时。
    next: Instant,
    /// 媒体模式的 SCTP 关联与发包节奏；数据通道模式为 None。
    media: Option<Media>,
    /// 媒体事件（复用）。
    evs: Vec<Ev>,
}

impl Driver {
    async fn run(mut self) {
        let mut buf = vec![0u8; RECV_BUF];
        loop {
            if self.shared.kill.load(Ordering::Acquire) {
                break;
            }
            self.reclaim_rx();
            self.flush();
            self.pump_media();
            if self.drain().is_err() || self.closed || !self.rtc.is_alive() {
                break;
            }
            let now = Instant::now();
            if let Some(why) = self.expired(now) {
                tracing::debug!(why, "fraw 对端关闭");
                break;
            }
            let wake = self.wake_at();
            let paused = self.shared.unread.load(Ordering::Acquire) > RX_CAP;
            self.shared.paused.store(paused, Ordering::Release);
            tokio::select! {
                () = self.shared.notify.notified() => {}
                r = self.sock.readable(), if !paused => {
                    if r.is_err() {
                        break;
                    }
                    if self.recv_batch(&mut buf).is_err() {
                        break;
                    }
                }
                () = tokio::time::sleep_until(tokio::time::Instant::from_std(wake)) => {
                    if self.rtc.handle_input(Input::Timeout(Instant::now())).is_err() {
                        break;
                    }
                }
            }
        }
        self.shutdown();
    }

    /// 批量收包：每包过地址策略后喂给 str0m 并抽干输出。
    fn recv_batch(&mut self, buf: &mut [u8]) -> Result<(), ()> {
        for _ in 0..RECV_BATCH {
            let (n, src) = match self.sock.try_recv_from(buf) {
                Ok(v) => v,
                Err(e) if e.kind() == std::io::ErrorKind::WouldBlock => return Ok(()),
                // Windows 上 ICMP 端口不可达会以 ConnectionReset 报到 recv，跳过即可
                Err(e) if e.kind() == std::io::ErrorKind::ConnectionReset => continue,
                Err(_) => return Err(()),
            };
            if !(self.allow)(src.ip().to_canonical()) {
                continue;
            }
            let Ok(r) = Receive::new(Protocol::Udp, src, self.local, &buf[..n]) else {
                continue;
            };
            self.rtc
                .handle_input(Input::Receive(Instant::now(), r))
                .map_err(|_| ())?;
            self.drain().map_err(|_| ())?;
        }
        Ok(())
    }

    /// 抽干 `poll_output`：发包、处理事件，直到拿到下一次超时。
    fn drain(&mut self) -> Result<(), str0m::RtcError> {
        loop {
            match self.rtc.poll_output()? {
                Output::Timeout(t) => {
                    self.next = t;
                    self.push_out();
                    return Ok(());
                }
                Output::Transmit(t) => self.send(t),
                Output::Event(e) => self.event(e),
            }
        }
    }

    /// 在驱动线程上释放读端读完的收包缓冲（见 [`Shared::spent`]）。
    fn reclaim_rx(&mut self) {
        std::mem::swap(&mut *crate::lock(&self.shared.spent), &mut self.rx_spent);
        self.rx_spent.clear();
    }

    /// 攒下这一包，抽干后一并交给发送任务（[`Self::push_out`]）。
    fn send(&mut self, t: str0m::net::Transmit) {
        self.pending.push((t.contents.into(), t.destination));
    }

    /// 把攒下的包交进发包队列（放不下的丢：SCTP / ICE 自己会重传），并在本线程释放发完的包。
    fn push_out(&mut self) {
        self.sendq.push(&mut self.pending, &mut self.spent);
        self.pending.clear();
        self.spent.clear();
    }

    fn event(&mut self, e: Event) {
        match e {
            // 媒体模式 ICE/DTLS 通了还要等 SCTP 握手（同 Go：另给 15 秒）
            Event::Connected if self.media.is_some() => {
                self.connect_by = Instant::now() + media::SETUP_TIMEOUT;
            }
            Event::Connected => self.up(),
            Event::MediaAdded(m) => {
                let pt = self
                    .rtc
                    .media(m.mid)
                    .and_then(|x| x.remote_pts().first().copied());
                if let (Some(md), Some(pt)) = (&mut self.media, pt) {
                    md.set_track(m.mid, pt);
                }
            }
            Event::RtpPacket(p) => {
                if let Some(md) = &mut self.media {
                    md.input(Instant::now(), p.payload);
                }
            }
            Event::IceConnectionStateChange(s) => {
                if s == IceConnectionState::Disconnected {
                    self.lost_since.get_or_insert_with(Instant::now);
                } else if s.is_connected() {
                    self.lost_since = None;
                }
            }
            Event::ChannelOpen(id, label) => self.open(id, &label),
            Event::ChannelData(d) => self.data(d),
            Event::ChannelClose(id) => self.remove(Key::Dc(id)),
            Event::Closed => self.closed = true,
            _ => {}
        }
    }

    fn up(&mut self) {
        self.connected = true;
        self.phase.send_replace(Phase::Up);
        self.touch_idle();
    }

    /// 媒体模式：推进 SCTP、把要发的包封成 RTP，处理通道事件。
    fn pump_media(&mut self) {
        let Some(md) = &mut self.media else {
            return;
        };
        let mut evs = std::mem::take(&mut self.evs);
        md.pump(Instant::now(), &mut self.rtc, &mut evs);
        if !self.connected && md.established() {
            self.up();
        }
        for e in evs.drain(..) {
            match e {
                Ev::Open(sid) => {
                    if !self.attach(Key::Sctp(sid))
                        && let Some(md) = &mut self.media
                    {
                        md.close_stream(sid);
                    }
                }
                Ev::Data(sid, d) => self.push(Key::Sctp(sid), d),
                Ev::Close(sid) => self.remove(Key::Sctp(sid)),
                Ev::Lost => self.closed = true,
            }
        }
        self.evs = evs;
    }

    fn open(&mut self, id: ChannelId, label: &str) {
        let ok = self
            .rtc
            .channel(id)
            .and_then(|c| c.config().cloned())
            .is_some_and(|c| {
                label == CHANNEL_LABEL
                    && c.protocol == CHANNEL_PROTOCOL
                    && c.ordered
                    && c.reliability == str0m::channel::Reliability::Reliable
            });
        if !ok || !self.attach(Key::Dc(id)) {
            self.rtc.direct_api().close_data_channel(id);
        }
    }

    /// 给新通道占一个槽位并交出流；槽满返回 false。
    fn attach(&mut self, id: Key) -> bool {
        let Some(idx) = self.slots.iter().position(Option::is_none) else {
            return false;
        };
        let slot = Arc::new(Slot::default());
        self.slots[idx] = Some(Entry {
            id,
            slot: slot.clone(),
        });
        let idx = idx as u16;
        self.by_id.insert(id, idx);
        self.channels.fetch_add(1, Ordering::AcqRel);
        self.idle_since = None;
        (self.on_stream)(Stream::new(self.shared.clone(), slot, idx));
        true
    }

    fn data(&mut self, d: ChannelData) {
        if d.binary {
            self.push(Key::Dc(d.id), d.data);
        } else if let Some(&idx) = self.by_id.get(&Key::Dc(d.id)) {
            // 同 Go：文本消息直接关通道
            self.close_channel(idx);
        }
    }

    fn push(&mut self, id: Key, data: Vec<u8>) {
        let Some(&idx) = self.by_id.get(&id) else {
            return;
        };
        let Some(e) = &self.slots[idx as usize] else {
            return;
        };
        let n = data.len();
        if crate::lock(&e.slot.st).push_rx(data) {
            self.shared.unread.fetch_add(n, Ordering::AcqRel);
        }
    }

    /// 对端关了通道（或我们关完）：终止流、腾出槽位。
    fn remove(&mut self, id: Key) {
        let Some(idx) = self.by_id.remove(&id) else {
            return;
        };
        if let Some(e) = self.slots[idx as usize].take() {
            crate::lock(&e.slot.st).terminate();
            self.channels.fetch_sub(1, Ordering::AcqRel);
        }
        self.touch_idle();
    }

    /// 本端关一条通道。
    fn close_channel(&mut self, idx: u16) {
        if let Some(e) = &self.slots[idx as usize] {
            let id = e.id;
            match id {
                Key::Dc(c) => self.rtc.direct_api().close_data_channel(c),
                Key::Sctp(sid) => {
                    if let Some(md) = &mut self.media {
                        md.close_stream(sid);
                    }
                }
            }
            self.remove(id);
        }
    }

    /// 把待办与被挡住的通道的发送缓冲写进 SCTP；发完且要求关闭的就关。
    fn flush(&mut self) {
        std::mem::swap(&mut *crate::lock(&self.shared.dirty), &mut self.scratch);
        self.scratch.append(&mut self.blocked);
        let mut close = Vec::new();
        for i in 0..self.scratch.len() {
            let idx = self.scratch[i];
            let Some(e) = &self.slots[idx as usize] else {
                continue;
            };
            let (id, rtc, md) = (e.id, &mut self.rtc, &mut self.media);
            let mut st = crate::lock(&e.slot.st);
            st.queued = false;
            let r = chan::drain_tx(&mut st, MAX_MESSAGE, |c| match id {
                Key::Dc(id) => match rtc.channel(id) {
                    Some(mut ch) => ch.write(true, c).map_err(|_| ()),
                    None => Err(()),
                },
                Key::Sctp(sid) => md.as_mut().ok_or(())?.write(sid, c),
            });
            match r {
                Some(false) => {
                    if !self.blocked.contains(&idx) {
                        self.blocked.push(idx);
                    }
                }
                Some(true) if st.closing => close.push(idx),
                Some(true) => {}
                None => close.push(idx),
            }
        }
        self.scratch.clear();
        for idx in close {
            self.close_channel(idx);
        }
    }

    fn touch_idle(&mut self) {
        if self.connected && self.by_id.is_empty() {
            self.idle_since.get_or_insert_with(Instant::now);
        } else {
            self.idle_since = None;
        }
    }

    /// 生命周期到点：返回原因。
    fn expired(&self, now: Instant) -> Option<&'static str> {
        if !self.connected && now >= self.connect_by {
            return Some("建立超时");
        }
        if let Some(t) = self.lost_since
            && now >= t + DISCONNECT_GRACE
        {
            return Some("ICE 断开");
        }
        if let Some(t) = self.idle_since
            && !self.idle.is_zero()
            && now >= t + self.idle
        {
            return Some("空闲回收");
        }
        None
    }

    fn wake_at(&self) -> Instant {
        let mut w = self.next;
        if !self.connected {
            w = w.min(self.connect_by);
        }
        if let Some(t) = self.lost_since {
            w = w.min(t + DISCONNECT_GRACE);
        }
        if let Some(t) = self.idle_since
            && !self.idle.is_zero()
        {
            w = w.min(t + self.idle);
        }
        if let Some(t) = self.media.as_ref().and_then(Media::wake_at) {
            w = w.min(t);
        }
        w
    }

    /// 收尾：尽量发出 DTLS close_notify，所有流读到 EOF、写报错。
    fn shutdown(&mut self) {
        if let Some(md) = &mut self.media
            && self.rtc.is_alive()
        {
            md.close(Instant::now(), &mut self.rtc);
            let _ = self.drain();
        }
        if self.rtc.is_alive() && self.rtc.close().is_ok() {
            for _ in 0..64 {
                match self.rtc.poll_output() {
                    Ok(Output::Transmit(t)) => self.send(t),
                    Ok(Output::Event(_)) => {}
                    _ => break,
                }
            }
        }
        self.push_out();
        self.rtc.disconnect();
        for e in self.slots.iter_mut().filter_map(Option::take) {
            crate::lock(&e.slot.st).terminate();
        }
        self.by_id.clear();
        self.channels.store(0, Ordering::Release);
        self.phase.send_replace(Phase::Done);
    }
}

impl Drop for Driver {
    /// 驱动无论怎样结束都让发送任务发完剩下的退出（它持有 socket）。
    fn drop(&mut self) {
        self.sendq.close();
    }
}

#[cfg(test)]
#[path = "peer_tests.rs"]
pub(crate) mod tests;
