//! 审计命中上报（特性 audit_v1，批 1e；Go 版 `node/audit_report.go`）。
//!
//! 内核按入站累计「账号命中审计规则」的次数，上报节拍取走并按 (节点, 账号, 审计编号) 合并进 pending。
//! 一次只有一份在途：收到 AuditAck 才丢；2 分钟没回执或换了新流（Welcome）就在下个上报节拍原样重发
//! （同一 report_id、同样内容），面板按 (服务器, report_id) 去重。只报编号和次数，不报访问内容。
//! 面板没声明 audit_v1（旧面板）时取出即丢，免得越积越多；断线期间照常累加，等重连后再发。
//! 待报只在内存里：进程退出时不等审计回执（与 Go 一致），最多丢一个节拍。

use std::collections::BTreeMap;
use std::time::{Duration, Instant};

use pdnd_panel::nodev1::{AuditHit as WireHit, AuditReport, Welcome, session_request};

use crate::server::Server;

/// Hello / Welcome 里「能收发审计命中上报、认 routes[].audit」的能力名。
pub(crate) const FEATURE_AUDIT: &str = "audit_v1";
/// 待报的 (节点, 账号, 审计编号) 条目上限（在途的另算）；超了新组合丢弃并计数。
const MAX_PENDING: usize = 1 << 16;
/// 一份上报的条目上限，多出来的等这一份确认后再封。
const MAX_HITS_PER_REPORT: usize = 5000;
/// 在途的一份多久没收到回执就重发。
const RESEND_AFTER: Duration = Duration::from_secs(120);

#[derive(Default)]
pub(crate) struct AuditReporter {
    /// 最近一次 Welcome 是否带 audit_v1；断线不清（断线期间照常累加）。
    pub(crate) supported: bool,
    /// (节点, 账号, 编号) → 次数；BTreeMap 本身有序，封包时按这个顺序。
    pub(crate) pending: BTreeMap<(String, i64, i64), u64>,
    pub(crate) inflight: Option<AuditReport>,
    /// 在途的一份上次发出的时间；None 表示还没发出或要在下个节拍重发。
    pub(crate) sent_at: Option<Instant>,
    pub(crate) dropped: u64,
}

impl AuditReporter {
    /// 没有在途的一份时把 pending 的前 5000 条封成新的一份。
    fn seal(&mut self) {
        if self.inflight.is_some() || self.pending.is_empty() {
            return;
        }
        let keys: Vec<(String, i64, i64)> = self
            .pending
            .keys()
            .take(MAX_HITS_PER_REPORT)
            .cloned()
            .collect();
        let hits = keys
            .into_iter()
            .map(|k| {
                let hits = self.pending.remove(&k).unwrap_or_default();
                WireHit {
                    node_id: k.0,
                    uid: k.1,
                    audit_id: k.2,
                    hits,
                }
            })
            .collect();
        self.inflight = Some(AuditReport {
            report_id: uuid::Uuid::new_v4().to_string(),
            hits,
        });
        self.sent_at = None;
    }
}

impl Server {
    /// 记下面板是否收审计上报；在途的一份在新流的下个上报节拍重发。
    pub(crate) fn on_welcome_audit(&mut self, w: &Welcome) {
        let a = &mut self.audit;
        a.supported = w.features.iter().any(|f| f == FEATURE_AUDIT);
        a.sent_at = None;
        if !a.supported {
            a.pending.clear();
            a.inflight = None;
        }
    }

    /// 取出该入站的审计计数并入待报（上报节拍和删入站前调）。
    pub(crate) fn collect_node_audit(&mut self, id: &str) {
        let hits = self.kernel.take_audit_hits(id);
        let a = &mut self.audit;
        if hits.is_empty() || !a.supported {
            return;
        }
        for h in hits {
            let k = (id.to_owned(), h.uid, h.audit_id);
            if !a.pending.contains_key(&k) && a.pending.len() >= MAX_PENDING {
                a.dropped += h.hits;
                continue;
            }
            *a.pending.entry(k).or_default() += h.hits;
        }
    }

    /// 上报节拍里调用：在途的一份到时间就重发，没有就封下一份发出。
    pub(crate) fn report_audit(&mut self) {
        if !self.audit.supported || !self.connected || self.link.is_none() {
            return;
        }
        let now = self.now();
        let a = &mut self.audit;
        if a.inflight.is_some() && a.sent_at.is_some_and(|t| now - t < RESEND_AFTER) {
            return;
        }
        a.seal();
        let Some(rep) = a.inflight.clone() else {
            return;
        };
        let report_id = rep.report_id.clone();
        if !self.send(session_request::Body::AuditReport(rep)) {
            tracing::debug!(%report_id, "审计上报没发出去，留待下个节拍");
            return;
        }
        let a = &mut self.audit;
        a.sent_at = Some(now);
        if a.dropped > 0 {
            tracing::warn!(次数 = a.dropped, "审计待报条目超过上限，部分命中次数已丢弃");
            a.dropped = 0;
        }
    }

    /// 面板已入库这一份：丢掉在途的一份，pending 还有就立刻接着发。
    pub(crate) fn on_audit_ack(&mut self, report_id: &str) {
        let a = &mut self.audit;
        if a.inflight.as_ref().is_none_or(|r| r.report_id != report_id) {
            tracing::debug!(%report_id, "收到对不上的审计回执，忽略");
            return;
        }
        a.inflight = None;
        a.sent_at = None;
        if !a.pending.is_empty() {
            self.report_audit();
        }
    }
}
