//! Fless 入站，同 Go 版 `kernel/fless.go`：TCP 443 上 REALITY（必须）→ 承载外壳
//! （direct / ftps / webdav）→ AnyTLS 会话（口令是用户 UUID，缺省填充方案）→ 每条子流再套
//! 「目标确认 + 分帧 + 方向 FIN」（见 [`stream`]）。
//!
//! 与普通 AnyTLS 的差别：认证失败直接关（不回落）；认证后 10 秒内没有目标子流就关；
//! 同时在跑的外层连接上限 256，子流上限 256。
//!
//! 非对称拓扑（上行、下行各走一条物理连接，见 [`asym`]）下，外壳握手之后先过方向握手，
//! 拼出的逻辑流里再跑上面这一套。附加入口（同一入站在另外 1 至 3 个 IP 上各开一个 443，各有自己的 REALITY 与外壳，用户表、
//! 准入与流量共用）按连接落在哪个本地地址来选。内部转交链见 [`relay`]。

mod asym;
pub(crate) mod carrier;
mod direction;
pub(crate) mod relay;
pub(crate) mod stream;

use std::io;
use std::net::{IpAddr, SocketAddr};
use std::sync::Arc;
use std::sync::atomic::{AtomicUsize, Ordering};

use pdnd_reality::RealityServerTarget;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite};
use tokio::sync::watch;

use crate::connerr::{self, Category, Stage};
use crate::vless::{Proto, Shared, Spec, anytls};
use carrier::Carrier;

#[cfg(test)]
mod asym_tests;
#[cfg(test)]
mod relay_tests;
#[cfg(test)]
mod tests;

type Raw = serde_json::Map<String, serde_json::Value>;

/// 同时在跑的外层连接上限（同 Go 版 `len(a.active) >= 256`）。
const MAX_ACTIVE: usize = 256;
/// 协议参数白名单。
const KEYS: [&str; 14] = [
    "security",
    "network",
    "carrier",
    "wire_version",
    "dest",
    "server_names",
    "private_key",
    "short_ids",
    "max_time_diff",
    "xver",
    "topology",
    "scope",
    "additional_listeners",
    "relay",
];
/// 节点编排层的公共键（同 Go 版 `base.IsConfigEnvelopeKey`）。
pub(crate) const ENVELOPE: [&str; 9] = [
    "server_port",
    "listen_ip",
    "protocol",
    "outbounds",
    "routes",
    "final",
    "rule_sets",
    "speed_limit_kbps",
    "bandwidth_limit_mbps",
];

/// 附加入口的报错（同 Go 版，不细分原因）。
const EXTRA_INVALID: &str = "fless 附加入口需要非对称模式、1至3个独立IP地址及完整REALITY配置";
const EXTRA_KEYS: [&str; 8] = [
    "listen",
    "carrier",
    "dest",
    "server_names",
    "private_key",
    "short_ids",
    "max_time_diff",
    "xver",
];

/// 一个附加入口。
#[derive(Debug)]
pub(crate) struct Endpoint {
    pub(crate) listen: IpAddr,
    /// 只有测试里的明文入口是 None。
    pub(crate) reality: Option<Arc<RealityServerTarget>>,
    carrier: Carrier,
}

/// 一代入站的 Fless 状态。
#[derive(Debug)]
pub(crate) struct State {
    pub(crate) carrier: Carrier,
    active: AtomicUsize,
    /// 非对称拓扑的准入状态；标准拓扑为 None。
    pub(crate) asym: Option<asym::Owner>,
    pub(crate) extra: Vec<Endpoint>,
    /// 内部转交链；没配为 None。
    pub(crate) relay: Option<relay::Relay>,
}

/// 外层连接名额：析构时归还。
struct Permit<'a>(&'a AtomicUsize);

impl Drop for Permit<'_> {
    fn drop(&mut self) {
        self.0.fetch_sub(1, Ordering::Relaxed);
    }
}

