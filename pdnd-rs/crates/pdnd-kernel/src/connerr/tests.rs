//! connerr 的用例：归类先后、跳过正常关闭、脱敏、打码、限流与摘要、Close 等在途摘要、并发计数，
//! 以及 vless 入站真报出一条打码后的失败。

use std::future::pending;
use std::sync::mpsc;

use bytes::Bytes;
use pdnd_node::{InboundConfig, Kernel, User};
use tokio::io::AsyncWriteExt;
use tokio::net::TcpStream;

use super::*;
use crate::NativeKernel;

#[derive(Debug, Clone, PartialEq, Eq)]
enum Ev {
    Line(Line),
    Sum(Suppressed),
}

/// 抓日志的出口。
#[derive(Clone, Default)]
pub(crate) struct Cap(Arc<Mutex<Vec<Ev>>>);

impl Cap {
    fn take(&self) -> Vec<Ev> {
        std::mem::take(&mut *crate::lock(&self.0))
    }

    fn lines(&self) -> Vec<Line> {
        crate::lock(&self.0)
            .iter()
            .filter_map(|e| match e {
                Ev::Line(l) => Some(l.clone()),
                Ev::Sum(_) => None,
            })
            .collect()
    }
}

impl Out for Cap {
    fn line(&self, l: &Line) {
        crate::lock(&self.0).push(Ev::Line(l.clone()));
    }

    fn suppressed(&self, s: &Suppressed) {
        crate::lock(&self.0).push(Ev::Sum(s.clone()));
    }
}

fn peer() -> SocketAddr {
    SocketAddr::from(([192, 0, 2, 10], 40_000))
}

fn names() -> (Arc<str>, Arc<str>) {
    ("edge-a".into(), "vless".into())
}

fn sink(cap: &Cap, burst: u32, window: Duration) -> Arc<Sink> {
    Arc::new(Sink::with(
        Box::new(cap.clone()),
        burst,
        window,
        Handle::current(),
    ))
}

fn eof() -> io::Error {
    io::ErrorKind::UnexpectedEof.into()
}

fn quic(e: quinn::ConnectionError) -> io::Error {
    io::Error::other(e)
}

fn closed(code: quinn::TransportErrorCode) -> quinn::ConnectionError {
    quinn::ConnectionError::ConnectionClosed(quinn::ConnectionClose {
        error_code: code,
        frame_type: None,
        reason: Bytes::from_static(b"x"),
    })
}

fn app_closed(code: u32) -> quinn::ConnectionError {
    quinn::ConnectionError::ApplicationClosed(quinn::ApplicationClose {
        error_code: quinn::VarInt::from_u32(code),
        reason: Bytes::new(),
    })
}

async fn elapsed() -> tokio::time::error::Elapsed {
    tokio::time::timeout(Duration::from_millis(1), pending::<()>())
        .await
        .expect_err("应当超时")
}

