//! mieru TCP 承载的端到端测试：用手写客户端按上游线格式收发。

use std::collections::HashMap;
use std::io;
use std::net::SocketAddr;
use std::time::Duration;

use pdnd_node::{InboundConfig, Kernel, User};
use serde_json::json;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::tcp::{OwnedReadHalf, OwnedWriteHalf};
use tokio::net::{TcpListener, TcpStream, UdpSocket};

use super::keys::{self, Cipher, KeySet, NONCE_LEN, Nonce, TAG_LEN};
use super::meta::{
    CLOSE_REQ, CLOSE_RESP, DATA_C2S, DATA_C2S_LE, DATA_S2C, DataMeta, LowEntropy, META_LEN, Meta,
    OPEN_REQ, OPEN_RESP, SessionMeta,
};
use crate::connerr::tests::{Cap, kernel, wait_lines};
use crate::connerr::{Category, Stage};
use crate::target::Target;
use crate::{NativeKernel, set_block_private_destinations};

pub(super) const T: Duration = Duration::from_secs(5);
pub(super) const U1: &str = "5f8c6a2e-3b1d-4c7a-9e2f-0a1b2c3d4e5f";
const U2: &str = "0e6e2c86-9f6b-4c43-8d1a-6c5bd1b8e6aa";

pub(super) fn free_port() -> u16 {
    crate::free_test_port()
}

pub(super) fn inbound(tag: &str, port: u16, raw: serde_json::Value) -> InboundConfig {
    InboundConfig {
        tag: tag.into(),
        listen: "127.0.0.1".into(),
        protocol: "mieru".into(),
        port,
        raw: raw.as_object().unwrap().clone(),
    }
}

pub(super) fn user(id: i64, uuid: &str) -> User {
    User {
        id,
        uuid: uuid.into(),
        ..User::default()
    }
}

fn setup(tag: &str, users: &[User]) -> (NativeKernel, u16) {
    set_block_private_destinations(false);
    let mut k = NativeKernel::new();
    let port = free_port();
    k.apply_inbound_with_users(&inbound(tag, port, json!({})), users)
        .unwrap();
    k.inbound_ready(tag).unwrap();
    (k, port)
}

pub(super) async fn echo_tcp() -> SocketAddr {
    let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let a = l.local_addr().unwrap();
    tokio::spawn(async move {
        while let Ok((mut s, _)) = l.accept().await {
            tokio::spawn(async move {
                let (mut r, mut w) = s.split();
                let _ = tokio::io::copy(&mut r, &mut w).await;
            });
        }
    });
    a
}

/// 连上就发 "bye" 然后关。
pub(super) async fn bye_tcp() -> SocketAddr {
    let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let a = l.local_addr().unwrap();
    tokio::spawn(async move {
        while let Ok((mut s, _)) = l.accept().await {
            let _ = s.write_all(b"bye").await;
        }
    });
    a
}

async fn echo_udp() -> SocketAddr {
    let s = UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let a = s.local_addr().unwrap();
    tokio::spawn(async move {
        let mut buf = vec![0u8; 65536];
        while let Ok((n, from)) = s.recv_from(&mut buf).await {
            let _ = s.send_to(&buf[..n], from).await;
        }
    });
    a
}

/// socks5 请求：`05 | CMD | 00 | 地址`。
pub(super) fn request(cmd: u8, a: SocketAddr) -> Vec<u8> {
    let mut v = vec![5, cmd, 0];
    Target::write_addr(a, &mut v);
    v
}

struct Client {
    r: OwnedReadHalf,
    w: OwnedWriteHalf,
    aead: chacha20poly1305::XChaCha20Poly1305,
    name: std::sync::Arc<str>,
    tx: Cipher,
    rx: Option<Cipher>,
    /// 每个会话收到的数据。
    bufs: HashMap<u32, Vec<u8>>,
    /// 收到的会话段。
    events: Vec<SessionMeta>,
    /// 每个会话下一个应收到的序号。
    seqs: HashMap<u32, u32>,
    /// 发出的全部字节（重放用）。
    sent: Vec<u8>,
}

