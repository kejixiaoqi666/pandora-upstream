//! 审计命中计数：建上游处计一次（不论成败）、嗅探过的按嗅探后的结果、账号未知不计；
//! UDP 每次定出站计、复查不计；经内核按入站分开取、只换分流照常计到同一入站。

use pdnd_node::AuditHit;

use super::*;
use crate::audit::{AuditSink, AuditStore};
use crate::plane::Upstream as Up;
use crate::sniff::tests::{client_hello, two_initials};

/// 挂了审计计数（入站 tag 为 "in"）的出口。
fn audited(v: serde_json::Value) -> (Arc<Plane>, Arc<AuditStore>) {
    let store = Arc::new(AuditStore::default());
    let mut rt = build(v).unwrap();
    rt.audit = Some(AuditSink::new(&store, "in"));
    let p = Plane::default();
    p.set(Routing(Arc::new(rt)));
    (Arc::new(p), store)
}

/// 取走计数：(账号, 编号, 次数)。
fn hits(store: &AuditStore) -> Vec<(i64, i64, u64)> {
    store
        .take("in")
        .iter()
        .map(|h| (h.uid, h.audit_id, h.hits))
        .collect()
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
async fn tcp_counts_at_dial_and_after_sniff() {
    let e = echo().await;
    let (p, store) = audited(json!({"routes": [
        {"matcher": {"port": 25}, "outbound": "block", "audit": 12},
        {"matcher": {"domain_suffix": "aud.test"}, "outbound": "block", "audit": 7},
        {"matcher": {"domain_suffix": "ok.test"}, "outbound": "direct", "audit": 8},
    ]}));
    // 拨号前计，被拦也计；账号未知不计
    assert!(p.dial_tcp(5, peer(), &ip("192.0.2.1:25")).await.is_err());
    assert!(p.dial_tcp(0, peer(), &ip("192.0.2.1:25")).await.is_err());
    // 目标是 IP、规则看域名：按嗅探出的 SNI 计
    let t = Target::Ip(e);
    let mut s = p.dial_tcp(5, peer(), &t).await.unwrap();
    assert_eq!(
        roundtrip(&mut s, &client_hello("x.aud.test", 0)).await,
        None
    );
    let hello = client_hello("a.ok.test", 0);
    let mut s = p.dial_tcp(5, peer(), &t).await.unwrap();
    assert_eq!(roundtrip(&mut s, &hello).await.as_deref(), Some(&hello[..]));
    // 嗅探后哪条也没中：不计
    let hello = client_hello("plain.example", 0);
    let mut s = p.dial_tcp(5, peer(), &t).await.unwrap();
    assert_eq!(roundtrip(&mut s, &hello).await.as_deref(), Some(&hello[..]));
    assert_eq!(hits(&store), [(5, 7, 1), (5, 8, 1), (5, 12, 1)]);
    assert!(hits(&store).is_empty(), "取出即清零");
}

#[test]
fn udp_counts_each_decision() {
    let (p, store) = audited(json!({"routes": [
        {"matcher": {"port": 53}, "outbound": "block", "audit": 3},
        {"matcher": {"port": 443}, "outbound": "direct", "audit": 9},
    ]}));
    let g = p.udp_gate(5, peer());
    // 被拦：会话仍算没建，下一个包重新定、再计一次
    assert!(g.admit(&ip("1.1.1.1:53"), b"q").is_empty());
    assert!(g.admit(&ip("1.1.1.1:53"), b"q").is_empty());
    // 定下会话计一次；之后同一目标与别的目标的复查不计
    assert!(!g.admit(&ip("1.1.1.1:443"), b"q").is_empty());
    assert!(!g.admit(&ip("1.1.1.1:443"), b"q").is_empty());
    assert!(!g.admit(&ip("8.8.8.8:443"), b"q").is_empty());
    // 目标固定的会话：建上游前问的那一次也是定出站
    let g = p.udp_gate(6, peer());
    assert!(!g.allows(&ip("1.1.1.1:53")));
    assert!(g.allows(&ip("1.1.1.1:443")));
    assert!(!g.admit(&ip("1.1.1.1:443"), b"q").is_empty());
    // 账号未知不计
    assert!(
        p.udp_gate(0, peer())
            .admit(&ip("1.1.1.1:53"), b"q")
            .is_empty()
    );
    assert_eq!(hits(&store), [(5, 3, 2), (5, 9, 1), (6, 3, 1), (6, 9, 1)]);

    // QUIC：按跨两个 Initial 的 SNI 计，认全之前不计
    let (p, store) = audited(json!({"routes": [
        {"matcher": {"domain_suffix": "q.test"}, "outbound": "block", "audit": 4},
    ]}));
    let g = p.udp_gate(5, peer());
    let [a, b] = two_initials(1, "a.q.test");
    let t = ip("1.1.1.1:443");
    assert!(g.admit(&t, &a).is_empty());
    assert!(hits(&store).is_empty());
    assert!(g.admit(&t, &b).is_empty());
    assert_eq!(hits(&store), [(5, 4, 1)]);
}

#[tokio::test(flavor = "multi_thread")]
async fn kernel_counts_per_inbound() {
    let e = echo().await;
    let rules =
        |id: i64| json!({"routes": [{"matcher": {"port": 25}, "outbound": "block", "audit": id}]});
    let (mut k, a) = start_proto("socks", rules(12));
    let blocked: SocketAddr = "192.0.2.1:25".parse().unwrap();
    let (_, r) = via_socks(a, 1, blocked).await;
    assert_ne!(r.get(1), Some(&0), "被规则拒绝");
    let (mut c, r) = via_socks(a, 1, e).await;
    assert_eq!(r.get(1), Some(&0));
    ping(&mut c).await;
    let one = |audit_id| AuditHit {
        uid: 1,
        audit_id,
        hits: 1,
    };
    assert_eq!(k.take_audit_hits("tr"), [one(12)]);
    assert!(k.take_audit_hits("tr").is_empty(), "取出即清零");
    assert!(k.take_audit_hits("other").is_empty());
    // 只改分流（原地热换）：照常计到同一个入站
    k.apply_inbound_with_users(&socks_cfg(a.port(), rules(13)), &[user1()])
        .unwrap();
    let (_, r) = via_socks(a, 1, blocked).await;
    assert_ne!(r.get(1), Some(&0));
    assert_eq!(k.take_audit_hits("tr"), [one(13)]);
}