#[tokio::test]
async fn classify_follows_go_order() {
    let crypto = quinn_proto::TransportError {
        code: quinn::TransportErrorCode::crypto(42),
        frame: None,
        reason: "x".into(),
    };
    let rustls_err = tokio_rustls::rustls::Error::General("x".into());
    let cases: Vec<(io::Error, Category)> = vec![
        // 打过标记的优先：里面就算是截断也按标记
        (
            io::Error::other(mark(Category::Auth, eof())),
            Category::Auth,
        ),
        (device_limit("vless"), Category::Limit),
        (
            mark(
                Category::Upstream,
                io::Error::from(io::ErrorKind::ConnectionRefused),
            ),
            Category::Upstream,
        ),
        (io::ErrorKind::TimedOut.into(), Category::Timeout),
        (io::Error::other(elapsed().await), Category::Timeout),
        (io::Error::other(eof()), Category::Truncated),
        (eof(), Category::Truncated),
        (io::ErrorKind::ConnectionReset.into(), Category::Reset),
        (io::ErrorKind::BrokenPipe.into(), Category::Reset),
        (io::ErrorKind::ConnectionAborted.into(), Category::Reset),
        (
            io::Error::new(io::ErrorKind::InvalidData, rustls_err),
            Category::Tls,
        ),
        (
            io::Error::new(io::ErrorKind::InvalidData, "bad header"),
            Category::Protocol,
        ),
        (quic(quinn::ConnectionError::TimedOut), Category::Timeout),
        (quic(quinn::ConnectionError::Reset), Category::Reset),
        (
            quic(quinn::ConnectionError::TransportError(crypto)),
            Category::Tls,
        ),
        (
            quic(closed(quinn::TransportErrorCode::crypto(40))),
            Category::Tls,
        ),
        (
            quic(closed(quinn::TransportErrorCode::PROTOCOL_VIOLATION)),
            Category::Protocol,
        ),
        (io::Error::other("whatever"), Category::Protocol),
    ];
    for (i, (e, want)) in cases.iter().enumerate() {
        assert_eq!(classify(Stage::Session, e), *want, "第 {i} 条：{e}");
    }
    // 握手阶段的 InvalidData 归 tls（Rust 自己解析 ClientHello；Go 那边是 RecordHeaderError）
    let bad = io::Error::new(io::ErrorKind::InvalidData, "expected client handshake");
    assert_eq!(classify(Stage::Tls, &bad), Category::Tls);
    assert_eq!(classify(Stage::Session, &bad), Category::Protocol);
}

#[test]
fn skips_normal_close_only() {
    use pdnd_reality::clean_eof;
    assert!(skip(&clean_eof("EOF")));
    assert!(skip(&io::Error::other(clean_eof("EOF"))));
    assert!(skip(&quic(quinn::ConnectionError::LocallyClosed)));
    assert!(skip(&quic(app_closed(0))));
    assert!(!skip(&quic(app_closed(1))));
    assert!(!skip(&eof()));
    assert!(!skip(&io::Error::other("x")));
}

#[test]
fn mark_keeps_text_and_kind() {
    let e = mark(
        Category::Auth,
        io::Error::new(io::ErrorKind::PermissionDenied, "vless 用户未授权"),
    );
    assert_eq!(e.kind(), io::ErrorKind::PermissionDenied);
    assert_eq!(e.to_string(), "vless 用户未授权");
    let e = mark(Category::Auth, "trojan user proof rejected");
    assert_eq!(e.kind(), io::ErrorKind::Other);
    assert_eq!(e.to_string(), "trojan user proof rejected");
    assert_eq!(device_limit("tuic").to_string(), "tuic device limit");
}

#[tokio::test]
async fn read_full_tells_clean_close_from_truncated() {
    let mut buf = [0u8; 4];
    let e = read_full(&mut &b""[..], &mut buf).await.unwrap_err();
    assert!(pdnd_reality::is_clean_eof(&e));
    let e = read_full(&mut &b"ab"[..], &mut buf).await.unwrap_err();
    assert!(!pdnd_reality::is_clean_eof(&e));
    assert_eq!(e.kind(), io::ErrorKind::UnexpectedEof);
    read_full(&mut &b"abcd"[..], &mut buf).await.unwrap();
    assert_eq!(&buf, b"abcd");
}

