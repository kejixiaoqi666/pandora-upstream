//! fless 非对称用例：上下行配对后的收发、换下行续传（含没确认的数据重发）、票据准入规则、
//! 票据用户与内层用户不一致、上行断开、失去下行或没配上对的回收、删用户。
//! 走测试专用的明文入口；客户端一侧在这里手写。

use std::net::SocketAddr;
use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use pdnd_node::{Kernel, User};
use serde_json::json;
use tokio::io::{AsyncReadExt, AsyncWriteExt, DuplexStream, ReadHalf, WriteHalf};
use tokio::net::TcpStream;
use tokio::sync::Mutex;
use tokio::task::JoinHandle;

use super::carrier::{self, Carrier};
use super::direction::{self as d, Claims, Reader};
use super::tests::{Client, addr};
use crate::NativeKernel;
use crate::connerr::tests::{Cap, kernel, wait_lines};
use crate::connerr::{Category, Stage};
use crate::streamframe::{self, Decoder};
use crate::tests_transport::{T, U1, echo, start_proto};
use crate::vless::anytls_client as c;

const SCOPE: [u8; 16] = [
    0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff,
];
const U2: &str = "0b6d1f3a-7c2e-4d59-8a41-9f0e1d2c3b4a";

fn start() -> (NativeKernel, SocketAddr) {
    start_proto(
        "fless",
        json!({"security": "test-plain", "wire_version": 1, "carrier": "direct",
            "topology": "asymmetric", "scope": "00112233445566778899aabbccddeeff"}),
    )
}

fn now() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap()
        .as_secs() as i64
}

/// 一张现在签发的票：会话号按 `session` 填满，nonce 每张不同。
pub(super) fn ticket(direction: u8, session: u8, generation: u64) -> Claims {
    static NEXT: AtomicU64 = AtomicU64::new(1);
    let mut nonce = [0u8; 16];
    nonce[..8].copy_from_slice(&NEXT.fetch_add(1, Ordering::Relaxed).to_be_bytes());
    Claims {
        direction,
        scope: SCOPE,
        user: 1,
        session: [session; 16],
        generation,
        issued: now(),
        expires: now() + 30,
        nonce,
    }
}

/// 开一条物理路径并发原始握手字节；返回连接与服务端回的状态（没回就是 None）。
pub(super) async fn hello(a: SocketAddr, wire: &[u8]) -> (Reader<TcpStream>, Option<u8>) {
    hello_via(a, Carrier::Direct, wire).await
}

async fn hello_via(a: SocketAddr, shell: Carrier, wire: &[u8]) -> (Reader<TcpStream>, Option<u8>) {
    let mut s = TcpStream::connect(a).await.unwrap();
    let pending = carrier::connect(&mut s, shell).await.unwrap();
    s.write_all(wire).await.unwrap();
    let mut rd = Reader::new(s, pending);
    let status = match tokio::time::timeout(T, rd.exact(2)).await {
        Ok(Ok(b)) => {
            assert_eq!(b[0], 1);
            Some(b[1])
        }
        _ => None,
    };
    (rd, status)
}

pub(super) async fn path(
    a: SocketAddr,
    password: &str,
    c: &Claims,
    offset: u64,
) -> (Reader<TcpStream>, u8) {
    let mut wire = d::encode(password, c);
    wire.extend_from_slice(&offset.to_be_bytes());
    let (rd, status) = hello(a, &wire).await;
    (rd, status.expect("方向握手没有响应"))
}

type Out = Arc<Mutex<WriteHalf<DuplexStream>>>;

/// 上行：把逻辑流里要发的字节封成数据帧。每帧故意发两遍，服务端要按位置去重。
fn bridge_up(rd: Reader<TcpStream>, mut from: ReadHalf<DuplexStream>) -> JoinHandle<()> {
    tokio::spawn(async move {
        let (mut s, _) = rd.into_parts();
        let (mut offset, mut buf) = (0u64, vec![0u8; 8192]);
        loop {
            let n = from.read(&mut buf).await.unwrap_or(0);
            let mut f = Vec::new();
            if n == 0 {
                d::encode_frame(d::FIN, offset, &[], &mut f);
                let _ = s.write_all(&f).await;
                // 上行连接留着，等服务端关
                let _ = s.read(&mut buf).await;
                return;
            }
            d::encode_frame(d::DATA, offset, &buf[..n], &mut f);
            d::encode_frame(d::DATA, offset, &buf[..n], &mut f);
            if s.write_all(&f).await.is_err() {
                return;
            }
            offset += n as u64;
        }
    })
}

