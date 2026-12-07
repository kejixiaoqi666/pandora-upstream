//! 出口：配置报错文字、block、socks5 / http 链式出站、出站组（故障转移、hash、健康）、
//! UDP 逐包复查，以及经内核的热换分流（在用连接不断）。

use std::sync::atomic::{AtomicUsize, Ordering};

use pdnd_node::{InboundConfig, Kernel, User};
use serde_json::json;
use tokio::net::{TcpListener, TcpStream, UdpSocket};

use super::group::{parse_probe, rendezvous};
use super::*;
use crate::tests_transport::{T, U1, echo, start_proto};

#[path = "plane/access_tests.rs"]
mod access_rec;
#[path = "plane/audit_tests.rs"]
mod audit;
#[path = "plane/flessout_tests.rs"]
mod fless;
#[path = "plane/hy3out_tests.rs"]
mod hy3;
#[path = "plane/lazy_tests.rs"]
mod lazy;
#[path = "plane/ssout_tests.rs"]
mod ssout;
#[path = "plane/tlsout_tests.rs"]
mod tlsout;
#[path = "plane/udp_tests.rs"]
mod udp;
#[path = "plane/udpout_tests.rs"]
mod udpout;

fn raw(v: serde_json::Value) -> Raw {
    v.as_object().unwrap().clone()
}

fn build(v: serde_json::Value) -> Result<Runtime, String> {
    Runtime::build("vless", &raw(v), None)
}

fn err(v: serde_json::Value) -> String {
    build(v).err().unwrap()
}

fn plane(v: serde_json::Value) -> Arc<Plane> {
    let p = Plane::default();
    p.set(Routing(Arc::new(build(v).unwrap())));
    Arc::new(p)
}

fn peer() -> SocketAddr {
    "127.0.0.1:40000".parse().unwrap()
}

fn domain(h: &str, port: u16) -> Target {
    Target::Domain(h.into(), port)
}

async fn ping(s: &mut (impl tokio::io::AsyncRead + tokio::io::AsyncWrite + Unpin)) {
    s.write_all(b"ping-pong").await.unwrap();
    let mut b = [0u8; 9];
    tokio::time::timeout(T, s.read_exact(&mut b))
        .await
        .expect("读超时")
        .expect("读失败");
    assert_eq!(&b, b"ping-pong");
}

/// 假上游代理：记下每次请求，握手后一律接到 `echo`（所以目标可以写解析不了的域名）。
struct Upstream {
    addr: SocketAddr,
    seen: Arc<Mutex<Vec<String>>>,
}

impl Upstream {
    fn seen(&self) -> Vec<String> {
        lock(&self.seen).clone()
    }

    fn settings(&self) -> serde_json::Value {
        json!({"server": "127.0.0.1", "server_port": self.addr.port(), "username": "u", "password": "p"})
    }
}

async fn socks_session(
    mut s: TcpStream,
    echo: SocketAddr,
    log: Arc<Mutex<Vec<String>>>,
) -> Option<()> {
    let mut h = [0u8; 2];
    s.read_exact(&mut h).await.ok()?;
    let mut methods = vec![0u8; usize::from(h[1])];
    s.read_exact(&mut methods).await.ok()?;
    let mut who = String::new();
    if methods.contains(&2) {
        s.write_all(&[5, 2]).await.ok()?;
        let mut b = [0u8; 2];
        s.read_exact(&mut b).await.ok()?;
        let mut u = vec![0u8; usize::from(b[1])];
        s.read_exact(&mut u).await.ok()?;
        let mut p = vec![0u8; usize::from(s.read_u8().await.ok()?)];
        s.read_exact(&mut p).await.ok()?;
        who = format!(
            "{}:{}@",
            String::from_utf8_lossy(&u),
            String::from_utf8_lossy(&p)
        );
        s.write_all(&[1, 0]).await.ok()?;
    } else {
        s.write_all(&[5, 0]).await.ok()?;
    }
    let mut q = [0u8; 4];
    s.read_exact(&mut q).await.ok()?;
    let host = match q[3] {
        1 => {
            let mut a = [0u8; 4];
            s.read_exact(&mut a).await.ok()?;
            IpAddr::from(a).to_string()
        }
        3 => {
            let mut name = vec![0u8; usize::from(s.read_u8().await.ok()?)];
            s.read_exact(&mut name).await.ok()?;
            String::from_utf8(name).ok()?
        }
        _ => return None,
    };
    let port = s.read_u16().await.ok()?;
    lock(&log).push(format!("{who}{host}:{port}"));
    let mut up = TcpStream::connect(echo).await.ok()?;
    s.write_all(&[5, 0, 0, 1, 0, 0, 0, 0, 0, 0]).await.ok()?;
    tokio::io::copy_bidirectional(&mut s, &mut up).await.ok()?;
    Some(())
}

