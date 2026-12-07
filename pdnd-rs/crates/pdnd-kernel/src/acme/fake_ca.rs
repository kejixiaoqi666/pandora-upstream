//! 测试用的假 ACME 服务端（纯 Rust，只在本机回环）：自签 CA，经 HTTPS 提供 RFC 8555 的最小子集
//! （directory / newNonce / newAccount / newOrder / authz / challenge / finalize / cert）和 ARI。
//! HTTP-01 真的回连本机端口取 key authorization 比对；DNS-01 查测试注入的 TXT 表。
//! 不验 JWS 签名（只解出头部与载荷），够测客户端流程与原因码，不当真 CA 用。

use std::collections::HashMap;
use std::net::SocketAddr;
use std::sync::{Arc, Mutex};
use std::time::{Duration, SystemTime};

use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD as B64;
use bytes::Bytes;
use http_body_util::{BodyExt, Full};
use pdnd_reality::rustls;
use rcgen::{
    BasicConstraints, CertificateParams, CertificateSigningRequestParams, IsCa, Issuer, KeyPair,
};
use rustls::pki_types::pem::PemObject;
use rustls::pki_types::{CertificateSigningRequestDer, PrivateKeyDer};
use serde_json::{Value, json};
use sha2::{Digest, Sha256};
use tokio::io::{AsyncReadExt, AsyncWriteExt};

/// 要注入的一个问题文档：（HTTP 状态, 类型尾段, 详情, Retry-After 秒）。
#[derive(Debug, Clone)]
pub(super) struct Fail {
    pub status: u16,
    pub kind: &'static str,
    pub detail: String,
    pub retry_after: Option<u64>,
}

impl Fail {
    pub fn new(status: u16, kind: &'static str, detail: &str) -> Self {
        Self {
            status,
            kind,
            detail: detail.to_owned(),
            retry_after: None,
        }
    }
}

/// 记下的一次下单。
#[derive(Debug, Clone)]
pub(super) struct SeenOrder {
    pub identifiers: Vec<(String, String)>,
    pub profile: Option<String>,
    pub replaces: Option<String>,
}

struct Order {
    identifier: (String, String),
    thumb: String,
    token: String,
    status: &'static str,
    chall_status: &'static str,
    chall_error: Option<Value>,
    cert_pem: Option<String>,
    replaces: Option<String>,
}

/// 可由测试调整的行为与观察到的请求。
pub(super) struct CaState {
    /// HTTP-01 回连的本机端口
    pub http_port: u16,
    /// 签发证书的寿命
    pub validity: Duration,
    /// 下一次 newOrder 返回此问题（用一次就清）
    pub fail_order: Option<Fail>,
    /// 一直拒绝带 replaces 的下单（alreadyReplaced）
    pub reject_replaces: bool,
    /// 验证一律判失败，带此问题类型
    pub fail_challenge: Option<Fail>,
    /// 当作所有账户都不存在
    pub forget_accounts: bool,
    /// ARI 建议窗口；None = 签发后第 30–31 天
    pub ari_window: Option<(SystemTime, SystemTime)>,
    /// 目录里不给 renewalInfo（模拟不支持 ARI 的 CA）
    pub no_ari: bool,
    /// DNS-01 的 TXT 表（名字 → 值），由测试的假托管商写
    pub dns: Arc<Mutex<HashMap<String, String>>>,
    pub orders: Vec<SeenOrder>,
    pub accounts_created: usize,
    pub ari_queries: usize,
    accounts: HashMap<String, String>,
    live: HashMap<usize, Order>,
    next_id: usize,
}

pub(super) struct FakeCa {
    pub directory_url: String,
    pub ca_pem: Vec<u8>,
    pub state: Arc<Mutex<CaState>>,
    task: tokio::task::JoinHandle<()>,
}

impl Drop for FakeCa {
    fn drop(&mut self) {
        self.task.abort();
    }
}

struct Ctx {
    base: String,
    state: Arc<Mutex<CaState>>,
    issuer: Issuer<'static, KeyPair>,
    ca_pem: String,
}