/// 下行：收数据帧，按位置去重后交给逻辑流并确认；服务端关了就把逻辑流的读端也关掉。
fn bridge_down(rd: Reader<TcpStream>, got: Arc<AtomicU64>, out: Out) -> JoinHandle<()> {
    tokio::spawn(async move {
        let (s, pending) = rd.into_parts();
        let (r, mut w) = s.into_split();
        let mut rd = Reader::new(r, pending);
        loop {
            let Ok(f) = rd.frame().await else {
                let _ = out.lock().await.shutdown().await;
                return;
            };
            let mut reply = Vec::new();
            if f.kind == d::FIN {
                d::encode_frame(d::FINACK, f.offset, &[], &mut reply);
                let _ = out.lock().await.shutdown().await;
            } else {
                let (next, end) = (
                    got.load(Ordering::Relaxed),
                    f.offset + f.payload.len() as u64,
                );
                assert!(f.offset <= next, "下行位置跳了：{} > {next}", f.offset);
                if end > next {
                    let fresh = &f.payload[(next - f.offset) as usize..];
                    out.lock().await.write_all(fresh).await.unwrap();
                    got.store(end, Ordering::Relaxed);
                }
                d::encode_frame(d::ACK, end.max(next), &[], &mut reply);
            }
            if w.write_all(&reply).await.is_err() {
                return;
            }
        }
    })
}

/// 配好对的一条逻辑流（客户端一侧）。
pub(super) struct Pair {
    pub(super) cl: Client<DuplexStream>,
    up: JoinHandle<()>,
    down: JoinHandle<()>,
    got: Arc<AtomicU64>,
    out: Out,
}

/// 用 `user` 的票据开上行与下行，逻辑流里用 `inner` 作 AnyTLS 口令认证。
async fn pair(a: SocketAddr, user: i64, password: &str, inner: &str, session: u8) -> Pair {
    let mut t = ticket(d::UP, session, 1);
    t.user = user;
    let (up, status) = path(a, password, &t, 0).await;
    assert_eq!(status, 0);
    let mut t = ticket(d::DOWN, session, 1);
    t.user = user;
    let (down, status) = path(a, password, &t, 0).await;
    assert_eq!(status, 0);
    join(up, down, inner).await
}

/// 两条已握手的路径拼成逻辑流，并在里面发 AnyTLS 认证。
pub(super) async fn join(up: Reader<TcpStream>, down: Reader<TcpStream>, inner: &str) -> Pair {
    let (mine, theirs) = tokio::io::duplex(64 * 1024);
    let (from, to) = tokio::io::split(theirs);
    let (got, out) = (Arc::new(AtomicU64::new(0)), Arc::new(Mutex::new(to)));
    let mut cl = Client {
        s: mine,
        pending: Vec::new(),
    };
    let mut b = c::auth(inner, 30);
    b.extend_from_slice(&c::settings());
    cl.s.write_all(&b).await.unwrap();
    Pair {
        cl,
        up: bridge_up(up, from),
        down: bridge_down(down, got.clone(), out.clone()),
        got,
        out,
    }
}

/// 开一条到回显服务的子流。
pub(super) async fn open(p: &mut Pair, sid: u32, e: SocketAddr) {
    p.cl.open(sid, &addr(e)).await;
    assert!(p.cl.wait(c::CMD_SYNACK, sid).await.is_empty());
    assert_eq!(p.cl.wait(c::CMD_PSH, sid).await, streamframe::ACCEPTED);
}