impl Client {
    async fn connect(port: u16, name: &str, password: &str) -> Self {
        let c = TcpStream::connect(("127.0.0.1", port)).await.unwrap();
        let (r, w) = c.into_split();
        let hashed = keys::hash_password(password.as_bytes(), name.as_bytes());
        let set = KeySet::derive(&hashed, keys::epoch_of(keys::unix_now()));
        let aead = set.keys[1].clone();
        let name: std::sync::Arc<str> = name.into();
        Self {
            r,
            w,
            tx: Cipher::opened(aead.clone(), [0; NONCE_LEN], name.clone()).sender(),
            aead,
            name,
            rx: None,
            bufs: HashMap::new(),
            events: Vec::new(),
            seqs: HashMap::new(),
            sent: Vec::new(),
        }
    }

    async fn write(&mut self, out: &[u8]) {
        self.sent.extend_from_slice(out);
        self.w.write_all(out).await.unwrap();
    }

    async fn session(&mut self, proto: u8, sid: u32, seq: u32, payload: &[u8]) {
        let pad = [0x41u8; 9];
        let meta = SessionMeta {
            proto,
            sid,
            seq,
            status: 0,
            payload_len: payload.len() as u16,
            suffix_len: pad.len() as u8,
        };
        let mut out = Vec::new();
        self.tx.seal(&meta.encode(keys::unix_now()), &mut out);
        if !payload.is_empty() {
            self.tx.seal(payload, &mut out);
        }
        out.extend_from_slice(&pad);
        self.write(&out).await;
    }

    async fn open(&mut self, sid: u32, payload: &[u8]) {
        self.session(OPEN_REQ, sid, 0, payload).await;
        let m = self.event().await;
        assert_eq!((m.proto, m.sid, m.seq), (OPEN_RESP, sid, 0));
    }

    fn data_meta(sid: u32, seq: u32, len: usize) -> DataMeta {
        DataMeta {
            proto: DATA_C2S,
            sid,
            seq,
            unack: 77,
            window: 4096,
            fragment: 0,
            prefix_len: 3,
            payload_len: len as u16,
            suffix_len: 5,
            low_entropy: None,
        }
    }

    async fn data(&mut self, sid: u32, seq: u32, payload: &[u8]) {
        let mut out = Vec::new();
        self.tx.seal(
            &Self::data_meta(sid, seq, payload.len()).encode(keys::unix_now()),
            &mut out,
        );
        out.extend_from_slice(&[1, 2, 3]);
        self.tx.seal(payload, &mut out);
        out.extend_from_slice(&[9; 5]);
        self.write(&out).await;
    }

    /// 低熵数据段：密文按掩码摊开，标签原样跟在后面。
    async fn data_low_entropy(&mut self, sid: u32, seq: u32, payload: &[u8]) {
        let (mode, mask, rotation) = (2u8, 0x0f0f_0fffu32, 3u8);
        let le = LowEntropy::new(mode, mask, payload.len() as u16, rotation);
        let mut sealed = Vec::new();
        let mut out = Vec::new();
        // 元数据要先于负载加密（nonce 顺序），长度可以先算出来
        let encoded_len = payload.len().div_ceil(5) * 8;
        let mut meta = Self::data_meta(sid, seq, encoded_len).encode(keys::unix_now());
        meta[0] = DATA_C2S_LE;
        meta[1] = mode;
        meta[25..29].copy_from_slice(&mask.to_be_bytes());
        meta[29..31].copy_from_slice(&(payload.len() as u16).to_be_bytes());
        meta[31] = rotation;
        self.tx.seal(&meta, &mut out);
        out.extend_from_slice(&[1, 2, 3]);
        self.tx.seal(payload, &mut sealed);
        let (body, tag) = sealed.split_at(payload.len());
        let encoded = le.encode(body, true);
        assert_eq!(encoded.len(), encoded_len);
        out.extend_from_slice(&encoded);
        out.extend_from_slice(tag);
        out.extend_from_slice(&[9; 5]);
        self.write(&out).await;
    }

    async fn sealed(&mut self, len: usize) -> io::Result<Vec<u8>> {
        let mut buf = vec![0u8; len + TAG_LEN];
        self.r.read_exact(&mut buf).await?;
        assert!(self.rx.as_mut().unwrap().open(&mut buf), "解不开");
        buf.truncate(len);
        Ok(buf)
    }

