//! 来源防御的用例：配置解析与校验、信号映射与权重、级别阈值/衰减/停留、握手与回落名额、令牌桶、
//! 拖延的状态与上限、认证成功免限、UDP 与基础设施只计数、多入站合成信号、淘汰不删忙条目、
//! 配置监视保留上一份有效配置，以及真 TLS 入站被灌垃圾后升级限流、认证成功的来源照常进。

use std::io;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::TcpStream;

use super::config::{Config, L2, L3, Mode, parse};
use super::signal::{Scenario, key, throttled};
use super::*;
use crate::connerr::{Category, Stage};

type Now = Arc<Mutex<Instant>>;

/// 可拨的时钟加一个按缺省配置打开的守卫（cfg(test) 下守卫缺省关）。
fn guard() -> (Arc<Guard>, Now) {
    let t: Now = Arc::new(Mutex::new(Instant::now()));
    let c = t.clone();
    let g = Arc::new(Guard::new(Box::new(move || *crate::lock(&c))));
    g.set_config(Config::default());
    (g, t)
}

fn advance(t: &Now, d: Duration) {
    *crate::lock(t) += d;
}

fn peer(last: u8) -> SocketAddr {
    SocketAddr::from(([198, 51, 100, last], 40000))
}

fn hit(g: &Guard, p: SocketAddr, sc: Scenario, n: usize) {
    for _ in 0..n {
        g.signal(p, false, sc, "");
    }
}

fn load(c: &AtomicU64) -> u64 {
    c.load(Ordering::Relaxed)
}

fn scenario(g: &Guard, sc: Scenario) -> u64 {
    load(&g.counters.scenarios[sc as usize])
}

fn with_level(l: usize, m: Mode) -> Config {
    let mut c = Config::default();
    c.levels[l] = m;
    c
}

