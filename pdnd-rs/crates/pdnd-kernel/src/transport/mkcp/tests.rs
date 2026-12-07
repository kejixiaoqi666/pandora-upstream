//! mKCP 单测：线格式、窗口、配置解析、状态机，以及 UDP 回环端到端。

use std::net::SocketAddr;
use std::sync::Arc;
use std::time::Duration;

use serde_json::json;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::UdpSocket;

use super::conn::{self, Conn, Shared, State};
use super::segment::{self, Ack, CMD_TERMINATE, Cmd, Data, Segment};
use super::window::{AckList, Congestion, PacketWriter, Receiving, Sending};
use super::{Config, Listener, Mask, parse};

const T: Duration = Duration::from_secs(10);

fn cfg(v: serde_json::Value) -> Result<Config, String> {
    parse(v.as_object().unwrap())
}

fn data(number: u32, payload: &[u8]) -> Data {
    Data {
        conv: 7,
        opt: 0,
        ts: 0,
        number,
        sending_next: 0,
        data: payload.to_vec(),
    }
}

/// 测试用客户端：同一套连接实现，跑在自己的 UDP socket 上（xray 客户端的角色）。
pub(crate) fn dial(server: SocketAddr, cfg: Arc<Config>, conv: u16) -> Conn {
    let std = std::net::UdpSocket::bind("127.0.0.1:0").unwrap();
    std.set_nonblocking(true).unwrap();
    let sock = Arc::new(UdpSocket::from_std(std).unwrap());
    let (out, c) = (sock.clone(), cfg.clone());
    let send: conn::Send = Box::new(move |pkts| {
        for p in pkts {
            let w = match &c.mask {
                Some(m) => m.seal(&p).unwrap(),
                None => p,
            };
            let _ = out.try_send_to(&w, server);
        }
    });
    let sh = Shared::new(conv, cfg.clone(), send, Box::new(|| {}));
    let weak = Arc::downgrade(&sh);
    tokio::spawn(async move {
        let mut buf = vec![0u8; 4096];
        loop {
            let Ok((n, _)) = sock.recv_from(&mut buf).await else {
                continue;
            };
            let plain = match &cfg.mask {
                Some(m) => match m.open(&buf[..n]) {
                    Some(p) => p,
                    None => continue,
                },
                None => buf[..n].to_vec(),
            };
            let Some(sh) = weak.upgrade() else { return };
            sh.input(segment::read_all(&plain));
        }
    });
    Conn(sh)
}

/// 测试用配置：tti 10ms 让回环跑得快。
pub(crate) fn test_config(extra: serde_json::Value) -> Arc<Config> {
    let mut v = json!({"tti": 10});
    v.as_object_mut()
        .unwrap()
        .extend(extra.as_object().unwrap().clone());
    Arc::new(cfg(v).unwrap())
}

#[test]
fn segments_round_trip_and_reject_garbage() {
    let segs = vec![
        Segment::Data(Data {
            conv: 9,
            opt: 1,
            ts: 0xdead_beef,
            number: 5,
            sending_next: 3,
            data: b"hello".to_vec(),
        }),
        Segment::Ack(Ack {
            conv: 9,
            opt: 0,
            receiving_window: 100,
            receiving_next: 4,
            ts: 77,
            numbers: vec![4, 6, 9],
        }),
        Segment::Cmd(Cmd {
            conv: 9,
            cmd: CMD_TERMINATE,
            opt: 0,
            sending_next: 1,
            receiving_next: 2,
            peer_rto: 300,
        }),
    ];
    let mut buf = Vec::new();
    for s in &segs {
        assert!(s.write_to(&mut buf));
    }
    assert_eq!(
        buf.len(),
        segs.iter().map(Segment::byte_size).sum::<usize>()
    );
    assert_eq!(segment::read_all(&buf), segs);
    // 截断：保留前面完整的段
    assert_eq!(segment::read_all(&buf[..buf.len() - 1]), segs[..2]);
    // 未知命令、过短一律不认
    assert!(Segment::read(&[0, 9, 7, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0]).is_none());
    assert!(Segment::read(&[0, 9, 1]).is_none());
    assert!(segment::read_all(b"GET / HTTP/1.1\r\n").is_empty());
    // 超过 128 个序号的 ACK 不编码
    let big = Segment::Ack(Ack {
        numbers: vec![0; 129],
        ..Ack::default()
    });
    assert!(!big.write_to(&mut Vec::new()));
}

