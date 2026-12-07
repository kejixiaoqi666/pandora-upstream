use super::session::*;
use super::*;
use serde_json::json;
use std::sync::Mutex;

fn cfg(v: serde_json::Value) -> Config {
    Config::parse(v.as_object().unwrap()).unwrap()
}

fn req(method: Method, uri: &str) -> Request<()> {
    Request::builder().method(method).uri(uri).body(()).unwrap()
}

#[test]
fn parse_defaults_and_errors() {
    let c = cfg(json!({"path": "x?ed=1"}));
    assert_eq!(c.path, "/x/?ed=1");
    assert_eq!(c.base_path(), "/x");
    assert_eq!(
        (c.mode, c.max_post, c.max_buffered_posts),
        (Mode::Auto, 1_000_000, 30)
    );
    assert_eq!(cfg(json!({})).path, "/");
    let e = |v: serde_json::Value| Config::parse(v.as_object().unwrap()).unwrap_err();
    assert!(e(json!({"mode": "bogus"})).contains("mode"));
    assert!(e(json!({"uplink_http_method": "GET"})).contains("GET"));
    assert!(e(json!({"sc_max_each_post_bytes": {"from": 5, "to": 1}})).contains("范围"));
    assert!(e(json!({"session_placement": "body"})).contains("session_placement"));
    assert!(e(json!({"headers": {"a": 1}})).contains("字符串"));
    assert!(e(json!({"server_max_header_bytes": 10})).contains("超出"));
    assert!(e(json!({"sc_max_buffered_posts": 0})).contains("positive"));
    assert!(
        Config::parse(
            json!({"sc_max_buffered_posts": 0, "mode": "stream-one"})
                .as_object()
                .unwrap()
        )
        .is_ok()
    );
}

#[test]
fn classify_auto() {
    let c = cfg(json!({"path": "/p"}));
    let k = |m: Method, u: &str| c.classify(&req(m, u));
    assert_eq!(
        k(Method::POST, "/p").unwrap(),
        (Kind::Duplex, String::new(), String::new())
    );
    assert_eq!(k(Method::POST, "/p/").unwrap().0, Kind::Duplex);
    assert_eq!(
        k(Method::GET, "/p/abc").unwrap(),
        (Kind::Downlink, "abc".into(), String::new())
    );
    assert_eq!(k(Method::POST, "/p/abc").unwrap().0, Kind::StreamUp);
    assert_eq!(
        k(Method::POST, "/p/abc/7").unwrap(),
        (Kind::Packet, "abc".into(), "7".into())
    );
    assert_eq!(k(Method::POST, "/p/abc/x").unwrap_err(), XErr::Bad);
    assert_eq!(
        k(Method::PUT, "/p/abc/1").unwrap_err(),
        XErr::MethodNotAllowed
    );
    assert!(!c.path_matches("/px"));
    assert!(c.path_matches("/p/a"));
}

#[test]
fn classify_modes_and_placements() {
    let su = cfg(json!({"mode": "stream-up"}));
    assert_eq!(
        su.classify(&req(Method::POST, "/s/1")).unwrap_err(),
        XErr::Bad
    );
    let one = cfg(json!({"mode": "stream-one"}));
    assert_eq!(
        one.classify(&req(Method::POST, "/s/1")).unwrap().0,
        Kind::Duplex
    );
    assert_eq!(
        one.classify(&req(Method::GET, "/")).unwrap_err(),
        XErr::MethodNotAllowed
    );
    let pu = cfg(json!({"mode": "packet-up"}));
    assert_eq!(
        pu.classify(&req(Method::GET, "/s")).unwrap().0,
        Kind::Downlink
    );
    assert_eq!(
        pu.classify(&req(Method::POST, "/s")).unwrap_err(),
        XErr::Bad
    );
    assert_eq!(pu.downlink_grace(), RECONNECT_GRACE);
    // 会话与序号放查询串 / 请求头 / Cookie
    let q =
        cfg(json!({"session_placement": "query", "seq_placement": "header", "seq_key": "x-seq"}));
    let mut r = req(Method::POST, "/?session=a%20b");
    r.headers_mut()
        .insert("x-seq", HeaderValue::from_static("3"));
    assert_eq!(
        q.classify(&r).unwrap(),
        (Kind::Packet, "a b".into(), "3".into())
    );
    let ck = cfg(json!({"session_placement": "cookie"}));
    let mut r = req(Method::GET, "/");
    r.headers_mut().insert(
        http::header::COOKIE,
        HeaderValue::from_static("x=1; session=\"zz\""),
    );
    assert_eq!(
        ck.classify(&r).unwrap(),
        (Kind::Downlink, "zz".into(), String::new())
    );
    assert!(ck.uses_cookies());
}

