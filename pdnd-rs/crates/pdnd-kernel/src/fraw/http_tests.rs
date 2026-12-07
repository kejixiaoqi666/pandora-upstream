use super::*;
use base64::Engine;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use hyper::client::conn::http1;
use serde_json::Value;

struct FakeHost;

impl Host for FakeHost {
    fn password(&self, user: &str) -> Option<String> {
        (user == "7").then(|| "pw".to_owned())
    }
    async fn accept(&self, user: String, sdp: String, cred: Credential) -> Option<String> {
        assert!(signal::credential_matches(&cred, "pw"));
        Some(format!("answer:{user}:{sdp}"))
    }
    async fn prepare(&self, _: String, session: String, _: Credential) -> Option<String> {
        Some(format!("{{ \"s\" : \"{session}<\" }}"))
    }
    async fn start(&self, _: String, _: String, d: String, _: Credential) -> bool {
        d.contains("ok")
    }
    async fn watch(&self, _: String, _: String, _: Credential) -> Option<bool> {
        Some(true)
    }
}

/// 起一条内存连接上的信令服务，返回客户端一侧。
fn start() -> (tokio::io::DuplexStream, watch::Sender<bool>) {
    let (a, b) = tokio::io::duplex(1 << 20);
    let (tx, rx) = watch::channel(false);
    tokio::spawn(serve(b, Arc::new(Auths::default()), Arc::new(FakeHost), rx));
    (a, tx)
}

struct Client(http1::SendRequest<http_body_util::Full<Bytes>>);

impl Client {
    async fn new(io: tokio::io::DuplexStream) -> Self {
        let (tx, conn) = http1::handshake(TokioIo::new(io)).await.unwrap();
        tokio::spawn(conn);
        Self(tx)
    }

    async fn call(
        &mut self,
        method: Method,
        uri: &str,
        ct: Option<&str>,
        body: &str,
    ) -> (StatusCode, String, Option<String>) {
        let mut b = Request::builder()
            .method(method)
            .uri(uri)
            .header(header::HOST, "fraw.test");
        if let Some(ct) = ct {
            b = b.header(header::CONTENT_TYPE, ct);
        }
        let req = b
            .body(http_body_util::Full::new(Bytes::from(body.to_owned())))
            .unwrap();
        let resp = self.0.send_request(req).await.unwrap();
        let status = resp.status();
        let cc = resp
            .headers()
            .get(header::CACHE_CONTROL)
            .map(|v| v.to_str().unwrap().to_owned());
        let body = resp.into_body().collect().await.unwrap().to_bytes();
        (status, String::from_utf8(body.to_vec()).unwrap(), cc)
    }

    async fn post(&mut self, uri: &str, body: &str) -> (StatusCode, String) {
        let (s, b, cc) = self
            .call(Method::POST, uri, Some("application/json"), body)
            .await;
        assert_eq!(cc.as_deref(), Some("no-store"));
        (s, b)
    }

