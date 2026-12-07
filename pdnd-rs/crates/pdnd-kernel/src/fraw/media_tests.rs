//! 媒体模式单测：SCTP 跑在 RTP 载荷上（客户端用 sctp-proto 直连 `Media`，不经网络）、DCEP 校验、填充节奏。
//! 真实的 SRTP / ICE / Pion 互通见 `inbound_tests::go_client_interop`（媒体模式）。

use super::*;

/// 收集服务端要发的 RTP 包。
#[derive(Default)]
struct Sent(Vec<Pkt>);

impl Sink for Sent {
    fn rtp(&mut self, _: Mid, _: Instant, p: Pkt) {
        self.0.push(p);
    }
}

fn media(now: Instant) -> Media {
    let mut m = Media::new(now);
    m.set_track(Mid::from("0"), Pt::from(96));
    m
}

/// 合规的 DCEP OPEN。
fn open_msg(chan_type: u8, label: &str, proto: &str) -> Vec<u8> {
    let mut b = vec![DCEP_OPEN, chan_type, 0, 0, 0, 0, 0, 0];
    b.extend_from_slice(&(label.len() as u16).to_be_bytes());
    b.extend_from_slice(&(proto.len() as u16).to_be_bytes());
    b.extend_from_slice(label.as_bytes());
    b.extend_from_slice(proto.as_bytes());
    b
}

#[test]
fn dcep_validation() {
    assert!(dcep_ok(&open_msg(0, CHANNEL_LABEL, CHANNEL_PROTOCOL)));
    assert!(!dcep_ok(&open_msg(0x80, CHANNEL_LABEL, CHANNEL_PROTOCOL)));
    assert!(!dcep_ok(&open_msg(0, "control", CHANNEL_PROTOCOL)));
    assert!(!dcep_ok(&open_msg(0, CHANNEL_LABEL, "x")));
    let mut b = open_msg(0, CHANNEL_LABEL, CHANNEL_PROTOCOL);
    b[7] = 1; // 带可靠性参数
    assert!(!dcep_ok(&b));
    b[7] = 0;
    b.push(0); // 长度对不上
    assert!(!dcep_ok(&b));
    assert!(!dcep_ok(&[DCEP_OPEN]));
}

/// 客户端一侧：sctp-proto 客户端关联（Go 发起方是 SCTP Client）。
struct Client {
    ep: Endpoint,
    h: AssociationHandle,
    a: Association,
    addr: SocketAddr,
}

impl Client {
    fn new() -> Self {
        let mut ec = EndpointConfig::default();
        ec.max_payload_size(SCTP_MTU - SCTP_HEADERS);
        let mut ep = Endpoint::new(Arc::new(ec), None);
        let addr = SocketAddr::from(([192, 0, 2, 2], 5000));
        let (h, a) = ep
            .connect(sctp_proto::ClientConfig::default(), addr)
            .unwrap();
        Self { ep, h, a, addr }
    }

    /// 客户端要发的包，按 Go 的格式加 1 字节描述符。
    fn out(&mut self, now: Instant) -> Vec<Arc<[u8]>> {
        self.a.handle_timeout(now);
        while let Some(e) = self.a.poll_endpoint_event() {
            if let Some(ae) = self.ep.handle_event(self.h, e) {
                self.a.handle_event(ae);
            }
        }
        let mut v = Vec::new();
        while let Some(t) = self.a.poll_transmit(now) {
            if let Payload::RawEncode(ps) = t.payload {
                for p in ps {
                    v.push(
                        std::iter::once(DESC_START)
                            .chain(p.iter().copied())
                            .collect(),
                    );
                }
            }
        }
        v
    }

    /// 收服务端的 RTP 载荷；填充包丢掉。
    fn input(&mut self, now: Instant, p: &[u8]) {
        if p[0] & 0x20 != 0 {
            return;
        }
        let b = Bytes::copy_from_slice(&p[1..]);
        if let Some((_, DatagramEvent::AssociationEvent(e))) =
            self.ep.handle(now, self.addr, None, None, b)
        {
            self.a.handle_event(e);
        }
    }

    fn read(&mut self, id: u16) -> Option<(Ppi, Vec<u8>)> {
        let mut s = self.a.stream(id).ok()?;
        let c = s.read().ok()??;
        let mut b = vec![0; c.len()];
        c.read(&mut b).ok()?;
        Some((c.ppi, b))
    }
}

