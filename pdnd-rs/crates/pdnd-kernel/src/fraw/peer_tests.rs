//! 回环自测：测试里用 str0m 当客户端（照 Go 客户端：先开 `control` 通道、再开 `stream` 通道）。
//! 与 Go 客户端的真互通在第 4 段做。

use super::*;
use str0m::change::SdpAnswer;
use str0m::channel::{ChannelConfig, Reliability};
use tokio::io::{AsyncReadExt, AsyncWriteExt};

pub(crate) fn loopback() -> Allow {
    Arc::new(|ip: IpAddr| ip.is_loopback())
}

/// 服务端：每条流回显，读到 EOF 后关写。
pub(crate) fn echo() -> OnStream {
    Arc::new(|mut s: Stream| {
        tokio::spawn(async move {
            let mut buf = vec![0u8; 8192];
            loop {
                match s.read(&mut buf).await {
                    Ok(0) | Err(_) => break,
                    Ok(n) => {
                        if s.write_all(&buf[..n]).await.is_err() {
                            break;
                        }
                    }
                }
            }
            let _ = s.shutdown().await;
        });
    })
}

/// 极简 str0m 客户端（测试用驱动）。
pub(crate) struct Client {
    pub(crate) rtc: Rtc,
    pub(crate) sock: UdpSocket,
    pub(crate) local: SocketAddr,
    buf: Vec<u8>,
}

impl Client {
    pub(crate) async fn new() -> Self {
        let sock = UdpSocket::bind("127.0.0.1:0").await.unwrap();
        let local = sock.local_addr().unwrap();
        let mut rtc = Rtc::builder()
            .set_sctp_max_message_size(MAX_MESSAGE as u32)
            .clear_codecs()
            .build(Instant::now());
        rtc.add_local_candidate(Candidate::host(local, "udp").unwrap());
        Self {
            rtc,
            sock,
            local,
            buf: vec![0; RECV_BUF],
        }
    }

    pub(crate) fn config(label: &str, protocol: &str) -> ChannelConfig {
        ChannelConfig {
            label: label.into(),
            protocol: protocol.into(),
            ordered: true,
            reliability: Reliability::Reliable,
            ..Default::default()
        }
    }

    /// 推进直到 `stop` 返回 Some，或超时。
    pub(crate) async fn pump<T>(
        &mut self,
        mut stop: impl FnMut(&mut Rtc, Event) -> Option<T>,
    ) -> Option<T> {
        let deadline = Instant::now() + Duration::from_secs(10);
        loop {
            let timeout = loop {
                match self.rtc.poll_output().unwrap() {
                    Output::Timeout(t) => break t,
                    Output::Transmit(t) => {
                        let _ = self.sock.send_to(&t.contents, t.destination).await;
                    }
                    Output::Event(e) => {
                        if let Some(v) = stop(&mut self.rtc, e) {
                            return Some(v);
                        }
                    }
                }
            };
            if Instant::now() > deadline {
                return None;
            }
            let wait = timeout.min(Instant::now() + Duration::from_millis(50));
            tokio::select! {
                r = self.sock.recv_from(&mut self.buf) => {
                    // Windows 上对端端口关掉后会报 ConnectionReset，跳过
                    let Ok((n, src)) = r else { continue };
                    let r = Receive::new(Protocol::Udp, src, self.local, &self.buf[..n]).unwrap();
                    self.rtc.handle_input(Input::Receive(Instant::now(), r)).unwrap();
                }
                () = tokio::time::sleep_until(tokio::time::Instant::from_std(wait)) => {
                    self.rtc.handle_input(Input::Timeout(Instant::now())).unwrap();
                }
            }
        }
    }
}

