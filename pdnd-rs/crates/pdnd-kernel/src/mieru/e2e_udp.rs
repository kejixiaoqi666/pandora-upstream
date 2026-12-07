//! mieru UDP 承载的端到端测试：手写客户端按上游线格式收发，自己做累计确认，可以装作丢包。

use std::collections::{BTreeMap, HashSet};
use std::sync::Arc;
use std::time::Duration;

use chacha20poly1305::XChaCha20Poly1305;
use pdnd_node::{Kernel, User};
use serde_json::json;
use tokio::net::UdpSocket;

use super::e2e::{T, U1, bye_tcp, echo_tcp, free_port, inbound, request, user};
use super::keys::{self, KeySet, NONCE_LEN, Nonce, TAG_LEN};
use super::meta::{
    ACK_C2S, ACK_S2C, CLOSE_REQ, CLOSE_RESP, DATA_C2S, DATA_S2C, DataMeta, META_LEN, Meta,
    OPEN_REQ, OPEN_RESP, SessionMeta,
};
use crate::{NativeKernel, set_block_private_destinations};

const HEAD: usize = NONCE_LEN + META_LEN + TAG_LEN;

fn setup(tag: &str, users: &[User]) -> (NativeKernel, u16) {
    set_block_private_destinations(false);
    let mut k = NativeKernel::new();
    let port = free_port();
    k.apply_inbound_with_users(&inbound(tag, port, json!({"transport": "udp"})), users)
        .unwrap();
    k.inbound_ready(tag).unwrap();
    (k, port)
}

struct Client {
    s: UdpSocket,
    aead: XChaCha20Poly1305,
    name: Arc<str>,
    sid: u32,
    next_send: u32,
    next_recv: u32,
    /// 乱序到达、还没接上的段。
    held: BTreeMap<u32, Vec<u8>>,
    /// 按序收到的数据。
    data: Vec<u8>,
    events: Vec<SessionMeta>,
    /// 这些序号第一次到达时装作没收到。
    drop_once: HashSet<u32>,
    /// 收到的数据段总数（含重发的）。
    segments: usize,
}

impl Client {
    async fn new(port: u16, name: &str, password: &str, sid: u32) -> Self {
        let s = UdpSocket::bind("127.0.0.1:0").await.unwrap();
        s.connect(("127.0.0.1", port)).await.unwrap();
        let hashed = keys::hash_password(password.as_bytes(), name.as_bytes());
        let set = KeySet::derive(&hashed, keys::epoch_of(keys::unix_now()));
        Self {
            s,
            aead: set.keys[1].clone(),
            name: name.into(),
            sid,
            next_send: 0,
            next_recv: 0,
            held: BTreeMap::new(),
            data: Vec::new(),
            events: Vec::new(),
            drop_once: HashSet::new(),
            segments: 0,
        }
    }

    fn session_packet(&self, proto: u8, seq: u32, payload: &[u8]) -> Vec<u8> {
        let pad = [0x41u8; 9];
        let meta = SessionMeta {
            proto,
            sid: self.sid,
            seq,
            status: 0,
            payload_len: payload.len() as u16,
            suffix_len: pad.len() as u8,
        };
        let nonce = keys::new_nonce(self.name.as_bytes());
        let mut out = nonce.to_vec();
        keys::seal_with(&self.aead, &nonce, &meta.encode(keys::unix_now()), &mut out);
        if !payload.is_empty() {
            keys::seal_with(&self.aead, &nonce, payload, &mut out);
        }
        out.extend_from_slice(&pad);
        out
    }

    fn data_packet(&self, proto: u8, sid: u32, seq: u32, payload: &[u8]) -> Vec<u8> {
        let meta = DataMeta {
            proto,
            sid,
            seq,
            unack: self.next_recv,
            window: 4096,
            fragment: 0,
            prefix_len: 3,
            payload_len: payload.len() as u16,
            suffix_len: 5,
            low_entropy: None,
        };
        let nonce = keys::new_nonce(self.name.as_bytes());
        let mut out = nonce.to_vec();
        keys::seal_with(&self.aead, &nonce, &meta.encode(keys::unix_now()), &mut out);
        out.extend_from_slice(&[1, 2, 3]);
        if !payload.is_empty() {
            keys::seal_with(&self.aead, &nonce, payload, &mut out);
        }
        out.extend_from_slice(&[9; 5]);
        out
    }