#[test]
fn sanitize_redacts_secrets_and_targets() {
    let fake_uuid = "0f3c2a1b-4d5e-4f60-8a9b-c0d1e2f3a4b5";
    // 虚构的长串，运行时拼出来，免得泄露扫描把夹具当成真密钥
    let fake_token = "q7Zx".repeat(8);
    let reason = format!(
        "connection failed: authentication: unknown user {fake_uuid}; dial tcp 198.51.100.7:443 \
         via [2001:db8::1]:8443 for upstream.example.test:80 key {fake_token}"
    );
    let got = sanitize(&reason);
    for leak in [
        fake_uuid,
        "198.51.100.7",
        "2001:db8",
        "upstream.example.test",
        fake_token.as_str(),
    ] {
        assert!(!got.contains(leak), "脱敏后仍含 {leak:?}: {got}");
    }
    for keep in ["authentication", "unknown user", "dial tcp"] {
        assert!(got.contains(keep), "脱敏把错误骨架 {keep:?} 也抹了: {got}");
    }
    // flow 名带 '-'，不当长串抹掉
    assert_eq!(
        sanitize("vless flow xtls-rprx-vision-udp443 不支持裸 UDP 命令"),
        "vless flow xtls-rprx-vision-udp443 不支持裸 UDP 命令"
    );
    let long = sanitize(&("坏 ".repeat(200) + "\n尾巴"));
    assert!(long.len() <= REASON_MAX + '…'.len_utf8(), "{long}");
    assert!(long.ends_with('…'));
    assert!(!long.contains(['\n', '\r']), "{long:?}");
    // 截在多字节字符中间时退到字符边界
    let cut = sanitize(&"坏".repeat(100));
    assert_eq!(cut, "坏".repeat(REASON_MAX / 3) + "…");
}

#[test]
fn masks_remote_to_prefix() {
    let m = |s: &str| mask_remote(s.parse().unwrap());
    assert_eq!(m("203.0.113.77:51000"), "203.0.113.0/24");
    assert_eq!(m("[2001:db8:abcd:12::9]:443"), "2001:db8:abcd::/48");
    assert_eq!(m("[::ffff:192.0.2.9]:1"), "192.0.2.0/24");
}

#[test]
fn duration_text_matches_go() {
    for (d, want) in [
        (Duration::ZERO, "0s"),
        (Duration::from_nanos(1), "1ns"),
        (Duration::from_nanos(1_500), "1.5\u{b5}s"),
        (Duration::from_millis(20), "20ms"),
        (Duration::from_millis(1_500), "1.5s"),
        (Duration::from_secs(60), "1m0s"),
        (Duration::from_secs(90), "1m30s"),
        (Duration::from_secs(3_600), "1h0m0s"),
        (Duration::from_millis(3_723_500), "1h2m3.5s"),
    ] {
        assert_eq!(go_duration(d), want, "{d:?}");
    }
}

#[tokio::test]
async fn burst_per_key_then_summary() {
    let cap = Cap::default();
    let window = Duration::from_secs(3_600);
    let s = sink(&cap, 2, window);
    let (ib, p) = names();
    for _ in 0..10 {
        s.report(
            &ib,
            &p,
            Stage::Session,
            peer(),
            false,
            &io::Error::other("bad header"),
        );
    }
    // 另一个分类单独计数
    let auth = mark(Category::Auth, "vless 用户未授权");
    s.report(&ib, &p, Stage::Session, peer(), false, &auth);
    let evs = cap.take();
    assert_eq!(evs.len(), 3, "{evs:?}");
    assert_eq!(
        evs[0],
        Ev::Line(Line {
            inbound: ib.clone(),
            protocol: p.clone(),
            stage: Stage::Session,
            category: Category::Protocol,
            reason: "bad header".into(),
            remote: "192.0.2.0/24".into(),
        })
    );
    let Ev::Line(l) = &evs[2] else {
        panic!("{evs:?}")
    };
    assert_eq!(
        (l.category, l.reason.as_str()),
        (Category::Auth, "vless 用户未授权")
    );
    // 到点：写被压下的条数，开始新一轮
    s.flush();
    assert_eq!(
        cap.take(),
        [Ev::Sum(Suppressed {
            inbound: ib.clone(),
            protocol: p.clone(),
            stage: Stage::Session,
            category: Category::Protocol,
            suppressed: 8,
            window,
        })]
    );
    s.report(
        &ib,
        &p,
        Stage::Session,
        peer(),
        false,
        &io::Error::other("bad header"),
    );
    assert_eq!(cap.lines().len(), 1);
    s.close();
}

