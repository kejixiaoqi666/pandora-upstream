//! TUIC v5 入站，与 Go 版 `kernel/tuic.go`、`internal/nativewire/tuic` 同口径：
//! QUIC 上用一条单向流认证（UUID + TLS exporter 算出的 token），之后双向流跑 TCP 代理，
//! UDP 走 DATAGRAM（native）或每包一条单向流（quic），由客户端选，服务端两种都收。
//!
//! 与 Go 版的差别：
//! - UUID 写错的用户告警后跳过，不让整批用户都装不上（Go 版整批报错）。
//! - 按目标复查出站、嗅探留到 D 阶段。

pub(crate) mod conn;
#[cfg(test)]
mod e2e;
mod wire;

pub(crate) use wire::uuid_str;

use std::sync::Arc;
use std::time::Duration;

use pdnd_node::User;
use tokio::sync::watch;

use crate::limit::{Bucket, Limiters};
use crate::quicuser::{Table, UserEntry};
use crate::stats::Stats;

type Raw = serde_json::Map<String, serde_json::Value>;

const DEFAULT_AUTH_TIMEOUT: Duration = Duration::from_secs(3);
const DEFAULT_HEARTBEAT: Duration = Duration::from_secs(10);
const DEFAULT_UDP_TIMEOUT: Duration = Duration::from_secs(300);
/// 每个 UDP 会话的上行队列长度，满了丢包。
pub(crate) const UDP_QUEUE: usize = 512;

/// 解析好的入站配置。
pub(crate) struct Spec {
    /// 握手用的 QUIC 配置（证书、ALPN、拥塞控制、传输参数都在里面）。
    pub(crate) server: Arc<quinn::ServerConfig>,
    pub(crate) auth_timeout: Duration,
    pub(crate) heartbeat: Duration,
    pub(crate) udp_timeout: Duration,
}

fn raw_str(raw: &Raw, key: &str) -> String {
    raw.get(key)
        .and_then(serde_json::Value::as_str)
        .unwrap_or_default()
        .trim()
        .to_owned()
}

/// 时长键：没写或写 0 用缺省值。
fn duration(raw: &Raw, key: &str, default: Duration) -> Result<Duration, String> {
    match raw.get(key) {
        None | Some(serde_json::Value::Null) => Ok(default),
        Some(v) => match crate::vless::duration_ms(v) {
            Some(0) => Ok(default),
            Some(ms) => Ok(Duration::from_millis(ms)),
            None => Err(format!("tuic {key}: must be a duration or seconds")),
        },
    }
}

/// 字符串或字符串列表（同 Go `base.StringList`）。
fn string_list(v: Option<&serde_json::Value>) -> Result<Vec<String>, &'static str> {
    use serde_json::Value;
    match v {
        None | Some(Value::Null) => Ok(Vec::new()),
        Some(Value::String(s)) if s.trim().is_empty() => Ok(Vec::new()),
        Some(Value::String(s)) => Ok(vec![s.trim().to_owned()]),
        Some(Value::Array(a)) => a
            .iter()
            .map(|x| {
                x.as_str()
                    .map(str::trim)
                    .filter(|s| !s.is_empty())
                    .map(str::to_owned)
                    .ok_or("列表包含非字符串或空值")
            })
            .collect(),
        Some(_) => Err("必须是字符串或字符串列表"),
    }
}

fn congestion(name: &str) -> Option<Arc<dyn quinn::congestion::ControllerFactory + Send + Sync>> {
    use quinn::congestion::{BbrConfig, CubicConfig, NewRenoConfig};
    Some(match name {
        "" | "cubic" => Arc::new(CubicConfig::default()),
        "new_reno" => Arc::new(NewRenoConfig::default()),
        "bbr" => Arc::new(BbrConfig::default()),
        _ => return None,
    })
}