    /// 开会话（请求里带 socks5 请求），等到应答。返回发出的那个包（重放用）。
    async fn open(&mut self, payload: &[u8]) -> Vec<u8> {
        let pkt = self.session_packet(OPEN_REQ, 0, payload);
        self.next_send = 1;
        self.s.send(&pkt).await.unwrap();
        let m = self.event().await;
        assert_eq!((m.proto, m.sid, m.seq), (OPEN_RESP, self.sid, 0));
        pkt
    }

    async fn send(&mut self, payload: &[u8]) {
        let pkt = self.data_packet(DATA_C2S, self.sid, self.next_send, payload);
        self.next_send += 1;
        self.s.send(&pkt).await.unwrap();
    }

    async fn ack(&self) {
        let pkt = self.data_packet(ACK_C2S, self.sid, self.next_send - 1, &[]);
        self.s.send(&pkt).await.unwrap();
    }

    /// 带序号的段到了：按序接上，然后发确认。
    async fn arrive(&mut self, seq: u32, payload: Vec<u8>) {
        if self.drop_once.remove(&seq) {
            return;
        }
        if seq >= self.next_recv {
            self.held.entry(seq).or_insert(payload);
        }
        while let Some(p) = self.held.remove(&self.next_recv) {
            self.data.extend_from_slice(&p);
            self.next_recv += 1;
        }
        self.ack().await;
    }

    /// 收一个包并处理。
    async fn pump(&mut self) {
        let mut buf = vec![0u8; 2048];
        let n = self.s.recv(&mut buf).await.unwrap();
        let pkt = &buf[..n];
        assert!((HEAD..=1400).contains(&n), "包长 {n}");
        let nonce: Nonce = pkt[..NONCE_LEN].try_into().unwrap();
        assert!(
            keys::hint_matches(self.name.as_bytes(), &nonce),
            "应带用户提示"
        );
        let mut head = pkt[NONCE_LEN..HEAD].to_vec();
        assert!(
            keys::open_with(&self.aead, &nonce, &mut head),
            "元数据解不开"
        );
        let plain: [u8; META_LEN] = head[..META_LEN].try_into().unwrap();
        match Meta::parse(&plain, keys::unix_now()).expect("元数据不合规") {
            Meta::Session(m) => {
                assert_eq!(m.payload_len, 0);
                assert_eq!(n, HEAD + usize::from(m.suffix_len));
                if m.proto == OPEN_RESP {
                    self.arrive(m.seq, Vec::new()).await;
                    if self.events.iter().any(|e| e.proto == OPEN_RESP) {
                        return;
                    }
                }
                self.events.push(m);
            }
            Meta::Data(m) => {
                let len = usize::from(m.payload_len);
                let at = HEAD + usize::from(m.prefix_len);
                let tag = if len > 0 { TAG_LEN } else { 0 };
                assert_eq!(n, at + len + tag + usize::from(m.suffix_len));
                assert!(m.unack <= self.next_send, "确认了没发过的序号");
                match m.proto {
                    ACK_S2C => assert_eq!(len, 0),
                    DATA_S2C => {
                        let mut body = pkt[at..at + len + TAG_LEN].to_vec();
                        assert!(keys::open_with(&self.aead, &nonce, &mut body), "负载解不开");
                        body.truncate(len);
                        self.segments += 1;
                        self.arrive(m.seq, body).await;
                    }
                    p => panic!("服务端发来 {p}"),
                }
            }
        }
    }

    async fn read(&mut self, n: usize) -> Vec<u8> {
        while self.data.len() < n {
            tokio::time::timeout(T, self.pump())
                .await
                .expect("等数据超时");
        }
        self.data.drain(..n).collect()
    }

    async fn event(&mut self) -> SessionMeta {
        while self.events.is_empty() {
            tokio::time::timeout(T, self.pump())
                .await
                .expect("等会话段超时");
        }
        self.events.remove(0)
    }

    /// 这段时间里对端有没有发会话段（确认段不算）。
    async fn no_event(&mut self, d: Duration) -> bool {
        let quiet = async {
            loop {
                self.pump().await;
                if !self.events.is_empty() {
                    break;
                }
            }
        };
        tokio::time::timeout(d, quiet).await.is_err()
    }