#[tokio::test(start_paused = true)]
async fn window_timer_writes_summary() {
    let cap = Cap::default();
    let s = sink(&cap, 1, Duration::from_millis(20));
    let (ib, p) = names();
    for _ in 0..3 {
        s.report(
            &ib,
            &p,
            Stage::Session,
            peer(),
            false,
            &io::Error::other("x"),
        );
    }
    tokio::time::sleep(Duration::from_millis(30)).await;
    let evs = cap.take();
    assert_eq!(evs.len(), 2, "{evs:?}");
    let Ev::Sum(sum) = &evs[1] else {
        panic!("{evs:?}")
    };
    assert_eq!((sum.suppressed, sum.window), (2, Duration::from_millis(20)));
    // 定时器已清掉：新一轮第一条重新起定时器
    s.report(
        &ib,
        &p,
        Stage::Session,
        peer(),
        false,
        &io::Error::other("x"),
    );
    s.report(
        &ib,
        &p,
        Stage::Session,
        peer(),
        false,
        &io::Error::other("x"),
    );
    tokio::time::sleep(Duration::from_millis(30)).await;
    assert_eq!(cap.take().len(), 2);
}

#[tokio::test]
async fn close_writes_last_round_then_drops() {
    let cap = Cap::default();
    let s = sink(&cap, 1, Duration::from_secs(3_600));
    let (ib, p) = names();
    let bad = io::Error::new(io::ErrorKind::InvalidData, "bad record");
    for _ in 0..4 {
        s.report(&ib, &p, Stage::Tls, peer(), false, &bad);
    }
    assert_eq!(cap.take().len(), 1);
    s.close();
    let evs = cap.take();
    let [Ev::Sum(sum)] = evs.as_slice() else {
        panic!("{evs:?}")
    };
    assert_eq!(
        (sum.stage, sum.category, sum.suppressed),
        (Stage::Tls, Category::Tls, 3)
    );
    // 关了之后的上报一律丢弃；再关一次什么也不写
    s.report(&ib, &p, Stage::Tls, peer(), false, &bad);
    s.close();
    assert!(cap.take().is_empty());
}

/// 写摘要时先报到、再慢慢写，用来卡住在途的那一轮。
struct Slow {
    cap: Cap,
    entered: Mutex<Option<mpsc::Sender<()>>>,
}

impl Out for Slow {
    fn line(&self, l: &Line) {
        self.cap.line(l);
    }

    fn suppressed(&self, s: &Suppressed) {
        if let Some(tx) = crate::lock(&self.entered).take() {
            let _ = tx.send(());
            std::thread::sleep(Duration::from_millis(200));
        }
        self.cap.suppressed(s);
    }
}