async fn http_session(
    mut s: TcpStream,
    echo: SocketAddr,
    log: Arc<Mutex<Vec<String>>>,
    deny: bool,
) -> Option<()> {
    let mut head = Vec::new();
    while !head.ends_with(b"\r\n\r\n") {
        head.push(s.read_u8().await.ok()?);
    }
    let head = String::from_utf8(head).ok()?;
    let auth = head
        .lines()
        .find_map(|l| l.strip_prefix("Proxy-Authorization: "))
        .unwrap_or("-");
    lock(&log).push(format!("{}|{auth}", head.lines().next()?));
    if deny {
        s.write_all(b"HTTP/1.1 403 Forbidden\r\n\r\n").await.ok()?;
        return None;
    }
    let mut up = TcpStream::connect(echo).await.ok()?;
    s.write_all(b"HTTP/1.1 200 Connection established\r\n\r\n")
        .await
        .ok()?;
    tokio::io::copy_bidirectional(&mut s, &mut up).await.ok()?;
    Some(())
}

/// `kind`：`socks`、`http`、`http-deny`（回 403）、`dead`（接了就关）。
async fn upstream(kind: &'static str, echo: SocketAddr) -> Upstream {
    let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = l.local_addr().unwrap();
    let seen = Arc::new(Mutex::new(Vec::new()));
    let log = seen.clone();
    tokio::spawn(async move {
        while let Ok((s, _)) = l.accept().await {
            let log = log.clone();
            tokio::spawn(async move {
                match kind {
                    "socks" => socks_session(s, echo, log).await,
                    "dead" => {
                        lock(&log).push("hit".into());
                        None
                    }
                    _ => http_session(s, echo, log, kind == "http-deny").await,
                }
            });
        }
    });
    Upstream { addr, seen }
}

