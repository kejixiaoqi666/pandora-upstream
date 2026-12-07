//! 访问留证上报（特性 access_v1；Go 版 `node/access_report.go`）。
//!
//! 留证已由内核的记录器落在本地文件里；这里只把「还没确认交付」的窗口原样送给面板，不在节点上判断或删减。
//! 一次只有一份在途：收到 AccessAck 才推进本地游标并立刻发下一份；超时或断线就按同一游标重发（换新 report_id）。
//! 因此同一个窗口可能到达面板多次，面板按 (服务器, 窗口起止) 去重。没有新窗口时隔一段时间发一份只带 stats 的报告，
//! 让面板看到记录器是否健康（队列满、写盘失败、缺口）。读文件和发送都在上报节拍里做，不碰转发路径。
//!
//! 与 Go 版的差别：一份另封顶 64 个窗口（面板一份最多收 64 个）。Go 版只按桶封顶，窗口多时面板判不合规仍回 ack，
//! 节点推进游标后那批窗口就缺失了。

use std::time::{Duration, Instant};

use pdnd_panel::nodev1::{
    AccessBucket, AccessGap, AccessReport, AccessStats, AccessWindow, Welcome, session_request,
};
use rand::Rng;

use crate::access::{self, Cursor, Stats, WindowData};
use crate::server::Server;

/// Hello / Welcome 里「能收发访问留证上报」的能力名。
pub(crate) const FEATURE_ACCESS: &str = "access_v1";
/// 一份上报最多装的桶数（窗口不拆，至少装一个窗口；记录器的封存阈值不超过它）。
pub(crate) const MAX_BUCKETS: usize = access::MAX_SEAL_BUCKETS as usize;
/// 一份上报最多装的窗口数（面板的上限）。
pub(crate) const MAX_WINDOWS: usize = 64;
/// 在途的一份多久没收到回执就重发。
pub(crate) const RESEND_AFTER: Duration = Duration::from_secs(120);
/// 没有新窗口时，隔多久仍发一份只带 stats 的报告。
pub(crate) const IDLE_REPORT_EVERY: Duration = Duration::from_secs(300);

struct Inflight {
    id: String,
    /// 面板确认这一份之后的游标。
    cursor: Cursor,
    /// 这一份带没带窗口（只带 stats 的确认后不推进游标）。
    windows: bool,
    sent_at: Instant,
}

pub(crate) struct AccessReporter {
    /// 当前流是否协商了 access_v1；断线清掉。
    negotiated: bool,
    /// 本次进程的随机标识，拼进 report_id。
    boot_id: String,
    seq: u64,
    inflight: Option<Inflight>,
    last_sent: Option<Instant>,
}

impl Default for AccessReporter {
    fn default() -> Self {
        Self {
            negotiated: false,
            boot_id: hex::encode(rand::rng().random::<[u8; 4]>()),
            seq: 0,
            inflight: None,
            last_sent: None,
        }
    }
}

impl Server {
    /// 记下当前流是否协商了 access_v1；在途的一份作废（新流上按游标重发）。
    pub(crate) fn on_welcome_access(&mut self, w: &Welcome) {
        self.access.negotiated = w.features.iter().any(|f| f == FEATURE_ACCESS);
        self.access.inflight = None;
    }

    /// 流断开或身份失效时调用：在途的一份作废，重连后按游标重发。
    pub(crate) fn reset_access(&mut self) {
        self.access.negotiated = false;
        self.access.inflight = None;
    }

    /// 上报节拍里调用：没有在途的一份就取下一批待交付窗口发出去。
    pub(crate) fn report_access(&mut self) {
        if !self.access.negotiated || !self.connected || self.link.is_none() {
            return;
        }
        let now = self.now();
        if self
            .access
            .inflight
            .as_ref()
            .is_some_and(|i| now - i.sent_at < RESEND_AFTER)
        {
            return;
        }
        self.access.inflight = None;
        let access::Pending { windows, cursor } =
            self.kernel.pending_access(MAX_BUCKETS, MAX_WINDOWS);
        if windows.is_empty()
            && self
                .access
                .last_sent
                .is_some_and(|t| now - t < IDLE_REPORT_EVERY)
        {
            return;
        }
        let a = &mut self.access;
        a.seq += 1;
        let report_id = format!("a{}-{}", a.boot_id, a.seq);
        let has_windows = !windows.is_empty();
        let rep = AccessReport {
            report_id: report_id.clone(),
            windows: windows.into_iter().map(window_to_proto).collect(),
            stats: Some(stats_to_proto(&self.kernel.access_stats())),
        };
        if !self.send(session_request::Body::AccessReport(rep)) {
            tracing::debug!(%report_id, "访问留证上报没发出去，留待下个节拍");
            return;
        }
        let a = &mut self.access;
        a.last_sent = Some(now);
        a.inflight = Some(Inflight {
            id: report_id,
            cursor,
            windows: has_windows,
            sent_at: now,
        });
    }

    /// 面板已入库这一份：推进本地游标，立刻接着发下一份（积压多时不必等下个节拍）。
    pub(crate) fn on_access_ack(&mut self, report_id: &str) {
        let Some(done) = self.access.inflight.take_if(|i| i.id == report_id) else {
            tracing::debug!(%report_id, "收到对不上的访问留证回执，忽略");
            return;
        };
        if !done.windows {
            return;
        }
        if let Err(e) = self.kernel.ack_access(&done.cursor) {
            tracing::warn!(err = %e, "记录访问留证游标失败，下次会重发已交付的窗口（面板会去重）");
        }
        self.report_access();
    }
}

fn window_to_proto(w: WindowData) -> AccessWindow {
    AccessWindow {
        start_unix_ms: w.start,
        end_unix_ms: w.end,
        buckets: w
            .buckets
            .into_iter()
            .map(|b| AccessBucket {
                uid: b.uid,
                src: b.src,
                inbound: b.inbound,
                dst: b.dst,
                port: u32::from(b.port),
                network: b.network,
                conns: b.conns,
                fail: b.fail,
                first_unix_ms: b.first,
                last_unix_ms: b.last,
            })
            .collect(),
        gaps: w
            .gaps
            .into_iter()
            .map(|g| AccessGap {
                reason: g.reason,
                lost: g.lost,
            })
            .collect(),
    }
}

fn stats_to_proto(st: &Stats) -> AccessStats {
    AccessStats {
        queued: st.queued,
        lost_queue_full: st.lost_queue_full,
        lost_disk: st.lost_disk,
        windows_written: st.windows_written,
        write_errors: st.write_errors,
        pending_buckets: st.pending_buckets,
    }
}