/// 解析并校验节点配置；检查顺序与报错口径同 Go 版。
pub(crate) fn parse_spec(raw: &Raw, port: u16) -> Result<Spec, String> {
    if port == 0 {
        return Err("tuic port is invalid".into());
    }
    let network = raw_str(raw, "network").to_ascii_lowercase();
    if !network.is_empty() && network != "udp" {
        return Err(format!("tuic requires UDP transport, got {network:?}"));
    }
    let mut tls = crate::tls::h3_server_config(raw).map_err(|e| format!("tuic {e}"))?;
    let cc_name = raw_str(raw, "congestion_control").to_ascii_lowercase();
    let cc = congestion(&cc_name)
        .ok_or_else(|| format!("tuic unsupported congestion_control {cc_name:?}"))?;
    let auth_timeout = duration(raw, "auth_timeout", DEFAULT_AUTH_TIMEOUT)?;
    let heartbeat = duration(raw, "heartbeat", DEFAULT_HEARTBEAT)?;
    let udp_timeout = duration(raw, "udp_timeout", DEFAULT_UDP_TIMEOUT)?;
    let zero_rtt = match raw.get("zero_rtt") {
        None | Some(serde_json::Value::Null) => false,
        Some(serde_json::Value::Bool(b)) => *b,
        Some(_) => return Err("tuic zero_rtt must be boolean".into()),
    };
    if raw.contains_key("udp_over_stream") {
        return Err("tuic 入站没有 udp_over_stream 开关：它是客户端侧的 UDP 中继模式选择，服务端两种都支持，请从配置里去掉".into());
    }
    let alpn = string_list(raw.get("alpn")).map_err(|e| format!("tuic alpn: {e}"))?;
    tls.alpn_protocols = if alpn.is_empty() {
        vec![b"h3".to_vec()]
    } else {
        alpn.into_iter().map(String::into_bytes).collect()
    };
    if zero_rtt {
        // QUIC 的 0-RTT 只认这个取值
        tls.max_early_data_size = u32::MAX;
    }
    let crypto = quinn::crypto::rustls::QuicServerConfig::try_from(tls)
        .map_err(|e| format!("tuic QUIC TLS 配置: {e}"))?;
    // 传输参数同 Go 版：双向、单向并发流各 1024，开 DATAGRAM，空闲 30 秒；保活靠应用层心跳
    let mut t = quinn::TransportConfig::default();
    t.max_idle_timeout(Some(
        quinn::IdleTimeout::try_from(Duration::from_secs(30)).expect("30 秒在 QUIC 空闲上限内"),
    ))
    .max_concurrent_bidi_streams(1024u32.into())
    .max_concurrent_uni_streams(1024u32.into())
    .stream_receive_window((6u32 << 20).into())
    .receive_window((15u32 << 20).into())
    .congestion_controller_factory(cc);
    let mut server = quinn::ServerConfig::with_crypto(Arc::new(crypto));
    server.transport_config(Arc::new(t));
    Ok(Spec {
        server: Arc::new(server),
        auth_timeout,
        heartbeat,
        udp_timeout,
    })
}

/// 用户 UUID 文本 → 用户表的键（规范写法：小写、带连字符）。
pub(crate) fn user_key(uuid: &str) -> Option<String> {
    crate::vless::parse_uuid(uuid.trim()).map(|b| wire::uuid_str(&b))
}