#[test]
fn config_errors() {
    let digest = "ab".repeat(32);
    let out = |kind: &str, settings: serde_json::Value| json!({"outbounds": [{"tag": "a", "type": kind, "settings": settings}]});
    let group = |settings: serde_json::Value| {
        json!({"outbounds": [
            {"tag": "s", "type": "socks", "settings": {"server": "192.0.2.1", "server_port": 1080}},
            {"tag": "g0", "type": "group", "settings": {"members": ["s"]}},
            {"tag": "g", "type": "group", "settings": settings},
        ]})
    };
    let many: Vec<String> = (0..17).map(|i| format!("m{i}")).collect();
    for (cfg, want) in [
        (json!({"outbounds": 1}), "outbounds 必须是数组".to_owned()),
        (json!({"routes": {}}), "routes 必须是数组".into()),
        (json!({"final": 1}), "final 必须是字符串".into()),
        (json!({"outbounds": [1]}), "outbounds[0] 必须是对象".into()),
        (
            json!({"outbounds": [{"tag": "a"}]}),
            "outbounds[0] 缺少 tag/type".into(),
        ),
        (
            out("socks", json!(1)),
            "outbounds[0].settings 必须是对象".into(),
        ),
        (
            json!({"outbounds": [{"tag": "direct", "type": "direct"}]}),
            "出站标签 \"direct\" 重复或覆盖内建出站".into(),
        ),
        (
            out("socks", json!({})),
            "创建出站 \"a\": 缺少 server".into(),
        ),
        (
            out("socks", json!({"server": "x.test", "server_port": 0})),
            "创建出站 \"a\": server_port 0 不合法".into(),
        ),
        (
            out("direct", json!({"send_through": 1})),
            "创建出站 \"a\": send_through 必须是字符串".into(),
        ),
        (
            out("direct", json!({"send_through": "x"})),
            "创建出站 \"a\": send_through 不是 IP 地址: \"x\"".into(),
        ),
        (
            out("direct", json!({"send_through": "0.0.0.0"})),
            "创建出站 \"a\": send_through 不能是通配或组播地址: \"0.0.0.0\"".into(),
        ),
        (json!({"routes": [1]}), "routes[0] 必须是对象".into()),
        (json!({"routes": [{}]}), "routes[0] 缺少 outbound".into()),
        (
            json!({"routes": [{"outbound": "direct", "matcher": 1}]}),
            "routes[0].matcher 必须是对象".into(),
        ),
        (
            json!({"routes": [{"outbound": "direct", "audit": 0}]}),
            "routes[0].audit 必须是正整数".into(),
        ),
        (
            json!({"routes": [{"outbound": "nope"}]}),
            "严格编译路由: 第 1 条规则指向不存在的出站 \"nope\"".into(),
        ),
        (
            json!({"routes": [{"outbound": "block", "matcher": {"geo": 1}}]}),
            "严格编译路由: 第 1 条规则: 不认识的匹配器 \"geo\"".into(),
        ),
        (
            json!({"final": "nope"}),
            "严格编译路由: 最终出站 \"nope\" 不存在".into(),
        ),
        (json!({"rule_sets": 1}), "rule_sets 必须是对象".into()),
        (
            json!({"rule_sets": {"cn": "abc"}}),
            "rule_sets 的 \"cn\" 必须是规则集摘要（64 位小写 hex）".into(),
        ),
        (
            json!({"rule_sets": {"cn": digest}}),
            "规则集 \"cn\"（abababababab）的内容还没有下发".into(),
        ),
        (group(json!({})), "出站组 \"g\" 缺少 members".into()),
        (
            group(json!({"members": many})),
            "出站组 \"g\" 成员超过 16 个".into(),
        ),
        (
            group(json!({"members": ["s", "s"]})),
            "出站组 \"g\" 的成员为空或重复".into(),
        ),
        (
            group(json!({"members": ["block"]})),
            "出站组 \"g\" 的成员 \"block\" 不是可用的普通出站".into(),
        ),
        (
            group(json!({"members": ["g0"]})),
            "出站组 \"g\" 的成员 \"g0\" 不是可用的普通出站".into(),
        ),
        (
            group(json!({"members": ["s"], "strategy": "rr"})),
            "出站组 \"g\" 的 strategy \"rr\" 不支持（fallback / hash）".into(),
        ),
        (
            group(json!({"members": ["s"], "probe_url": "https://x.test/"})),
            "出站组 \"g\" 的 probe_url: 须是 http://主机[:端口]/路径".into(),
        ),
        (
            group(json!({"members": ["s"], "probe_interval_s": 4})),
            "出站组 \"g\" 的 probe_interval_s 须是 5–600 的整数".into(),
        ),
    ] {
        assert_eq!(err(cfg), want);
    }
    assert!(
        err(out("wireguard", json!({})))
            .starts_with("创建出站 \"a\": 不支持的出站类型 \"wireguard\"")
    );
    assert!(err(out("direct", json!({"domain_strategy": "fastest"}))).contains("domain_strategy"));
    // 合法的整份配置
    build(json!({
        "outbounds": [
            {"tag": "v6", "type": "direct", "settings": {"domain_strategy": "prefer_ipv6", "send_through": "192.0.2.7"}},
            {"tag": "s", "type": "SOCKS5", "settings": {"server": "[2001:db8::1]", "server_port": "1080"}},
            {"tag": "g", "type": "group", "settings": {"members": ["s", "v6", "direct"], "strategy": "hash", "probe_interval_s": 5}},
        ],
        "routes": [{"matcher": {"port": 25}, "outbound": "block", "audit": 3}, {"outbound": "g"}],
        "final": " g ",
    }))
    .unwrap();
}

