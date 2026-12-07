//! 访问留证的内核端（Go 版 `kernel/nativecore.go` 的 recordAccess 与 `kernel/access_source.go`）。
//!
//! 建上游处拿到拨号结果后记一笔：只做一次非阻塞入队，账号未知不记；被连接数上限拒掉的连接不到这里，不记。
//! 没开留证（记录器为空）时什么都不做。单面板部署的内核没有 tag 前缀，留证都在 default 目录。

use std::sync::Arc;

use pdnd_node::access::{Key, Recorder};

use crate::route::Meta;

/// 一个入站的留证入口：记录器 + 完整入站标签。
#[derive(Clone)]
pub(crate) struct AccessSink {
    rec: Arc<Recorder>,
    tag: Arc<str>,
}

impl AccessSink {
    pub(crate) fn new(rec: &Arc<Recorder>, tag: &str) -> Self {
        Self {
            rec: rec.clone(),
            tag: tag.into(),
        }
    }

    /// failed：上游没拨通（含被规则拦下）。目标取小写域名（嗅探过的按嗅探出的），没有域名取目标 IP 的文本。
    pub(crate) fn record(&self, user: i64, m: &Meta, failed: bool) {
        let Some(src) = m.source_ip else {
            return;
        };
        if user <= 0 {
            return;
        }
        let host = if m.domain.is_empty() {
            m.ip.map(|ip| ip.to_string()).unwrap_or_default()
        } else {
            m.domain.to_lowercase()
        };
        self.rec.record(
            Key {
                user_id: user,
                src,
                inbound: self.tag.clone(),
                host,
                port: m.port,
                network: m.network,
            },
            failed,
        );
    }
}
