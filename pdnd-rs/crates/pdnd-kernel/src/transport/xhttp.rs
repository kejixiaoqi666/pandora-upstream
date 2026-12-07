//! xhttp 传输，同 Go 版 `kernel/transport/xhttp`（xhttp.go、server.go、session.go、packet.go、budget.go）。
//!
//! 按请求判定角色（[`Config::classify`]）：
//! - stream-one（`Kind::Duplex`）：请求体是上行、响应体是下行，一个请求就是一条连接；
//! - 下行 GET（`Kind::Downlink`）：带会话、不带序号，把会话下行队列按序写回响应体；
//! - packet-up（`Kind::Packet`）：带会话与序号，整包读完按线上序号排进上行队列；
//! - stream-up（`Kind::StreamUp`）：带会话、不带序号的上行流，请求体按块排进上行队列。
//!
//! 会话跨多条 HTTP 连接，由入站共用的 [`Broker`] 中转；会话第一次出现时起一个协议会话，
//! 读写的是会话的上下行队列。一个会话只许一种上行（第二条 stream-up 回 409）；未认证会话按
//! 入站限会话数与待读字节（超出回 503）。出错只回状态码，不写错误文本。

use std::time::Duration;

use base64::Engine as _;
use http_body_util::BodyExt as _;

mod session;
#[cfg(test)]
mod tests;

use session::{Broker, DownBody, DownGuard, Session, SessionIo};

use super::{
    Arc, Body, Bytes, BytesMut, H2Io, HeaderMap, HeaderValue, InBody, Method, OnConn, OutBody, Raw,
    Request, Response, StatusCode, empty, host_matches, mpsc, raw_int, raw_str, request_host,
};

/// 会话建起来后这么久还没接上下行 GET 就回收（Xray 同为 30 秒）。
const UNATTACHED_GRACE: Duration = Duration::from_secs(30);
/// 显式 packet-up / stream-down 的下行 GET 断开后，等客户端重连下行的时长。
const RECONNECT_GRACE: Duration = Duration::from_secs(30);
/// 单个入站同时存在的会话上限。
const MAX_SESSIONS: usize = 8192;
/// 同时处于「已建会话、尚未认证」的会话上限。
const MAX_UNAUTH_SESSIONS: usize = 256;
/// 未认证字节预算按 sc_max_each_post_bytes 的倍数：单会话 2 个包，整个入站 16 个包。
const UNAUTH_SESSION_POSTS: i64 = 2;
const UNAUTH_TOTAL_POSTS: i64 = 16;
/// X-Padding 长度范围，同 Xray 的 xPaddingBytes 缺省。
const PAD_MIN: usize = 100;
const PAD_MAX: usize = 1000;
static PAD: [u8; PAD_MAX] = [b'X'; PAD_MAX];

/// 调度模式。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum Mode {
    Auto,
    PacketUp,
    StreamUp,
    StreamOne,
    StreamDown,
}

/// 一次请求在会话里的角色。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Kind {
    Duplex,
    Downlink,
    Packet,
    StreamUp,
}

/// 出错类别 → 状态码（同 Go 版 `xhttpErrorStatus`）。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum XErr {
    MethodNotAllowed,
    Bad,
    Conflict,
    Capacity,
    TooLarge,
}

impl XErr {
    fn status(self) -> StatusCode {
        match self {
            Self::MethodNotAllowed => StatusCode::METHOD_NOT_ALLOWED,
            Self::Bad => StatusCode::BAD_REQUEST,
            Self::Conflict => StatusCode::CONFLICT,
            Self::Capacity => StatusCode::SERVICE_UNAVAILABLE,
            Self::TooLarge => StatusCode::PAYLOAD_TOO_LARGE,
        }
    }
}

