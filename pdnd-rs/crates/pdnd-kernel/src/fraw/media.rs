//! fraw 媒体模式 v1 服务端（同 Go `frawwire/media.go`、`media_peer.go`，设计见 docs/protocols/fraw.md 5.2）：
//! SDP 只协商一条 VP8 视频收发；代理数据放在 SRTP 加密的 RTP 载荷里 —— 1 字节 VP8 载荷描述符 + 一个 SCTP 包。
//! SCTP（sctp-proto，sans-IO）跑在这条 RTP 双向通道上负责可靠与拥塞，其上照旧是 DCEP 通道：标签、协议、
//! 64 名额、请求帧与数据通道模式相同。不是可播放的视频：外部只看得到 RTP 头、RTCP、包长与节奏。
//!
//! 节奏同 Go：有数据立即发，同一帧（约 33 ms）内的包共用时间戳，一批的最后一包置 marker；一整帧没数据补一个
//! 填充包（描述符 N 位，接收端丢弃）；连续 1 秒没数据降到每秒一个填充包，一有数据立即恢复。
//! 服务端只做应答方：SCTP 被动等客户端 INIT（Go 应答方是 SCTP Server），不主动开通道。

use std::collections::HashSet;
use std::net::SocketAddr;
use std::sync::Arc;
use std::time::{Duration, Instant};

use bytes::Bytes;
use sctp_proto::{
    Association, AssociationHandle, DatagramEvent, Endpoint, EndpointConfig, Event, Payload,
    PayloadProtocolIdentifier as Ppi, ServerConfig, StreamEvent, TransportConfig,
};
use str0m::Rtc;
use str0m::media::{Mid, Pt};
use str0m::rtp::RtpWrite;

use super::peer::{CHANNEL_LABEL, CHANNEL_PROTOCOL, MAX_MESSAGE};

/// SCTP 包上限：加 1 字节描述符、RTP 头与 SRTP 认证标签后仍在常见视频包长以内（同 Go `mediaSCTPMTU`）。
const SCTP_MTU: u32 = 1100;
/// SCTP 公共头（12 字节）+ 一个 DATA 块头（16 字节）：载荷上限 = MTU 减去它。
const SCTP_HEADERS: u32 = 28;
/// 帧节拍（约 30 fps）与 VP8 的 90 kHz 时钟。
const FRAME: Duration = Duration::from_nanos(1_000_000_000 / 30);
const TICKS_PER_FRAME: u32 = 90_000 / 30;
/// 连续这么久没数据就把填充降到每秒一个（同 Go，用户 11-16 定 B3）。
const IDLE_AFTER: Duration = Duration::from_secs(1);
const IDLE_FRAME: Duration = Duration::from_secs(1);
/// VP8 载荷描述符：S 位标帧首包，N 位（非参考帧）标填充包。
const DESC_START: u8 = 0x10;
const DESC_PADDING: u8 = 0x20 | DESC_START;
/// ICE/DTLS 建好后等 SCTP 握手的上限（同 Go `mediaSetupTimeout`）。
pub(crate) const SETUP_TIMEOUT: Duration = Duration::from_secs(15);
/// 整条关联的发送缓冲上限（同数据通道模式）。
const BUFFERED: usize = 1 << 20;
/// DCEP 消息类型与可靠有序通道类型。
const DCEP_OPEN: u8 = 0x03;
const DCEP_ACK: u8 = 0x02;
const RELIABLE_ORDERED: u8 = 0x00;

/// 交给驱动的通道事件（按到达顺序）。
pub(crate) enum Ev {
    /// 对端开了一条合规通道（已回 ACK）。
    Open(u16),
    Data(u16, Vec<u8>),
    /// 对端关了通道。
    Close(u16),
    /// 关联没了：整个对端结束（同 Go，避免连得上却开不了通道的僵尸会话）。
    Lost,
}