#[test]
fn receiving_reorders_and_bounds() {
    let mut r = Receiving::new(4);
    let mut out = bytes::BytesMut::new();
    assert!(r.accept(data(1, b"b")));
    r.drain_into(&mut out);
    assert!(out.is_empty(), "缺 0 号不能交付");
    assert!(!r.accept(data(1, b"b")), "重复段不收");
    assert!(!r.accept(data(4, b"x")), "超窗不收");
    assert!(r.accept(data(0, b"a")));
    r.drain_into(&mut out);
    assert_eq!(&out[..], b"ab");
    assert_eq!(r.next, 2);
    assert!(r.is_stale(1) && !r.is_stale(2));
    assert_eq!(r.remaining(), 4);
}

#[test]
fn sending_retransmits_and_reports_loss() {
    let mut s = Sending::default();
    for n in 0..4 {
        s.push(data(n, b"x"));
    }
    let mut pw = PacketWriter::new(1400);
    // 首发最多 2 个，不算丢包
    assert_eq!(s.flush(&mut pw, 1000, 100, 2), Some(0));
    assert_eq!(s.flush(&mut pw, 1000, 100, 10), Some(0));
    // 没到超时不重发
    assert_eq!(s.flush(&mut pw, 1050, 100, 10), None);
    // 选择确认 1 号、累积确认到 2：剩 2、3
    assert!(s.remove(1));
    assert!(!s.remove(1));
    s.clear(2);
    assert_eq!((s.len(), s.first()), (2, 2));
    // 超时后两段都重发：2/2 丢包
    assert_eq!(s.flush(&mut pw, 1200, 100, 10), Some(100));
    pw.flush();
    let got: Vec<_> = pw.ready.iter().flat_map(|p| segment::read_all(p)).collect();
    let numbers: Vec<_> = got
        .iter()
        .map(|s| match s {
            Segment::Data(d) => (d.number, d.sending_next),
            other => panic!("{other:?}"),
        })
        .collect();
    assert_eq!(numbers, [(0, 0), (1, 0), (2, 0), (3, 0), (2, 2), (3, 2)]);
}

#[test]
fn acks_split_by_mss_and_carry_window() {
    // mss 33 → 每段最多 4 个序号
    let mut a = AckList::new(33);
    for n in 0..6 {
        a.add(n, n * 10);
    }
    let mut pw = PacketWriter::new(1400);
    a.flush(&mut pw, 100, 200, 7, 6, 55);
    pw.flush();
    let acks: Vec<_> = segment::read_all(&pw.ready[0]);
    assert_eq!(acks.len(), 2);
    let Segment::Ack(first) = &acks[0] else {
        panic!()
    };
    assert_eq!(
        (
            first.numbers.clone(),
            first.ts,
            first.receiving_window,
            first.receiving_next
        ),
        (vec![0, 1, 2, 3], 30, 55, 6)
    );
    // 没到重发时间、又没有窗口变化：什么都不发
    pw.ready.clear();
    a.flush(&mut pw, 150, 200, 7, 6, 55);
    pw.flush();
    assert!(pw.ready.is_empty());
    // 上层读走数据后 touch：单发一个空 ACK 通告新窗口
    a.clear(6);
    a.touch();
    a.flush(&mut pw, 160, 200, 7, 6, 99);
    pw.flush();
    let Segment::Ack(w) = &segment::read_all(&pw.ready[0])[0] else {
        panic!()
    };
    assert!(w.numbers.is_empty() && w.receiving_window == 99);
}

#[test]
fn congestion_clamps() {
    let mut c = Congestion::new(32, true);
    for _ in 0..20 {
        c.on_loss(50);
    }
    assert_eq!(c.size(), 16);
    for _ in 0..20 {
        c.on_loss(0);
    }
    assert_eq!(c.size(), 64);
    let mut off = Congestion::new(32, false);
    off.on_loss(90);
    assert_eq!(off.size(), 32);
}