#[tokio::test(flavor = "multi_thread")]
async fn paired_echo_and_downlink_migration() {
    let e = echo().await;
    let (mut k, a) = start();
    let mut p = pair(a, 1, U1, U1, 1).await;
    open(&mut p, 1, e).await;
    let mut dec = Decoder::default();
    p.cl.data(1, b"hello").await;
    assert_eq!(p.cl.recv(1, &mut dec, 5).await, (b"hello".to_vec(), false));
    // 分几轮发（测试客户端是写完再读，一轮太大两头会互等）
    let big: Vec<u8> = (0..40_000u32).map(|i| (i % 251) as u8).collect();
    for _ in 0..5 {
        p.cl.data(1, &big).await;
        assert_eq!(p.cl.recv(1, &mut dec, big.len()).await.0, big);
    }

    // 下行断开：期间发的数据留在回放窗口里
    p.down.abort();
    let _ = (&mut p.down).await;
    p.cl.data(1, b"while-detached").await;
    // 第二代下行接上，但只收不确认：拿到第一帧就断
    let seen = p.got.load(Ordering::Relaxed);
    let (mut rd, status) = path(a, U1, &ticket(d::DOWN, 1, 2), seen).await;
    assert_eq!(status, 0);
    let first = rd.frame().await.unwrap();
    assert_eq!((first.kind, first.offset), (d::DATA, seen));
    assert!(first.payload.len() > 3);
    drop(rd);
    // 第三代从那一帧中间接上：没确认的数据要从报的位置重发，不多不少
    let (mut rd, status) = path(a, U1, &ticket(d::DOWN, 1, 3), seen + 3).await;
    assert_eq!(status, 0);
    let again = rd.frame().await.unwrap();
    assert_eq!((again.kind, again.offset), (d::DATA, seen + 3));
    assert!(
        first.payload[3..].starts_with(&again.payload)
            || again.payload.starts_with(&first.payload[3..])
    );
    // 把这一帧交给逻辑流，之后由桥接着收
    {
        let mut out = p.out.lock().await;
        out.write_all(&first.payload[..3]).await.unwrap();
        out.write_all(&again.payload).await.unwrap();
    }
    let end = again.offset + again.payload.len() as u64;
    p.got.store(end, Ordering::Relaxed);
    let (s, pending) = rd.into_parts();
    let mut rd = Reader::new(s, pending);
    let mut ack = Vec::new();
    d::encode_frame(d::ACK, end, &[], &mut ack);
    rd.get_mut().write_all(&ack).await.unwrap();
    p.down = bridge_down(rd, p.got.clone(), p.out.clone());
    assert_eq!(p.cl.recv(1, &mut dec, 14).await.0, b"while-detached");
    // 换过下行后照常收发、半关闭
    p.cl.data(1, b"after").await;
    assert_eq!(p.cl.recv(1, &mut dec, 5).await.0, b"after");
    p.cl.raw(1, &streamframe::FIN).await;
    assert_eq!(p.cl.recv(1, &mut dec, 1).await, (Vec::new(), true));

    let want = (5 + 5 * big.len() + 14 + 5) as i64;
    let t = k.get_traffic("tr").unwrap();
    assert_eq!((t[0].id, t[0].upload, t[0].download), (1, want, want));

    // 旧代次、跳代次、退到已确认之前的续传位置都不收
    for (generation, offset) in [(3, end), (5, end), (4, 0)] {
        let (_rd, status) = path(a, U1, &ticket(d::DOWN, 1, generation), offset).await;
        assert_eq!(status, 1, "代次 {generation} 位置 {offset}");
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn ticket_admission_rules() {
    let (_k, a) = start();
    // 乱写的票据、错口令、别的 scope、过期、不存在的用户
    let (_rd, status) = hello(a, &[7u8; d::TICKET + 8]).await;
    assert_eq!(status, Some(1));
    assert_eq!(path(a, "wrong", &ticket(d::UP, 1, 1), 0).await.1, 1);
    let mut t = ticket(d::UP, 1, 1);
    t.scope = [9; 16];
    assert_eq!(path(a, U1, &t, 0).await.1, 1);
    let mut t = ticket(d::UP, 1, 1);
    (t.issued, t.expires) = (now() - 40, now() - 10);
    assert_eq!(path(a, U1, &t, 0).await.1, 1);
    let mut t = ticket(d::UP, 1, 1);
    t.user = 2;
    assert_eq!(path(a, U1, &t, 0).await.1, 1);
    // 上行不能带续传位置；新会话的下行只能是第一代、从头开始
    assert_eq!(path(a, U1, &ticket(d::UP, 1, 1), 5).await.1, 1);
    assert_eq!(path(a, U1, &ticket(d::DOWN, 1, 2), 0).await.1, 1);
    assert_eq!(path(a, U1, &ticket(d::DOWN, 1, 1), 5).await.1, 1);

    // 正常的上行；同一张票重放被拒；同一会话第二条上行被拒
    let t = ticket(d::UP, 2, 1);
    let (_up, status) = path(a, U1, &t, 0).await;
    assert_eq!(status, 0);
    assert_eq!(path(a, U1, &t, 0).await.1, 1);
    assert_eq!(path(a, U1, &ticket(d::UP, 2, 1), 0).await.1, 1);
    // 逻辑流建好之前不能换下行
    let (_down, status) = path(a, U1, &ticket(d::DOWN, 2, 1), 0).await;
    assert_eq!(status, 0);
    assert_eq!(path(a, U1, &ticket(d::DOWN, 2, 3), 0).await.1, 1);

    // 每个用户最多 16 条逻辑流（上面已有一条）
    let mut held = Vec::new();
    for session in 10..25 {
        let (rd, status) = path(a, U1, &ticket(d::UP, session, 1), 0).await;
        assert_eq!(status, 0, "会话 {session}");
        held.push(rd);
    }
    assert_eq!(path(a, U1, &ticket(d::UP, 99, 1), 0).await.1, 1);
}

#[tokio::test(flavor = "multi_thread")]
async fn inner_user_must_match_ticket() {
    let (mut k, a) = start();
    let u2 = User {
        id: 2,
        uuid: U2.into(),
        ..User::default()
    };
    k.add_users("tr", &[u2]).unwrap();
    // 票据是用户 2 的，逻辑流里却用用户 1 的口令认证：直接断
    let mut p = pair(a, 2, U2, U1, 1).await;
    assert!(p.cl.closed().await);
    // 一致的照常
    let e = echo().await;
    let mut p = pair(a, 2, U2, U2, 2).await;
    open(&mut p, 1, e).await;
    p.cl.data(1, b"two").await;
    assert_eq!(p.cl.recv(1, &mut Decoder::default(), 3).await.0, b"two");
    let t = k.get_traffic("tr").unwrap();
    assert_eq!((t.len(), t[0].id, t[0].upload), (1, 2, 3));
}

#[tokio::test(flavor = "multi_thread")]
async fn uplink_loss_and_user_removal_end_the_session() {
    let e = echo().await;
    let (mut k, a) = start();
    // 上行断了：整条逻辑流结束，下行也被关；会话号不能再用
    let mut p = pair(a, 1, U1, U1, 1).await;
    open(&mut p, 1, e).await;
    p.up.abort();
    assert!(p.cl.closed().await);
    assert_eq!(path(a, U1, &ticket(d::DOWN, 1, 2), 0).await.1, 1);
    assert_eq!(path(a, U1, &ticket(d::UP, 1, 1), 0).await.1, 1);
    // 上行来了不合规矩的帧（确认只该出现在下行）：同样结束
    let (mut up, status) = path(a, U1, &ticket(d::UP, 2, 1), 0).await;
    assert_eq!(status, 0);
    let (mut down, status) = path(a, U1, &ticket(d::DOWN, 2, 1), 0).await;
    assert_eq!(status, 0);
    let mut f = Vec::new();
    d::encode_frame(d::ACK, 0, &[], &mut f);
    up.get_mut().write_all(&f).await.unwrap();
    assert!(
        tokio::time::timeout(T, down.exact(1))
            .await
            .unwrap()
            .is_err()
    );
    // 删用户：逻辑流断开
    let mut p = pair(a, 1, U1, U1, 3).await;
    open(&mut p, 1, e).await;
    k.del_users("tr", &[U1.to_owned()]).unwrap();
    assert!(p.cl.closed().await);
}

#[tokio::test(flavor = "multi_thread")]
async fn detached_or_unpaired_sessions_expire() {
    let e = echo().await;
    let (_k, a) = start();
    // 丢了下行又迟迟不续接（测试里时限是 2 秒）：结束，之后的续接被拒
    let mut p = pair(a, 1, U1, U1, 1).await;
    open(&mut p, 1, e).await;
    p.down.abort();
    // 只有上行、等不到下行：同样回收
    let (mut lonely, status) = path(a, U1, &ticket(d::UP, 2, 1), 0).await;
    assert_eq!(status, 0);
    tokio::time::sleep(Duration::from_millis(2600)).await;
    let seen = p.got.load(Ordering::Relaxed);
    assert_eq!(path(a, U1, &ticket(d::DOWN, 1, 2), seen).await.1, 1);
    assert_eq!(path(a, U1, &ticket(d::DOWN, 2, 1), 0).await.1, 1);
    assert!(
        tokio::time::timeout(T, lonely.exact(1))
            .await
            .unwrap()
            .is_err()
    );
    // 时限内续接的不受影响
    let mut p = pair(a, 1, U1, U1, 3).await;
    open(&mut p, 1, e).await;
    p.down.abort();
    tokio::time::sleep(Duration::from_millis(1000)).await;
    let seen = p.got.load(Ordering::Relaxed);
    let (rd, status) = path(a, U1, &ticket(d::DOWN, 3, 2), seen).await;
    assert_eq!(status, 0);
    p.down = bridge_down(rd, p.got.clone(), p.out.clone());
    tokio::time::sleep(Duration::from_millis(2600)).await;
    p.cl.data(1, b"alive").await;
    assert_eq!(p.cl.recv(1, &mut Decoder::default(), 5).await.0, b"alive");
}

#[tokio::test(flavor = "multi_thread")]
async fn additional_listener_carries_the_other_direction() {
    let e = echo().await;
    // 主入口 127.0.0.1（direct 外壳），附加入口 127.0.0.2（webdav 外壳），同一个端口
    let (mut k, a) = start_proto(
        "fless",
        json!({"security": "test-plain", "wire_version": 1, "carrier": "direct",
            "topology": "asymmetric", "scope": "00112233445566778899aabbccddeeff",
            "additional_listeners": [{"listen": "127.0.0.2", "carrier": "webdav"}]}),
    );
    let b = SocketAddr::from(([127, 0, 0, 2], a.port()));
    // 上行走主入口、下行走附加入口，准入状态是同一份
    let (up, status) = path(a, U1, &ticket(d::UP, 1, 1), 0).await;
    assert_eq!(status, 0);
    let mut wire = d::encode(U1, &ticket(d::DOWN, 1, 1));
    wire.extend_from_slice(&0u64.to_be_bytes());
    let (down, status) = hello_via(b, Carrier::Webdav, &wire).await;
    assert_eq!(status, Some(0));
    let mut p = join(up, down, U1).await;
    open(&mut p, 1, e).await;
    p.cl.data(1, b"split").await;
    assert_eq!(p.cl.recv(1, &mut Decoder::default(), 5).await.0, b"split");
    let t = k.get_traffic("tr").unwrap();
    assert_eq!((t[0].id, t[0].upload, t[0].download), (1, 5, 5));
    // 外壳跟着入口走：附加入口上用主入口的外壳握不上
    let mut wire = d::encode(U1, &ticket(d::UP, 2, 1));
    wire.extend_from_slice(&0u64.to_be_bytes());
    assert_eq!(hello_via(b, Carrier::Direct, &wire).await.1, None);
}

/// 同 Go：方向票据不对报「方向认证失败」；非对称下内层认证失败一律打 auth 标，
/// 内层用户与票据不符报 "connection failed"。对端打码。
#[tokio::test(flavor = "multi_thread")]
async fn reports_failures() {
    let cap = Cap::default();
    let raw = json!({"security": "test-plain", "wire_version": 1, "carrier": "direct",
        "topology": "asymmetric", "scope": "00112233445566778899aabbccddeeff"});
    let (mut k, a) = kernel(&cap, "fless", raw, U1);
    let (_rd, status) = hello(a, &[7u8; d::TICKET + 8]).await;
    assert_eq!(status, Some(1));
    let l = wait_lines(&cap, 1).await.remove(0);
    assert_eq!(
        (l.stage, l.category, l.reason.as_str(), l.remote.as_str()),
        (
            Stage::Session,
            Category::Protocol,
            "fless 方向认证失败",
            "127.0.0.0/24"
        ),
        "{l:?}"
    );
    let mut p = pair(a, 1, U1, "wrong-password", 1).await;
    assert!(p.cl.closed().await);
    let l = wait_lines(&cap, 2).await.remove(1);
    assert_eq!(
        (l.category, l.reason.as_str()),
        (Category::Auth, "unknown user password: fallback disabled"),
        "{l:?}"
    );
    let u2 = User {
        id: 2,
        uuid: U2.into(),
        ..User::default()
    };
    k.add_users("edge-a", &[u2]).unwrap();
    let mut p = pair(a, 2, U2, U1, 2).await;
    assert!(p.cl.closed().await);
    let l = wait_lines(&cap, 3).await.remove(2);
    assert_eq!(
        (l.category, l.reason.as_str()),
        (Category::Auth, "connection failed"),
        "{l:?}"
    );
}
