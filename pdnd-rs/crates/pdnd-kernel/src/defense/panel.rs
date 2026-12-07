//! 面板侧的防御接口（同 Go 版 `kernel/defense_rules.go`、`defense_grey.go`、`defense_panel.go`、`defense_report.go` 的 stats）。
//!
//! - 接收：面板开关设置、规则包（验签、断路器、换表，失败旧表原样保留）；
//! - 查询：accept 之后、握手之前按面板规则丢弃来源连接，没丢弃的再查灰名单把分数抬到 L2 / L3 门槛；
//! - 上报：取走窗口并填上累计计数与当前状态。
//!
//! 任何一处出问题都退化成「没有这条规则」，不会让节点掉线；UDP 来源不经过这里。

use std::net::IpAddr;
use std::sync::Arc;
use std::sync::atomic::{AtomicI64, Ordering};
use std::time::Instant;

use pdnd_node::{DefenseWindow, PanelDefenseRules, PanelDefenseSettings, RulesError, RulesResult};

use super::config::{Config, Mode, PanelDefense};
use super::guard::{Guard, bump};
use super::report::wall_ms;
use super::rules::{REASON_OBSERVE, RulesErr};
use super::rules_table::{PanelRules, Table, best_match};

/// 规则丢弃日志的最短间隔（同来源守卫的 10 秒）。
const DROP_LOG_EVERY_MS: i64 = 10_000;

/// 上一次记规则丢弃日志的墙钟毫秒（Go `lastRuleDropLog`，进程级）。
static LAST_DROP_LOG: AtomicI64 = AtomicI64::new(i64::MIN);

/// 永远不丢弃的来源（Go `neverBlocked`）：本机、内网、链路本地、未指定、组播、配置的 never_block 与基础设施网段。
/// 认证成功过的另算（要查来源守卫）。
pub(crate) fn never_blocked(a: IpAddr, cfg: &Config) -> bool {
    let a = a.to_canonical();
    let fixed = match a {
        IpAddr::V4(v4) => {
            v4.is_loopback()
                || v4.is_private()
                || v4.is_link_local()
                || v4.is_unspecified()
                || v4.is_multicast()
        }
        IpAddr::V6(v6) => {
            let s0 = v6.segments()[0];
            v6.is_loopback()
                || (s0 & 0xfe00) == 0xfc00
                || (s0 & 0xffc0) == 0xfe80
                || v6.is_unspecified()
                || v6.is_multicast()
        }
    };
    fixed || cfg.never_block.iter().any(|n| n.contains(a)) || cfg.infrastructure(a).is_some()
}

impl Guard {
    /// accept 之后、握手之前调用（Go `denyBySourceRules`）：命中且按该级开关要处置时返回 true，调用方立即关连接。
    /// 没有任何面板钉过公钥时只读一次快照。
    pub(crate) fn deny_by_rules(&self, peer: IpAddr) -> bool {
        let tabs = self.rules.tables();
        if tabs.is_empty() {
            return false;
        }
        let now = self.now();
        let cfg = self.config();
        if self.deny_by_tables(peer, &tabs, &cfg, now) {
            return true;
        }
        self.greylist(peer, &tabs, &cfg, now);
        false
    }

    fn deny_by_tables(&self, a: IpAddr, tabs: &[Arc<Table>], cfg: &Config, now: Instant) -> bool {
        let Some(best) = best_match(tabs, a, now, false) else {
            return false;
        };
        let mut mode = cfg.effective(usize::from(best.level));
        if mode == Mode::Off {
            return false;
        }
        if mode == Mode::Enforce && best.reason & REASON_OBSERVE != 0 {
            mode = Mode::Monitor;
        }
        if never_blocked(a, cfg) || self.is_good(a) {
            return false;
        }
        if mode == Mode::Monitor {
            bump(&self.counters.would_rule_drop);
            return false;
        }
        bump(&self.counters.rule_drops);
        let now_ms = wall_ms();
        let last = LAST_DROP_LOG.load(Ordering::Relaxed);
        if now_ms.saturating_sub(last) >= DROP_LOG_EVERY_MS
            && LAST_DROP_LOG
                .compare_exchange(last, now_ms, Ordering::Relaxed, Ordering::Relaxed)
                .is_ok()
        {
            // 只有规则 id，不带来源地址
            tracing::info!(
                rule = best.id,
                level = best.level,
                累计 = self.counters.rule_drops.load(Ordering::Relaxed),
                "按面板规则丢弃来源连接"
            );
        }
        true
    }