/// 节点配置（键名与缺省同 Go 版 `ParseConfig`）。
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) struct Config {
    host: String,
    /// 规范化后首尾都带 `/`，可带 `?query`。
    path: String,
    mode: Mode,
    headers: Vec<(String, String)>,
    /// sc_max_each_post_bytes 的上限。
    max_post: usize,
    max_buffered_posts: usize,
    session_placement: String,
    session_key: String,
    seq_placement: String,
    seq_key: String,
    uplink_method: Method,
    uplink_data_placement: String,
    uplink_data_key: String,
    pub(super) max_header_bytes: usize,
}

/// `{from,to}` 区间；没配返回缺省。
fn parse_range(
    raw: &Raw,
    key: &str,
    fallback: (i64, i64),
    min: i64,
    max: i64,
) -> Result<(i64, i64), String> {
    let Some(v) = raw.get(key).filter(|v| !v.is_null()) else {
        return Ok(fallback);
    };
    let obj = v
        .as_object()
        .ok_or_else(|| format!("xhttp {key}: 必须是 {{from,to}}"))?;
    let from = obj
        .get("from")
        .and_then(raw_int)
        .ok_or_else(|| format!("xhttp {key}: from 必须是整数"))?;
    let to = obj
        .get("to")
        .and_then(raw_int)
        .ok_or_else(|| format!("xhttp {key}: to 必须是整数"))?;
    if from < min || to < from || to > max {
        return Err(format!("xhttp {key}: 范围无效"));
    }
    Ok((from, to))
}

fn normalize_path(path: &str) -> Result<String, String> {
    let path = path.trim();
    let (base, query) = match path.split_once('?') {
        Some((b, q)) => (b, Some(q)),
        None => (path, None),
    };
    let mut base = if base.is_empty() {
        "/".to_owned()
    } else {
        base.to_owned()
    };
    if !base.starts_with('/') {
        base.insert(0, '/');
    }
    if !base.ends_with('/') {
        base.push('/');
    }
    if base.contains(['\r', '\n']) {
        return Err("xhttp path 包含控制字符".into());
    }
    Ok(match query {
        Some(q) => format!("{base}?{q}"),
        None => base,
    })
}

fn valid_placement(v: &str, allow_body: bool) -> bool {
    (allow_body && matches!(v, "body" | "auto"))
        || matches!(v, "path" | "query" | "header" | "cookie")
}