pub(crate) struct Media {
    endpoint: Endpoint,
    handle: AssociationHandle,
    assoc: Option<Association>,
    /// sctp-proto 要个地址，跑在 RTP 上用不到，填个固定值。
    fake: SocketAddr,
    established: bool,
    open: HashSet<u16>,
    /// 协商出的视频 mid 与 VP8 载荷类型；没协商好之前发的包丢掉（同 Pion SRTP 未就绪时丢）。
    track: Option<(Mid, Pt)>,
    start: Instant,
    seq: u64,
    last_frame: u32,
    /// 本帧发过数据、上次有数据的时刻、是否已降帧、下一次节拍。
    sent: bool,
    last_data: Instant,
    idle: bool,
    tick: Instant,
    /// 一轮要发的 SCTP 包（复用，不每轮分配）。
    batch: Vec<Bytes>,
}

impl Media {
    pub(crate) fn new(now: Instant) -> Self {
        let mut ec = EndpointConfig::default();
        ec.max_payload_size(SCTP_MTU - SCTP_HEADERS);
        let transport = TransportConfig::default()
            .with_max_init_retransmits(None)
            .with_max_data_retransmits(None)
            .with_max_receive_buffer_size(1 << 20)
            .with_max_receive_message_size(MAX_MESSAGE as u32);
        let mut sc = ServerConfig::default();
        sc.transport = Arc::new(transport);
        Self {
            endpoint: Endpoint::new(Arc::new(ec), Some(Arc::new(sc))),
            handle: AssociationHandle(0),
            assoc: None,
            fake: SocketAddr::from(([192, 0, 2, 1], 5000)),
            established: false,
            open: HashSet::new(),
            track: None,
            start: now,
            seq: 0,
            last_frame: u32::MAX,
            sent: false,
            last_data: now,
            idle: false,
            tick: now + FRAME,
            batch: Vec::new(),
        }
    }

    pub(crate) fn established(&self) -> bool {
        self.established
    }

    /// 协商出视频轨：记下 mid 与对端的第一个载荷类型（只注册了 VP8）。
    pub(crate) fn set_track(&mut self, mid: Mid, pt: Pt) {
        self.track.get_or_insert((mid, pt));
    }

    /// 收到一个 RTP 载荷：去掉描述符喂给 SCTP；填充包、空包丢弃。
    pub(crate) fn input(&mut self, now: Instant, payload: Arc<[u8]>) {
        if payload.len() < 2 || payload[0] & 0x20 != 0 {
            return;
        }
        let data = Bytes::from_owner(payload).slice(1..);
        let Some((h, ev)) = self.endpoint.handle(now, self.fake, None, None, data) else {
            return;
        };
        match ev {
            // 同 str0m：一条会话只认第一条关联，重发的 INIT 不覆盖
            DatagramEvent::NewAssociation(a) if self.assoc.is_none() => {
                self.assoc = Some(a);
                self.handle = h;
            }
            DatagramEvent::NewAssociation(_) => {}
            DatagramEvent::AssociationEvent(e) => {
                if let Some(a) = &mut self.assoc {
                    a.handle_event(e);
                }
            }
        }
    }

    /// SCTP 定时器到点就推进，并把关联发给端点的事件转过去。
    fn timers(&mut self, now: Instant) {
        if let Some(a) = &mut self.assoc {
            if a.poll_timeout().is_some_and(|t| now >= t) {
                a.handle_timeout(now);
            }
            while let Some(e) = a.poll_endpoint_event() {
                if let Some(ae) = self.endpoint.handle_event(self.handle, e) {
                    a.handle_event(ae);
                }
            }
        }
    }

    /// 下一次要醒的时刻：SCTP 定时器与帧节拍（视频轨协商好才有节拍）。
    pub(crate) fn wake_at(&self) -> Option<Instant> {
        let t = self.assoc.as_ref().and_then(Association::poll_timeout);
        let tick = self.track.map(|_| self.tick);
        match (t, tick) {
            (Some(a), Some(b)) => Some(a.min(b)),
            (a, b) => a.or(b),
        }
    }