/// 两边来回走几轮；返回服务端吐出的通道事件与填充包数。
fn exchange(c: &mut Client, m: &mut Media, now: Instant, evs: &mut Vec<Ev>) -> usize {
    let mut padding = 0;
    for _ in 0..8 {
        for p in c.out(now) {
            m.input(now, p);
        }
        let mut sent = Sent::default();
        m.pump(now, &mut sent, evs);
        for p in &sent.0 {
            assert_eq!(p.pt, Pt::from(96));
            if p.payload[0] & 0x20 != 0 {
                padding += 1;
            }
            c.input(now, &p.payload);
        }
    }
    padding
}

#[test]
fn sctp_and_dcep_over_rtp() {
    let t0 = Instant::now();
    let mut m = media(t0);
    let mut c = Client::new();
    let mut evs = Vec::new();
    exchange(&mut c, &mut m, t0, &mut evs);
    assert!(m.established(), "SCTP 握手没走完");
    // 合规通道：服务端回 ACK、交出 Open
    let mut s = c.a.open_stream(0, Ppi::Dcep).unwrap();
    s.write_with_ppi(&open_msg(0, CHANNEL_LABEL, CHANNEL_PROTOCOL), Ppi::Dcep)
        .unwrap();
    exchange(&mut c, &mut m, t0, &mut evs);
    assert!(matches!(evs.as_slice(), [Ev::Open(0)]));
    assert_eq!(c.read(0), Some((Ppi::Dcep, vec![DCEP_ACK])));
    evs.clear();
    // 两个方向的二进制数据
    let mut s = c.a.stream(0).unwrap();
    s.write_with_ppi(b"hello", Ppi::Binary).unwrap();
    exchange(&mut c, &mut m, t0, &mut evs);
    assert!(matches!(evs.as_slice(), [Ev::Data(0, d)] if d == b"hello"));
    evs.clear();
    assert_eq!(m.write(0, b"world"), Ok(true));
    assert_eq!(m.write(2, b"x"), Err(()), "没开的流不能写");
    exchange(&mut c, &mut m, t0, &mut evs);
    assert_eq!(c.read(0), Some((Ppi::Binary, b"world".to_vec())));
    // 标签不对的通道（如客户端的 control）：不交出、不回 ACK
    let mut s = c.a.open_stream(2, Ppi::Dcep).unwrap();
    s.write_with_ppi(&open_msg(0, "control", CHANNEL_PROTOCOL), Ppi::Dcep)
        .unwrap();
    exchange(&mut c, &mut m, t0, &mut evs);
    assert!(evs.is_empty());
    assert_eq!(c.read(2), None);
    // 文本消息：关通道
    let mut s = c.a.stream(0).unwrap();
    s.write_with_ppi(b"txt", Ppi::String).unwrap();
    exchange(&mut c, &mut m, t0, &mut evs);
    assert!(matches!(evs.as_slice(), [Ev::Close(0)]));
    assert_eq!(m.write(0, b"x"), Err(()));
}

#[test]
fn padding_and_idle_pacing() {
    let t0 = Instant::now();
    let mut m = media(t0);
    // 填充包、过短的包不进 SCTP
    m.input(t0, Arc::from(&[DESC_PADDING, 1, 2, 3][..]));
    m.input(t0, Arc::from(&[DESC_START][..]));
    assert!(m.assoc.is_none());
    let mut evs = Vec::new();
    let mut sent = Sent::default();
    // 前 1 秒每帧一个填充包（共用帧时间戳、置 marker），之后降到每秒一个
    let mut t = t0;
    while t < t0 + Duration::from_secs(3) {
        t = m.wake_at().unwrap();
        m.pump(t, &mut sent, &mut evs);
    }
    let pads: Vec<_> = sent
        .0
        .iter()
        .filter(|p| p.payload[0] == DESC_PADDING)
        .collect();
    assert_eq!(pads.len(), sent.0.len(), "全是帧首填充包");
    assert!(pads.iter().all(|p| p.marker && p.payload.len() == 1));
    assert!(
        (30..=34).contains(&pads.len()),
        "1 秒 30 帧 + 之后每秒 1 个，实得 {}",
        pads.len()
    );
    assert!(pads.windows(2).all(|w| w[1].seq == w[0].seq + 1));
    assert!(pads.windows(2).all(|w| w[1].ts > w[0].ts));
    assert!(evs.is_empty());
}
