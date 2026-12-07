//! juicity 入站，与 Go 版 `kernel/juicity.go`、`juicity_udp.go` 同口径：
//! QUIC 上第一条单向流认证（UUID + TLS exporter 算出的 token），之后每条双向流是一个 TCP 代理或一组 UDP 转发。
//!
//! 与 Go 版的差别：
//! - UUID 写错的用户告警后跳过，不让整批用户都装不上（Go 版整批报错）。
//! - 按目标复查出站、嗅探留到 D 阶段。
//!
//! 与 Go 版相同、容易误会的一点：`congestion_control` 只校验取值，不作用到 QUIC 上（Go 版也没用它）。

pub(crate) mod conn;
#[cfg(test)]
mod e2e;

use std::sync::Arc;
use std::time::Duration;

use pdnd_node::User;
use tokio::sync::watch;

use crate::limit::{Bucket, Limiters};
use crate::quicuser::{Table, UserEntry};
use crate::stats::Stats;
use crate::tuic::user_key;

type Raw = serde_json::Map<String, serde_json::Value>;

/// 解析好的入站配置。
pub(crate) struct Spec {
    /// 握手用的 QUIC 配置。
    pub(crate) server: Arc<quinn::ServerConfig>,
}

fn raw_str(raw: &Raw, key: &str) -> String {
    raw.get(key)
        .and_then(serde_json::Value::as_str)
        .unwrap_or_default()
        .trim()
        .to_owned()
}

/// 解析并校验节点配置；检查顺序与报错口径同 Go 版。
pub(crate) fn parse_spec(raw: &Raw, port: u16) -> Result<Spec, String> {
    if port == 0 {
        return Err("juicity port is invalid".into());
    }
    let network = raw_str(raw, "network");
    if !network.is_empty() && !network.eq_ignore_ascii_case("udp") {
        return Err(format!("juicity requires UDP transport, got {network:?}"));
    }
    let tls = crate::tls::h3_server_config(raw).map_err(|e| format!("juicity {e}"))?;
    let cc = raw_str(raw, "congestion_control").to_ascii_lowercase();
    if !matches!(cc.as_str(), "" | "cubic" | "new_reno" | "bbr") {
        return Err(format!("juicity unsupported congestion_control {cc:?}"));
    }
    let crypto = quinn::crypto::rustls::QuicServerConfig::try_from(tls)
        .map_err(|e| format!("juicity QUIC TLS 配置: {e}"))?;
    // 传输参数同 Go 版：双向、单向并发流各 100，保活 10 秒，空闲 2 分钟
    let mut t = quinn::TransportConfig::default();
    t.max_idle_timeout(Some(
        quinn::IdleTimeout::try_from(Duration::from_secs(120)).expect("2 分钟在 QUIC 空闲上限内"),
    ))
    .keep_alive_interval(Some(Duration::from_secs(10)))
    .max_concurrent_bidi_streams(100u32.into())
    .max_concurrent_uni_streams(100u32.into());
    let mut server = quinn::ServerConfig::with_crypto(Arc::new(crypto));
    server.transport_config(Arc::new(t));
    Ok(Spec {
        server: Arc::new(server),
    })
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
                tracing::warn!(id = u.id, "juicity 用户 UUID 无效，跳过");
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

    #[test]
    fn spec_errors_match_go() {
        for cc in ["", "cubic", "new_reno", "BBR"] {
            parse_spec(
                &raw(json!({"network": "UDP", "congestion_control": cc})),
                443,
            )
            .unwrap();
        }
        let err = |extra, port| parse_spec(&raw(extra), port).err().expect("应当报错");
        assert_eq!(err(json!({}), 0), "juicity port is invalid");
        assert_eq!(
            err(json!({"network": "tcp"}), 443),
            "juicity requires UDP transport, got \"tcp\""
        );
        assert_eq!(
            err(json!({"congestion_control": "brutal"}), 443),
            "juicity unsupported congestion_control \"brutal\""
        );
        assert!(
            parse_spec(&Raw::new(), 443)
                .err()
                .unwrap()
                .starts_with("juicity ")
        );
    }
}