#[test]
fn rule_set_store() {
    let digest = "cd".repeat(32);
    assert!(
        put_rule_set("xyz", b"{}")
            .unwrap_err()
            .contains("64 位小写 hex")
    );
    assert!(
        put_rule_set(&digest, b"[]")
            .unwrap_err()
            .starts_with("规则集不是合法的 JSON 对象")
    );
    put_rule_set(&digest, br#"{"domain_suffix":["blocked.test"]}"#).unwrap();
    let rt = build(json!({
        "rule_sets": {"bad": digest},
        "routes": [{"matcher": {"rule_set": "bad"}, "outbound": "block"}],
    }))
    .unwrap();
    let m = meta("vless", peer(), "tcp", &domain("a.blocked.test", 443), 0);
    assert_eq!(rt.core.engine.select(&m), "block");
    let m = meta("vless", peer(), "tcp", &domain("ok.test", 443), 0);
    assert_eq!(rt.core.engine.select(&m), "direct");
}

#[test]
fn probe_urls() {
    let p = parse_probe("http://cp.test/generate_204").unwrap();
    assert_eq!(
        (p.dest, p.host.as_str(), p.path.as_str()),
        (domain("cp.test", 80), "cp.test", "/generate_204")
    );
    let p = parse_probe("http://192.0.2.1:8080").unwrap();
    assert_eq!(
        (p.dest, p.path.as_str()),
        (Target::Ip("192.0.2.1:8080".parse().unwrap()), "/")
    );
    let p = parse_probe("http://[2001:db8::1]:81/x?y=1").unwrap();
    assert_eq!(
        (p.dest, p.host.as_str(), p.path.as_str()),
        (
            Target::Ip("[2001:db8::1]:81".parse().unwrap()),
            "[2001:db8::1]:81",
            "/x?y=1"
        )
    );
    let p = parse_probe("http://[2001:db8::1]?q").unwrap();
    assert_eq!(
        (p.dest, p.path.as_str()),
        (Target::Ip("[2001:db8::1]:80".parse().unwrap()), "/?q")
    );
    for bad in [
        "https://x.test/",
        "http://",
        "http:///x",
        "http://u@x.test/",
        "http://[::1/x",
    ] {
        assert_eq!(
            parse_probe(bad).err(),
            Some("须是 http://主机[:端口]/路径"),
            "{bad}"
        );
    }
    assert_eq!(parse_probe("http://x.test:0/").err(), Some("端口不合法"));
    assert_eq!(
        parse_probe("http://x.test:99999/").err(),
        Some("端口不合法")
    );
}

#[test]
fn health_thresholds() {
    let h = Health::default();
    // 连续 3 次失败才下线，中间一次成功就重新数
    for ok in [false, false, true, false, false] {
        h.report(ok);
        assert!(!h.is_down());
    }
    h.report(false);
    assert!(h.is_down());
    // 下线后连续 2 次成功才恢复
    for ok in [true, false, true] {
        h.report(ok);
        assert!(h.is_down());
    }
    h.report(true);
    assert!(!h.is_down());
}

#[tokio::test(flavor = "multi_thread")]
async fn direct_block_and_source_rules() {
    let e = echo().await;
    let t = Target::Ip(e);
    let mut s = Plane::default().dial_tcp(1, peer(), &t).await.unwrap();
    ping(&mut s).await;
    let p = plane(json!({"final": "block"}));
    let got = p.dial_tcp(1, peer(), &t).await.unwrap_err();
    assert_eq!(
        (got.kind(), got.to_string().as_str()),
        (io::ErrorKind::PermissionDenied, "目标被规则拒绝")
    );
    // 来源网段与入站协议条件
    let p = plane(json!({"routes": [
        {"matcher": {"protocol": "trojan"}, "outbound": "block"},
        {"matcher": {"source_ip_cidr": "192.0.2.0/24"}, "outbound": "block"},
    ]}));
    ping(&mut p.dial_tcp(1, peer(), &t).await.unwrap()).await;
    assert!(
        p.dial_tcp(1, "192.0.2.5:1".parse().unwrap(), &t)
            .await
            .is_err()
    );
    let trojan = Plane::default();
    let rt = Runtime::build(
        "trojan",
        &raw(json!({"routes": [{"matcher": {"protocol": "trojan"}, "outbound": "block"}]})),
        None,
    );
    trojan.set(Routing(Arc::new(rt.unwrap())));
    assert!(trojan.dial_tcp(1, peer(), &t).await.is_err());
}

#[tokio::test(flavor = "multi_thread")]
async fn socks_and_http_chain() {
    let e = echo().await;
    let (socks, http, deny) = (
        upstream("socks", e).await,
        upstream("http", e).await,
        upstream("http-deny", e).await,
    );
    let anon = upstream("socks", e).await;
    let p = plane(json!({
        "outbounds": [
            {"tag": "s", "type": "socks5", "settings": socks.settings()},
            {"tag": "anon", "type": "socks", "settings": {"server": "127.0.0.1", "server_port": anon.addr.port()}},
            {"tag": "h", "type": "http", "settings": http.settings()},
            {"tag": "deny", "type": "http", "settings": {"server": "127.0.0.1", "server_port": deny.addr.port()}},
        ],
        "routes": [
            {"matcher": {"domain_suffix": "via-socks.test"}, "outbound": "s"},
            {"matcher": {"port": 8443}, "outbound": "h"},
            {"matcher": {"port": 9443}, "outbound": "deny"},
            {"matcher": {"ip_cidr": "198.51.100.0/24"}, "outbound": "anon"},
        ],
    }));
    // 域名原样交给上游代理（不在本机解析）
    ping(
        &mut p
            .dial_tcp(1, peer(), &domain("a.via-socks.test", 443))
            .await
            .unwrap(),
    )
    .await;
    assert_eq!(socks.seen(), ["u:p@a.via-socks.test:443"]);
    ping(
        &mut p
            .dial_tcp(1, peer(), &Target::Ip("198.51.100.7:80".parse().unwrap()))
            .await
            .unwrap(),
    )
    .await;
    assert_eq!(anon.seen(), ["198.51.100.7:80"]);
    ping(
        &mut p
            .dial_tcp(1, peer(), &domain("x.test", 8443))
            .await
            .unwrap(),
    )
    .await;
    assert_eq!(http.seen(), ["CONNECT x.test:8443 HTTP/1.1|Basic dTpw"]);
    let got = p
        .dial_tcp(1, peer(), &domain("x.test", 9443))
        .await
        .unwrap_err();
    assert_eq!(got.to_string(), "上游拒绝 CONNECT: 403 Forbidden");
    assert_eq!(deny.seen(), ["CONNECT x.test:9443 HTTP/1.1|-"]);
    // 没命中规则的照常直连
    ping(&mut p.dial_tcp(1, peer(), &Target::Ip(e)).await.unwrap()).await;
}

#[tokio::test(flavor = "multi_thread")]
async fn group_fallback() {
    let e = echo().await;
    let (dead, live) = (upstream("dead", e).await, upstream("socks", e).await);
    let p = plane(json!({
        "outbounds": [
            {"tag": "dead", "type": "socks", "settings": dead.settings()},
            {"tag": "live", "type": "socks", "settings": live.settings()},
            {"tag": "g", "type": "group", "settings": {"members": ["dead", "live"]}},
            {"tag": "alldead", "type": "group", "settings": {"members": ["dead"]}},
        ],
        "routes": [{"matcher": {"port": 1}, "outbound": "alldead"}],
        "final": "g",
    }));
    let t = domain("x.test", 443);
    // 第一成员拨不通：同一次连接里立刻换下一个
    for _ in 0..3 {
        ping(&mut p.dial_tcp(1, peer(), &t).await.unwrap()).await;
    }
    assert_eq!((dead.seen().len(), live.seen().len()), (3, 3));
    // 连续 3 次失败后第一成员下线：不再先试它
    let core = p.current().core.clone();
    let first = |tag: &str| core.groups[tag].order(1)[0].0.clone();
    assert_eq!(first("g"), "live");
    ping(&mut p.dial_tcp(1, peer(), &t).await.unwrap()).await;
    assert_eq!((dead.seen().len(), live.seen().len()), (3, 4));
    // 健康输出：按组、成员配置顺序；同一成员在两个组里共用一份健康
    let rows = |p: &Plane| -> Vec<(String, String, bool)> {
        p.group_health()
            .into_iter()
            .map(|r| (r.group, r.member, r.up))
            .collect()
    };
    let row = |g: &str, m: &str, up| (g.to_owned(), m.to_owned(), up);
    assert_eq!(
        rows(&p),
        [
            row("g", "dead", false),
            row("g", "live", true),
            row("alldead", "dead", false)
        ]
    );
    assert!(Plane::default().group_health().is_empty());
    // 全部下线仍按顺序尝试，报最后一个成员的错
    let got = p
        .dial_tcp(1, peer(), &domain("x.test", 1))
        .await
        .unwrap_err();
    assert!(got.to_string().starts_with("socks5 握手: "), "{got}");
    assert_eq!(dead.seen().len(), 4);
    // 恢复：连续 2 次成功
    let h = &core.groups["g"].members[0].1;
    h.report(true);
    assert_eq!(first("g"), "live");
    h.report(true);
    assert_eq!(first("g"), "dead");
}

#[test]
fn group_hash_is_stable() {
    let member = |t: &str| json!({"tag": t, "type": "socks", "settings": {"server": "192.0.2.1", "server_port": 1080}});
    let rt = build(json!({"outbounds": [
        member("s1"), member("s2"), member("s3"),
        {"tag": "g3", "type": "group", "settings": {"members": ["s1", "s2", "s3"], "strategy": "hash"}},
        {"tag": "g2", "type": "group", "settings": {"members": ["s1", "s2"], "strategy": "hash"}},
    ]}))
    .unwrap();
    let pick = |g: &str, user: i64| rt.core.groups[g].order(user)[0].0.clone();
    let mut count = HashMap::<String, usize>::new();
    for user in 1..=300 {
        let m = pick("g3", user);
        assert_eq!(m, pick("g3", user), "同一用户每次选同一个");
        // 少一个成员：原来不在它上面的用户不动
        if m != "s3" {
            assert_eq!(m, pick("g2", user));
        }
        *count.entry(m).or_default() += 1;
    }
    assert!(
        count.values().all(|&n| n > 60) && count.len() == 3,
        "{count:?}"
    );
    // 与 Go 版同一个算法（FNV-1a 64 + splitmix64 收尾）
    assert_eq!(rendezvous(0, ""), {
        let mut h: u64 = 14_695_981_039_346_656_037;
        for _ in 0..8 {
            h = h.wrapping_mul(1_099_511_628_211);
        }
        h ^= h >> 30;
        h = h.wrapping_mul(0xbf58_476d_1ce4_e5b9);
        h ^= h >> 27;
        h = h.wrapping_mul(0x94d0_49bb_1331_11eb);
        h ^ (h >> 31)
    });
    // 下线的成员排到后面
    rt.core.groups["g3"].members.iter().for_each(|m| {
        if m.0 == pick("g3", 7) {
            (0..3).for_each(|_| m.1.report(false));
        }
    });
    assert_ne!(
        rt.core.groups["g3"].order(7).last().unwrap().0,
        pick("g3", 7)
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn group_probe_marks_members() {
    let e = echo().await;
    // 回显服务不会回 204：探测失败 3 次后成员下线
    let live = upstream("socks", e).await;
    let rt = Runtime::build(
        "vless",
        &raw(json!({"outbounds": [
            {"tag": "s", "type": "socks", "settings": live.settings()},
            {"tag": "g", "type": "group", "settings": {"members": ["s"], "probe_url": "http://probe.test/x"}},
        ]})),
        None,
    )
    .unwrap();
    let g = &rt.core.groups["g"];
    assert!(!rt.core.probe_once("s", &g.probe).await);
    assert_eq!(live.seen(), ["u:p@probe.test:80"]);
    // 回 204 的目标：探测通过
    let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let a = l.local_addr().unwrap();
    let hits = Arc::new(AtomicUsize::new(0));
    let n = hits.clone();
    tokio::spawn(async move {
        while let Ok((mut s, _)) = l.accept().await {
            let mut head = Vec::new();
            while !head.ends_with(b"\r\n\r\n") {
                let Ok(b) = s.read_u8().await else { break };
                head.push(b);
            }
            if head.starts_with(b"GET /generate_204 HTTP/1.1\r\nHost: 127.0.0.1:") {
                n.fetch_add(1, Ordering::Relaxed);
            }
            let _ = s.write_all(b"HTTP/1.1 204 No Content\r\n\r\n").await;
        }
    });
    let p = parse_probe(&format!("http://{a}/generate_204")).unwrap();
    assert!(rt.core.probe_once("direct", &p).await);
    assert_eq!(hits.load(Ordering::Relaxed), 1);
}

fn user1() -> User {
    User {
        id: 1,
        uuid: U1.into(),
        ..User::default()
    }
}

fn socks_cfg(port: u16, v: serde_json::Value) -> InboundConfig {
    InboundConfig {
        tag: "tr".into(),
        listen: "127.0.0.1".into(),
        protocol: "socks".into(),
        port,
        raw: raw(v),
    }
}

/// 经 socks 入站连 `to`，返回连接与应答码。
async fn via_socks(inbound: SocketAddr, cmd: u8, to: SocketAddr) -> (TcpStream, Vec<u8>) {
    let mut s = TcpStream::connect(inbound).await.unwrap();
    let mut m = vec![5, 1, 2, 1, U1.len() as u8];
    m.extend_from_slice(U1.as_bytes());
    m.push(U1.len() as u8);
    m.extend_from_slice(U1.as_bytes());
    m.extend_from_slice(&[5, cmd, 0]);
    Target::write_addr(to, &mut m);
    s.write_all(&m).await.unwrap();
    let mut head = [0u8; 4];
    tokio::time::timeout(T, s.read_exact(&mut head))
        .await
        .unwrap()
        .unwrap();
    assert_eq!(head, [5, 2, 1, 0], "认证通过");
    let mut reply = vec![0u8; 10];
    let n = tokio::time::timeout(T, s.read(&mut reply))
        .await
        .unwrap()
        .unwrap_or(0);
    reply.truncate(n);
    (s, reply)
}

#[tokio::test(flavor = "multi_thread")]
async fn kernel_hot_swaps_routing() {
    let e = echo().await;
    let (mut k, a) = start_proto("socks", json!({}));
    let (mut c1, r) = via_socks(a, 1, e).await;
    assert_eq!(r.get(1), Some(&0));
    ping(&mut c1).await;
    // 只改分流：在用的连接不断，新连接按新规则
    k.apply_inbound_with_users(&socks_cfg(a.port(), json!({"final": "block"})), &[user1()])
        .unwrap();
    ping(&mut c1).await;
    let (_, r) = via_socks(a, 1, e).await;
    assert_ne!(r.get(1), Some(&0), "新连接应被 block 拒绝");
    // 写错的分流整表拒绝，旧分流与连接都保留
    let bad = k
        .apply_inbound_with_users(&socks_cfg(a.port(), json!({"final": "nope"})), &[user1()])
        .unwrap_err();
    assert!(
        bad.previous_preserved && bad.message.contains("最终出站 \"nope\" 不存在"),
        "{}",
        bad.message
    );
    ping(&mut c1).await;
    let (_, r) = via_socks(a, 1, e).await;
    assert_ne!(r.get(1), Some(&0));
    // 按规则放行一部分
    let rules = json!({"final": "block", "routes": [{"matcher": {"port": e.port()}, "outbound": "direct"}]});
    k.apply_inbound_with_users(&socks_cfg(a.port(), rules.clone()), &[user1()])
        .unwrap();
    let (mut c2, r) = via_socks(a, 1, e).await;
    assert_eq!(r.get(1), Some(&0));
    ping(&mut c2).await;
    ping(&mut c1).await;
    // 别的键也变了：照旧整代重建，旧连接断开
    let mut other = rules;
    other["network"] = json!("udp");
    k.apply_inbound_with_users(&socks_cfg(a.port(), other), &[user1()])
        .unwrap();
    let mut b = [0u8; 1];
    let n = tokio::time::timeout(T, c1.read(&mut b))
        .await
        .unwrap()
        .unwrap_or(0);
    assert_eq!(n, 0, "整代重建后旧连接应断开");
    let (mut c3, r) = via_socks(a, 1, e).await;
    assert_eq!(r.get(1), Some(&0));
    ping(&mut c3).await;
}

#[tokio::test(flavor = "multi_thread")]
async fn kernel_udp_follows_routing() {
    crate::set_block_private_destinations(false);
    let mut echoes = Vec::new();
    for _ in 0..2 {
        let u = UdpSocket::bind("127.0.0.1:0").await.unwrap();
        echoes.push(u.local_addr().unwrap());
        tokio::spawn(async move {
            let mut b = [0u8; 2048];
            while let Ok((n, from)) = u.recv_from(&mut b).await {
                let _ = u.send_to(&b[..n], from).await;
            }
        });
    }
    let (open, shut) = (echoes[0], echoes[1]);
    let (_k, a) = start_proto(
        "socks",
        json!({"network": "udp", "routes": [{"matcher": {"port": shut.port()}, "outbound": "block"}]}),
    );
    let (_ctl, r) = via_socks(a, 3, "0.0.0.0:0".parse().unwrap()).await;
    assert_eq!(r[..4], [5, 0, 0, 1]);
    let relay = SocketAddr::new(a.ip(), u16::from_be_bytes([r[8], r[9]]));
    let c = UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let send = |to: SocketAddr, msg: &'static [u8]| {
        let mut d = vec![0, 0, 0];
        Target::write_addr(to, &mut d);
        d.extend_from_slice(msg);
        d
    };
    let mut b = [0u8; 2048];
    // 被拦的目标：包被丢，不影响同一会话里别的目标
    c.send_to(&send(shut, b"blocked"), relay).await.unwrap();
    c.send_to(&send(open, b"hello"), relay).await.unwrap();
    let (n, _) = tokio::time::timeout(T, c.recv_from(&mut b))
        .await
        .unwrap()
        .unwrap();
    assert_eq!(&b[..n], send(open, b"hello"));
    c.send_to(&send(shut, b"blocked"), relay).await.unwrap();
    let quiet = tokio::time::timeout(Duration::from_millis(300), c.recv_from(&mut b)).await;
    assert!(quiet.is_err(), "被拦目标不应有回包");
}
