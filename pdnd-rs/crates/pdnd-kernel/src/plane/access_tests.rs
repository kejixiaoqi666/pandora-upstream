//! 访问留证记录点：TCP 拿到拨号结果后记（被拦记失败）、嗅探过的按嗅探出的域名记、域名一律小写、账号未知不记；
//! UDP 每次定出站记（被拦记失败）、复查不记；经内核挂记录器、按游标取出与确认。都经记录器落盘再读回核对。

use std::path::Path;

use pdnd_node::access::{self, Config, Recorder, Runner};

use super::*;
use crate::access::AccessSink;
use crate::plane::Upstream as Up;
use crate::sniff::tests::client_hello;

/// 挂了访问留证（入站 tag 为 "in"）的出口；记录器写在 dir 里。
fn recorded(v: serde_json::Value, dir: &Path) -> (Arc<Plane>, Arc<Recorder>, Runner) {
    let (rec, runner) = access::start(Config::default(), dir.to_path_buf()).unwrap();
    let mut rt = build(v).unwrap();
    rt.access = Some(AccessSink::new(&rec, "in"));
    let p = Plane::default();
    p.set(Routing(Arc::new(rt)));
    (Arc::new(p), rec, runner)
}

/// 一个桶：(账号, 目标, 端口, 网络, 次数, 失败)。
type Row = (i64, String, u16, String, u32, u32);

/// 停记录器（写完最后一个窗口）后读回全部桶；顺带核对来源与入站。
fn rows(rec: &Recorder, runner: Runner) -> Vec<Row> {
    runner.stop();
    let p = rec.pending(access::DEFAULT_PANEL, 10_000, 64);
    let src = peer().ip().to_canonical().to_string();
    let mut v: Vec<Row> = p
        .windows
        .iter()
        .flat_map(|w| &w.buckets)
        .map(|b| {
            assert_eq!((b.src.as_str(), b.inbound.as_str()), (src.as_str(), "in"));
            (
                b.uid,
                b.dst.clone(),
                b.port,
                b.network.clone(),
                b.conns,
                b.fail,
            )
        })
        .collect();
    v.sort();
    v
}

fn row(dst: &str, port: u16, net: &str, conns: u32, fail: u32) -> Row {
    (5, dst.to_owned(), port, net.to_owned(), conns, fail)
}

fn ip(s: &str) -> Target {
    Target::Ip(s.parse().unwrap())
}

/// 写一段数据，读回同样长度的回显；读不到返回 None。
async fn roundtrip(s: &mut Up, data: &[u8]) -> Option<Vec<u8>> {
    s.write_all(data).await.ok()?;
    let mut b = vec![0u8; data.len()];
    tokio::time::timeout(T, s.read_exact(&mut b))
        .await
        .ok()?
        .ok()?;
    Some(b)
}

#[tokio::test(flavor = "multi_thread")]
async fn tcp_records_dial_result_and_sniffed_domain() {
    let e = echo().await;
    let dir = tempfile::tempdir().unwrap();
    let (p, rec, runner) = recorded(
        json!({"routes": [
            {"matcher": {"port": 25}, "outbound": "block"},
            {"matcher": {"domain_suffix": "blk.test"}, "outbound": "block"},
        ]}),
        dir.path(),
    );
    // 被拦记失败；账号未知不记；域名目标记小写域名
    assert!(p.dial_tcp(5, peer(), &ip("192.0.2.1:25")).await.is_err());
    assert!(p.dial_tcp(0, peer(), &ip("192.0.2.1:25")).await.is_err());
    let upper = Target::Domain("MiXed.Example".into(), 25);
    assert!(p.dial_tcp(5, peer(), &upper).await.is_err());
    // 目标是 IP、规则看域名：按嗅探出的域名记（被拦记失败、放行记成功）；嗅探不出域名记 IP
    let t = Target::Ip(e);
    let mut s = p.dial_tcp(5, peer(), &t).await.unwrap();
    assert_eq!(
        roundtrip(&mut s, &client_hello("x.blk.test", 0)).await,
        None
    );
    let hello = client_hello("a.ok.example", 0);
    let mut s = p.dial_tcp(5, peer(), &t).await.unwrap();
    assert_eq!(roundtrip(&mut s, &hello).await.as_deref(), Some(&hello[..]));
    let mut s = p.dial_tcp(5, peer(), &t).await.unwrap();
    let plain = b"ping\r\n";
    assert_eq!(roundtrip(&mut s, plain).await.as_deref(), Some(&plain[..]));
    let got = tokio::task::block_in_place(|| rows(&rec, runner));
    let mut want = vec![
        row("192.0.2.1", 25, "tcp", 1, 1),
        row("mixed.example", 25, "tcp", 1, 1),
        row("x.blk.test", e.port(), "tcp", 1, 1),
        row("a.ok.example", e.port(), "tcp", 1, 0),
        row(&e.ip().to_string(), e.port(), "tcp", 1, 0),
    ];
    want.sort();
    assert_eq!(got, want);
}