/// 一代入站状态。换配置时整个换掉（旧的随之关闭），流量与在线设备在 [`Stats`] 里跨代保留。
pub(crate) struct Shared {
    pub(crate) spec: Spec,
    table: Table,
    pub(crate) stats: Arc<Stats>,
    pub(crate) closed: watch::Sender<bool>,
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
            table: Table::new(stats.clone(), limiters, node_cap),
            stats,
            closed: watch::Sender::new(false),
        }
    }

    pub(crate) fn limiter(&self, u: &UserEntry) -> Option<Arc<Bucket>> {
        self.table.limiter(u)
    }

    /// 按规范 UUID 文本找人。
    pub(crate) fn find(&self, uuid: &str) -> Option<Arc<UserEntry>> {
        self.table.find(uuid)
    }

    /// 加入或替换用户。UUID 与用户号都没变的保留原记录（不断线），只更新上限。
    pub(crate) fn add_users(&self, users: &[User]) {
        self.table.add_users(users, |u| {
            let key = user_key(&u.uuid);
            if key.is_none() {
                tracing::warn!(id = u.id, "tuic 用户 UUID 无效，跳过");
            }
            key
        });
    }

    /// 按 UUID 删，并断开名下连接。
    pub(crate) fn del_users(&self, creds: &[String]) {
        self.table.del_users(creds, user_key);
    }

    pub(crate) fn close(&self) {
        self.closed.send_replace(true);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn raw(extra: serde_json::Value) -> Raw {
        let c = rcgen::generate_simple_self_signed(vec!["example.test".into()]).unwrap();
        let (cert, key) = (c.cert.pem(), c.signing_key.serialize_pem());
        let mut r = json!({"cert_mode": "self", "cert_pem": cert, "key_pem": key});
        r.as_object_mut()
            .unwrap()
            .extend(extra.as_object().unwrap().clone());
        r.as_object().unwrap().clone()
    }

    fn err(extra: serde_json::Value) -> String {
        parse_spec(&raw(extra), 443).err().expect("应当报错")
    }

    #[test]
    fn spec_defaults_and_values() {
        let s = parse_spec(&raw(json!({})), 443).unwrap();
        assert_eq!(
            (s.auth_timeout, s.heartbeat, s.udp_timeout),
            (DEFAULT_AUTH_TIMEOUT, DEFAULT_HEARTBEAT, DEFAULT_UDP_TIMEOUT)
        );
        let s = parse_spec(
            &raw(json!({
                "network": "UDP", "congestion_control": "BBR", "zero_rtt": true,
                "auth_timeout": "5s", "heartbeat": 3, "udp_timeout": "1m30s", "alpn": ["h3", "tuic"],
            })),
            443,
        )
        .unwrap();
        assert_eq!(
            (s.auth_timeout, s.heartbeat, s.udp_timeout),
            (
                Duration::from_secs(5),
                Duration::from_secs(3),
                Duration::from_secs(90)
            )
        );
        for cc in ["cubic", "new_reno", "bbr", ""] {
            parse_spec(&raw(json!({"congestion_control": cc, "alpn": "h3"})), 443).unwrap();
        }
    }

    #[test]
    fn spec_errors_match_go() {
        assert_eq!(
            parse_spec(&raw(json!({})), 0).err().unwrap(),
            "tuic port is invalid"
        );
        assert_eq!(
            err(json!({"network": "tcp"})),
            "tuic requires UDP transport, got \"tcp\""
        );
        assert!(
            parse_spec(&Raw::new(), 443)
                .err()
                .unwrap()
                .starts_with("tuic ")
        );
        assert_eq!(
            err(json!({"congestion_control": "brutal"})),
            "tuic unsupported congestion_control \"brutal\""
        );
        for k in ["auth_timeout", "heartbeat", "udp_timeout"] {
            assert!(err(json!({k: "soon"})).starts_with(&format!("tuic {k}: ")));
        }
        assert_eq!(
            err(json!({"zero_rtt": "yes"})),
            "tuic zero_rtt must be boolean"
        );
        assert!(
            err(json!({"udp_over_stream": false}))
                .starts_with("tuic 入站没有 udp_over_stream 开关")
        );
        assert_eq!(
            err(json!({"alpn": ["h3", ""]})),
            "tuic alpn: 列表包含非字符串或空值"
        );
        assert_eq!(
            err(json!({"alpn": ["h3", 1]})),
            "tuic alpn: 列表包含非字符串或空值"
        );
        assert_eq!(
            err(json!({"alpn": 3})),
            "tuic alpn: 必须是字符串或字符串列表"
        );
        // 先报拥塞控制，再报时长
        assert!(
            err(json!({"congestion_control": "x", "heartbeat": "soon"}))
                .contains("congestion_control")
        );
    }

    #[test]
    fn users_keyed_by_canonical_uuid() {
        let sh = Shared::new(
            parse_spec(&raw(json!({})), 443).unwrap(),
            Arc::default(),
            Arc::default(),
            0,
        );
        let u = |id, uuid: &str| User {
            id,
            uuid: uuid.into(),
            ..User::default()
        };
        sh.add_users(&[
            u(1, "A1B2C3D4-0000-4000-8000-0123456789AB"),
            u(2, "not-a-uuid"),
            u(3, "a1b2c3d400004000800000000000000f"),
        ]);
        let k1 = "a1b2c3d4-0000-4000-8000-0123456789ab";
        assert_eq!(sh.find(k1).unwrap().id, 1);
        assert_eq!(
            sh.find("a1b2c3d4-0000-4000-8000-00000000000f").unwrap().id,
            3
        );
        let kept = sh.find(k1).unwrap();
        sh.add_users(&[u(1, k1)]);
        assert!(Arc::ptr_eq(&kept, &sh.find(k1).unwrap()) && !kept.retired());
        sh.del_users(&["A1B2C3D4-0000-4000-8000-0123456789AB".into()]);
        assert!(sh.find(k1).is_none() && kept.retired());
    }
}
