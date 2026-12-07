//! VLESS 入站（裸 TCP、普通 TLS 或 REALITY），与 Go 版 `kernel/vless*.go` 同约定：
//! 凭据是用户 UUID；flow 由客户端每条连接自带（空 / xtls-rprx-vision / xtls-rprx-vision-udp443），
//! Vision 在 REALITY 与普通 TLS 上收（同 Go 版）。REALITY 的握手、伪装与 Vision 填充用 `pdnd-reality`（改自 shoes）。
//!
//! 第一批：tcp 传输、TCP / UDP / mux（XUDP）命令、直连出站、流量计数、在线设备、删人踢线、按用户限速；
//! 之后补了设备数、连接数、认证失败的回落（fallback）与普通 TLS（file / self 证书）；ws / httpupgrade / grpc / h2 传输也已接上。
//!
//! VMess 也走这一套（无 REALITY、无回落：认证失败排空），请求头与 body 编解码见 [`vmess`]、[`vmess_body`]。
//!
//! Trojan 与 VLESS 共用这一套（安全层、传输、回落、限速、会话表），只是请求头与 UDP 帧不同，见 [`trojan`]。

pub(crate) mod anytls;
#[cfg(test)]
pub(crate) use anytls::client as anytls_client;
pub(crate) mod conn;
mod mux;
mod naive;
mod proxy;
#[cfg(test)]
pub(crate) use naive::Padded as naive_padded;
mod request;
#[cfg(test)]
mod tests_vmess;
mod trojan;
mod vmess;
mod vmess_body;

use std::collections::{HashMap, HashSet};
use std::sync::{Arc, RwLock};

use base64::Engine;
use pdnd_node::User;
use pdnd_reality::RealityServerTarget;
use tokio::sync::watch;

use crate::limit::{Bucket, Limiters};
use crate::quota::UserCaps;
use crate::stats::{Counter, Stats};

/// max_time_diff 上限（秒），同 Go 版 10 分钟。
const MAX_TIME_DIFF_SECS: u64 = 600;

type Raw = serde_json::Map<String, serde_json::Value>;

/// 入站协议：两者共用连接层，只有请求头、响应与 UDP 帧不同。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum Proto {
    Vless,
    Trojan,
    Vmess,
    Anytls,
    Naive,
    Socks,
    Http,
    Fless,
    Fraw,
}

impl Proto {
    fn name(self) -> &'static str {
        match self {
            Self::Vless => "vless",
            Self::Trojan => "trojan",
            Self::Vmess => "vmess",
            Self::Anytls => "anytls",
            Self::Naive => "naive",
            Self::Socks => "socks",
            Self::Http => "http",
            Self::Fless => "fless",
            Self::Fraw => "fraw",
        }
    }
}

/// 解析好的入站配置。
pub(crate) struct Spec {
    pub(crate) proto: Proto,
    /// security reality 时的 REALITY 配置（这时 `tls` 不看，同 Go 版）。
    pub(crate) reality: Option<Arc<RealityServerTarget>>,
    /// 普通 TLS；与 reality 都是 None 为裸 VLESS。
    pub(crate) tls: Option<Arc<crate::tls::TlsSpec>>,
    /// 认证失败的回落目标（host:port）；None 由中性 404 页面接住。
    pub(crate) fallback: Option<String>,
    /// 传输：tcp 或 ws / httpupgrade / grpc / h2（回落只在 tcp 上，同 Go 版）。
    pub(crate) network: Arc<crate::transport::Network>,
    /// xhttp-h3 的 QUIC 配置（证书同普通 TLS 的键，但不看 `tls` 开关）。
    pub(crate) h3: Option<Arc<quinn::ServerConfig>>,
    /// anytls 的填充方案；其他协议为 None。
    pub(crate) anytls: Option<Arc<anytls::Padding>>,
    /// fless 的承载外壳与连接名额；其他协议为 None。
    pub(crate) fless: Option<Arc<crate::fless::State>>,
    /// fraw 的对端池与预共享准备表；其他协议为 None。
    pub(crate) fraw: Option<Arc<crate::fraw::State>>,
}