impl State {
    /// 连接落在哪个附加入口上；主入口返回 None。
    pub(crate) fn endpoint(&self, local: IpAddr) -> Option<&Endpoint> {
        let local = local.to_canonical();
        self.extra.iter().find(|e| e.listen == local)
    }

    fn enter(&self) -> Option<Permit<'_>> {
        let mut n = self.active.load(Ordering::Relaxed);
        loop {
            if n >= MAX_ACTIVE {
                return None;
            }
            match self
                .active
                .compare_exchange_weak(n, n + 1, Ordering::Relaxed, Ordering::Relaxed)
            {
                Ok(_) => return Some(Permit(&self.active)),
                Err(now) => n = now,
            }
        }
    }
}

/// 字符串值去首尾空白；不是字符串当空（同 Go 版 `base.RawString`）。
fn text<'a>(raw: &'a Raw, key: &str) -> &'a str {
    raw.get(key).and_then(|v| v.as_str()).unwrap_or("").trim()
}

/// 拓扑与 scope 的口径同 Go 版 `flessTopology`；非对称时返回 scope。
fn asymmetric(raw: &Raw) -> Result<Option<[u8; 16]>, String> {
    let topology = match raw.get("topology") {
        None => "standard",
        Some(v) => match v.as_str() {
            Some(t @ ("standard" | "asymmetric")) => t,
            _ => return Err("fless topology 不合法".into()),
        },
    };
    if topology == "standard" {
        if raw.contains_key("scope") {
            return Err("standard 不接受非对称scope".into());
        }
        return Ok(None);
    }
    let scope = raw.get("scope").and_then(|v| v.as_str()).unwrap_or("");
    let ok = scope.len() == 32 && scope.bytes().all(|b| b.is_ascii_hexdigit());
    if !ok {
        return Err("非对称scope必须为32位十六进制".into());
    }
    let mut out = [0u8; 16];
    for (i, b) in out.iter_mut().enumerate() {
        *b = u8::from_str_radix(&scope[i * 2..i * 2 + 2], 16).unwrap_or(0);
    }
    if out == [0; 16] {
        return Err("非对称scope不能为空".into());
    }
    Ok(Some(out))
}

/// 主入口之外还要绑的地址：各附加入口（端口同主入口），再加 owner 的内部链监听。没有就是空。
pub(crate) fn binds(spec: &Spec, port: u16) -> Vec<SocketAddr> {
    let Some(f) = spec.fless.as_ref() else {
        return Vec::new();
    };
    let extra = f.extra.iter().map(|e| SocketAddr::new(e.listen, port));
    extra
        .chain(f.relay.as_ref().and_then(relay::Relay::listen))
        .collect()
}

/// 这条连接是不是落在 owner 的内部链监听上。
pub(crate) fn on_relay(spec: &Spec, local: SocketAddr) -> bool {
    let listen = spec.fless.as_ref().and_then(|f| f.relay.as_ref()?.listen());
    listen == Some(SocketAddr::new(local.ip().to_canonical(), local.port()))
}

/// 具体的单播地址（IPv4 映射的 IPv6 归成 IPv4）。
fn exact_ip(s: &str) -> Option<IpAddr> {
    let ip = s.parse::<IpAddr>().ok()?.to_canonical();
    (!ip.is_unspecified() && !ip.is_multicast()).then_some(ip)
}

fn has_null(v: &serde_json::Value) -> bool {
    match v {
        serde_json::Value::Null => true,
        serde_json::Value::Array(a) => a.iter().any(has_null),
        serde_json::Value::Object(o) => o.values().any(has_null),
        _ => false,
    }
}

