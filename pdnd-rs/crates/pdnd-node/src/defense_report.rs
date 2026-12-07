//! 防御层上报与面板防御下发（特性 defense_v1；Go 版 `node/defense_report.go`）。
//!
//! 上报节拍里把内核防御层这一窗口的 (来源, 场景, 入站, 细分原因) 聚合取出来，封成一份 DefenseReport 发给面板。
//! 尽力而为：没连着、面板没声明 defense_v1、发送队列满，都不阻塞，也不无界增长——待发队列最多 8 份，满了丢最旧的
//! 并把它的桶数记进下一份的 dropped_buckets；一份至多 2000 个桶（按计数从大到小取，多出的计入 dropped_buckets）。
//! 面板按 (boot_id, batch_seq) 去重，重发安全。内容只有来源键、场景编号、计数、时间与入站标签，不含用户标识与载荷。
//!
//! 面板下发的开关设置与规则包交给内核；不合法或被拒都只记日志，原有设置与旧规则保持不变。

use std::collections::VecDeque;
use std::time::{Duration, Instant};

use pdnd_panel::nodev1::{
    DefenseBucket as WireBucket, DefenseReport, DefenseRules, DefenseSettings,
    DefenseStats as WireStats, Welcome, session_request,
};
use rand::Rng;

use crate::kernel::{
    DefenseStats, DefenseWindow, PanelDefenseRules, PanelDefenseSettings, RulesError,
};
use crate::server::Server;

/// Hello / Welcome 里「能收发防御上报与下发」的能力名。
pub(crate) const FEATURE_DEFENSE: &str = "defense_v1";
const PENDING_MAX: usize = 8;
const MAX_BUCKETS_PER_REPORT: usize = 2000;
/// 窗口里什么都没发生时，隔多久仍发一份只带统计的报告（让面板看到防御层在线、模式是什么）。
const IDLE_REPORT_EVERY: Duration = Duration::from_secs(5 * 60);

pub(crate) struct DefenseReporter {
    /// 当前流的 Welcome.features 含 defense_v1；断线清掉。
    pub(crate) negotiated: bool,
    boot_id: String,
    seq: u64,
    /// 待发的报告，跨流保留。
    pub(crate) pending: VecDeque<DefenseReport>,
    /// 被挤出待发队列、还没写进任何一份报告的桶数。
    carried_drops: u64,
    last_sent: Option<Instant>,
}

impl Default for DefenseReporter {
    fn default() -> Self {
        let b: [u8; 8] = rand::rng().random();
        Self {
            negotiated: false,
            boot_id: hex::encode(b),
            seq: 0,
            pending: VecDeque::new(),
            carried_drops: 0,
            last_sent: None,
        }
    }
}

impl DefenseReporter {
    fn enqueue(&mut self, w: DefenseWindow, now: Instant) {
        self.seq += 1;
        let mut dropped = w.dropped + self.carried_drops;
        self.carried_drops = 0;
        let mut buckets = w.buckets;
        if buckets.len() > MAX_BUCKETS_PER_REPORT {
            dropped += (buckets.len() - MAX_BUCKETS_PER_REPORT) as u64;
            buckets.truncate(MAX_BUCKETS_PER_REPORT);
        }
        self.pending.push_back(DefenseReport {
            boot_id: self.boot_id.clone(),
            batch_seq: self.seq,
            window_start_unix_ms: w.start_ms,
            window_end_unix_ms: w.end_ms,
            buckets: buckets
                .into_iter()
                .map(|b| WireBucket {
                    source: b.source,
                    scenario: i32::from(b.scenario),
                    count: b.count,
                    first_unix_ms: b.first_ms,
                    last_unix_ms: b.last_ms,
                    inbound: b.inbound,
                    level: u32::from(b.level),
                    authenticated: b.authenticated,
                    observe_only: b.observe_only,
                    port_pairs: b.port_pairs,
                    port_same: b.port_same,
                    port_seq: b.port_seq,
                    detail: u32::from(b.detail),
                    distinct_credentials: u32::from(b.distinct_credentials),
                    infrastructure: b.infrastructure,
                })
                .collect(),
            stats: Some(stats_to_wire(w.stats)),
            dropped_buckets: dropped,
        });
        while self.pending.len() > PENDING_MAX {
            if let Some(old) = self.pending.pop_front() {
                self.carried_drops += old.buckets.len() as u64 + old.dropped_buckets;
            }
        }
        self.last_sent = Some(now);
    }
}