/// 入站要绑的监听：换代时监听种类不同（或 mKCP 参数变了）必须重绑，不能原地换。
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) enum Listen {
    Tcp,
    Mkcp(Arc<crate::transport::mkcp::Config>),
    H3,
}

impl Spec {
    /// 同 Go 版：REALITY 优先走 TCP；否则 mkcp、xhttp-h3 改听 UDP。
    pub(crate) fn listen(&self) -> Listen {
        match (&*self.network, &self.reality) {
            (crate::transport::Network::Mkcp(m), None) => Listen::Mkcp(m.clone()),
            (crate::transport::Network::XhttpH3(_), None) => Listen::H3,
            _ => Listen::Tcp,
        }
    }
}

/// 按 Go 版 `vless.go` 与 `transport/reality/config.go` 的口径校验配置。
pub(crate) fn parse_spec(raw: &Raw) -> Result<Spec, String> {
    parse_with(raw, Proto::Vless)
}

/// 按 Go 版 `trojan.go` Validate 的口径：传输少了 xhttp，ws / httpupgrade 不能叠 REALITY。
pub(crate) fn parse_trojan_spec(raw: &Raw) -> Result<Spec, String> {
    parse_with(raw, Proto::Trojan)
}

/// 按 Go 版 `vmess.go` Validate 的口径：传输同 vless 全套，没有 REALITY 与回落；
/// raw 里的 `security` 是 VMess 加密方式（不是 TLS），TLS 只看 `tls` 开关；alterId 必须为 0。
pub(crate) fn parse_vmess_spec(raw: &Raw) -> Result<Spec, String> {
    let sec = raw
        .get("security")
        .and_then(|v| v.as_str())
        .unwrap_or_default()
        .trim()
        .to_ascii_lowercase();
    if !matches!(
        sec.as_str(),
        "" | "none" | "zero" | "aes-128-gcm" | "chacha20-poly1305" | "auto"
    ) {
        return Err(format!(
            "native vmess currently accepts none/zero/aes-128-gcm/chacha20-poly1305/auto; unsupported {sec:?}"
        ));
    }
    if let Some(a) = raw.get("alterId")
        && !matches!(a, serde_json::Value::Null)
        && !matches!(a.as_str(), Some(""))
        && int_value(a) != Some(0)
    {
        return Err("native vmess does not accept legacy alterId".into());
    }
    let network = crate::transport::parse(
        raw,
        "vmess",
        &[
            "ws",
            "httpupgrade",
            "grpc",
            "h2",
            "xhttp",
            "xhttp-h3",
            "mkcp",
        ],
    )?;
    let mut h3 = None;
    if matches!(network, crate::transport::Network::XhttpH3(_)) {
        let tls = crate::tls::h3_server_config(raw).map_err(|e| format!("vmess xhttp-h3 {e}"))?;
        h3 = Some(crate::transport::h3::server_config(tls)?);
    }
    let tls = if h3.is_some() {
        None
    } else {
        crate::tls::parse(raw)?
    };
    Ok(Spec {
        proto: Proto::Vmess,
        reality: None,
        tls,
        fallback: None,
        network: Arc::new(network),
        h3,
        anytls: None,
        fless: None,
        fraw: None,
    })
}