/// 附加入口的口径同 Go 版 `flessAdditionalSpecs`：1 至 3 项、不认未知键与任何 null、
/// 主入口与各项的地址都必须是具体 IP 且互不重复，每项按一份完整的 fless 配置再校验一遍。
fn extras(raw: &Raw, listen: &str, need_reality: bool) -> Option<Vec<Endpoint>> {
    let value = raw.get("additional_listeners")?;
    let list = value.as_array()?;
    let size = serde_json::to_vec(value).ok()?.len();
    if list.is_empty() || list.len() > 3 || size > 32768 {
        return None;
    }
    let mut seen = vec![exact_ip(listen)?];
    let mut out = Vec::new();
    for item in list {
        let o = item.as_object()?;
        if has_null(item) || o.keys().any(|k| !EXTRA_KEYS.contains(&k.as_str())) {
            return None;
        }
        let mut next = Raw::new();
        for key in ["listen", "carrier", "dest", "private_key"] {
            let v = o.get(key).map_or(Some(""), |v| v.as_str())?;
            next.insert(key.into(), v.into());
        }
        for key in ["server_names", "short_ids"] {
            if let Some(v) = o.get(key) {
                if !v.as_array()?.iter().all(serde_json::Value::is_string) {
                    return None;
                }
                next.insert(key.into(), v.clone());
            }
        }
        let xver = o.get("xver").map_or(Some(0), serde_json::Value::as_i64)?;
        next.insert("xver".into(), xver.into());
        if let Some(v) = o.get("max_time_diff") {
            next.insert("max_time_diff".into(), v.clone());
        }
        let ip = exact_ip(next.remove("listen")?.as_str()?)?;
        if seen.contains(&ip) {
            return None;
        }
        seen.push(ip);
        let security = if need_reality {
            "reality"
        } else {
            "test-plain"
        };
        next.insert("security".into(), security.into());
        next.insert("network".into(), "tcp".into());
        next.insert("wire_version".into(), 1.into());
        next.insert("topology".into(), "asymmetric".into());
        next.insert("scope".into(), raw.get("scope")?.clone());
        let spec = parse(&next, "", need_reality).ok()?;
        out.push(Endpoint {
            listen: ip,
            reality: spec.reality,
            carrier: spec.fless?.carrier,
        });
    }
    Some(out)
}

/// 按 Go 版 `flessAdapter.Validate` 的口径校验配置。`listen` 是主入口的监听地址。
pub(crate) fn parse_spec(raw: &Raw, port: u16, listen: &str) -> Result<Spec, String> {
    // 测试里的明文入口：不过 REALITY，端口随意
    #[cfg(test)]
    if text(raw, "security") == "test-plain" {
        return parse(raw, listen, false);
    }
    if port != 443 {
        return Err("fless 需要 protocol=fless 与端口 443".into());
    }
    parse(raw, listen, true)
}

/// `need_reality` 只有测试里的明文入口传 false（本机没有 REALITY 客户端，外壳以内的部分单独测）。
fn parse(raw: &Raw, listen: &str, need_reality: bool) -> Result<Spec, String> {
    if raw
        .keys()
        .any(|k| !KEYS.contains(&k.as_str()) && !ENVELOPE.contains(&k.as_str()))
    {
        return Err("fless 配置含未支持字段".into());
    }
    for key in ["security", "network", "carrier", "dest", "private_key"] {
        if raw.get(key).is_some_and(|v| !v.is_string()) {
            return Err("fless 配置字段类型不合法".into());
        }
    }
    let version = raw.get("wire_version").and_then(crate::vless::int_value);
    if (need_reality && text(raw, "security") != "reality") || version != Some(1) {
        return Err("fless 需要 security=reality 与 wire_version=1".into());
    }
    if !matches!(text(raw, "network"), "" | "tcp") {
        return Err("fless 外层仅支持 TCP".into());
    }
    let carrier = Carrier::parse(text(raw, "carrier")).ok_or("fless 承载不支持")?;
    let asym = asymmetric(raw)?;
    let reality = if need_reality {
        Some(Arc::new(crate::vless::parse_reality(raw)?))
    } else {
        None
    };
    let extra = match raw.contains_key("additional_listeners") {
        false => Vec::new(),
        true if asym.is_none() => return Err(EXTRA_INVALID.into()),
        true => extras(raw, listen, need_reality).ok_or(EXTRA_INVALID)?,
    };
    let relay = relay::parse(raw, asym)?;
    let padding = anytls::parse_padding(None)?;
    Ok(Spec {
        proto: Proto::Fless,
        reality,
        tls: None,
        fallback: None,
        network: Arc::new(crate::transport::Network::Tcp),
        h3: None,
        anytls: Some(Arc::new(padding)),
        fless: Some(Arc::new(State {
            carrier,
            active: AtomicUsize::new(0),
            asym: asym.map(asym::Owner::new),
            extra,
            relay,
        })),
        fraw: None,
    })
}