fn stats_to_wire(s: DefenseStats) -> WireStats {
    WireStats {
        throttled_handshakes: s.throttled_handshakes,
        refused_fallbacks: s.refused_fallbacks,
        tarpitted: s.tarpitted,
        udp_observed: s.udp_observed,
        would_degrade: s.would_degrade,
        would_tarpit: s.would_tarpit,
        degraded_events: s.degraded_events,
        tracked_sources: s.tracked_sources,
        mode: s.mode,
        panics: s.panics,
        tripped: s.tripped,
        effective_levels: s.effective_levels,
        applied_settings_revision: s.applied_settings_revision,
        applied_rules_seq: s.applied_rules_seq,
        rules_active: s.rules_active,
        rules_rejected: s.rules_rejected,
        breaker_trips: s.breaker_trips,
        rule_drops: s.rule_drops,
        would_rule_drop: s.would_rule_drop,
        grey_applied: s.grey_applied,
        would_grey: s.would_grey,
        kernel_fw: s.kernel_fw,
        kernel_fw_scan_flags: s.kernel_fw_scan_flags,
    }
}

impl Server {
    /// 记下当前流是否协商了 defense_v1。
    pub(crate) fn on_welcome_defense(&mut self, w: &Welcome) {
        self.defense.negotiated = w.features.iter().any(|f| f == FEATURE_DEFENSE);
    }

    /// 上报节拍里调用：取窗口、入队、尽量发出去。
    pub(crate) fn report_defense(&mut self) {
        if !self.defense.negotiated {
            return;
        }
        let Some(w) = self.kernel.drain_defense(&self.server_id) else {
            return;
        };
        let now = self.now();
        let d = &mut self.defense;
        let last = *d.last_sent.get_or_insert(now);
        if !w.buckets.is_empty() || w.dropped > 0 || now - last >= IDLE_REPORT_EVERY {
            d.enqueue(w, now);
        }
        self.flush_defense();
    }

    fn flush_defense(&mut self) {
        if !self.connected || self.link.is_none() {
            return;
        }
        while let Some(rep) = self.defense.pending.front().cloned() {
            if !self.send(session_request::Body::DefenseReport(rep)) {
                tracing::debug!(
                    待发份数 = self.defense.pending.len(),
                    "防御上报没发出去，留待下个节拍"
                );
                return;
            }
            self.defense.pending.pop_front();
        }
    }

    /// 面板下发的开关设置交给内核防御层。没协商 defense_v1 的流上收到的忽略。
    pub(crate) fn on_defense_settings(&mut self, d: &DefenseSettings) {
        if !self.defense.negotiated {
            return;
        }
        let s = PanelDefenseSettings {
            revision: d.revision,
            mode: d.mode.clone(),
            level2: d.level2.clone(),
            level3: d.level3.clone(),
            level4: d.level4.clone(),
            level5: d.level5.clone(),
        };
        match self.kernel.apply_panel_defense(&self.server_id, &s) {
            None => {}
            Some(Err(err)) => {
                tracing::warn!(revision = d.revision, %err, "面板下发的防御开关不合法，已忽略");
            }
            Some(Ok(())) => tracing::info!(
                revision = d.revision,
                总开关 = %d.mode,
                L2 = %d.level2,
                L3 = %d.level3,
                L4 = %d.level4,
                L5 = %d.level5,
                "已应用面板的防御开关"
            ),
        }
    }

    /// 面板下发的规则包交给内核（验签、断路器、换表都在内核里）。没协商 defense_v1 的流上收到的忽略。
    pub(crate) fn on_defense_rules(&mut self, d: &DefenseRules) {
        if !self.defense.negotiated {
            return;
        }
        let r = PanelDefenseRules {
            bundle: d.bundle.clone(),
            signature: d.signature.clone(),
            key_id: d.key_id.clone(),
            public_key: d.public_key.clone(),
        };
        let key_id = &d.key_id;
        match self.kernel.apply_panel_rules(&self.server_id, &r) {
            None => {}
            Some(Err(RulesError::Stale)) => {
                tracing::debug!(key_id = %key_id, "规则包不比当前的新，已忽略");
            }
            Some(Err(RulesError::NeedSnapshot)) => {
                tracing::warn!(key_id = %key_id, "规则增量与当前版本对不上，等面板发快照");
            }
            Some(Err(RulesError::Rejected(err))) => {
                tracing::warn!(key_id = %key_id, %err, "面板下发的规则包被拒收，旧规则保持不变");
            }
            Some(Ok(res)) if !d.bundle.is_empty() => tracing::info!(
                seq = res.seq,
                规则数 = res.rules,
                新增 = res.added,
                删除 = res.removed,
                "已应用面板的防御规则"
            ),
            Some(Ok(_)) => {}
        }
    }
}