/// 按 Go 版 `anytls.go` Validate 的口径：只走 TCP；security none / reality；
/// 非 REALITY 时配了证书才起 TLS（只认 1.3），`tls` 必须是布尔、开了就得有证书。
pub(crate) fn parse_anytls_spec(raw: &Raw) -> Result<Spec, String> {
    let s = |k: &str| {
        raw.get(k)
            .and_then(|v| v.as_str())
            .unwrap_or_default()
            .trim()
            .to_ascii_lowercase()
    };
    let net = s("network");
    if !net.is_empty() && net != "tcp" {
        return Err(format!("anytls requires TCP transport, got {net:?}"));
    }
    let network = crate::transport::parse(raw, "anytls", &[])?;
    let mut reality = None;
    let mut tls = None;
    match s("security").as_str() {
        "" | "none" => {
            let has_cert = crate::tls::has_certificate(raw);
            if has_cert {
                tls = Some(crate::tls::build(raw, true).map_err(|e| format!("anytls {e}"))?);
            }
            if let Some(v) = raw.get("tls") {
                let enabled = v.as_bool().ok_or("anytls tls must be boolean")?;
                if enabled && !has_cert {
                    return Err("anytls enabled TLS requires cert_path and key_path".into());
                }
            }
        }
        "reality" => {
            reality = Some(Arc::new(
                parse_reality(raw).map_err(|e| format!("anytls {e}"))?,
            ));
            if raw.get("tls").and_then(serde_json::Value::as_bool) == Some(true) {
                return Err("anytls cannot stack REALITY and certificate TLS".into());
            }
        }
        other => return Err(format!("anytls rejects unsupported security {other:?}")),
    }
    let padding = anytls::parse_padding(raw.get("padding_scheme"))?;
    let fallback =
        crate::fallback::parse_addr(raw.get("fallback")).map_err(|e| format!("anytls {e}"))?;
    Ok(Spec {
        proto: Proto::Anytls,
        reality,
        tls,
        fallback,
        network: Arc::new(network),
        h3: None,
        anytls: Some(Arc::new(padding)),
        fless: None,
        fraw: None,
    })
}

/// 按 Go 版 `naive.go` Validate 的口径：只走 TCP，security 只能 none，必须开 TLS（ALPN h2 / http/1.1）。
pub(crate) fn parse_socks_spec(raw: &Raw) -> Result<Spec, String> {
    proxy::parse_spec(raw, Proto::Socks)
}

pub(crate) fn parse_http_spec(raw: &Raw) -> Result<Spec, String> {
    proxy::parse_spec(raw, Proto::Http)
}

pub(crate) fn parse_naive_spec(raw: &Raw) -> Result<Spec, String> {
    let s = |k: &str| {
        raw.get(k)
            .and_then(|v| v.as_str())
            .unwrap_or_default()
            .trim()
            .to_ascii_lowercase()
    };
    let net = s("network");
    if !net.is_empty() && net != "tcp" {
        return Err("native naive currently accepts tcp only".into());
    }
    let sec = s("security");
    if !sec.is_empty() && sec != "none" {
        return Err(format!("native naive rejects unsupported security {sec:?}"));
    }
    if raw.get("tls").and_then(serde_json::Value::as_bool) != Some(true) {
        return Err("native naive requires TLS with ALPN h2".into());
    }
    let tls = Some(crate::tls::build(raw, false)?);
    let fallback =
        crate::fallback::parse_addr(raw.get("fallback")).map_err(|e| format!("naive {e}"))?;
    Ok(Spec {
        proto: Proto::Naive,
        reality: None,
        tls,
        fallback,
        network: Arc::new(crate::transport::Network::Tcp),
        h3: None,
        anytls: None,
        fless: None,
        fraw: None,
    })
}