/// REALITY 认证过的连接：外壳握手 → （非对称：方向握手）→ AnyTLS 认证 → 会话。任何一步不对都直接关，
/// 失败点与文案同 Go `handleAccepted`，在 session 阶段上报（外层连接满了同 Go 不报）。
pub(crate) async fn serve<S>(
    mut s: S,
    peer: SocketAddr,
    local: SocketAddr,
    sh: &Shared,
    closed: watch::Receiver<bool>,
) where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let Some(state) = sh.spec.fless.clone() else {
        return;
    };
    let Some(permit) = state.enter() else {
        tracing::debug!(%peer, "fless 外层连接已达上限，拒绝");
        return;
    };
    // 外壳跟着入口走
    let carrier = state
        .endpoint(local.ip())
        .map_or(state.carrier, |e| e.carrier);
    let first = match carrier::accept(&mut s, carrier).await {
        Ok(rest) => rest,
        Err(e) => return sh.stats.report(Stage::Session, peer, &e),
    };
    // 入口不看票据，原样转给 owner
    if let Some(r) = state.relay.as_ref().filter(|r| r.is_entry()) {
        if let Err(e) = relay::forward(s, first, peer, r, closed).await {
            sh.stats.report(Stage::Session, peer, &e);
        }
        return;
    }
    if let Some(owner) = &state.asym {
        if let Err(e) = asym::serve(s, first, peer, sh, closed, owner, permit).await {
            sh.stats.report(Stage::Session, peer, &e);
        }
        return;
    }
    session(s, first, peer, sh, closed, None).await;
}

/// 外壳以内的会话：`first` 是已经读到的字节；`bound` 是非对称票据上的用户号，内层认出的必须是同一个。
async fn session<S>(
    mut s: S,
    mut first: Vec<u8>,
    peer: SocketAddr,
    sh: &Shared,
    closed: watch::Receiver<bool>,
    bound: Option<i64>,
) where
    S: AsyncRead + AsyncWrite + Unpin,
{
    // 非对称下内层失败同 Go `handleFlessLogical` 一律打 auth 标
    let refuse = |e: io::Error| {
        let e = if bound.is_some() {
            connerr::mark(Category::Auth, e)
        } else {
            e
        };
        sh.stats.report(Stage::Session, peer, &e);
    };
    // 认证只看第一次读（同 AnyTLS）；外壳多读到的字节就算这一次
    if first.is_empty() {
        let mut buf = vec![0u8; 16 * 1024];
        match tokio::time::timeout(carrier::TIMEOUT, s.read(&mut buf)).await {
            Ok(Ok(n)) if n > 0 => {
                buf.truncate(n);
                first = buf;
            }
            // 对端直接关是正常关闭
            Ok(Ok(_)) => return,
            Ok(Err(e)) => return refuse(e),
            Err(_) => return refuse(connerr::timed_out("fless authentication: i/o timeout")),
        }
    }
    let Some((user, used)) = anytls::authenticate(&first, sh) else {
        // 同 Go sing-anytls：口令对不上报 "unknown user password: fallback disabled"；
        // 认证头凑不够是 io.EOF，不报
        if first.get(..32).is_some_and(|k| sh.lookup(k).is_none()) {
            refuse(io::Error::new(
                io::ErrorKind::InvalidData,
                "unknown user password: fallback disabled",
            ));
        }
        return;
    };
    if bound.is_some_and(|id| id != user.id) {
        let e = connerr::mark(Category::Auth, "connection failed");
        return sh.stats.report(Stage::Session, peer, &e);
    }
    let rest = first.split_off(used);
    anytls::serve(s, rest, user, peer, sh, closed).await;
}