impl FakeCa {
    pub async fn start(http_port: u16) -> Self {
        let ca_key = KeyPair::generate().unwrap();
        let mut ca_params = CertificateParams::new(Vec::<String>::new()).unwrap();
        ca_params.is_ca = IsCa::Ca(BasicConstraints::Unconstrained);
        ca_params
            .distinguished_name
            .push(rcgen::DnType::CommonName, "pdnd fake acme ca");
        let ca_cert = ca_params.self_signed(&ca_key).unwrap();
        let ca_pem = ca_cert.pem();
        let issuer = Issuer::new(ca_params, ca_key);

        let tls_key = KeyPair::generate().unwrap();
        let tls_cert = CertificateParams::new(vec!["127.0.0.1".to_owned()])
            .unwrap()
            .signed_by(&tls_key, &issuer)
            .unwrap();
        let provider = Arc::new(rustls::crypto::ring::default_provider());
        let cfg = rustls::ServerConfig::builder_with_provider(provider)
            .with_safe_default_protocol_versions()
            .unwrap()
            .with_no_client_auth()
            .with_single_cert(
                vec![tls_cert.der().clone()],
                PrivateKeyDer::from_pem_slice(tls_key.serialize_pem().as_bytes()).unwrap(),
            )
            .unwrap();
        let acceptor = tokio_rustls::TlsAcceptor::from(Arc::new(cfg));

        let ln = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr: SocketAddr = ln.local_addr().unwrap();
        let base = format!("https://{addr}");
        let state = Arc::new(Mutex::new(CaState {
            http_port,
            validity: Duration::from_secs(90 * 86400),
            fail_order: None,
            reject_replaces: false,
            fail_challenge: None,
            forget_accounts: false,
            ari_window: None,
            no_ari: false,
            dns: Arc::default(),
            orders: Vec::new(),
            accounts_created: 0,
            ari_queries: 0,
            accounts: HashMap::new(),
            live: HashMap::new(),
            next_id: 0,
        }));
        let ctx = Arc::new(Ctx {
            base: base.clone(),
            state: state.clone(),
            issuer,
            ca_pem: ca_pem.clone(),
        });
        let task = tokio::spawn(async move {
            loop {
                let Ok((s, _)) = ln.accept().await else {
                    continue;
                };
                let acceptor = acceptor.clone();
                let ctx = ctx.clone();
                tokio::spawn(async move {
                    let Ok(tls) = acceptor.accept(s).await else {
                        return;
                    };
                    let svc = hyper::service::service_fn(move |req| {
                        let ctx = ctx.clone();
                        async move { Ok::<_, std::convert::Infallible>(handle(&ctx, req).await) }
                    });
                    let _ = hyper::server::conn::http1::Builder::new()
                        .serve_connection(hyper_util::rt::TokioIo::new(tls), svc)
                        .await;
                });
            }
        });
        Self {
            directory_url: format!("{base}/dir"),
            ca_pem: ca_pem.into_bytes(),
            state,
            task,
        }
    }

    pub fn lock(&self) -> std::sync::MutexGuard<'_, CaState> {
        self.state.lock().unwrap()
    }
}

type Resp = http::Response<Full<Bytes>>;

fn nonce() -> String {
    B64.encode(rand::random::<[u8; 16]>())
}

fn reply(status: u16, body: Value, location: Option<&str>) -> Resp {
    let mut b = http::Response::builder()
        .status(status)
        .header("Replay-Nonce", nonce())
        .header("content-type", "application/json");
    if let Some(l) = location {
        b = b.header("Location", l);
    }
    b.body(Full::new(Bytes::from(body.to_string()))).unwrap()
}

fn problem(f: &Fail) -> Resp {
    let mut b = http::Response::builder()
        .status(f.status)
        .header("Replay-Nonce", nonce())
        .header("content-type", "application/problem+json");
    if let Some(s) = f.retry_after {
        b = b.header("Retry-After", s.to_string());
    }
    let body = json!({
        "type": format!("urn:ietf:params:acme:error:{}", f.kind),
        "detail": f.detail,
        "status": f.status,
    });
    b.body(Full::new(Bytes::from(body.to_string()))).unwrap()
}