    async fn skip(&mut self, n: u8) -> io::Result<()> {
        let mut pad = [0u8; 255];
        self.r.read_exact(&mut pad[..usize::from(n)]).await?;
        Ok(())
    }

    /// 读一个段。
    async fn pump(&mut self) -> io::Result<()> {
        let plain = if self.rx.is_none() {
            let mut head = [0u8; NONCE_LEN + META_LEN + TAG_LEN];
            self.r.read_exact(&mut head).await?;
            let nonce: Nonce = head[..NONCE_LEN].try_into().unwrap();
            assert!(
                keys::hint_matches(self.name.as_bytes(), &nonce),
                "应带用户提示"
            );
            let mut buf = head[NONCE_LEN..].to_vec();
            assert!(keys::open_with(&self.aead, &nonce, &mut buf), "首段解不开");
            self.rx = Some(Cipher::opened(self.aead.clone(), nonce, self.name.clone()));
            buf[..META_LEN].to_vec()
        } else {
            self.sealed(META_LEN).await?
        };
        let plain: [u8; META_LEN] = plain[..].try_into().unwrap();
        match Meta::parse(&plain, keys::unix_now()).expect("元数据不合规") {
            Meta::Session(m) => {
                assert_eq!(m.payload_len, 0);
                self.skip(m.suffix_len).await?;
                if m.proto == OPEN_RESP {
                    self.seqs.insert(m.sid, 1);
                } else if let Some(want) = self.seqs.get_mut(&m.sid) {
                    assert_eq!(m.seq, *want, "会话段序号");
                    *want += 1;
                }
                self.events.push(m);
            }
            Meta::Data(m) => {
                assert_eq!(
                    (m.proto, m.unack, m.window, m.fragment),
                    (DATA_S2C, 0, 4096, 0)
                );
                self.skip(m.prefix_len).await?;
                let payload = self.sealed(usize::from(m.payload_len)).await?;
                self.skip(m.suffix_len).await?;
                let want = self.seqs.get_mut(&m.sid).expect("数据段的会话没开过");
                assert_eq!(m.seq, *want, "数据段序号");
                *want += 1;
                self.bufs
                    .entry(m.sid)
                    .or_default()
                    .extend_from_slice(&payload);
            }
        }
        Ok(())
    }

    async fn read(&mut self, sid: u32, n: usize) -> Vec<u8> {
        while self.bufs.get(&sid).map_or(0, Vec::len) < n {
            tokio::time::timeout(T, self.pump())
                .await
                .expect("等数据超时")
                .unwrap();
        }
        self.bufs.get_mut(&sid).unwrap().drain(..n).collect()
    }

    async fn event(&mut self) -> SessionMeta {
        while self.events.is_empty() {
            tokio::time::timeout(T, self.pump())
                .await
                .expect("等会话段超时")
                .unwrap();
        }
        self.events.remove(0)
    }

    /// 对端有没有在这段时间里发任何字节。
    async fn silent(&mut self, d: Duration) -> bool {
        let mut b = [0u8; 1];
        !matches!(
            tokio::time::timeout(d, self.r.read(&mut b)).await,
            Ok(Ok(n)) if n > 0
        )
    }

    /// 对端关了连接。
    async fn closed(&mut self) -> bool {
        let mut b = [0u8; 1];
        matches!(
            tokio::time::timeout(T, self.r.read(&mut b)).await,
            Ok(Ok(0) | Err(_))
        )
    }
}

/// CONNECT 应答：`05 00 00 01 | v4 | 端口`。
async fn expect_connected(c: &mut Client, sid: u32) {
    let r = c.read(sid, 10).await;
    assert_eq!(r[..4], [5, 0, 0, 1], "{r:?}");
}