    /// 这段时间里对端有没有发任何包。
    async fn silent(&self, d: Duration) -> bool {
        let mut b = [0u8; 2048];
        tokio::time::timeout(d, self.s.recv(&mut b)).await.is_err()
    }
}

/// CONNECT 应答：`05 00 00 01 | v4 | 端口`。
async fn expect_connected(c: &mut Client) {
    let r = c.read(10).await;
    assert_eq!(r[..4], [5, 0, 0, 1], "{r:?}");
}

fn pattern(n: usize) -> Vec<u8> {
    (0..n).map(|i| (i * 31 % 251) as u8).collect()
}

#[tokio::test(flavor = "multi_thread")]
async fn connect_roundtrip_and_traffic() {
    let (mut k, port) = setup("mu1", &[user(1, U1)]);
    let echo = echo_tcp().await;
    let mut c = Client::new(port, U1, U1, 7).await;
    c.open(&request(1, echo)).await;
    expect_connected(&mut c).await;
    // 200 KB 分段发，边发边收（顺带确认）
    let body = pattern(200_000);
    for chunk in body.chunks(1200) {
        c.send(chunk).await;
        if c.next_send % 16 == 0 {
            let _ = tokio::time::timeout(Duration::from_millis(2), c.pump()).await;
        }
    }
    let got = c.read(body.len()).await;
    assert!(got == body, "回显不一致");
    let tr = k.get_traffic("mu1").unwrap();
    assert_eq!(
        (tr[0].id, tr[0].upload, tr[0].download),
        (1, 200_000, 200_000),
        "{tr:?}"
    );
    // 客户端关会话：回应答
    let pkt = c.session_packet(CLOSE_REQ, c.next_send, &[]);
    c.s.send(&pkt).await.unwrap();
    let m = c.event().await;
    assert_eq!((m.proto, m.sid), (CLOSE_RESP, 7));
    // 会话已不在：再发数据得到关会话请求，序号是我们等着的那个
    c.send(b"late").await;
    let m = c.event().await;
    assert_eq!((m.proto, m.sid, m.seq), (CLOSE_REQ, 7, c.next_recv));
}

#[tokio::test(flavor = "multi_thread")]
async fn lost_segments_are_retransmitted() {
    let (_k, port) = setup("mu2", &[user(1, U1)]);
    let echo = echo_tcp().await;
    let mut c = Client::new(port, U1, U1, 9).await;
    // 开会话应答（序号 0）、CONNECT 应答（1）和几段数据第一次都装作丢了
    c.drop_once = [0, 1, 4, 5, 9, 30].into();
    c.open(&request(1, echo)).await;
    expect_connected(&mut c).await;
    let body = pattern(60_000);
    for chunk in body.chunks(1200) {
        c.send(chunk).await;
    }
    let got = c.read(body.len()).await;
    assert!(got == body, "回显不一致");
    assert!(c.drop_once.is_empty(), "{:?}", c.drop_once);
    // 60 KB 至少 46 段，丢过的要重发
    assert!(c.segments > 46 + 4, "{}", c.segments);
}

#[tokio::test(flavor = "multi_thread")]
async fn bad_password_replay_and_unknown_session() {
    let (_k, port) = setup("mu3", &[user(1, U1)]);
    let echo = echo_tcp().await;
    // 错口令：不回任何包
    let mut bad = Client::new(port, U1, "wrong", 1).await;
    let pkt = bad.session_packet(OPEN_REQ, 0, &request(1, echo));
    bad.s.send(&pkt).await.unwrap();
    bad.next_send = 1;
    bad.send(b"x").await;
    assert!(bad.silent(Duration::from_millis(400)).await);
    // 太短的包、乱字节：不回
    bad.s.send(&[7u8; 40]).await.unwrap();
    bad.s.send(&[7u8; 300]).await.unwrap();
    assert!(bad.silent(Duration::from_millis(200)).await);
    // 没开过的会话：数据段得到关会话请求
    let mut c = Client::new(port, U1, U1, 21).await;
    c.next_send = 5;
    c.next_recv = 3;
    c.send(b"hello").await;
    let m = c.event().await;
    assert_eq!((m.proto, m.sid, m.seq), (CLOSE_REQ, 21, 3));
    // 正常开关一次，再把开会话请求原样重发：不建会话
    let mut c = Client::new(port, U1, U1, 22).await;
    let first = c.open(&request(1, echo)).await;
    expect_connected(&mut c).await;
    let pkt = c.session_packet(CLOSE_REQ, c.next_send, &[]);
    c.s.send(&pkt).await.unwrap();
    assert_eq!(c.event().await.proto, CLOSE_RESP);
    c.s.send(&first).await.unwrap();
    assert!(c.no_event(Duration::from_millis(400)).await);
    assert!(c.silent(Duration::from_millis(200)).await);
}