impl Config {
    pub(crate) fn parse(raw: &Raw) -> Result<Self, String> {
        let path = normalize_path(&raw_str(raw, "path"))?;
        let mode = match raw_str(raw, "mode").to_ascii_lowercase().as_str() {
            "" | "auto" => Mode::Auto,
            "packet-up" => Mode::PacketUp,
            "stream-up" => Mode::StreamUp,
            "stream-one" => Mode::StreamOne,
            "stream-down" => Mode::StreamDown,
            m => return Err(format!("xhttp mode {m:?} 不受支持")),
        };
        let mut headers = Vec::new();
        match raw.get("headers") {
            None | Some(serde_json::Value::Null) => {}
            Some(serde_json::Value::Object(m)) => {
                for (k, v) in m {
                    let v = v
                        .as_str()
                        .ok_or_else(|| format!("xhttp header {k:?} 必须是字符串"))?;
                    if k.trim().is_empty()
                        || k.contains(['\r', '\n'])
                        || v.contains(['\r', '\n'])
                        || http::HeaderName::from_bytes(k.as_bytes()).is_err()
                        || HeaderValue::from_str(v).is_err()
                    {
                        return Err(format!("xhttp header {k:?} 无效"));
                    }
                    headers.push((k.clone(), v.to_owned()));
                }
            }
            Some(_) => return Err("xhttp headers 必须是对象".into()),
        }
        let max_post = parse_range(
            raw,
            "sc_max_each_post_bytes",
            (1_000_000, 1_000_000),
            1,
            64 << 20,
        )?;
        parse_range(
            raw,
            "sc_min_posts_interval_ms",
            (30, 30),
            0,
            24 * 60 * 60 * 1000,
        )?;
        parse_range(raw, "sc_stream_up_server_secs", (20, 80), 0, 24 * 60 * 60)?;
        let mut max_buffered_posts = 30;
        if let Some(v) = raw.get("sc_max_buffered_posts").and_then(raw_int) {
            if !(0..=10000).contains(&v) {
                return Err("xhttp sc_max_buffered_posts 超出范围".into());
            }
            max_buffered_posts = v as usize;
        }
        let pick = |k: &str, d: &str| {
            let v = raw_str(raw, k);
            if v.is_empty() { d.to_owned() } else { v }
        };
        let session_placement = pick("session_placement", "path");
        let session_key = pick("session_key", "session");
        let seq_placement = pick("seq_placement", "path");
        let seq_key = pick("seq_key", "seq");
        let uplink_data_placement = pick("uplink_data_placement", "body");
        let uplink_data_key = pick("uplink_data_key", "data");
        for (name, v, body) in [
            ("session_placement", &session_placement, false),
            ("seq_placement", &seq_placement, false),
            ("uplink_data_placement", &uplink_data_placement, true),
        ] {
            if !valid_placement(v, body) {
                return Err(format!("xhttp {name}={v:?} 无效"));
            }
        }
        let uplink_method = match pick("uplink_http_method", "POST")
            .to_ascii_uppercase()
            .as_str()
        {
            "POST" => Method::POST,
            "GET" => Method::GET,
            _ => return Err("xhttp uplink_http_method 仅支持 GET 或 POST".into()),
        };
        if uplink_method == Method::GET && uplink_data_placement == "body" {
            return Err(
                "xhttp uplink_http_method=GET 需要 uplink_data_placement 为 header 或 cookie"
                    .into(),
            );
        }
        parse_range(raw, "uplink_chunk_size", max_post, 64, 64 << 20)?;
        let mut max_header_bytes = 8192;
        if let Some(v) = raw.get("server_max_header_bytes").and_then(raw_int) {
            if !(1024..=1 << 20).contains(&v) {
                return Err("xhttp server_max_header_bytes 超出范围".into());
            }
            max_header_bytes = v as usize;
        }
        if mode != Mode::StreamOne && max_buffered_posts == 0 {
            return Err("xhttp packet queue max_pending must be positive".into());
        }
        Ok(Self {
            host: raw_str(raw, "host"),
            path,
            mode,
            headers,
            max_post: max_post.1 as usize,
            max_buffered_posts,
            session_placement,
            session_key,
            seq_placement,
            seq_key,
            uplink_method,
            uplink_data_placement,
            uplink_data_key,
            max_header_bytes,
        })
    }

    /// 配置路径去掉查询串与末尾斜杠。
    fn base_path(&self) -> &str {
        let p = self
            .path
            .split_once('?')
            .map_or(self.path.as_str(), |(p, _)| p);
        p.strip_suffix('/').unwrap_or(p)
    }

    fn path_matches(&self, req_path: &str) -> bool {
        let p = self.base_path();
        p.is_empty()
            || req_path == p
            || req_path.strip_prefix(p).is_some_and(|r| r.starts_with('/'))
    }

    /// 同 Go 版 `extractRequestMetaOptions`：返回（会话号，序号），缺的为空串。
    fn extract<B>(
        &self,
        req: &Request<B>,
        allow_missing_session: bool,
        allow_missing_seq: bool,
    ) -> Result<(String, String), XErr> {
        let req_path = req.uri().path();
        if !self.path_matches(req_path) {
            return Err(XErr::Bad);
        }
        let rest = &req_path[self.base_path().len()..];
        let parts: Vec<&str> = rest.trim_matches('/').split('/').collect();
        let first_empty = parts[0].is_empty();
        if allow_missing_session
            && allow_missing_seq
            && self.session_placement == "path"
            && first_empty
        {
            return Ok((String::new(), String::new()));
        }
        let (mut session, mut seq) = (String::new(), String::new());
        let mut missing_seq = false;
        if self.session_placement == "path" {
            if first_empty {
                return Err(XErr::Bad);
            }
            session = percent_decode(parts[0], false);
        }
        if self.seq_placement == "path" {
            let i = usize::from(self.session_placement == "path");
            match parts.get(i).filter(|p| !p.is_empty()) {
                Some(p) => seq = percent_decode(p, false),
                None if allow_missing_seq => missing_seq = true,
                None => return Err(XErr::Bad),
            }
        }
        if self.session_placement != "path" {
            session = read_meta(req, &self.session_placement, &self.session_key);
        }
        if self.seq_placement != "path" {
            seq = read_meta(req, &self.seq_placement, &self.seq_key);
        }
        if session.is_empty() && allow_missing_session {
            return Ok((String::new(), String::new()));
        }
        if session.is_empty() || (!allow_missing_seq && seq.is_empty()) {
            return Err(XErr::Bad);
        }
        if allow_missing_seq && (missing_seq || seq.is_empty()) {
            return Ok((session, String::new()));
        }
        if seq.parse::<u64>().is_err() {
            return Err(XErr::Bad);
        }
        Ok((session, seq))
    }