#[test]
fn config_parse_and_validate() {
    assert_eq!(parse(b"").unwrap(), Config::default());
    assert_eq!(parse(b" \n").unwrap(), Config::default());
    let d = Config::default();
    assert_eq!(
        (d.master, d.effective(L2), d.effective(L3), d.effective(4)),
        (Mode::Enforce, Mode::Enforce, Mode::Monitor, Mode::Monitor)
    );
    let c = parse(
        br#"{"mode":"monitor","levels":{"L3":"enforce"},
            "limits":{"max_sources":2048,"max_tarpit_total":10,"max_tarpit_per_source":2,"tarpit_delay_ms":500},
            "never_block":["192.0.2.0/24"],"infrastructure":["198.51.100.0/24","2001:db8::1"],
            "proxy_protocol":{"from":["203.0.113.7"]},"kernel_fw":{"enabled":true}}"#,
    )
    .unwrap();
    // 总开关是上限
    assert_eq!(
        (c.master, c.effective(L2), c.effective(L3)),
        (Mode::Monitor, Mode::Monitor, Mode::Monitor)
    );
    assert_eq!(
        (
            c.max_sources,
            c.max_tarpit_total,
            c.max_tarpit_per,
            c.tarpit_delay
        ),
        (2048, 10, 2, Duration::from_millis(500))
    );
    let infra = |s: &str| c.infrastructure(s.parse().unwrap()).is_some();
    assert!(infra("198.51.100.9") && infra("::ffff:198.51.100.9"));
    assert!(infra("2001:db8::1") && !infra("2001:db8::2"));
    assert!(infra("203.0.113.7"), "PROXY 可信前置也算基础设施");
    assert!(!infra("192.0.2.1"), "never_block 不是基础设施");
    assert!(c.kernel_fw && !d.kernel_fw);
    assert_eq!(c.never_block.len(), 1);
    assert_eq!(c.never_block[0].to_string(), "192.0.2.0/24");
    // IPv4 映射网段按 IPv4 存（前缀减 96），不在掩码里溢出
    let m = parse(br#"{"infrastructure":["::ffff:198.51.100.9/120","::ffff:0:0/80"]}"#).unwrap();
    assert_eq!(m.infrastructure[0].to_string(), "198.51.100.0/24");
    assert_eq!(
        m.infrastructure(IpAddr::V4(Ipv4Addr::new(198, 51, 100, 200))),
        Some(IpAddr::V4(Ipv4Addr::new(198, 51, 100, 0))),
        "返回所在网段的网络地址"
    );
    assert_eq!(m.infrastructure[1].to_string(), "::/80");
    for (bad, want) in [
        (r#"{"x":1}"#, "unknown field"),
        (r#"{"mode":"on"}"#, "must be off, monitor or enforce"),
        (r#"{"levels":{"L1":"off"}}"#, r#"unknown level "L1""#),
        (r#"{"levels":{"L2":"x"}}"#, "level L2: mode"),
        (
            r#"{"limits":{"max_sources":10}}"#,
            "limits.max_sources 10 out of range [1024, 4194304]",
        ),
        (r#"{"limits":{"tarpit_delay_ms":99}}"#, "[100, 30000]"),
        (r#"{"limits":{"max_tarpit_per_source":65}}"#, "[1, 64]"),
        (r#"{"limits":{"max_tarpit_total":-1}}"#, "[1, 65536]"),
        (
            r#"{"infrastructure":["198.51.100.0/33"]}"#,
            "不是合法的地址或网段",
        ),
        (r#"{"never_block":["nope"]}"#, "never_block"),
        (r#"{"kernel_fw":{"enabled":true,"x":1}}"#, "unknown field"),
        (r#"{"mode":"#, "defense config: "),
    ] {
        let e = parse(bad.as_bytes()).unwrap_err();
        assert!(e.contains(want), "{bad}: {e}");
    }
    let many: Vec<String> = (0..257).map(|i| format!("2001:db8::{i:x}")).collect();
    let e = parse(
        serde_json::json!({ "infrastructure": many })
            .to_string()
            .as_bytes(),
    )
    .unwrap_err();
    assert!(e.contains("最多 256 条"), "{e}");
}

#[test]
fn scenario_mapping_and_weights() {
    let x = || io::Error::other("x");
    let cases = [
        (Stage::Tls, Category::Tls, x(), Some(Scenario::TlsGarbage)),
        (
            Stage::Session,
            Category::Protocol,
            x(),
            Some(Scenario::ProtocolGarbage),
        ),
        (
            Stage::Tls,
            Category::Timeout,
            x(),
            Some(Scenario::SlowHandshake),
        ),
        (
            Stage::Session,
            Category::Timeout,
            x(),
            Some(Scenario::SlowHandshake),
        ),
        (
            Stage::Tls,
            Category::Reset,
            x(),
            Some(Scenario::HandshakeReset),
        ),
        (
            Stage::Session,
            Category::Truncated,
            x(),
            Some(Scenario::HandshakeReset),
        ),
        (
            Stage::Session,
            Category::Auth,
            x(),
            Some(Scenario::AuthFail),
        ),
        (
            Stage::Session,
            Category::Auth,
            replayed("r"),
            Some(Scenario::ReplayHit),
        ),
        (Stage::Session, Category::Limit, x(), None),
        (Stage::Tls, Category::Upstream, x(), None),
        (
            Stage::Tls,
            Category::Upstream,
            reality_reject(x()),
            Some(Scenario::RealityReject),
        ),
        (
            Stage::Tls,
            Category::Protocol,
            throttled(),
            Some(Scenario::HandshakeThrottled),
        ),
    ];
    for (stage, cat, err, want) in cases {
        assert_eq!(
            scenario_for(stage, cat, &err),
            want,
            "{stage:?} {cat:?} {err}"
        );
    }
    // 标记不改文本与 kind
    let r = reality_reject(io::Error::new(io::ErrorKind::TimedOut, "t"));
    assert_eq!(
        (r.kind(), r.to_string()),
        (io::ErrorKind::TimedOut, "t".into())
    );
    assert_eq!(
        replayed("vmess replayed request").to_string(),
        "vmess replayed request"
    );
    // 权重同 Go scenarioWeights（编号 1..10）
    let w: Vec<f64> = [
        Scenario::RealityReject,
        Scenario::TlsGarbage,
        Scenario::HandshakeReset,
        Scenario::SlowHandshake,
        Scenario::ProtocolGarbage,
        Scenario::AuthFail,
        Scenario::ReplayHit,
        Scenario::FallbackAbuse,
        Scenario::MultiPort,
        Scenario::HandshakeThrottled,
    ]
    .iter()
    .enumerate()
    .map(|(i, s)| {
        assert_eq!(*s as usize, i + 1);
        s.weight()
    })
    .collect();
    assert_eq!(w, [1.0, 1.0, 0.5, 0.5, 1.0, 2.0, 5.0, 10.0, 15.0, 0.0]);
}

#[test]
fn source_key_v4_and_v6_64() {
    let ip = |s: &str| s.parse::<IpAddr>().unwrap();
    assert_eq!(key(ip("::ffff:198.51.100.1")), ip("198.51.100.1"));
    assert_eq!(key(ip("2001:db8:1:2:aaaa::1")), ip("2001:db8:1:2::"));
    let (g, _t) = guard();
    let a = SocketAddr::new(ip("2001:db8:1:2::1"), 1);
    hit(&g, a, Scenario::AuthFail, 15);
    assert_eq!(g.level(ip("2001:db8:1:2::ffff")).0, 2, "同一 /64 共用分数");
    assert_eq!(g.level(ip("2001:db8:1:3::1")).0, 0);
}

#[test]
fn levels_decay_and_dwell() {
    let (g, t) = guard();
    let p = peer(1);
    hit(&g, p, Scenario::AuthFail, 2);
    assert_eq!(g.level(p.ip()), (0, 4.0));
    hit(&g, p, Scenario::RealityReject, 1);
    assert_eq!(g.level(p.ip()), (1, 5.0));
    hit(&g, p, Scenario::FallbackAbuse, 2);
    hit(&g, p, Scenario::ReplayHit, 1);
    assert_eq!(g.level(p.ip()), (2, 30.0));
    assert_eq!(load(&g.counters.degraded_events), 1);
    // 1 分钟后分数已低于 30，最短停留期内仍是 L2
    advance(&t, Duration::from_secs(60));
    let (lvl, score) = g.level(p.ip());
    assert!(score < 30.0 && lvl == 2, "{lvl} {score}");
    // 过了停留期按分数降级
    advance(&t, Duration::from_secs(61));
    assert_eq!(g.level(p.ip()).0, 1);
    // 半衰期 10 分钟
    let q = peer(2);
    hit(&g, q, Scenario::FallbackAbuse, 4);
    advance(&t, Duration::from_secs(600));
    let (lvl, score) = g.level(q.ip());
    assert!((score - 20.0).abs() < 1e-9 && lvl == 1, "{lvl} {score}");
    // 分数衰减到 0.5 以下且没有在途连接：条目删掉
    advance(&t, Duration::from_secs(3600));
    g.level(p.ip());
    g.level(q.ip());
    assert_eq!(g.entries(), 0);
}

#[test]
fn handshake_slots() {
    let (g, _t) = guard();
    let p = peer(3);
    let held: Vec<_> = (0..128)
        .map(|_| g.acquire_handshake(p).unwrap().unwrap())
        .collect();
    assert!(g.acquire_handshake(p).is_err());
    drop(held);
    assert_eq!(g.entries(), 0, "正常流量不在表里留东西");
    hit(&g, p, Scenario::AuthFail, 15);
    let held: Vec<_> = (0..4)
        .map(|_| g.acquire_handshake(p).unwrap().unwrap())
        .collect();
    assert!(g.acquire_handshake(p).is_err(), "L2 握手并发 4");
    assert_eq!(load(&g.counters.throttled_handshakes), 2);
    assert!(
        g.acquire_handshake(peer(4)).unwrap().is_some(),
        "别的来源不受影响"
    );
    drop(held);
    // L2 monitor：照常放行，超过 4 的只计 would_degrade
    g.set_config(with_level(L2, Mode::Monitor));
    let held: Vec<_> = (0..6)
        .map(|_| g.acquire_handshake(p).unwrap().unwrap())
        .collect();
    assert_eq!(load(&g.counters.would_degrade), 2);
    assert_eq!(load(&g.counters.throttled_handshakes), 2);
    drop(held);
}

#[test]
fn fallback_slots_and_tokens() {
    let (g, t) = guard();
    let p = peer(5);
    let held: Vec<_> = (0..32)
        .map(|_| g.acquire_fallback(p).unwrap().unwrap())
        .collect();
    assert!(g.acquire_fallback(p).is_err());
    drop(held);
    hit(&g, p, Scenario::FallbackAbuse, 4);
    let a = g.acquire_fallback(p).unwrap();
    let b = g.acquire_fallback(p).unwrap();
    assert!(g.acquire_fallback(p).is_err(), "L2 回落并发 2");
    drop((a, b));
    // 令牌桶深 4：前两个各花一个，再来两个花光，第五个没令牌
    drop(g.acquire_fallback(p).unwrap());
    drop(g.acquire_fallback(p).unwrap());
    assert!(g.acquire_fallback(p).is_err(), "令牌用完");
    advance(&t, Duration::from_secs(1));
    drop(g.acquire_fallback(p).unwrap());
    assert!(g.acquire_fallback(p).is_err(), "每秒补一个");
    assert_eq!(load(&g.counters.refused_fallbacks), 4);
}

#[test]
fn tarpit_modes_and_caps() {
    let (g, _t) = guard();
    let p = peer(6);
    hit(&g, p, Scenario::FallbackAbuse, 10);
    assert_eq!(g.level(p.ip()).0, 3);
    // 缺省 L3 monitor：不拖，只计数
    assert!(g.tarpit(p).is_none());
    assert_eq!(load(&g.counters.would_tarpit), 1);
    let mut c = with_level(L3, Mode::Enforce);
    c.max_tarpit_total = 5;
    g.set_config(c.clone());
    assert!(g.tarpit(peer(7)).is_none(), "L0 来源不拖");
    let held: Vec<_> = (0..4).map(|_| g.tarpit(p).unwrap()).collect();
    assert_eq!(held[0].0, Duration::from_secs(3));
    assert!(g.tarpit(p).is_none(), "单来源上限 4");
    let q = peer(8);
    hit(&g, q, Scenario::FallbackAbuse, 10);
    let one = g.tarpit(q).unwrap();
    assert!(g.tarpit(q).is_none(), "总上限 5");
    assert_eq!(load(&g.counters.tarpitted), 5);
    drop((held, one));
    assert!(g.tarpit(q).is_some(), "名额归还");
    // 总开关 monitor 压住 L3 enforce
    c.master = Mode::Monitor;
    g.set_config(c);
    assert!(g.tarpit(p).is_none());
    assert_eq!(load(&g.counters.would_tarpit), 2);
}

#[test]
fn good_source_is_exempt_for_seven_days() {
    let (g, t) = guard();
    g.set_config(with_level(L3, Mode::Enforce));
    let p = peer(9);
    hit(&g, p, Scenario::FallbackAbuse, 10);
    g.mark_good(p.ip());
    assert_eq!(g.level(p.ip()).0, 0);
    let held: Vec<_> = (0..200)
        .map(|_| g.acquire_handshake(p).unwrap().unwrap())
        .collect();
    let fb: Vec<_> = (0..40)
        .map(|_| g.acquire_fallback(p).unwrap().unwrap())
        .collect();
    assert!(g.tarpit(p).is_none());
    hit(&g, p, Scenario::FallbackAbuse, 10);
    assert_eq!(g.level(p.ip()).0, 0);
    drop((held, fb));
    advance(&t, Duration::from_secs(7 * 24 * 3600 + 1));
    hit(&g, p, Scenario::AuthFail, 15);
    assert_eq!(g.level(p.ip()).0, 2, "免限 7 天到期");
}

#[test]
fn udp_and_infrastructure_only_count() {
    let (g, _t) = guard();
    g.signal(peer(10), true, Scenario::AuthFail, "a");
    assert_eq!(g.entries(), 0);
    assert_eq!(load(&g.counters.udp_observed), 1);
    assert_eq!(scenario(&g, Scenario::AuthFail), 1);
    g.set_config(parse(br#"{"infrastructure":["198.51.100.0/28"]}"#).unwrap());
    g.signal(peer(11), false, Scenario::AuthFail, "a");
    assert_eq!(g.entries(), 0, "基础设施不进来源表");
    assert_eq!(scenario(&g, Scenario::AuthFail), 2);
    g.signal(peer(200), false, Scenario::AuthFail, "a");
    assert_eq!(g.entries(), 1);
}

#[test]
fn multi_port_adds_synthetic_signal() {
    let (g, t) = guard();
    let p = peer(12);
    for tag in ["a", "b", "a", "c", "d"] {
        g.signal(p, false, Scenario::ProtocolGarbage, tag);
    }
    assert_eq!(g.level(p.ip()), (1, 20.0));
    assert_eq!(scenario(&g, Scenario::MultiPort), 1);
    advance(&t, Duration::from_secs(61));
    for tag in ["e", "f", "g"] {
        g.signal(p, false, Scenario::ProtocolGarbage, tag);
    }
    assert_eq!(scenario(&g, Scenario::MultiPort), 2);
}

#[test]
fn off_does_nothing() {
    let (g, _t) = guard();
    g.set_config(Config {
        master: Mode::Off,
        ..Config::default()
    });
    let p = peer(13);
    hit(&g, p, Scenario::FallbackAbuse, 20);
    g.mark_good(p.ip());
    assert!(g.acquire_handshake(p).unwrap().is_none());
    assert!(g.acquire_fallback(p).unwrap().is_none());
    assert!(g.tarpit(p).is_none());
    assert_eq!(g.entries(), 0);
    assert_eq!(scenario(&g, Scenario::FallbackAbuse), 0);
}

#[test]
fn eviction_keeps_busy_sources() {
    let (g, _t) = guard();
    g.set_config(parse(br#"{"limits":{"max_sources":1024}}"#).unwrap());
    let p = peer(14);
    hit(&g, p, Scenario::AuthFail, 15);
    let slot = g.acquire_handshake(p).unwrap();
    for i in 0..5000u32 {
        let ip = Ipv6Addr::new(0x2001, 0xdb8, (i >> 16) as u16, i as u16, 0, 0, 0, 1);
        g.signal(
            SocketAddr::new(ip.into(), 1),
            false,
            Scenario::ProtocolGarbage,
            "",
        );
    }
    assert!(g.entries() <= 1024, "{}", g.entries());
    assert_eq!(g.level(p.ip()).0, 2, "有在途连接的条目不淘汰");
    drop(slot);
}

#[test]
fn source_fallback_and_abuse() {
    let (g, _t) = guard();
    let p = peer(15);
    let src = Source(Some((g.clone(), p)));
    let slot = src.acquire().unwrap();
    assert!(slot.is_some());
    src.abuse();
    assert_eq!(g.level(p.ip()), (1, 10.0));
    assert_eq!(scenario(&g, Scenario::FallbackAbuse), 1);
    drop(slot);
    assert!(Source::default().acquire().unwrap().is_none());
    Source::default().abuse();
}

async fn wait_for(g: &Guard, what: &str, ok: impl Fn(&Config) -> bool) {
    let deadline = Instant::now() + Duration::from_secs(5);
    while !ok(&g.config()) {
        assert!(Instant::now() < deadline, "等不到{what}：{:?}", g.config());
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
}

#[tokio::test]
async fn watcher_keeps_last_valid_config() {
    let dir = tempfile::tempdir().unwrap();
    let path = dir.path().join("defense.json");
    let (g, _t) = guard();
    g.set_config(Config {
        master: Mode::Off,
        ..Config::default()
    });
    let (p, w) = (path.clone(), g.clone());
    let task = tokio::spawn(async move { config::watch(&p, Duration::from_millis(20), w).await });
    wait_for(&g, "文件不存在用缺省", |c| *c == Config::default()).await;
    std::fs::write(&path, r#"{"mode":"monitor"}"#).unwrap();
    wait_for(&g, "读到新配置", |c| c.master == Mode::Monitor).await;
    std::fs::write(&path, r#"{"mode":"#).unwrap();
    tokio::time::sleep(Duration::from_millis(200)).await;
    assert_eq!(g.config().master, Mode::Monitor, "坏文件保留上一份");
    std::fs::write(&path, r#"{"levels":{"L3":"enforce"}}"#).unwrap();
    wait_for(&g, "修好后重读", |c| {
        c.master == Mode::Enforce && c.effective(L3) == Mode::Enforce
    })
    .await;
    std::fs::remove_file(&path).unwrap();
    wait_for(&g, "删掉回到缺省", |c| *c == Config::default()).await;
    task.abort();
}

/// 连上、发一段、等服务端关。
async fn poke(a: SocketAddr, b: &[u8]) {
    let mut c = TcpStream::connect(a).await.unwrap();
    c.write_all(b).await.unwrap();
    let mut sink = Vec::new();
    let _ = tokio::time::timeout(Duration::from_secs(2), c.read_to_end(&mut sink)).await;
}

/// 服务端是否在 `wait` 内关了连接。
async fn closed_within(c: &mut TcpStream, wait: Duration) -> bool {
    let mut b = [0u8; 16];
    matches!(
        tokio::time::timeout(wait, c.read(&mut b)).await,
        Ok(Ok(0) | Err(_))
    )
}

#[tokio::test(flavor = "multi_thread")]
async fn tls_flood_is_throttled_but_good_source_passes() {
    let cap = crate::connerr::tests::Cap::default();
    let c = rcgen::generate_simple_self_signed(vec!["example.test".into()]).unwrap();
    let raw = serde_json::json!({"tls": true, "cert_mode": "self", "cert_pem": c.cert.pem(), "key_pem": c.signing_key.serialize_pem()});
    let uuid = "0b7e4f3a-9c21-4d58-8a6e-3f1c2d4b5a69";
    let (k, a) = crate::connerr::tests::kernel(&cap, "vless", raw, uuid);
    let g = k.errs.guard().clone();
    g.set_config(Config::default());
    let me = IpAddr::V4(Ipv4Addr::LOCALHOST);
    // 不像 TLS 的首包：每条 tls_garbage 1 分，灌到 L2
    for _ in 0..100 {
        if g.level(me).0 >= 2 {
            break;
        }
        poke(a, &[0x47; 64]).await;
    }
    assert_eq!(g.level(me).0, 2);
    assert!(scenario(&g, Scenario::TlsGarbage) >= 30);
    // 占满 4 个握手名额（连上不发，服务端在等 ClientHello）
    let mut idle = Vec::new();
    for _ in 0..4 {
        idle.push(TcpStream::connect(a).await.unwrap());
    }
    tokio::time::sleep(Duration::from_millis(300)).await;
    let mut fifth = TcpStream::connect(a).await.unwrap();
    assert!(
        closed_within(&mut fifth, Duration::from_secs(2)).await,
        "第 5 个握手应被直接关"
    );
    assert!(load(&g.counters.throttled_handshakes) >= 1);
    assert!(scenario(&g, Scenario::HandshakeThrottled) >= 1);
    // 认证成功过的来源免限：同样的并发照常进握手
    g.mark_good(me);
    let mut sixth = TcpStream::connect(a).await.unwrap();
    assert!(
        !closed_within(&mut sixth, Duration::from_millis(500)).await,
        "认证成功过的来源不限"
    );
    drop((idle, fifth, sixth));
    drop(k);
}

/// REALITY 读 ClientHello 就失败的也算 reality_reject，并带上子原因（同 Go 的 RejectedError）。
#[tokio::test]
async fn reality_read_failure_is_reality_reject_with_detail() {
    use tokio::io::AsyncWriteExt;
    let (mut c, s) = tokio::io::duplex(1024);
    c.write_all(b"GET / HTTP/1.1\r\n\r\n").await.unwrap();
    c.shutdown().await.unwrap();
    let t = pdnd_reality::RealityServerTarget {
        private_key: [7; 32],
        short_ids: vec![[0; 8]],
        server_names: std::collections::HashSet::from(["a.example".to_owned()]),
        dest: "127.0.0.1:9".into(),
        max_time_diff: None,
        cipher_suites: Vec::new(),
        xver: 0,
    };
    let a = peer(1);
    let Err(e) = pdnd_reality::setup_reality_server_stream(s, &t, a, a).await else {
        panic!("应当失败");
    };
    assert_eq!(
        scenario_for(Stage::Tls, Category::Protocol, &e),
        Some(Scenario::RealityReject)
    );
    assert_eq!(
        pdnd_reality::reject_detail(&e),
        Some(pdnd_reality::RejectDetail::NotTls)
    );
}

/// h2 回落请求体撞上上行上限：照旧以错误结束，同时给来源记一次 fallback_abuse（Go uploadCapNotifier）。
#[tokio::test]
async fn h2_fallback_upload_cap_signals_abuse() {
    use http_body_util::{BodyExt, Full};
    use hyper_util::rt::{TokioExecutor, TokioIo};
    use tokio::io::AsyncReadExt;
    // 回落站点：只收不回
    let site = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = site.local_addr().unwrap().to_string();
    tokio::spawn(async move {
        while let Ok((mut c, _)) = site.accept().await {
            tokio::spawn(async move {
                let mut buf = vec![0u8; 1 << 16];
                while matches!(c.read(&mut buf).await, Ok(n) if n > 0) {}
            });
        }
    });
    let (g, _) = guard();
    let src = Source(Some((g.clone(), peer(3))));
    let (cli, srv) = tokio::io::duplex(1 << 16);
    tokio::spawn(
        async move { crate::fallback_h2::serve(srv, Vec::new(), Some(&addr), &src).await },
    );
    let (mut tx, conn) =
        hyper::client::conn::http2::handshake(TokioExecutor::new(), TokioIo::new(cli))
            .await
            .unwrap();
    tokio::spawn(conn);
    let body = Full::new(bytes::Bytes::from(vec![
        0u8;
        (crate::fallback::MAX_UPLOAD + (1 << 20))
            as usize
    ]))
    .map_err(|e| match e {})
    .boxed();
    let req = http::Request::post("https://a.example/up")
        .body(body)
        .unwrap();
    tokio::spawn(async move {
        let _ = tx.send_request(req).await;
    });
    let deadline = tokio::time::Instant::now() + Duration::from_secs(10);
    while scenario(&g, Scenario::FallbackAbuse) == 0 {
        assert!(
            tokio::time::Instant::now() < deadline,
            "没记上 fallback_abuse"
        );
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    assert_eq!(scenario(&g, Scenario::FallbackAbuse), 1);
}