fn parse_with(raw: &Raw, proto: Proto) -> Result<Spec, String> {
    let s = |k: &str| {
        raw.get(k)
            .and_then(|v| v.as_str())
            .unwrap_or_default()
            .trim()
            .to_ascii_lowercase()
    };
    let allowed: &[&str] = match proto {
        Proto::Vless => &[
            "ws",
            "httpupgrade",
            "grpc",
            "h2",
            "xhttp",
            "xhttp-h3",
            "mkcp",
        ],
        Proto::Trojan
        | Proto::Vmess
        | Proto::Anytls
        | Proto::Naive
        | Proto::Socks
        | Proto::Http
        | Proto::Fless
        | Proto::Fraw => &["ws", "httpupgrade", "grpc", "h2", "mkcp"],
    };
    let mut network = crate::transport::parse(raw, proto.name(), allowed)?;
    let fallback = crate::fallback::parse_addr(raw.get("fallback"))?;
    let reality = match s("security").as_str() {
        "" | "none" => None,
        "reality" => Some(Arc::new(parse_reality(raw)?)),
        other => {
            return Err(format!(
                "{} 的 security 不支持 {other:?}（只支持 none / reality）",
                proto.name()
            ));
        }
    };
    if reality.is_some()
        && matches!(
            network,
            crate::transport::Network::Ws { .. } | crate::transport::Network::HttpUpgrade { .. }
        )
        && proto == Proto::Trojan
    {
        return Err("native trojan websocket cannot stack REALITY".into());
    }
    // REALITY 下标准客户端把 server name 当 :authority 发（同 Go 版 serveNativeGRPCHosts 与 h2）
    if let (
        Some(r),
        crate::transport::Network::Grpc { hosts, .. } | crate::transport::Network::H2 { hosts, .. },
    ) = (&reality, &mut network)
    {
        if hosts.iter().any(|h| !h.is_empty()) {
            hosts.extend(r.server_names.iter().cloned());
        }
    }
    let mut h3 = None;
    if matches!(network, crate::transport::Network::XhttpH3(_)) {
        // 同 Go 版 Validate：tls 开关只给 TCP；REALITY 走自研 REALITY-QUIC（Rust 版暂无）
        if raw.get("tls").and_then(serde_json::Value::as_bool) == Some(true) {
            return Err("native vless TLS is currently supported on TCP only".into());
        }
        if reality.is_some() {
            return Err(
                "Rust 版 pdnd 暂不支持 xhttp-h3 + REALITY（Go 版为自研 REALITY-QUIC）".into(),
            );
        }
        let tls = crate::tls::h3_server_config(raw).map_err(|e| format!("vless xhttp-h3 {e}"))?;
        h3 = Some(crate::transport::h3::server_config(tls)?);
    }
    let tls = if reality.is_some() || h3.is_some() {
        None
    } else {
        crate::tls::parse(raw)?
    };
    Ok(Spec {
        proto,
        reality,
        tls,
        fallback,
        network: Arc::new(network),
        h3,
        anytls: None,
        fless: None,
        fraw: None,
    })
}

/// 字符串或字符串数组 → 列表。
fn string_list(v: Option<&serde_json::Value>) -> Result<Vec<String>, String> {
    match v {
        None | Some(serde_json::Value::Null) => Ok(Vec::new()),
        Some(serde_json::Value::String(s)) => Ok(vec![s.clone()]),
        Some(serde_json::Value::Array(a)) => a
            .iter()
            .map(|x| {
                x.as_str()
                    .map(str::to_owned)
                    .ok_or_else(|| "不是字符串".to_owned())
            })
            .collect(),
        Some(_) => Err("必须是字符串或字符串数组".into()),
    }
}

pub(crate) fn parse_reality(raw: &Raw) -> Result<RealityServerTarget, String> {
    let dest = raw
        .get("dest")
        .and_then(|v| v.as_str())
        .unwrap_or_default()
        .trim()
        .to_owned();
    if dest.is_empty() {
        return Err("reality 需要 dest".into());
    }
    let port_ok = dest
        .rsplit_once(':')
        .is_some_and(|(h, p)| !h.is_empty() && p.parse::<u16>().is_ok());
    if !port_ok {
        return Err(format!("reality dest 必须是 host:port，收到 {dest:?}"));
    }
    let names =
        string_list(raw.get("server_names")).map_err(|e| format!("reality server_names: {e}"))?;
    if names.is_empty() {
        return Err("reality 至少需要一个 server_name".into());
    }
    let mut server_names = HashSet::new();
    for n in names {
        let n = n.trim().trim_end_matches('.').to_ascii_lowercase();
        if n.is_empty() || n.contains([' ', '/', '\\']) {
            return Err(format!("reality server_name {n:?} 无效"));
        }
        server_names.insert(n);
    }
    let private_key = decode_key(
        raw.get("private_key")
            .and_then(|v| v.as_str())
            .unwrap_or_default(),
    )?;
    let mut ids =
        string_list(raw.get("short_ids")).map_err(|e| format!("reality short_ids: {e}"))?;
    if ids.is_empty() {
        ids.push(String::new());
    }
    let mut short_ids = Vec::new();
    for id in ids {
        let id = id.trim();
        let bytes = (id.len() <= 16 && id.len() % 2 == 0)
            .then(|| hex_decode(id))
            .flatten()
            .ok_or_else(|| format!("reality short_id {id:?} 必须是不超过 16 位的偶数位十六进制"))?;
        let mut out = [0u8; 8];
        out[..bytes.len()].copy_from_slice(&bytes);
        if !short_ids.contains(&out) {
            short_ids.push(out);
        }
    }
    let max_time_diff = match raw.get("max_time_diff") {
        None | Some(serde_json::Value::Null) => None,
        Some(v) => {
            let ms = duration_ms(v).ok_or("reality max_time_diff 必须是非负整数秒或 duration")?;
            if ms > MAX_TIME_DIFF_SECS * 1000 {
                return Err("reality max_time_diff 不能超过 10 分钟".into());
            }
            (ms > 0).then_some(ms)
        }
    };
    let xver = match raw.get("xver") {
        None | Some(serde_json::Value::Null) => 0,
        Some(v) => int_value(v)
            .filter(|n| (0..=2).contains(n))
            .and_then(|n| u8::try_from(n).ok())
            .ok_or("reality xver 必须是 0、1 或 2")?,
    };
    Ok(RealityServerTarget {
        private_key,
        short_ids,
        server_names,
        dest,
        max_time_diff,
        cipher_suites: Vec::new(),
        xver,
    })
}