    /// 同 Go 版 `classifyRequest`。
    fn classify<B>(&self, req: &Request<B>) -> Result<(Kind, String, String), XErr> {
        let uplink = req.method() == self.uplink_method;
        let get = req.method() == Method::GET;
        match self.mode {
            Mode::StreamOne => {
                if !uplink {
                    return Err(XErr::MethodNotAllowed);
                }
                let (s, q) = self.extract(req, true, true)?;
                return Ok((Kind::Duplex, s, q));
            }
            Mode::PacketUp | Mode::StreamDown => {
                if !uplink && !get {
                    return Err(XErr::MethodNotAllowed);
                }
                let (s, q) = self.extract(req, false, get)?;
                // 上行方法配成 GET 时，带序号的 GET 是上行包，不带序号的才是下行
                if get && (!uplink || q.is_empty()) {
                    return Ok((Kind::Downlink, s, q));
                }
                return Ok((Kind::Packet, s, q));
            }
            Mode::Auto | Mode::StreamUp => {}
        }
        if !uplink && !get {
            return Err(XErr::MethodNotAllowed);
        }
        let (s, q) = self.extract(req, true, true)?;
        if s.is_empty() {
            if !uplink || !q.is_empty() {
                return Err(XErr::Bad);
            }
            return Ok((Kind::Duplex, s, q));
        }
        if get && (q.is_empty() || !uplink) {
            return Ok((Kind::Downlink, s, String::new()));
        }
        if q.is_empty() {
            return Ok((Kind::StreamUp, s, q));
        }
        if self.mode == Mode::StreamUp {
            return Err(XErr::Bad);
        }
        Ok((Kind::Packet, s, q))
    }

    /// 下行 GET 断开后保留会话的时长：auto / stream-up 立刻回收，显式 packet-up / stream-down 留续接窗口。
    fn downlink_grace(&self) -> Duration {
        match self.mode {
            Mode::PacketUp | Mode::StreamDown => RECONNECT_GRACE,
            _ => Duration::ZERO,
        }
    }

    fn uses_cookies(&self) -> bool {
        self.session_placement == "cookie"
            || self.seq_placement == "cookie"
            || self.uplink_data_placement == "cookie"
    }
}

/// `%XX` 解码（`plus` 时 `+` 当空格，查询串用）；坏的转义原样保留。
fn percent_decode(s: &str, plus: bool) -> String {
    let b = s.as_bytes();
    let mut out = Vec::with_capacity(b.len());
    let mut i = 0;
    while i < b.len() {
        match b[i] {
            b'%' if i + 2 < b.len() => {
                match std::str::from_utf8(&b[i + 1..i + 3])
                    .ok()
                    .and_then(|h| u8::from_str_radix(h, 16).ok())
                {
                    Some(v) => {
                        out.push(v);
                        i += 3;
                        continue;
                    }
                    None => out.push(b'%'),
                }
            }
            b'+' if plus => out.push(b' '),
            c => out.push(c),
        }
        i += 1;
    }
    String::from_utf8_lossy(&out).into_owned()
}