    async fn challenge(&mut self, uri: &str) -> String {
        let (s, b) = self.post(uri, r#"{"version":1}"#).await;
        assert_eq!(s, StatusCode::OK);
        assert!(b.ends_with('\n'));
        let v: Value = serde_json::from_str(&b).unwrap();
        v["challenge"].as_str().unwrap().to_owned()
    }
}

#[tokio::test]
async fn https_offer_round_trip() {
    let (io, _tx) = start();
    let mut c = Client::new(io).await;
    let ch = c.challenge("/challenge").await;
    assert_eq!(ch.len(), 43);
    let offer = signal::sign_offer("7", "pw", &ch, "v=0 sdp");
    let (s, b) = c.post("/offer", &offer).await;
    assert_eq!(s, StatusCode::OK);
    assert_eq!(b, "{\"version\":1,\"sdp\":\"answer:7:v=0 sdp\"}\n");
    // 挑战用过一次就作废
    let (s, _) = c.post("/offer", &offer).await;
    assert_eq!(s, StatusCode::NOT_FOUND);
}

#[tokio::test]
async fn refuses_with_plain_404() {
    let (io, _tx) = start();
    let mut c = Client::new(io).await;
    for (m, uri, ct, body) in [
        (
            Method::GET,
            "/challenge",
            Some("application/json"),
            r#"{"version":1}"#,
        ),
        (
            Method::POST,
            "/challenge?",
            Some("application/json"),
            r#"{"version":1}"#,
        ),
        (
            Method::POST,
            "/challenge?a=1",
            Some("application/json"),
            r#"{"version":1}"#,
        ),
        (
            Method::POST,
            "/challenge",
            Some("application/json; charset=utf-8"),
            r#"{"version":1}"#,
        ),
        (Method::POST, "/challenge", None, r#"{"version":1}"#),
        (
            Method::POST,
            "/challenge",
            Some("application/json"),
            r#"{"version":2}"#,
        ),
        (
            Method::POST,
            "/challenge",
            Some("application/json"),
            r#"{"version":1,"x":1}"#,
        ),
        (
            Method::POST,
            "/other",
            Some("application/json"),
            r#"{"version":1}"#,
        ),
        (Method::GET, "/signal", None, ""),
        (
            Method::POST,
            "/preshared/challenge?",
            Some("application/json"),
            r#"{"version":1}"#,
        ),
    ] {
        let (s, b, cc) = c.call(m.clone(), uri, ct, body).await;
        assert_eq!(s, StatusCode::NOT_FOUND, "{m} {uri}");
        assert_eq!(b, "404 page not found\n");
        assert_eq!(cc.as_deref(), Some("no-store"));
    }
    // 超过 128 KiB 的体
    let big = format!("{{\"version\":1,\"pad\":\"{}\"}}", "a".repeat(MAX_BODY));
    let (s, _) = c.post("/challenge", &big).await;
    assert_eq!(s, StatusCode::NOT_FOUND);
}

#[tokio::test]
async fn websocket_round_trip() {
    let (io, _tx) = start();
    let req = tungstenite::client::IntoClientRequest::into_client_request("ws://fraw.test/signal")
        .unwrap();
    let mut req = req;
    req.headers_mut().insert(
        header::SEC_WEBSOCKET_PROTOCOL,
        HeaderValue::from_static(WS_PROTOCOL),
    );
    let (mut ws, resp) = tokio_tungstenite::client_async(req, io).await.unwrap();
    assert_eq!(
        resp.headers().get(header::SEC_WEBSOCKET_PROTOCOL).unwrap(),
        WS_PROTOCOL
    );
    ws.send(Message::text(r#"{"version":1}"#)).await.unwrap();
    let Some(Ok(Message::Text(t))) = ws.next().await else {
        panic!("没收到挑战");
    };
    let v: Value = serde_json::from_str(&t).unwrap();
    let ch = v["challenge"].as_str().unwrap();
    ws.send(Message::text(signal::sign_offer("7", "pw", ch, "o")))
        .await
        .unwrap();
    let Some(Ok(Message::Text(t))) = ws.next().await else {
        panic!("没收到 answer");
    };
    assert_eq!(t.as_str(), r#"{"version":1,"sdp":"answer:7:o"}"#);
}

#[tokio::test]
async fn websocket_requires_subprotocol_and_same_origin() {
    for (proto, origin) in [(None, None), (Some(WS_PROTOCOL), Some("https://evil.test"))] {
        let (io, _tx) = start();
        let mut req =
            tungstenite::client::IntoClientRequest::into_client_request("ws://fraw.test/signal")
                .unwrap();
        if let Some(p) = proto {
            req.headers_mut()
                .insert(header::SEC_WEBSOCKET_PROTOCOL, HeaderValue::from_static(p));
        }
        if let Some(o) = origin {
            req.headers_mut()
                .insert(header::ORIGIN, HeaderValue::from_static(o));
        }
        assert!(tokio_tungstenite::client_async(req, io).await.is_err());
    }
}

fn preshared_req(action: &str, ch: &str, desc: Option<&str>) -> String {
    let mut r = PresharedRequest {
        version: 1,
        action: action.into(),
        user: "7".into(),
        challenge: ch.into(),
        session: "ab".repeat(16),
        description: desc.map(|d| serde_json::value::RawValue::from_string(d.into()).unwrap()),
        proof: String::new(),
    };
    r.proof = URL_SAFE_NO_PAD.encode(r.mac("pw").unwrap());
    let mut v = serde_json::json!({
        "version": 1, "action": action, "user": "7", "challenge": ch,
        "session": r.session, "proof": r.proof,
    });
    if let Some(d) = desc {
        v["description"] = serde_json::from_str(d).unwrap();
    }
    v.to_string()
}

#[tokio::test]
async fn preshared_round_trip() {
    let (io, _tx) = start();
    let mut c = Client::new(io).await;
    let ch = c.challenge("/preshared/challenge").await;
    let (s, b) = c
        .post("/preshared/prepare", &preshared_req("prepare", &ch, None))
        .await;
    assert_eq!(s, StatusCode::OK);
    let lt = format!("{}u003c", '\\');
    assert_eq!(
        b,
        format!(
            "{{\"version\":1,\"description\":{{\"s\":\"{}{lt}\"}}}}\n",
            "ab".repeat(16)
        )
    );
    // 路径与 action 不符：不消费挑战，直接拒
    let ch = c.challenge("/preshared/challenge").await;
    let (s, _) = c
        .post("/preshared/watch", &preshared_req("prepare", &ch, None))
        .await;
    assert_eq!(s, StatusCode::NOT_FOUND);
    let (s, _) = c
        .post(
            "/preshared/start",
            &preshared_req("start", &ch, Some(r#"{"ok":1}"#)),
        )
        .await;
    assert_eq!(s, StatusCode::OK);
    let ch = c.challenge("/preshared/challenge").await;
    let (s, b) = c
        .post("/preshared/watch", &preshared_req("watch", &ch, None))
        .await;
    assert_eq!(
        (s, b.as_str()),
        (StatusCode::OK, "{\"version\":1,\"closed\":true}\n")
    );
    // 信令的挑战不能用在预共享上（两份认证器）
    let ch = c.challenge("/challenge").await;
    let (s, _) = c
        .post("/preshared/watch", &preshared_req("watch", &ch, None))
        .await;
    assert_eq!(s, StatusCode::NOT_FOUND);
}

#[tokio::test]
async fn closed_flag_ends_connection() {
    let (io, tx) = start();
    let mut c = Client::new(io).await;
    let _ = c.challenge("/challenge").await;
    tx.send(true).unwrap();
    tokio::time::sleep(Duration::from_millis(50)).await;
    assert!(c.0.ready().await.is_err() || c.0.is_closed());
}