#[test]
fn decode_helpers() {
    assert_eq!(percent_decode("a%2Fb%zz%4", false), "a/b%zz%4");
    assert_eq!(percent_decode("a+b", true), "a b");
    assert_eq!(query_get("x=1&k=v%21", "k").as_deref(), Some("v!"));
}

#[tokio::test]
async fn queue_orders_dedups_and_budgets() {
    let q = Queue::new(3);
    q.push(1, Bytes::from_static(b"b")).unwrap();
    q.push(1, Bytes::from_static(b"b")).unwrap();
    assert_eq!(q.push(1, Bytes::from_static(b"x")).unwrap_err(), XErr::Bad);
    q.push(0, Bytes::from_static(b"a")).unwrap();
    let pop = || std::future::poll_fn(|cx| q.poll_pop(cx));
    assert_eq!(pop().await.unwrap().unwrap(), "a");
    assert_eq!(pop().await.unwrap().unwrap(), "b");
    // 已读走的序号重发无害
    q.push(0, Bytes::from_static(b"zz")).unwrap();
    q.push(3, Bytes::new()).unwrap();
    q.push(4, Bytes::new()).unwrap();
    q.push(5, Bytes::new()).unwrap();
    assert_eq!(q.push(6, Bytes::new()).unwrap_err(), XErr::Capacity);
    q.close(true);
    // 序号 2 没来：关了之后读不到后面的，按结束处理
    assert_eq!(pop().await.unwrap(), None);
    // 未认证预算
    let b = Arc::new(Budget {
        used: Mutex::new(0),
        limit: 10,
    });
    let q = Queue::new(10);
    q.use_budget(b.clone(), 6);
    q.push(1, Bytes::from_static(b"12345")).unwrap();
    assert_eq!(
        q.push(2, Bytes::from_static(b"12")).unwrap_err(),
        XErr::Capacity
    );
    assert_eq!(*lock(&b.used), 5);
    q.leave_budget();
    assert_eq!(*lock(&b.used), 0);
    q.push(2, Bytes::from_static(b"1234567")).unwrap();
    q.discard();
    assert_eq!(lock(&q.st).bytes, 0);
}

#[tokio::test]
async fn broker_limits_conflict_and_reap() {
    let b = Broker::new(&cfg(
        json!({"sc_max_each_post_bytes": {"from": 10, "to": 10}}),
    ));
    let (s, created) = b.open("a").unwrap();
    assert!(created);
    assert!(!b.open("a").unwrap().1);
    assert_eq!(b.open("").err(), Some(XErr::Bad));
    s.claim(Kind::StreamUp).unwrap();
    assert_eq!(s.claim(Kind::StreamUp).unwrap_err(), XErr::Conflict);
    assert_eq!(s.claim(Kind::Packet).unwrap_err(), XErr::Conflict);
    s.up.push(1, Bytes::from_static(b"0123456789")).unwrap();
    assert_eq!(b.counts(), (1, 1, 10));
    b.authenticated("a");
    assert_eq!(b.counts(), (1, 0, 0));
    b.close("a", &s);
    assert_eq!(b.counts(), (0, 0, 0));
    // 下行 GET 断开且无续接窗口：立刻回收
    let (s, _) = b.open("b").unwrap();
    drop(DownGuard::attach(&s, Duration::ZERO));
    assert_eq!(lock(&s.up.st).closed, Some(false));
}

#[tokio::test(start_paused = true)]
async fn unattached_session_reaped() {
    let b = Broker::new(&cfg(json!({})));
    let (s, _) = b.open("a").unwrap();
    tokio::time::sleep(UNATTACHED_GRACE + Duration::from_secs(1)).await;
    assert_eq!(lock(&s.down.st).closed, Some(false));
    // 接上下行的不回收
    let (s2, _) = b.open("b").unwrap();
    let g = DownGuard::attach(&s2, RECONNECT_GRACE);
    tokio::time::sleep(UNATTACHED_GRACE * 2).await;
    assert_eq!(lock(&s2.down.st).closed, None);
    drop(g);
    tokio::time::sleep(RECONNECT_GRACE + Duration::from_secs(1)).await;
    assert_eq!(lock(&s2.down.st).closed, Some(false));
}