#[tokio::test(flavor = "multi_thread")]
async fn connect_roundtrip_and_traffic() {
    let (mut k, port) = setup("m1", &[user(1, U1), user(2, U2)]);
    let echo = echo_tcp().await;
    let mut c = Client::connect(port, U2, U2).await;
    // 请求放在开会话段的负载里
    c.open(7, &request(1, echo)).await;
    expect_connected(&mut c, 7).await;
    c.data(7, 1, b"hello").await;
    assert_eq!(c.read(7, 5).await, b"hello");
    let big: Vec<u8> = (0..200_000u32).map(|i| (i * 7) as u8).collect();
    let mut seq = 2;
    for part in big.chunks(32768) {
        c.data(7, seq, part).await;
        seq += 1;
    }
    assert_eq!(c.read(7, big.len()).await, big);
    // 客户端关会话：回关会话应答
    c.session(CLOSE_REQ, 7, seq, &[]).await;
    let m = c.event().await;
    assert_eq!((m.proto, m.sid), (CLOSE_RESP, 7));
    tokio::time::sleep(Duration::from_millis(100)).await;
    let tr = k.get_traffic("m1").unwrap();
    assert_eq!(tr.len(), 1, "{tr:?}");
    assert_eq!(
        (tr[0].id, tr[0].upload, tr[0].download),
        (2, 200_005, 200_005)
    );
    // 同一条连接上接着开新会话
    c.open(8, &[]).await;
    c.data(8, 1, &request(1, echo)).await;
    expect_connected(&mut c, 8).await;
    c.data(8, 2, b"again").await;
    assert_eq!(c.read(8, 5).await, b"again");
}

#[tokio::test(flavor = "multi_thread")]
async fn sessions_interleaved_and_low_entropy() {
    let (_k, port) = setup("m2", &[user(1, U1)]);
    let echo = echo_tcp().await;
    let mut c = Client::connect(port, U1, U1).await;
    c.open(1, &request(1, echo)).await;
    c.open(2, &[]).await;
    // 请求拆成两段发
    let req = request(1, echo);
    c.data(2, 1, &req[..2]).await;
    c.data(2, 2, &req[2..]).await;
    expect_connected(&mut c, 1).await;
    expect_connected(&mut c, 2).await;
    c.data(1, 1, b"one").await;
    c.data_low_entropy(2, 3, b"low entropy payload!").await;
    c.data(1, 2, b"-more").await;
    assert_eq!(c.read(2, 20).await, b"low entropy payload!");
    assert_eq!(c.read(1, 8).await, b"one-more");
}

#[tokio::test(flavor = "multi_thread")]
async fn bad_password_and_replay_get_nothing() {
    let (_k, port) = setup("m3", &[user(1, U1)]);
    let echo = echo_tcp().await;
    let mut bad = Client::connect(port, U1, U2).await;
    bad.session(OPEN_REQ, 1, 0, &request(1, echo)).await;
    assert!(bad.silent(Duration::from_millis(400)).await);
    // 合法连接的首段原样重发：不应答
    let mut good = Client::connect(port, U1, U1).await;
    good.open(1, &request(1, echo)).await;
    expect_connected(&mut good, 1).await;
    let mut replay = TcpStream::connect(("127.0.0.1", port)).await.unwrap();
    replay.write_all(&good.sent).await.unwrap();
    let mut b = [0u8; 1];
    assert!(
        tokio::time::timeout(Duration::from_millis(400), replay.read(&mut b))
            .await
            .is_err()
    );
    // 首段不是开会话：不应答
    let mut odd = Client::connect(port, U1, U1).await;
    odd.data(1, 0, b"x").await;
    assert!(odd.silent(Duration::from_millis(400)).await);
}

#[tokio::test(flavor = "multi_thread")]
async fn target_close_and_unknown_session() {
    let (_k, port) = setup("m4", &[user(1, U1)]);
    let bye = bye_tcp().await;
    let mut c = Client::connect(port, U1, U1).await;
    c.open(3, &request(1, bye)).await;
    expect_connected(&mut c, 3).await;
    assert_eq!(c.read(3, 3).await, b"bye");
    // 目标关了：服务端发关会话请求
    let m = c.event().await;
    assert_eq!((m.proto, m.sid), (CLOSE_REQ, 3));
    c.session(CLOSE_RESP, 3, 1, &[]).await;
    // 给没开过的会话发数据：让我们关掉它，序号用我们报的待确认序号
    c.data(99, 5, b"zz").await;
    let m = c.event().await;
    assert_eq!((m.proto, m.sid, m.seq), (CLOSE_REQ, 99, 77));
    // 目标连不上：会话被关
    let dead = SocketAddr::from(([127, 0, 0, 1], free_port()));
    c.open(4, &request(1, dead)).await;
    let m = c.event().await;
    assert_eq!((m.proto, m.sid), (CLOSE_REQ, 4));
}