fn rfc3339(t: SystemTime) -> String {
    time::OffsetDateTime::from(t)
        .format(&time::format_description::well_known::Rfc3339)
        .unwrap()
}

/// JWK 指纹（RFC 7638，EC P-256）。
fn thumbprint(jwk: &Value) -> String {
    let s = |k: &str| jwk.get(k).and_then(Value::as_str).unwrap_or_default();
    let canon = format!(
        r#"{{"crv":"{}","kty":"{}","x":"{}","y":"{}"}}"#,
        s("crv"),
        s("kty"),
        s("x"),
        s("y")
    );
    B64.encode(Sha256::digest(canon.as_bytes()))
}

fn order_json(ctx: &Ctx, id: usize, o: &Order) -> Value {
    let mut v = json!({
        "status": o.status,
        "identifiers": [{"type": o.identifier.0, "value": o.identifier.1}],
        "authorizations": [format!("{}/authz/{id}", ctx.base)],
        "finalize": format!("{}/finalize/{id}", ctx.base),
    });
    if let Some(r) = &o.replaces {
        v["replaces"] = json!(r);
    }
    if o.cert_pem.is_some() {
        v["certificate"] = json!(format!("{}/cert/{id}", ctx.base));
    }
    v
}

fn chall_json(ctx: &Ctx, id: usize, o: &Order, kind: &str) -> Value {
    let mut v = json!({
        "type": kind,
        "url": format!("{}/chall/{id}/{kind}", ctx.base),
        "token": o.token,
        "status": o.chall_status,
    });
    if let Some(e) = &o.chall_error {
        v["error"] = e.clone();
    }
    v
}

fn authz_json(ctx: &Ctx, id: usize, o: &Order) -> Value {
    let status = match o.chall_status {
        "valid" => "valid",
        "invalid" => "invalid",
        _ => "pending",
    };
    let mut challs = vec![chall_json(ctx, id, o, "http-01")];
    if o.identifier.0 == "dns" {
        challs.push(chall_json(ctx, id, o, "dns-01"));
    }
    json!({
        "status": status,
        "identifier": {"type": o.identifier.0, "value": o.identifier.1},
        "challenges": challs,
    })
}