#[test]
fn state_transitions() {
    use State::*;
    assert_eq!(Active.on_local_close(), Some(ReadyToClose));
    assert_eq!(PeerClosed.on_local_close(), Some(Terminating));
    assert_eq!(PeerTerminating.on_local_close(), Some(Terminated));
    assert_eq!(Terminating.on_local_close(), None);
    assert_eq!(Active.on_peer_close(), Some(PeerClosed));
    assert_eq!(ReadyToClose.on_peer_close(), Some(Terminating));
    assert_eq!(PeerClosed.on_peer_close(), None);
    assert_eq!(Active.on_peer_terminate(), Some(PeerTerminating));
    assert_eq!(PeerClosed.on_peer_terminate(), Some(PeerTerminating));
    assert_eq!(ReadyToClose.on_peer_terminate(), Some(Terminating));
    assert_eq!(Terminating.on_peer_terminate(), Some(Terminated));
    assert_eq!(Terminated.on_peer_terminate(), None);
}

#[test]
fn parse_defaults_nested_and_errors() {
    let d = cfg(json!({})).unwrap();
    assert_eq!(
        (
            d.mtu,
            d.tti,
            d.snd_wnd,
            d.in_flight,
            d.rcv_wnd,
            d.socket_buffer,
            d.congestion
        ),
        (1350, 50, 1024, 194, 776, 2 << 20, false)
    );
    assert!(d.mask.is_none());
    // xray 写法：嵌套 + 驼峰；嵌套优先
    let n = cfg(json!({"mtu": 1400, "kcp_settings": {
        "mtu": 1200, "tti": 20, "uplinkCapacity": 10, "downlinkCapacity": 1,
        "congestion": true, "writeBufferSize": 1, "readBufferSize": 4,
        "header": {"type": "none"}
    }}))
    .unwrap();
    assert_eq!(
        (
            n.mtu,
            n.tti,
            n.snd_wnd,
            n.in_flight,
            n.rcv_wnd,
            n.socket_buffer,
            n.congestion
        ),
        (1200, 20, 873, 174, 17, 4 << 20, true)
    );
    let e = |v| cfg(v).err().unwrap();
    assert!(e(json!({"mtu": 500})).contains("mtu"));
    assert!(e(json!({"tti": 5})).contains("tti"));
    assert!(e(json!({"uplink_capacity": 0})).contains("uplink_capacity"));
    assert!(e(json!({"mtu": "abc"})).contains("整数"));
    assert!(e(json!({"congestion": "yes"})).contains("布尔"));
    assert!(e(json!({"write_buffer_size": 0})).contains("writeBufferSize"));
    assert!(e(json!({"seed": "x"})).contains("seed"));
    assert!(e(json!({"header": {"type": "wechat-video"}})).contains("wechat-video"));
    assert!(e(json!({"mask": "aes128gcm"})).contains("密码"));
    assert!(e(json!({"mask": "xor", "mask_password": "p"})).contains("未知"));
    assert!(e(json!({"mask": "aes128gcm", "mask_password": "p", "mtu": 1450})).contains("1432"));
    let two = json!({"finalmask": {"udp": [{"type": "mkcp-aes128gcm"}, {"type": "none"}]}});
    assert!(e(two).contains("一层"));
    // 扁平掩码与 finalmask 等价（同密码同密钥）
    let flat = cfg(json!({"mask": "mkcp-aes128gcm", "mask_password": "pw"})).unwrap();
    let fm = cfg(
        json!({"finalmask": {"udp": [{"type": "mkcp-aes128gcm", "settings": {"password": "pw"}}]}}),
    )
    .unwrap();
    assert!(flat.mask.is_some() && flat.mask == fm.mask);
    assert!(
        cfg(json!({"mask": "mkcp-original"}))
            .unwrap()
            .mask
            .is_none()
    );
}

#[test]
fn mask_seals_and_rejects_wrong_key() {
    let (a, b) = (Mask::new("k1"), Mask::new("k2"));
    let sealed = a.seal(b"payload").unwrap();
    assert_eq!(sealed.len(), 7 + Mask::OVERHEAD);
    assert_eq!(a.open(&sealed).unwrap(), b"payload");
    assert!(b.open(&sealed).is_none());
    assert!(a.open(&sealed[..20]).is_none());
    assert!(a.seal(&[0; 4096]).is_none());
}