fn query_get(query: &str, key: &str) -> Option<String> {
    query.split('&').find_map(|kv| {
        let (k, v) = kv.split_once('=').unwrap_or((kv, ""));
        (percent_decode(k, true) == key).then(|| percent_decode(v, true))
    })
}

fn cookie_get<B>(req: &Request<B>, name: &str) -> Option<String> {
    req.headers()
        .get_all(http::header::COOKIE)
        .iter()
        .filter_map(|v| v.to_str().ok())
        .flat_map(|v| v.split(';'))
        .find_map(|kv| {
            let (k, v) = kv.trim().split_once('=')?;
            (k.trim() == name).then(|| {
                let v = v.trim();
                v.strip_prefix('"')
                    .and_then(|x| x.strip_suffix('"'))
                    .unwrap_or(v)
                    .to_owned()
            })
        })
}

fn read_meta<B>(req: &Request<B>, placement: &str, key: &str) -> String {
    match placement {
        "query" => req.uri().query().and_then(|q| query_get(q, key)),
        "header" => req
            .headers()
            .get(key)
            .and_then(|v| v.to_str().ok())
            .map(str::to_owned),
        "cookie" => cookie_get(req, key),
        _ => None,
    }
    .unwrap_or_default()
}

/// 同 Xray hub.go：host、path 通过后的每个响应都带 CORS 头与随机长度的 X-Padding。
fn xray_headers<B>(cfg: &Config, req: &Request<B>) -> HeaderMap {
    let mut h = HeaderMap::new();
    let origin = req
        .headers()
        .get(http::header::ORIGIN)
        .filter(|v| !v.is_empty())
        .cloned()
        .unwrap_or(HeaderValue::from_static("*"));
    h.insert(http::header::ACCESS_CONTROL_ALLOW_ORIGIN, origin);
    if cfg.uses_cookies() {
        h.insert(
            http::header::ACCESS_CONTROL_ALLOW_CREDENTIALS,
            HeaderValue::from_static("true"),
        );
    }
    if req.method() == Method::OPTIONS {
        let or_star = |n: http::header::HeaderName| {
            req.headers()
                .get(n)
                .filter(|v| !v.is_empty())
                .cloned()
                .unwrap_or(HeaderValue::from_static("*"))
        };
        h.insert(
            http::header::ACCESS_CONTROL_ALLOW_METHODS,
            or_star(http::header::ACCESS_CONTROL_REQUEST_METHOD),
        );
        h.insert(
            http::header::ACCESS_CONTROL_ALLOW_HEADERS,
            or_star(http::header::ACCESS_CONTROL_REQUEST_HEADERS),
        );
    }
    let n = rand::random_range(PAD_MIN..=PAD_MAX);
    h.insert(
        "x-padding",
        HeaderValue::from_bytes(&PAD[..n]).expect("全是 X"),
    );
    h
}

/// 按角色写缓冲与缓存头（同 Go 版 `setXHTTPKindHeaders`）。
fn kind_headers(h: &mut HeaderMap, kind: Kind, empty_body: bool) {
    let no_buf = || HeaderValue::from_static("no");
    let no_store = || HeaderValue::from_static("no-store");
    match kind {
        Kind::Duplex | Kind::Downlink => {
            h.insert("x-accel-buffering", no_buf());
            h.insert(http::header::CACHE_CONTROL, no_store());
            h.insert(
                http::header::CONTENT_TYPE,
                HeaderValue::from_static("text/event-stream"),
            );
        }
        Kind::StreamUp => {
            h.insert("x-accel-buffering", no_buf());
            h.insert(http::header::CACHE_CONTROL, no_store());
        }
        Kind::Packet if empty_body => {
            h.insert(http::header::CACHE_CONTROL, no_store());
        }
        Kind::Packet => {}
    }
}

fn reply(status: StatusCode, headers: HeaderMap, body: Body) -> Response<Body> {
    let mut r = Response::new(body);
    *r.status_mut() = status;
    *r.headers_mut() = headers;
    r
}