#[test]
fn udp_records_each_decision() {
    let dir = tempfile::tempdir().unwrap();
    let (p, rec, runner) = recorded(
        json!({"routes": [{"matcher": {"port": 53}, "outbound": "block"}]}),
        dir.path(),
    );
    let g = p.udp_gate(5, peer());
    // 被拦：会话仍算没建，下一个包重新定、再记一次失败
    assert!(g.admit(&ip("1.1.1.1:53"), b"q").is_empty());
    assert!(g.admit(&ip("1.1.1.1:53"), b"q").is_empty());
    // 定下会话记一次；之后同一目标与别的目标的复查不记
    assert!(!g.admit(&ip("1.1.1.1:443"), b"q").is_empty());
    assert!(!g.admit(&ip("1.1.1.1:443"), b"q").is_empty());
    assert!(!g.admit(&ip("8.8.8.8:443"), b"q").is_empty());
    // 账号未知不记
    assert!(
        p.udp_gate(0, peer())
            .admit(&ip("1.1.1.1:53"), b"q")
            .is_empty()
    );
    assert_eq!(
        rows(&rec, runner),
        [
            row("1.1.1.1", 53, "udp", 2, 2),
            row("1.1.1.1", 443, "udp", 1, 0)
        ]
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn kernel_records_and_reports() {
    let e = echo().await;
    let rules = json!({"routes": [{"matcher": {"port": 25}, "outbound": "block"}]});
    let (mut k, a) = start_proto("socks", rules.clone());
    let dir = tempfile::tempdir().unwrap();
    let (rec, runner) = access::start(Config::default(), dir.path().to_path_buf()).unwrap();
    k.set_access_recorder(rec);
    // 已装的入站换一代分流后开始记
    k.apply_inbound_with_users(&socks_cfg(a.port(), rules), &[user1()])
        .unwrap();
    let blocked: SocketAddr = "192.0.2.1:25".parse().unwrap();
    let (_, r) = via_socks(a, 1, blocked).await;
    assert_ne!(r.get(1), Some(&0), "被规则拒绝");
    let (mut c, r) = via_socks(a, 1, e).await;
    assert_eq!(r.get(1), Some(&0));
    ping(&mut c).await;
    assert_eq!(k.access_stats().queued, 2);
    tokio::task::block_in_place(|| runner.stop());
    let p = k.pending_access(10_000, 64);
    let mut got: Vec<(i64, String, String, u16, u32, u32)> = p
        .windows
        .iter()
        .flat_map(|w| &w.buckets)
        .map(|b| {
            (
                b.uid,
                b.inbound.clone(),
                b.dst.clone(),
                b.port,
                b.conns,
                b.fail,
            )
        })
        .collect();
    got.sort();
    let mut want = vec![
        (1, "tr".to_owned(), "192.0.2.1".to_owned(), 25, 1, 1),
        (1, "tr".to_owned(), e.ip().to_string(), e.port(), 1, 0),
    ];
    want.sort();
    assert_eq!(got, want);
    k.ack_access(&p.cursor).unwrap();
    assert!(
        k.pending_access(10_000, 64).windows.is_empty(),
        "确认后不再取到"
    );
}