fn decode_key(v: &str) -> Result<[u8; 32], String> {
    use base64::engine::general_purpose::{STANDARD, STANDARD_NO_PAD, URL_SAFE, URL_SAFE_NO_PAD};
    let v = v.trim();
    if v.is_empty() {
        return Err("reality private_key 不能为空".into());
    }
    [URL_SAFE_NO_PAD, URL_SAFE, STANDARD_NO_PAD, STANDARD]
        .iter()
        .find_map(|e| e.decode(v).ok().and_then(|b| <[u8; 32]>::try_from(b).ok()))
        .ok_or_else(|| "reality private_key 必须是 32 字节 base64url 私钥".into())
}

fn hex_decode(s: &str) -> Option<Vec<u8>> {
    (0..s.len())
        .step_by(2)
        .map(|i| u8::from_str_radix(s.get(i..i + 2)?, 16).ok())
        .collect()
}

/// JSON 整数或整数串（同 Go 版 `confnum.Int64`）。
pub(crate) fn int_value(v: &serde_json::Value) -> Option<i64> {
    match v {
        serde_json::Value::Number(n) => n.as_i64().or_else(|| {
            n.as_f64()
                .filter(|f| f.fract() == 0.0 && f.abs() < 1e15)
                .map(|f| f as i64)
        }),
        serde_json::Value::String(s) => s.trim().parse().ok(),
        _ => None,
    }
}

/// 时长（毫秒）：整数秒，或 Go duration 串（如 `90s`、`1m30s`、`500ms`）。
pub(crate) fn duration_ms(v: &serde_json::Value) -> Option<u64> {
    if let Some(s) = v.as_str()
        && let Some(ms) = go_duration_ms(s.trim())
    {
        return Some(ms);
    }
    int_value(v)
        .and_then(|n| u64::try_from(n).ok())
        .and_then(|n| n.checked_mul(1000))
}

fn go_duration_ms(s: &str) -> Option<u64> {
    if s.is_empty() || s.starts_with(|c: char| !c.is_ascii_digit()) {
        return None;
    }
    let mut total = 0f64;
    let mut rest = s;
    while !rest.is_empty() {
        let num_end = rest
            .find(|c: char| !(c.is_ascii_digit() || c == '.'))
            .unwrap_or(rest.len());
        let n: f64 = rest[..num_end].parse().ok()?;
        rest = &rest[num_end..];
        let unit_end = rest
            .find(|c: char| c.is_ascii_digit())
            .unwrap_or(rest.len());
        let scale = match &rest[..unit_end] {
            "ms" => 1.0,
            "s" => 1000.0,
            "m" => 60_000.0,
            "h" => 3_600_000.0,
            _ => return None,
        };
        rest = &rest[unit_end..];
        total += n * scale;
    }
    // 毫秒以下舍去；上限由调用方查
    (total.is_finite() && total < 1e15).then_some(total as u64)
}