    /// 抽干 SCTP：事件交给 `out`，要发的 SCTP 包封成 RTP 写进 str0m；节拍到了补填充包。
    pub(crate) fn pump(&mut self, now: Instant, rtc: &mut impl Sink, out: &mut Vec<Ev>) {
        self.timers(now);
        self.events(out);
        let mut batch = std::mem::take(&mut self.batch);
        loop {
            let t = match self.endpoint.poll_transmit() {
                Some(t) => Some(t),
                None => self.assoc.as_mut().and_then(|a| a.poll_transmit(now)),
            };
            let Some(t) = t else { break };
            if let Payload::RawEncode(v) = t.payload {
                batch.extend(v);
            }
        }
        let n = batch.len();
        for (i, p) in batch.drain(..).enumerate() {
            self.send(now, rtc, 0, &p, i + 1 == n);
        }
        self.batch = batch;
        if n > 0 {
            self.sent = true;
            self.last_data = now;
            if self.idle {
                self.idle = false;
                self.tick = now + FRAME;
            }
        }
        if self.track.is_some() && now >= self.tick {
            if !self.sent {
                self.send(now, rtc, DESC_PADDING, &[], true);
            }
            self.sent = false;
            if !self.idle && now.duration_since(self.last_data) >= IDLE_AFTER {
                self.idle = true;
            }
            self.tick = now + if self.idle { IDLE_FRAME } else { FRAME };
        }
    }

    /// 发一个 RTP 包：同一帧内的包共用时间戳，帧首包置 S 位（同 Go `pace.send`）。
    fn send(&mut self, now: Instant, rtc: &mut impl Sink, mut desc: u8, body: &[u8], marker: bool) {
        let Some((mid, pt)) = self.track else {
            return;
        };
        let frame = (now.duration_since(self.start).as_nanos() / FRAME.as_nanos()) as u32;
        if frame == self.last_frame {
            desc &= !DESC_START;
        } else {
            desc |= DESC_START;
            self.last_frame = frame;
        }
        // 一次分配一次拷贝（str0m 的 RTP 写入要 Arc<[u8]>）
        let payload: Arc<[u8]> = std::iter::once(desc).chain(body.iter().copied()).collect();
        self.seq += 1;
        let ts = frame.wrapping_mul(TICKS_PER_FRAME);
        let p = Pkt {
            pt,
            seq: self.seq,
            ts,
            payload,
            marker,
        };
        rtc.rtp(mid, now, p);
    }

    fn events(&mut self, out: &mut Vec<Ev>) {
        let Some(a) = &mut self.assoc else {
            return;
        };
        while let Some(e) = a.poll() {
            match e {
                Event::Connected => {
                    a.set_max_send_message_size(MAX_MESSAGE as u32);
                    self.established = true;
                }
                Event::AssociationLost { .. } => out.push(Ev::Lost),
                Event::Stream(StreamEvent::Readable { id }) => {
                    read_stream(a, &mut self.open, id, out);
                }
                Event::Stream(StreamEvent::Finished { id } | StreamEvent::Stopped { id, .. }) => {
                    if self.open.remove(&id) {
                        out.push(Ev::Close(id));
                    }
                    if let Ok(mut s) = a.stream(id) {
                        let _ = s.close();
                    }
                }
                _ => {}
            }
        }
    }

    /// 写一块数据：关联发送缓冲满了回 Ok(false)（等 ACK 再写），通道不在了回 Err。
    pub(crate) fn write(&mut self, id: u16, b: &[u8]) -> Result<bool, ()> {
        let a = self.assoc.as_mut().ok_or(())?;
        if !self.open.contains(&id) || a.is_closing() || a.is_closed() {
            return Err(());
        }
        let used: usize = self
            .open
            .iter()
            .filter_map(|&i| a.stream(i).ok()?.buffered_amount().ok())
            .sum();
        if used + b.len() > BUFFERED {
            return Ok(false);
        }
        let mut s = a.stream(id).map_err(|_| ())?;
        s.write_with_ppi(b, Ppi::Binary).map_err(|_| ())?;
        Ok(true)
    }