#[tokio::test(flavor = "multi_thread")]
async fn target_close_and_kick() {
    let (mut k, port) = setup("mu4", &[user(1, U1)]);
    let bye = bye_tcp().await;
    let echo = echo_tcp().await;
    // 目标发完就关：数据送达后服务端发关会话请求，并重发到收到应答
    let mut c = Client::new(port, U1, U1, 31).await;
    c.open(&request(1, bye)).await;
    expect_connected(&mut c).await;
    assert_eq!(c.read(3).await, b"bye");
    let m = c.event().await;
    assert_eq!((m.proto, m.sid), (CLOSE_REQ, 31));
    let again = c.event().await;
    assert_eq!((again.proto, again.seq), (CLOSE_REQ, m.seq));
    let pkt = c.session_packet(CLOSE_RESP, c.next_send, &[]);
    c.s.send(&pkt).await.unwrap();
    // 删用户：会话没了，再发数据也认不出人，不回包
    let mut c = Client::new(port, U1, U1, 32).await;
    c.open(&request(1, echo)).await;
    expect_connected(&mut c).await;
    c.send(b"ping").await;
    assert_eq!(c.read(4).await, b"ping");
    k.del_users("mu4", &[U1.into()]).unwrap();
    tokio::time::sleep(Duration::from_millis(100)).await;
    while c.s.try_recv(&mut [0u8; 2048]).is_ok() {}
    c.send(b"gone").await;
    assert!(c.silent(Duration::from_millis(400)).await);
}

#[tokio::test(flavor = "multi_thread")]
async fn tcp_and_udp_ports_do_not_conflict() {
    set_block_private_destinations(false);
    let mut k = NativeKernel::new();
    let port = free_port();
    // 同一端口：一个 tcp 承载、一个 udp 承载可以并存
    k.apply_inbound_with_users(&inbound("mu5t", port, json!({})), &[user(1, U1)])
        .unwrap();
    k.apply_inbound_with_users(
        &inbound("mu5u", port, json!({"transport": "udp"})),
        &[user(1, U1)],
    )
    .unwrap();
    k.inbound_ready("mu5u").unwrap();
    let echo = echo_tcp().await;
    let mut c = Client::new(port, U1, U1, 41).await;
    c.open(&request(1, echo)).await;
    expect_connected(&mut c).await;
    c.send(b"both").await;
    assert_eq!(c.read(4).await, b"both");
    // 第三个再要同端口的 udp：撞的是 udp 那一个
    let err = k
        .apply_inbound_with_users(
            &inbound("mu5x", port, json!({"transport": "udp"})),
            &[user(1, U1)],
        )
        .unwrap_err();
    assert_eq!(
        err.runtime_reason.as_deref(),
        Some(format!("port_in_use:{port}/udp:other").as_str())
    );
    // 同一个入站 tcp 改 udp：不能原地换，要重新绑；此时 udp 被 mu5u 占着
    let err = k
        .apply_inbound_with_users(
            &inbound("mu5t", port, json!({"transport": "udp"})),
            &[user(1, U1)],
        )
        .unwrap_err();
    assert_eq!(
        err.runtime_reason.as_deref(),
        Some(format!("port_in_use:{port}/udp:other").as_str())
    );
    assert!(err.previous_preserved);
    // 换个端口改 udp 就行，且真的在收 UDP
    let other = free_port();
    k.apply_inbound_with_users(
        &inbound("mu5t", other, json!({"transport": "udp"})),
        &[user(1, U1)],
    )
    .unwrap();
    let mut c = Client::new(other, U1, U1, 42).await;
    c.open(&request(1, echo)).await;
    expect_connected(&mut c).await;
}