/// 一个入站的 xhttp 承载：配置 + 会话中转（stream-one 没有会话）。
pub(crate) struct Xhttp {
    pub(super) cfg: Config,
    broker: Option<Arc<Broker>>,
}

impl std::fmt::Debug for Xhttp {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        self.cfg.fmt(f)
    }
}

impl PartialEq for Xhttp {
    fn eq(&self, o: &Self) -> bool {
        self.cfg == o.cfg
    }
}

impl Eq for Xhttp {}

impl Xhttp {
    pub(crate) fn parse(raw: &Raw) -> Result<Self, String> {
        let cfg = Config::parse(raw)?;
        let broker = (cfg.mode != Mode::StreamOne).then(|| Arc::new(Broker::new(&cfg)));
        Ok(Self { cfg, broker })
    }

    /// 同 Go 版 `Server.ServeHTTP`。
    pub(super) async fn handle<B: InBody>(
        self: Arc<Self>,
        req: Request<B>,
        on: &OnConn,
    ) -> Response<Body> {
        let cfg = &self.cfg;
        // host、path 对不上：不带任何附加头的 404
        if !host_matches(request_host(&req), &cfg.host) || !cfg.path_matches(req.uri().path()) {
            return reply(StatusCode::NOT_FOUND, HeaderMap::new(), empty());
        }
        let mut h = xray_headers(cfg, &req);
        if req.method() == Method::OPTIONS {
            return reply(StatusCode::OK, h, empty());
        }
        let (kind, id, seq) = match cfg.classify(&req) {
            Ok(v) => v,
            Err(e) => return reply(e.status(), h, empty()),
        };
        for (k, v) in &cfg.headers {
            if req.headers().get(k.as_str()).and_then(|x| x.to_str().ok()) != Some(v.as_str()) {
                return reply(StatusCode::NOT_FOUND, h, empty());
            }
        }
        let empty_body = hyper::body::Body::size_hint(req.body()).exact() == Some(0);
        kind_headers(&mut h, kind, empty_body);
        match kind {
            Kind::Duplex => {
                let (tx, rx) = mpsc::channel(8);
                on(
                    Box::new(H2Io {
                        body: req.into_body(),
                        pending: Bytes::new(),
                        tx,
                    }),
                    None,
                );
                reply(StatusCode::OK, h, out_body(rx))
            }
            Kind::Packet => match self.packet(req, &id, &seq, on).await {
                Ok(()) => reply(StatusCode::OK, h, empty()),
                Err(e) => reply(e.status(), h, empty()),
            },
            Kind::Downlink => match self.open(&id, on) {
                Ok(s) => {
                    let guard = DownGuard::attach(&s, cfg.downlink_grace());
                    reply(StatusCode::OK, h, DownBody { s, _guard: guard }.boxed())
                }
                Err(e) => reply(e.status(), h, empty()),
            },
            Kind::StreamUp => {
                let s = match self
                    .open(&id, on)
                    .and_then(|s| s.claim(Kind::StreamUp).map(|()| s))
                {
                    Ok(s) => s,
                    Err(e) => return reply(e.status(), h, empty()),
                };
                let (tx, rx) = mpsc::channel::<Bytes>(1);
                tokio::spawn(pump_stream_up(req.into_body(), s, tx));
                reply(StatusCode::OK, h, out_body(rx))
            }
        }
    }

    /// packet-up 上行包：读负载（≤ sc_max_each_post_bytes）→ 开会话 → 按序号入队。
    async fn packet<B: InBody>(
        &self,
        req: Request<B>,
        id: &str,
        seq: &str,
        on: &OnConn,
    ) -> Result<(), XErr> {
        let cfg = &self.cfg;
        let declared = req
            .headers()
            .get(http::header::CONTENT_LENGTH)
            .and_then(|v| v.to_str().ok())
            .and_then(|v| v.trim().parse::<u64>().ok());
        if declared.is_some_and(|n| n > cfg.max_post as u64) {
            return Err(XErr::TooLarge);
        }
        let seq: u64 = seq.parse().map_err(|_| XErr::Bad)?;
        let payload = uplink_payload(cfg, req).await?;
        let s = self.open(id, on)?;
        s.claim(Kind::Packet)?;
        s.up.push(seq, payload)
    }