/// 用户 UUID 文本（带不带连字符都认）→ 16 字节。
pub(crate) fn parse_uuid(s: &str) -> Option<[u8; 16]> {
    let hex: String = s.chars().filter(|c| *c != '-').collect();
    if hex.len() != 32 {
        return None;
    }
    hex_decode(&hex)?.try_into().ok()
}

/// 用户表里的一条。
pub(crate) struct UserEntry {
    pub(crate) id: i64,
    pub(crate) counter: Arc<Counter>,
    /// 限速、设备数、连接数上限；名单更新时原地改，新连接按新值判。
    pub(crate) caps: UserCaps,
    pub(crate) kick: watch::Sender<bool>,
    /// VMess 的 cmdKey 与 authID 解密块（加用户时算好）；其他协议为 None。
    pub(crate) vmess: Option<vmess::UserKeys>,
}

crate::singmux::mux_user!(UserEntry);

/// 查表键：vless 是 16 字节 UUID，trojan 是口令的 hex(SHA-224)（56 字节，同 Go 版只存摘要）。
type Key = Box<[u8]>;

#[derive(Default, Clone)]
struct Users {
    by_uuid: HashMap<Key, Arc<UserEntry>>,
    /// 凭据（vless 小写 UUID，trojan 口令原文）→ 键。
    by_cred: HashMap<String, Key>,
    /// 用户号 → 键（只有 fraw 填：信令按用户号认人）。
    by_id: HashMap<i64, Key>,
}

/// 一代入站状态；换配置时整个换掉，流量与在线设备在 [`Stats`] 里跨代保留。
pub(crate) struct Shared {
    pub(crate) spec: Spec,
    users: RwLock<Arc<Users>>,
    pub(crate) stats: Arc<Stats>,
    pub(crate) closed: watch::Sender<bool>,
    limiters: Arc<Limiters>,
    node_cap: u32,
}

impl Shared {
    pub(crate) fn new(
        spec: Spec,
        stats: Arc<Stats>,
        limiters: Arc<Limiters>,
        node_cap: u32,
    ) -> Self {
        Self {
            spec,
            users: RwLock::default(),
            stats,
            closed: watch::Sender::new(false),
            limiters,
            node_cap,
        }
    }

    pub(crate) fn limiter(&self, u: &UserEntry) -> Option<Arc<Bucket>> {
        crate::limit::with_node(
            self.limiters.get(u.id, u.caps.speed_kbps(), self.node_cap),
            u.caps.node_bandwidth().as_deref(),
        )
    }

    pub(crate) fn lookup(&self, uuid: &[u8]) -> Option<Arc<UserEntry>> {
        self.users
            .read()
            .unwrap_or_else(|e| e.into_inner())
            .by_uuid
            .get(uuid)
            .cloned()
    }

    fn update(&self, f: impl FnOnce(&mut Users)) {
        let mut g = self.users.write().unwrap_or_else(|e| e.into_inner());
        let mut next = (**g).clone();
        f(&mut next);
        *g = Arc::new(next);
    }

    /// 凭据写法 → 删除与比对用的凭据文本、查表键。
    fn cred_key(&self, raw: &str) -> Option<(String, Key)> {
        match self.spec.proto {
            Proto::Vless | Proto::Vmess => {
                let cred = raw.trim().to_lowercase();
                let uuid = parse_uuid(&cred)?;
                Some((cred, Box::new(uuid)))
            }
            // 同 Go 版：口令就是 UUID 原文（不改大小写），只拒空白与超长
            Proto::Trojan => (!raw.trim().is_empty() && raw.len() <= 256)
                .then(|| (raw.to_owned(), trojan::proof(raw).into_boxed_slice())),
            // 同 Go 版：口令是 UUID 去首尾空白，表里存 SHA-256
            Proto::Anytls | Proto::Fless => {
                let p = raw.trim();
                (!p.is_empty()).then(|| (p.to_owned(), anytls::proof(p).into_boxed_slice()))
            }
            // 同 Go 版：naive / socks / http 的用户名与口令都是 UUID 原文去首尾空白（不改大小写）
            Proto::Naive | Proto::Socks | Proto::Http => {
                let p = raw.trim();
                (!p.is_empty()).then(|| (p.to_owned(), p.as_bytes().into()))
            }
            // 同 Go 版 fraw：口令是 UUID 原文（不去空白、不改大小写），只拒空
            Proto::Fraw => (!raw.is_empty()).then(|| (raw.to_owned(), raw.as_bytes().into())),
        }
    }