    /// 本端关一条通道（SCTP 流重置）。
    pub(crate) fn close_stream(&mut self, id: u16) {
        self.open.remove(&id);
        if let Some(a) = &mut self.assoc
            && let Ok(mut s) = a.stream(id)
        {
            let _ = s.close();
        }
    }

    /// 收尾：尽量发 SCTP ABORT 之类的收尾包。
    pub(crate) fn close(&mut self, now: Instant, rtc: &mut impl Sink) {
        if let Some(a) = &mut self.assoc {
            let _ = a.close();
        }
        let mut out = Vec::new();
        self.pump(now, rtc, &mut out);
    }
}

/// RTP 出口：生产是 str0m 的发送流（应答时按协商的 mid 自动建好），测试里收集起来。
pub(crate) trait Sink {
    fn rtp(&mut self, mid: Mid, now: Instant, p: Pkt);
}

/// 一个要发的 RTP 包。
pub(crate) struct Pkt {
    pub(crate) pt: Pt,
    pub(crate) seq: u64,
    pub(crate) ts: u32,
    /// 描述符 + SCTP 包。
    pub(crate) payload: Arc<[u8]>,
    pub(crate) marker: bool,
}

impl Sink for Rtc {
    fn rtp(&mut self, mid: Mid, now: Instant, p: Pkt) {
        // SRTP 未就绪或流不在：丢包（同 Pion），SCTP 自己重传
        if let Some(tx) = self.direct_api().stream_tx_by_mid(mid, None) {
            tx.write_rtp(RtpWrite::new(p.pt, p.seq.into(), p.ts, now, p.payload).marker(p.marker));
        }
    }
}

/// 读一条流里到齐的消息：没开的流第一条必须是合规的 DCEP OPEN（回 ACK），否则关流。
fn read_stream(a: &mut Association, open: &mut HashSet<u16>, id: u16, out: &mut Vec<Ev>) {
    let Ok(mut s) = a.stream(id) else {
        return;
    };
    loop {
        let chunks = match s.read() {
            Ok(Some(c)) => c,
            Ok(None) => return,
            Err(_) => {
                let _ = s.close();
                if open.remove(&id) {
                    out.push(Ev::Close(id));
                }
                return;
            }
        };
        let mut buf = vec![0u8; chunks.len()];
        if chunks.read(&mut buf).is_err() {
            return;
        }
        let ppi = chunks.ppi;
        if open.contains(&id) {
            match ppi {
                Ppi::Binary => out.push(Ev::Data(id, buf)),
                Ppi::BinaryEmpty => out.push(Ev::Data(id, Vec::new())),
                // 文本消息或协议外的：同数据通道模式，关通道
                _ => {
                    open.remove(&id);
                    let _ = s.close();
                    out.push(Ev::Close(id));
                    return;
                }
            }
            continue;
        }
        if ppi == Ppi::Dcep && dcep_ok(&buf) && s.write_with_ppi(&[DCEP_ACK], Ppi::Dcep).is_ok() {
            open.insert(id);
            out.push(Ev::Open(id));
        } else {
            let _ = s.close();
            return;
        }
    }
}

/// DCEP OPEN 合规：`stream` 标签、`pandora-fraw/1` 协议、可靠有序（同 Go `mediaSession.accept`）。
fn dcep_ok(b: &[u8]) -> bool {
    if b.len() < 12 || b[0] != DCEP_OPEN || b[1] != RELIABLE_ORDERED || b[4..8] != [0; 4] {
        return false;
    }
    let ll = u16::from_be_bytes([b[8], b[9]]) as usize;
    let pl = u16::from_be_bytes([b[10], b[11]]) as usize;
    b.len() == 12 + ll + pl
        && &b[12..12 + ll] == CHANNEL_LABEL.as_bytes()
        && &b[12 + ll..] == CHANNEL_PROTOCOL.as_bytes()
}

#[cfg(test)]
#[path = "media_tests.rs"]
mod tests;