async fn handle(ctx: &Ctx, req: http::Request<hyper::body::Incoming>) -> Resp {
    let path = req.uri().path().to_owned();
    let method = req.method().clone();
    if path == "/dir" {
        let no_ari = ctx.state.lock().unwrap().no_ari;
        let mut d = json!({
            "newNonce": format!("{}/nonce", ctx.base),
            "newAccount": format!("{}/acct", ctx.base),
            "newOrder": format!("{}/order", ctx.base),
            "meta": {"profiles": {"classic": "90 天", "shortlived": "约 6 天"}},
        });
        if !no_ari {
            d["renewalInfo"] = json!(format!("{}/ari", ctx.base));
        }
        return reply(200, d, None);
    }
    if path == "/nonce" {
        return http::Response::builder()
            .status(200)
            .header("Replay-Nonce", nonce())
            .body(Full::new(Bytes::new()))
            .unwrap();
    }
    if let Some(_cid) = path.strip_prefix("/ari/") {
        let mut st = ctx.state.lock().unwrap();
        st.ari_queries += 1;
        let now = SystemTime::now();
        let (start, end) = st.ari_window.unwrap_or((
            now + Duration::from_secs(30 * 86400),
            now + Duration::from_secs(31 * 86400),
        ));
        let body = json!({"suggestedWindow": {"start": rfc3339(start), "end": rfc3339(end)}});
        return http::Response::builder()
            .status(200)
            .header("Retry-After", "21600")
            .header("content-type", "application/json")
            .body(Full::new(Bytes::from(body.to_string())))
            .unwrap();
    }
    if method != http::Method::POST {
        return problem(&Fail::new(405, "malformed", "只收 POST"));
    }
    let body = req.into_body().collect().await.unwrap().to_bytes();
    let jws: Value = serde_json::from_slice(&body).unwrap_or(Value::Null);
    let dec = |k: &str| -> Value {
        let s = jws.get(k).and_then(Value::as_str).unwrap_or_default();
        if s.is_empty() {
            return Value::Null;
        }
        serde_json::from_slice(&B64.decode(s).unwrap_or_default()).unwrap_or(Value::Null)
    };
    let header = dec("protected");
    let payload = dec("payload");

    if path == "/acct" {
        let Some(jwk) = header.get("jwk") else {
            return problem(&Fail::new(400, "malformed", "newAccount 要带 jwk"));
        };
        let mut st = ctx.state.lock().unwrap();
        st.next_id += 1;
        st.accounts_created += 1;
        let kid = format!("{}/acct/{}", ctx.base, st.next_id);
        st.accounts.insert(kid.clone(), thumbprint(jwk));
        return reply(201, json!({"status": "valid"}), Some(&kid));
    }

    let kid = header
        .get("kid")
        .and_then(Value::as_str)
        .unwrap_or_default();
    let thumb = {
        let st = ctx.state.lock().unwrap();
        match st.accounts.get(kid) {
            Some(t) if !st.forget_accounts => t.clone(),
            _ => {
                return problem(&Fail::new(400, "accountDoesNotExist", "账户不存在"));
            }
        }
    };

    if path == "/order" {
        let ident = payload["identifiers"][0].clone();
        let identifier = (
            ident["type"].as_str().unwrap_or_default().to_owned(),
            ident["value"].as_str().unwrap_or_default().to_owned(),
        );
        let replaces = payload["replaces"].as_str().map(str::to_owned);
        let mut st = ctx.state.lock().unwrap();
        st.orders.push(SeenOrder {
            identifiers: vec![identifier.clone()],
            profile: payload["profile"].as_str().map(str::to_owned),
            replaces: replaces.clone(),
        });
        if let Some(f) = st.fail_order.take() {
            return problem(&f);
        }
        if replaces.is_some() && st.reject_replaces {
            return problem(&Fail::new(409, "alreadyReplaced", "旧证书已被替换"));
        }
        st.next_id += 1;
        let id = st.next_id;
        let o = Order {
            identifier,
            thumb,
            token: B64.encode(rand::random::<[u8; 16]>()),
            status: "pending",
            chall_status: "pending",
            chall_error: None,
            cert_pem: None,
            replaces,
        };
        let v = order_json(ctx, id, &o);
        st.live.insert(id, o);
        return reply(201, v, Some(&format!("{}/order/{id}", ctx.base)));
    }

    let mut parts = path.trim_start_matches('/').split('/');
    let (Some(kind), Some(Ok(id))) = (parts.next(), parts.next().map(str::parse::<usize>)) else {
        return problem(&Fail::new(404, "malformed", "未知路径"));
    };
    let sub = parts.next().unwrap_or_default().to_owned();
    let _ = thumb;

    match kind {
        "order" => with_order(ctx, id, |o| reply(200, order_json(ctx, id, o), None)),
        "authz" => with_order(ctx, id, |o| reply(200, authz_json(ctx, id, o), None)),
        "cert" => with_order(ctx, id, |o| match &o.cert_pem {
            Some(p) => http::Response::builder()
                .status(200)
                .header("Replay-Nonce", nonce())
                .header("content-type", "application/pem-certificate-chain")
                .body(Full::new(Bytes::from(p.clone())))
                .unwrap(),
            None => problem(&Fail::new(404, "malformed", "证书未签发")),
        }),
        "chall" => {
            if payload.is_object() {
                validate(ctx, id, &sub).await;
            }
            with_order(ctx, id, |o| reply(200, chall_json(ctx, id, o, &sub), None))
        }
        "finalize" => {
            let csr = payload["csr"].as_str().unwrap_or_default();
            let der = B64.decode(csr).unwrap_or_default();
            let (validity, ready) = {
                let st = ctx.state.lock().unwrap();
                let ready = st.live.get(&id).is_some_and(|o| o.status == "ready");
                (st.validity, ready)
            };
            if !ready {
                return problem(&Fail::new(403, "orderNotReady", "订单未就绪"));
            }
            let mut params =
                CertificateSigningRequestParams::from_der(&CertificateSigningRequestDer::from(der))
                    .unwrap();
            let now = SystemTime::now();
            params.params.not_before = (now - Duration::from_secs(60)).into();
            params.params.not_after = (now + validity).into();
            // ARI 证书标识要用 AKI（同真实 CA）
            params.params.use_authority_key_identifier_extension = true;
            let leaf = params.signed_by(&ctx.issuer).unwrap();
            let chain = format!("{}{}", leaf.pem(), ctx.ca_pem);
            let mut st = ctx.state.lock().unwrap();
            let Some(o) = st.live.get_mut(&id) else {
                return problem(&Fail::new(404, "malformed", "订单不存在"));
            };
            o.status = "valid";
            o.cert_pem = Some(chain);
            reply(200, order_json(ctx, id, o), None)
        }
        _ => problem(&Fail::new(404, "malformed", "未知路径")),
    }
}