    /// 取会话；第一次出现时建会话并起协议会话（认证通过时经回调告诉中转）。
    fn open(&self, id: &str, on: &OnConn) -> Result<Arc<Session>, XErr> {
        let broker = self.broker.as_ref().ok_or(XErr::Bad)?;
        let (s, created) = broker.open(id)?;
        if created {
            let io = SessionIo {
                broker: broker.clone(),
                id: id.to_owned(),
                s: s.clone(),
                read_buf: Bytes::new(),
                write_seq: 0,
            };
            let (b, id) = (broker.clone(), id.to_owned());
            on(Box::new(io), Some(Box::new(move || b.authenticated(&id))));
        }
        Ok(s)
    }
}

fn out_body(rx: mpsc::Receiver<Bytes>) -> Body {
    OutBody {
        rx,
        done: false,
        grpc: false,
    }
    .boxed()
}

/// 读 packet-up 的负载（同 Go 版 `uplinkPayload`）：header 拼 `key-0..`，cookie 拼 `key_0..`
/// （都是 base64url 无填充），body 读请求体，auto 三者依次拼接。超过上限即拒。
async fn uplink_payload<B: InBody>(cfg: &Config, req: Request<B>) -> Result<Bytes, XErr> {
    let limit = cfg.max_post;
    let place = cfg.uplink_data_placement.as_str();
    let b64 = base64::engine::general_purpose::URL_SAFE_NO_PAD;
    let mut out = BytesMut::new();
    if matches!(place, "header" | "auto") {
        let mut enc = String::new();
        for i in 0.. {
            match req
                .headers()
                .get(format!("{}-{i}", cfg.uplink_data_key))
                .and_then(|v| v.to_str().ok())
                .filter(|v| !v.is_empty())
            {
                Some(v) => enc.push_str(v),
                None => break,
            }
        }
        out.extend_from_slice(&b64.decode(enc).map_err(|_| XErr::Bad)?);
    }
    if matches!(place, "cookie" | "auto") {
        let mut enc = String::new();
        for i in 0.. {
            match cookie_get(&req, &format!("{}_{i}", cfg.uplink_data_key)) {
                Some(v) => enc.push_str(&v),
                None => break,
            }
        }
        out.extend_from_slice(&b64.decode(enc).map_err(|_| XErr::Bad)?);
    }
    if out.len() > limit {
        return Err(XErr::TooLarge);
    }
    if !matches!(place, "header" | "cookie") {
        let mut body = req.into_body();
        while let Some(f) = body.frame().await {
            let f = f.map_err(|_| XErr::Bad)?;
            if let Ok(d) = f.into_data() {
                if out.len() + d.len() > limit {
                    return Err(XErr::TooLarge);
                }
                out.extend_from_slice(&d);
            }
        }
    }
    Ok(out.freeze())
}

/// stream-up：请求体按到达的块排进上行队列（序号本端分配），读完即上行半关闭；出错关上行。
/// 结束时丢掉 `_done`，响应随之结束。
async fn pump_stream_up<B: InBody>(mut body: B, s: Arc<Session>, _done: mpsc::Sender<Bytes>) {
    loop {
        match body.frame().await {
            None => return s.up.close(true),
            Some(Err(_)) => return s.up.close(false),
            Some(Ok(f)) => {
                let Ok(d) = f.into_data() else { continue };
                if d.is_empty() {
                    continue;
                }
                // 队列满时在这里等，等于给上行限速
                if std::future::poll_fn(|cx| s.up.poll_store(cx, None, &d))
                    .await
                    .is_err()
                {
                    return s.up.close(false);
                }
            }
        }
    }
}