    /// 灰名单（Go `greylistBySourceRules`）：永远不丢弃连接，只把分数抬到该级门槛，之后走已有的 L2 / L3。
    fn greylist(&self, a: IpAddr, tabs: &[Arc<Table>], cfg: &Config, now: Instant) {
        let Some(best) = best_match(tabs, a, now, true) else {
            return;
        };
        if cfg.master == Mode::Off
            || cfg.effective(usize::from(best.level)) == Mode::Off
            || never_blocked(a, cfg)
        {
            return;
        }
        if best.reason & REASON_OBSERVE != 0 {
            bump(&self.counters.would_grey);
            return;
        }
        if self.seed_floor(a, best.level) {
            bump(&self.counters.grey_applied);
        }
    }

    /// 应用面板开关（Go `ApplyPanelDefense`）。
    pub(crate) fn apply_panel_defense(
        &self,
        consumer: &str,
        s: &PanelDefenseSettings,
    ) -> Result<(), String> {
        let p = PanelDefense::parse(
            s.revision,
            &s.mode,
            [&s.level2, &s.level3, &s.level4, &s.level5],
        )?;
        self.set_panel(consumer, p);
        Ok(())
    }

    /// 应用面板规则包（Go `ApplyPanelRules`）：除「不比当前新」外的失败都计入被拒收，断路器另计一次。
    pub(crate) fn apply_panel_rules(
        &self,
        consumer: &str,
        r: &PanelDefenseRules,
    ) -> Result<RulesResult, RulesError> {
        let pr = PanelRules {
            bundle: &r.bundle,
            signature: &r.signature,
            key_id: &r.key_id,
            public_key: &r.public_key,
        };
        let res = self
            .rules
            .apply(consumer, &pr, self.now(), wall_ms() / 1000, || {
                self.good_sources()
            });
        match res {
            Ok(a) => Ok(RulesResult {
                seq: a.seq,
                rules: a.rules,
                added: a.added,
                removed: a.removed,
            }),
            Err(RulesErr::Stale) => Err(RulesError::Stale),
            Err(e) => {
                bump(&self.counters.rules_rejected);
                if matches!(e, RulesErr::Breaker(..)) {
                    bump(&self.counters.breaker_trips);
                }
                Err(match e {
                    RulesErr::NeedSnapshot => RulesError::NeedSnapshot,
                    e => RulesError::Rejected(e.to_string()),
                })
            }
        }
    }

    /// 取走 consumer 的上报窗口并填上累计计数（Go `DrainDefenseWindow` + `stats`）。
    pub(crate) fn drain(&self, consumer: &str) -> DefenseWindow {
        let mut w = self.agg.drain(consumer, wall_ms());
        let cfg = self.config();
        let c = &self.counters;
        let ld = |a: &std::sync::atomic::AtomicU64| a.load(Ordering::Relaxed);
        let (seq, active) = self.rules.stats(consumer);
        w.stats = pdnd_node::DefenseStats {
            throttled_handshakes: ld(&c.throttled_handshakes),
            refused_fallbacks: ld(&c.refused_fallbacks),
            tarpitted: ld(&c.tarpitted),
            udp_observed: ld(&c.udp_observed),
            would_degrade: ld(&c.would_degrade),
            would_tarpit: ld(&c.would_tarpit),
            degraded_events: ld(&c.degraded_events),
            tracked_sources: u32::try_from(self.entries()).unwrap_or(u32::MAX),
            mode: cfg.master.as_str().to_owned(),
            // Rust 版没有 panic 兜底与熔断（panic 即进程级错误），恒为 0 / false
            panics: 0,
            tripped: false,
            effective_levels: cfg.effective_levels(),
            applied_settings_revision: self.panel_revision(consumer),
            applied_rules_seq: seq,
            rules_active: active,
            rules_rejected: ld(&c.rules_rejected),
            breaker_trips: ld(&c.breaker_trips),
            rule_drops: ld(&c.rule_drops),
            would_rule_drop: ld(&c.would_rule_drop),
            grey_applied: ld(&c.grey_applied),
            would_grey: ld(&c.would_grey),
            kernel_fw: (*crate::lock(&self.fw_state)).to_owned(),
            kernel_fw_scan_flags: ld(&c.fw_scan_flags),
        };
        w
    }
}

#[cfg(test)]
#[path = "panel_tests.rs"]
pub(super) mod tests;