fn with_order(ctx: &Ctx, id: usize, f: impl FnOnce(&Order) -> Resp) -> Resp {
    let st = ctx.state.lock().unwrap();
    match st.live.get(&id) {
        Some(o) => f(o),
        None => problem(&Fail::new(404, "malformed", "订单不存在")),
    }
}

/// 做一次验证并定订单状态。
async fn validate(ctx: &Ctx, id: usize, kind: &str) {
    let (ident, token, thumb, port, fail, dns) = {
        let st = ctx.state.lock().unwrap();
        let Some(o) = st.live.get(&id) else { return };
        if o.chall_status != "pending" {
            return;
        }
        (
            o.identifier.1.clone(),
            o.token.clone(),
            o.thumb.clone(),
            st.http_port,
            st.fail_challenge.clone(),
            st.dns.clone(),
        )
    };
    let key_auth = format!("{token}.{thumb}");
    let result: Result<(), Fail> = if let Some(f) = fail {
        Err(f)
    } else if kind == "dns-01" {
        let want = B64.encode(Sha256::digest(key_auth.as_bytes()));
        let got = dns
            .lock()
            .unwrap()
            .get(&format!("_acme-challenge.{ident}"))
            .cloned();
        if got.as_deref() == Some(want.as_str()) {
            Ok(())
        } else {
            Err(Fail::new(403, "unauthorized", "TXT 记录不对"))
        }
    } else {
        match http01_get(port, &token).await {
            Ok(body) if body == key_auth => Ok(()),
            Ok(_) => Err(Fail::new(403, "unauthorized", "key authorization 不对")),
            Err(e) => Err(Fail::new(400, "connection", &e)),
        }
    };
    let mut st = ctx.state.lock().unwrap();
    let Some(o) = st.live.get_mut(&id) else {
        return;
    };
    match result {
        Ok(()) => {
            o.chall_status = "valid";
            o.status = "ready";
        }
        Err(f) => {
            o.chall_status = "invalid";
            o.status = "invalid";
            o.chall_error = Some(json!({
                "type": format!("urn:ietf:params:acme:error:{}", f.kind),
                "detail": f.detail,
                "status": f.status,
            }));
        }
    }
}

async fn http01_get(port: u16, token: &str) -> Result<String, String> {
    let mut s = tokio::net::TcpStream::connect(("127.0.0.1", port))
        .await
        .map_err(|e| e.to_string())?;
    let req = format!(
        "GET /.well-known/acme-challenge/{token} HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"
    );
    s.write_all(req.as_bytes())
        .await
        .map_err(|e| e.to_string())?;
    let mut buf = Vec::new();
    tokio::time::timeout(Duration::from_secs(5), s.read_to_end(&mut buf))
        .await
        .map_err(|_| "回连超时".to_owned())?
        .map_err(|e| e.to_string())?;
    let text = String::from_utf8_lossy(&buf);
    let (head, body) = text.split_once("\r\n\r\n").ok_or("响应不完整")?;
    if !head.starts_with("HTTP/1.1 200") {
        return Err(format!(
            "状态行 {}",
            head.lines().next().unwrap_or_default()
        ));
    }
    Ok(body.to_owned())
}