    /// fraw 信令按用户号（十进制，同 Go `strconv.FormatInt`）查用户与当前口令；入站已关为 None。
    pub(crate) fn fraw_user(&self, id: &str) -> Option<(Arc<UserEntry>, String)> {
        let n: i64 = id.parse().ok()?;
        if *self.closed.borrow() || n.to_string() != id {
            return None;
        }
        let t = self.users.read().unwrap_or_else(|e| e.into_inner()).clone();
        let key = t.by_id.get(&n)?;
        let e = t.by_uuid.get(key)?.clone();
        Some((e, String::from_utf8(key.to_vec()).ok()?))
    }

    /// 加入或替换用户。凭据与用户号都没变的保留原记录（不断线），只更新上限。
    pub(crate) fn add_users(&self, users: &[User]) {
        let stats = &self.stats;
        let quota = &self.limiters.conns;
        let proto = self.spec.proto.name();
        self.update(|t| {
            for u in users {
                let Some((cred, uuid)) = self.cred_key(&u.uuid) else {
                    tracing::warn!(id = u.id, proto, "用户凭据无效，跳过");
                    continue;
                };
                if let Some(old) = t.by_cred.get(&cred).and_then(|k| t.by_uuid.get(k))
                    && old.id == u.id
                {
                    old.caps.update(u);
                    continue;
                }
                remove_cred(t, &cred);
                // fraw 同 Go：按用户号替换，旧口令的会话撤销
                if self.spec.proto == Proto::Fraw {
                    if u.id <= 0 {
                        tracing::warn!(id = u.id, proto, "用户号无效，跳过");
                        continue;
                    }
                    if let Some(old) = t.by_id.remove(&u.id)
                        && let Some(e) = t.by_uuid.remove(&old)
                    {
                        e.kick.send_replace(true);
                        t.by_cred.retain(|_, v| *v != old);
                    }
                    t.by_id.insert(u.id, uuid.clone());
                }
                // 同一 UUID 换了凭据写法（大小写、连字符）也只留一条
                if let Some(old) = t.by_uuid.remove(&uuid) {
                    old.kick.send_replace(true);
                    t.by_cred.retain(|_, v| *v != uuid);
                }
                t.by_uuid.insert(
                    uuid.clone(),
                    Arc::new(UserEntry {
                        id: u.id,
                        counter: stats.counter(u.id),
                        caps: UserCaps::new(u, quota.clone(), self.stats.plane.clone()),
                        kick: watch::Sender::new(false),
                        vmess: (self.spec.proto == Proto::Vmess).then(|| {
                            vmess::UserKeys::new(
                                &<[u8; 16]>::try_from(&*uuid).expect("vmess 键是 16 字节 UUID"),
                            )
                        }),
                    }),
                );
                t.by_cred.insert(cred, uuid);
            }
        });
    }

    /// 按凭据删，并断开名下连接。
    pub(crate) fn del_users(&self, creds: &[String]) {
        let limiters = &self.limiters;
        self.update(|t| {
            for c in creds {
                let Some((cred, _)) = self.cred_key(c) else {
                    continue;
                };
                if let Some(id) = remove_cred(t, &cred) {
                    limiters.remove(id);
                }
            }
        });
    }

    pub(crate) fn close(&self) {
        self.closed.send_replace(true);
        if let Some(f) = &self.spec.fraw {
            f.close();
        }
    }
}

fn remove_cred(t: &mut Users, cred: &str) -> Option<i64> {
    let key = t.by_cred.remove(cred)?;
    let e = t.by_uuid.remove(&key)?;
    if t.by_id.get(&e.id) == Some(&key) {
        t.by_id.remove(&e.id);
    }
    e.kick.send_replace(true);
    Some(e.id)
}

#[cfg(test)]
#[path = "tests_spec.rs"]
mod tests;