async fn listen(cfg: &Arc<Config>) -> (Listener, SocketAddr) {
    let sock = UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let a = sock.local_addr().unwrap();
    (Listener::new(sock, cfg.clone()), a)
}

async fn wait_until(mut f: impl FnMut() -> bool) {
    tokio::time::timeout(T, async {
        while !f() {
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
    })
    .await
    .expect("等待超时");
}

/// 端到端：服务端回显，客户端写 1 MiB 读回比对；收尾后会话表清空。
async fn echo_round_trip(extra: serde_json::Value) {
    let cfg = test_config(extra);
    let (mut l, a) = listen(&cfg).await;
    let client = dial(a, cfg.clone(), 0x1234);
    let payload: Vec<u8> = (0..1 << 20).map(|i| (i * 31 % 251) as u8).collect();
    let (mut r, mut w) = tokio::io::split(client);
    let want = payload.clone();
    let writer = tokio::spawn(async move {
        w.write_all(&want).await.unwrap();
        w
    });
    let (server, peer) = tokio::time::timeout(T, l.accept()).await.unwrap().unwrap();
    assert_eq!(peer.ip(), a.ip());
    let echo = tokio::spawn(async move {
        let (mut sr, mut sw) = tokio::io::split(server);
        tokio::io::copy(&mut sr, &mut sw).await.unwrap();
    });
    let mut got = vec![0u8; payload.len()];
    tokio::time::timeout(T, r.read_exact(&mut got))
        .await
        .unwrap()
        .unwrap();
    assert!(got == payload, "回显内容不一致");
    assert_eq!(l.session_count(), 1);
    // 客户端关闭：服务端读到 EOF，回显结束丢弃连接，会话从表里删掉
    let w = writer.await.unwrap();
    drop(tokio::io::ReadHalf::unsplit(r, w));
    tokio::time::timeout(T, echo).await.unwrap().unwrap();
    wait_until(|| l.session_count() == 0).await;
}

#[tokio::test(flavor = "multi_thread")]
async fn loopback_plain() {
    echo_round_trip(json!({})).await;
}

#[tokio::test(flavor = "multi_thread")]
async fn loopback_masked() {
    echo_round_trip(json!({"mask": "mkcp-aes128gcm", "mask_password": "pw", "mtu": 1400})).await;
}

#[tokio::test(flavor = "multi_thread")]
async fn wrong_mask_and_garbage_create_no_session() {
    let cfg = test_config(json!({"mask": "mkcp-aes128gcm", "mask_password": "right"}));
    let (mut l, a) = listen(&cfg).await;
    let wrong = test_config(json!({"mask": "mkcp-aes128gcm", "mask_password": "wrong"}));
    let mut c = dial(a, wrong, 1);
    c.write_all(b"hi").await.unwrap();
    // 单独一个会话不存在时的 Terminate 不建会话
    let plain = UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let mut b = Vec::new();
    Segment::Cmd(Cmd {
        conv: 2,
        cmd: CMD_TERMINATE,
        opt: 0,
        sending_next: 0,
        receiving_next: 0,
        peer_rto: 0,
    })
    .write_to(&mut b);
    plain
        .send_to(&Mask::new("right").seal(&b).unwrap(), a)
        .await
        .unwrap();
    plain.send_to(b"garbage", a).await.unwrap();
    tokio::time::sleep(Duration::from_millis(300)).await;
    assert_eq!(l.session_count(), 0);
    assert!(
        tokio::time::timeout(Duration::from_millis(50), l.accept())
            .await
            .is_err()
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn listener_drop_closes_sessions() {
    let cfg = test_config(json!({}));
    let (mut l, a) = listen(&cfg).await;
    let mut c = dial(a, cfg.clone(), 3);
    c.write_all(b"x").await.unwrap();
    let (mut s, _) = tokio::time::timeout(T, l.accept()).await.unwrap().unwrap();
    let mut one = [0u8; 1];
    s.read_exact(&mut one).await.unwrap();
    assert_eq!(s.state(), State::Active);
    // 监听器丢弃：会话全部本地关闭，写入随即失败
    drop(l);
    wait_until(|| s.state() != State::Active).await;
    assert!(s.write_all(b"y").await.is_err());
}
