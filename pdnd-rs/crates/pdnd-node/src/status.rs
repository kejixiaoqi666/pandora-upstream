//! 运行状态如实上报（Go 版 `node/status.go`）。
//!
//! RUNNING  入站在服务，面板最新确认过的配置已装上
//! DEGRADED 新配置装不上、旧配置仍在服务（config_apply_failed 或内核原因）；靠落盘缓存服务（serving_cached_config）；
//!          在服务但证书已过期（cert_expired，续期一直失败）
//! DOWN     入站没起来（not_started 或内核原因）
//! 端口冲突 `port_in_use:<端口>/<L4>:<占用者节点 id 或 other>` 拆成 reason 与 reason_node_id。

use pdnd_panel::nodev1::{
    Heartbeat, NodeRuntime, OutboundGroupMember, RuntimeStatus, session_request,
};

use crate::server::{Node, Server};

const REASON_NOT_STARTED: &str = "not_started";
const REASON_APPLY_FAILED: &str = "config_apply_failed";
const REASON_SERVING_CACHED: &str = "serving_cached_config";
const REASON_PORT_IN_USE: &str = "port_in_use";
const MAX_REASON_BYTES: usize = 200;

/// 只留可打印 ASCII 并截断。
pub(crate) fn ascii_reason(s: &str) -> String {
    s.bytes()
        .filter(|c| (0x20..0x7f).contains(c))
        .take(MAX_REASON_BYTES)
        .map(char::from)
        .collect()
}

/// port_in_use:443/tcp:<节点 id> → (port_in_use:443/tcp, 节点 id)；占用者是 other 时 id 为空。
fn split_port_reason(reason: &str) -> (String, String) {
    let Some(rest) = reason
        .strip_prefix(REASON_PORT_IN_USE)
        .and_then(|r| r.strip_prefix(':'))
    else {
        return (reason.to_owned(), String::new());
    };
    let Some((port, owner)) = rest.split_once(':') else {
        return (reason.to_owned(), String::new());
    };
    let code = format!("{REASON_PORT_IN_USE}:{port}");
    if owner == "other" {
        (code, String::new())
    } else {
        (code, owner.to_owned())
    }
}

impl Node {
    pub(crate) fn runtime(&self, cert_expired: bool) -> NodeRuntime {
        let runtime_or = |fallback: &str| {
            self.last_apply_err
                .as_ref()
                .map_or_else(|| fallback.to_owned(), |e| e.runtime_or(fallback))
        };
        let (status, reason) = if !self.started {
            (RuntimeStatus::Down, runtime_or(REASON_NOT_STARTED))
        } else if self.failed.is_some() {
            (RuntimeStatus::Degraded, runtime_or(REASON_APPLY_FAILED))
        } else if self.from_cache {
            (RuntimeStatus::Degraded, REASON_SERVING_CACHED.to_owned())
        } else if cert_expired {
            (
                RuntimeStatus::Degraded,
                crate::certs::REASON_CERT_EXPIRED.to_owned(),
            )
        } else {
            (RuntimeStatus::Running, String::new())
        };
        let (reason, reason_node_id) = split_port_reason(&reason);
        NodeRuntime {
            node_id: self.id.clone(),
            status: status as i32,
            reason,
            reason_node_id,
            ..NodeRuntime::default()
        }
    }
}

impl Server {
    /// 报本机资源占用与各节点运行状态；没连着就不采样。失败不重试，下个节拍再来。
    pub(crate) fn send_heartbeat(&mut self) {
        if !self.connected || self.link.is_none() {
            return;
        }
        let mut hb = Heartbeat {
            metrics: Some((self.metrics)()),
            nodes: Vec::new(),
        };
        let now = std::time::SystemTime::now();
        for n in self.order.iter().filter_map(|id| self.nodes.get(id)) {
            let mut rt = n.runtime(self.cert_expired(n, now));
            rt.cert = self.cert_status(n);
            // 出站组成员健康（Go groupHealth）：只报已起来的入站
            if n.started {
                rt.outbound_groups = self
                    .kernel
                    .group_health(&n.id)
                    .into_iter()
                    .map(|h| OutboundGroupMember {
                        group: h.group,
                        member: h.member,
                        up: h.up,
                    })
                    .collect();
            }
            if rt.status != RuntimeStatus::Running as i32 {
                tracing::warn!(node = %n.id, 状态 = ?RuntimeStatus::try_from(rt.status), 原因 = %rt.reason, err = ?n.last_apply_err.as_ref().map(|e| e.message.as_str()), "节点降级运行");
            }
            hb.nodes.push(rt);
        }
        if !self.send(session_request::Body::Heartbeat(hb)) {
            tracing::debug!("心跳没发出去，等下个节拍");
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn reasons() {
        assert_eq!(ascii_reason("a\u{7}中b"), "ab");
        assert_eq!(ascii_reason(&"x".repeat(500)).len(), MAX_REASON_BYTES);
        assert_eq!(
            split_port_reason("port_in_use:443/tcp:n2"),
            ("port_in_use:443/tcp".into(), "n2".into())
        );
        assert_eq!(
            split_port_reason("port_in_use:443/udp:other"),
            ("port_in_use:443/udp".into(), String::new())
        );
        assert_eq!(
            split_port_reason("not_started"),
            ("not_started".into(), String::new())
        );
    }
}