#[tokio::test(flavor = "multi_thread")]
async fn udp_over_stream() {
    let (mut k, port) = setup("m5", &[user(1, U1)]);
    let echo = echo_udp().await;
    let mut c = Client::connect(port, U1, U1).await;
    c.open(1, &request(3, SocketAddr::from(([0, 0, 0, 0], 0))))
        .await;
    assert_eq!(c.read(1, 10).await, [5, 0, 0, 1, 0, 0, 0, 0, 0, 0]);
    let packet = |payload: &[u8]| {
        let mut body = vec![0, 0, 0];
        Target::write_addr(echo, &mut body);
        body.extend_from_slice(payload);
        let mut v = vec![0];
        v.extend_from_slice(&(body.len() as u16).to_be_bytes());
        v.extend_from_slice(&body);
        v.push(0xff);
        v
    };
    let mut seq = 1;
    for payload in [&b"ping"[..], &[7u8; 1200]] {
        c.data(1, seq, &packet(payload)).await;
        seq += 1;
        let want = packet(payload);
        assert_eq!(c.read(1, want.len()).await, want);
    }
    tokio::time::sleep(Duration::from_millis(100)).await;
    let tr = k.get_traffic("m5").unwrap();
    assert_eq!((tr[0].upload, tr[0].download), (1204, 1204));
    // 封包后缀不对：会话结束
    let mut broken = packet(b"x");
    *broken.last_mut().unwrap() = 0;
    c.data(1, seq, &broken).await;
    let m = c.event().await;
    assert_eq!((m.proto, m.sid), (CLOSE_REQ, 1));
}

#[tokio::test(flavor = "multi_thread")]
async fn kick_and_spec() {
    let (mut k, port) = setup("m6", &[user(1, U1), user(2, U2)]);
    let echo = echo_tcp().await;
    let mut c = Client::connect(port, U1, U1).await;
    c.open(1, &request(1, echo)).await;
    expect_connected(&mut c, 1).await;
    let mut other = Client::connect(port, U2, U2).await;
    other.open(1, &request(1, echo)).await;
    expect_connected(&mut other, 1).await;
    k.del_users("m6", &[U1.into()]).unwrap();
    assert!(c.closed().await);
    other.data(1, 1, b"still").await;
    assert_eq!(other.read(1, 5).await, b"still");
    // 删掉的用户连不上
    let mut gone = Client::connect(port, U1, U1).await;
    gone.session(OPEN_REQ, 1, 0, &[]).await;
    assert!(gone.silent(Duration::from_millis(400)).await);
    // 配置校验
    let e = k
        .apply_inbound_with_users(
            &inbound("m7", free_port(), json!({"transport":"quic"})),
            &[],
        )
        .unwrap_err();
    assert_eq!(e.message, "native mieru transport must be tcp or udp");
}

/// 同 Go core/mieru 的 reportConnError：命令不支持、请求读不出各报一条 protocol；对端打码。
#[tokio::test(flavor = "multi_thread")]
async fn reports_bad_requests() {
    let cap = Cap::default();
    let (_k, a) = kernel(&cap, "mieru", json!({}), U1);
    let mut c = Client::connect(a.port(), U1, U1).await;
    c.session(OPEN_REQ, 1, 0, &request(2, a)).await;
    let l = wait_lines(&cap, 1).await.remove(0);
    assert_eq!(
        (l.stage, l.category, l.reason.as_str(), l.remote.as_str()),
        (
            Stage::Session,
            Category::Protocol,
            "mieru socks5 command 2 unsupported",
            "127.0.0.0/24"
        ),
        "{l:?}"
    );
    c.session(OPEN_REQ, 2, 0, &[4, 1, 0, 1, 127, 0, 0, 1, 0, 80])
        .await;
    let l = wait_lines(&cap, 2).await.remove(1);
    assert_eq!(
        (l.stage, l.category, l.reason.as_str()),
        (
            Stage::Session,
            Category::Protocol,
            "mieru socks5 request: invalid version: 4"
        ),
        "{l:?}"
    );
}