/// 建一对：返回客户端、服务端句柄、客户端的 stream 通道。
async fn connect(idle: Duration) -> (Client, Handle, ChannelId) {
    let mut c = Client::new().await;
    let mut api = c.rtc.sdp_api();
    let control = api.add_channel_with_config(Client::config("control", CHANNEL_PROTOCOL));
    let (offer, pending) = api.apply().unwrap();
    let opts = Opts {
        local_ip: "127.0.0.1".parse().unwrap(),
        idle,
        allow_remote: loopback(),
        media: false,
    };
    let (answer, h) = answer(&offer.to_sdp_string(), opts, echo()).await.unwrap();
    assert!(sdp::matches_mode(&answer, false));
    let answer = SdpAnswer::from_sdp_string(&answer).unwrap();
    c.rtc.sdp_api().accept_answer(pending, answer).unwrap();
    // 等 control 打开（服务端随即会关掉它）
    c.pump(|_, e| matches!(e, Event::ChannelOpen(id, _) if id == control).then_some(()))
        .await
        .unwrap();
    let stream = c
        .rtc
        .direct_api()
        .create_data_channel(Client::config(CHANNEL_LABEL, CHANNEL_PROTOCOL));
    c.pump(|_, e| matches!(e, Event::ChannelOpen(id, _) if id == stream).then_some(()))
        .await
        .unwrap();
    (c, h, stream)
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn echo_over_data_channel() {
    let (mut c, h, id) = connect(Duration::ZERO).await;
    assert_eq!(h.channels(), 1, "control 通道应被拒，只剩 stream");
    // 发 100 KiB（多块）并等回显
    let payload: Vec<u8> = (0..100 * 1024).map(|i| (i % 251) as u8).collect();
    let mut sent = 0;
    let mut got = Vec::new();
    while got.len() < payload.len() {
        while sent < payload.len() {
            let n = (payload.len() - sent).min(MAX_MESSAGE);
            if !c
                .rtc
                .channel(id)
                .unwrap()
                .write(true, &payload[sent..sent + n])
                .unwrap()
            {
                break;
            }
            sent += n;
        }
        let r = c
            .pump(|_, e| match e {
                Event::ChannelData(d) if d.id == id => Some(d.data),
                _ => None,
            })
            .await
            .expect("等回显超时");
        got.extend_from_slice(&r);
    }
    assert_eq!(got, payload);
    // 客户端关通道 → 服务端流读到 EOF、槽位腾出
    c.rtc.direct_api().close_data_channel(id);
    let deadline = Instant::now() + Duration::from_secs(5);
    while h.channels() != 0 && Instant::now() < deadline {
        let _ = tokio::time::timeout(Duration::from_millis(50), c.pump(|_, _| None::<()>)).await;
    }
    assert_eq!(h.channels(), 0);
    h.close();
    tokio::time::timeout(Duration::from_secs(5), h.done())
        .await
        .unwrap();
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn idle_peer_is_reclaimed() {
    let (mut c, h, id) = connect(Duration::from_millis(300)).await;
    c.rtc.direct_api().close_data_channel(id);
    let deadline = Instant::now() + Duration::from_secs(5);
    while !h.is_done() && Instant::now() < deadline {
        let _ = tokio::time::timeout(Duration::from_millis(100), c.pump(|_, _| None::<()>)).await;
    }
    assert!(h.is_done(), "无通道 300ms 后应回收");
}

#[tokio::test]
async fn unconnected_peer_expires_and_bad_offers_fail() {
    let opts = || Opts {
        local_ip: "127.0.0.1".parse().unwrap(),
        idle: Duration::ZERO,
        allow_remote: loopback(),
        media: false,
    };
    assert!(answer("", opts(), echo()).await.is_none());
    assert!(
        answer("v=0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\n", opts(), echo())
            .await
            .is_none()
    );
    // 合法 offer 但客户端不来：15 秒限期（这里只验句柄可主动关）
    let mut c = Client::new().await;
    let mut api = c.rtc.sdp_api();
    api.add_channel("stream".into());
    let (offer, _) = api.apply().unwrap();
    let (_, h) = answer(&offer.to_sdp_string(), opts(), echo())
        .await
        .unwrap();
    assert!(!h.is_done());
    h.close();
    tokio::time::timeout(Duration::from_secs(2), h.done())
        .await
        .unwrap();
}