#[test]
fn close_waits_for_inflight_flush() {
    let rt = tokio::runtime::Builder::new_current_thread()
        .enable_time()
        .build()
        .unwrap();
    let cap = Cap::default();
    let (tx, rx) = mpsc::channel();
    let out = Slow {
        cap: cap.clone(),
        entered: Mutex::new(Some(tx)),
    };
    let s = Arc::new(Sink::with(
        Box::new(out),
        0,
        Duration::from_secs(3_600),
        rt.handle().clone(),
    ));
    let ib: Arc<str> = "edge-a".into();
    let (p1, p2): (Arc<str>, Arc<str>) = ("p1".into(), "p2".into());
    let err = io::Error::other("x");
    s.report(&ib, &p1, Stage::Session, peer(), false, &err);
    let inflight = {
        let s = s.clone();
        std::thread::spawn(move || s.flush())
    };
    rx.recv().unwrap();
    s.report(&ib, &p2, Stage::Session, peer(), false, &err);
    s.close();
    // close 返回时在途那一轮已写完，最后一轮排在它后面（同 Go 的 flushing.Wait）
    let got: Vec<String> = cap
        .take()
        .into_iter()
        .map(|e| match e {
            Ev::Sum(s) => s.protocol.to_string(),
            Ev::Line(l) => format!("line {}", l.protocol),
        })
        .collect();
    assert_eq!(got, ["p1", "p2"]);
    inflight.join().unwrap();
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn concurrent_reports_add_up() {
    let cap = Cap::default();
    let s = sink(&cap, 5, Duration::from_millis(20));
    let mut tasks = Vec::new();
    for i in 0..16 {
        let s = s.clone();
        tasks.push(tokio::spawn(async move {
            let ib: Arc<str> = format!("edge-{}", i % 4).into();
            let p: Arc<str> = "vless".into();
            for j in 0..200 {
                s.report(
                    &ib,
                    &p,
                    Stage::Session,
                    peer(),
                    false,
                    &io::Error::other("x"),
                );
                if j % 50 == 0 {
                    tokio::time::sleep(Duration::from_millis(7)).await;
                }
            }
        }));
    }
    for t in tasks {
        t.await.unwrap();
    }
    s.close();
    let (mut lines, mut suppressed) = (0u64, 0u64);
    for e in cap.take() {
        match e {
            Ev::Line(_) => lines += 1,
            Ev::Sum(s) => suppressed += s.suppressed,
        }
    }
    assert_eq!(lines + suppressed, 16 * 200);
}

/// 装一个只认一个用户的入站，日志换成抓取的。
pub(crate) fn kernel(
    cap: &Cap,
    protocol: &str,
    raw: serde_json::Value,
    known: &str,
) -> (NativeKernel, SocketAddr) {
    let port = crate::free_test_port();
    let mut k = NativeKernel::new();
    k.errs = Arc::new(Sink::with(
        Box::new(cap.clone()),
        BURST,
        WINDOW,
        Handle::current(),
    ));
    let cfg = InboundConfig {
        tag: "edge-a".into(),
        listen: "127.0.0.1".into(),
        protocol: protocol.into(),
        port,
        raw: raw.as_object().cloned().unwrap_or_default(),
    };
    let u = User {
        id: 1,
        uuid: known.into(),
        ..User::default()
    };
    k.apply_inbound_with_users(&cfg, &[u]).unwrap();
    (k, SocketAddr::from(([127, 0, 0, 1], port)))
}

async fn send_and_close(a: SocketAddr, b: &[u8]) {
    let mut c = TcpStream::connect(a).await.unwrap();
    c.write_all(b).await.unwrap();
    c.shutdown().await.unwrap();
    // 留着连接等服务端处理完
    tokio::time::sleep(Duration::from_millis(50)).await;
}

pub(crate) async fn wait_lines(cap: &Cap, n: usize) -> Vec<Line> {
    let deadline = tokio::time::Instant::now() + Duration::from_secs(5);
    loop {
        let l = cap.lines();
        if l.len() >= n {
            return l;
        }
        assert!(
            tokio::time::Instant::now() < deadline,
            "等不到第 {n} 条：{l:?}"
        );
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn vless_inbound_reports_masked_failures() {
    let known = "6a1f0c3e-2b4d-4e8f-9a7c-5d3b1e0f2a4c";
    let cap = Cap::default();
    let (_k, a) = kernel(&cap, "vless", serde_json::json!({}), known);
    // 连上就关是正常关闭，不报
    send_and_close(a, b"").await;
    // UUID 不在名单：认证失败，打码后的对端
    let mut probe = vec![0u8, 0xde, 0xad, 0xbe, 0xef];
    probe.extend(1..=12u8);
    send_and_close(a, &probe).await;
    let lines = wait_lines(&cap, 1).await;
    let l = &lines[0];
    assert_eq!(
        (&*l.inbound, &*l.protocol, l.stage, l.category),
        ("edge-a", "vless", Stage::Session, Category::Auth),
        "{lines:?}"
    );
    assert_eq!(l.reason, "vless 用户未授权");
    assert_eq!(l.remote, "127.0.0.0/24");
    let all = format!("{lines:?}");
    for leak in ["deadbeef", known, "127.0.0.1"] {
        assert!(!all.contains(leak), "日志含 {leak:?}: {all}");
    }
    // 头收了半截就关：截断
    send_and_close(a, &[0u8, 1, 2]).await;
    let lines = wait_lines(&cap, 2).await;
    assert_eq!(lines[1].category, Category::Truncated, "{lines:?}");
    // 版本字节不对：protocol
    send_and_close(a, b"\x05abc").await;
    let lines = wait_lines(&cap, 3).await;
    assert_eq!(
        (lines[2].category, lines[2].reason.as_str()),
        (Category::Protocol, "vless 版本字节不对")
    );
    assert_eq!(lines.len(), 3, "{lines:?}");
}

#[test]
fn cause_keeps_kind_and_chain() {
    let e = cause("read client handshake", pdnd_reality::clean_eof("EOF"));
    assert_eq!(e.to_string(), "read client handshake: EOF");
    assert!(skip(&e), "里层是正常关闭，照旧不报");
    let e = cause("read server handshake", timed_out("i/o timeout"));
    assert_eq!(e.to_string(), "read server handshake: i/o timeout");
    assert_eq!(
        (e.kind(), classify(Stage::Tls, &e)),
        (io::ErrorKind::TimedOut, Category::Timeout)
    );
    let e = cause("server handshake", io::ErrorKind::ConnectionRefused.into());
    let e = mark(Category::Upstream, e);
    assert_eq!(classify(Stage::Tls, &e), Category::Upstream);
    assert!(e.to_string().starts_with("server handshake: "), "{e}");
}

const KNOWN: &str = "6a1f0c3e-2b4d-4e8f-9a7c-5d3b1e0f2a4c";

#[tokio::test(flavor = "multi_thread")]
async fn shadowsocks_inbound_reports_auth_failure() {
    let cap = Cap::default();
    let raw = serde_json::json!({"method": "aes-128-gcm"});
    let (_k, a) = kernel(&cap, "shadowsocks", raw, KNOWN);
    // salt 加首块长度对不上任何用户：认证失败，上报后排空
    send_and_close(a, &[7u8; 64]).await;
    let l = &wait_lines(&cap, 1).await[0];
    assert_eq!(
        (&*l.protocol, l.stage, l.category, l.reason.as_str()),
        (
            "shadowsocks",
            Stage::Session,
            Category::Auth,
            "shadowsocks user authentication failed"
        ),
        "{l:?}"
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn shadowtls_inbound_reports_outer_failures() {
    let cap = Cap::default();
    // 诱饵指向没人听的端口：认证失败先报 auth，再报连不上诱饵
    let decoy = crate::free_test_port();
    let raw = serde_json::json!({"password": "outer-pw", "server": format!("127.0.0.1:{decoy}")});
    let (_k, a) = kernel(&cap, "shadowtls", raw, KNOWN);
    let hello = crate::shadowtls::hello::client::client_hello("wrong-pw", "www.example.com");
    send_and_close(a, &hello).await;
    let lines = wait_lines(&cap, 2).await;
    let l = &lines[0];
    assert_eq!(
        (&*l.protocol, l.stage, l.category, l.reason.as_str()),
        (
            "shadowtls",
            Stage::Tls,
            Category::Auth,
            "client hello verify failed: hmac mismatch"
        ),
        "{lines:?}"
    );
    assert_eq!(
        (lines[1].stage, lines[1].category),
        (Stage::Tls, Category::Upstream),
        "{lines:?}"
    );
    assert!(
        lines[1].reason.starts_with("server handshake: "),
        "{lines:?}"
    );
    // ClientHello 收了半截就关：截断
    send_and_close(a, &hello[..20]).await;
    let lines = wait_lines(&cap, 3).await;
    assert_eq!(
        (lines[2].stage, lines[2].category, lines[2].reason.as_str()),
        (
            Stage::Tls,
            Category::Truncated,
            "read client handshake: unexpected EOF"
        ),
        "{lines:?}"
    );
}
