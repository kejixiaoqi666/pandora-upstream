//! `config.json` 的可选 `runtime` 段（Go 版 `runtime_tuning.go`）：连接回收、停机排空、内存上限、私网目标、嗅探等待。
//!
//! 取值范围与 Go 一致；Rust 版生效的是：`shutdown_drain_seconds`（停机排空）、`allow_private_destinations`、
//! `sniff_timeout_ms`。`connection_idle_seconds` / `half_close_seconds` 只校验（内核空闲回收是固定值，见差异说明）；
//! `memory_limit_percent` 是 Go 运行时的软内存上限，Rust 没有 GC，只校验、不生效。

use std::time::Duration;

use anyhow::{Result, bail};
use serde::Deserialize;

/// 停机时等在途连接自然结束的缺省上限（Go `DefaultShutdownDrain`）。
pub const DEFAULT_SHUTDOWN_DRAIN: Duration = Duration::from_secs(5);
/// 按需嗅探等首批数据的缺省上限（毫秒，Go `DefaultSniffTimeout`）。
pub const DEFAULT_SNIFF_TIMEOUT_MS: i64 = 300;

#[derive(Debug, Default, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct RuntimeTuning {
    pub connection_idle_seconds: Option<i64>,
    pub half_close_seconds: Option<i64>,
    pub shutdown_drain_seconds: Option<i64>,
    pub memory_limit_percent: Option<i64>,
    #[serde(default)]
    pub allow_private_destinations: bool,
    pub sniff_timeout_ms: Option<i64>,
}

impl RuntimeTuning {
    pub fn validate(&self) -> Result<()> {
        for (name, v) in [
            (
                "runtime.connection_idle_seconds",
                self.connection_idle_seconds,
            ),
            ("runtime.half_close_seconds", self.half_close_seconds),
            (
                "runtime.shutdown_drain_seconds",
                self.shutdown_drain_seconds,
            ),
        ] {
            if let Some(v) = v
                && !(0..=86400).contains(&v)
            {
                bail!("{name} 取值 {v} 超出 0–86400");
            }
        }
        if self.half_close_seconds == Some(0) {
            bail!("runtime.half_close_seconds 不能为 0（那等于一侧关闭后永不收尾）");
        }
        if let Some(v) = self.sniff_timeout_ms
            && !(1..=5000).contains(&v)
        {
            bail!("runtime.sniff_timeout_ms 取值 {v} 超出 1–5000");
        }
        if let Some(p) = self.memory_limit_percent
            && !(0..=100).contains(&p)
        {
            bail!("runtime.memory_limit_percent 取值 {p} 超出 0–100");
        }
        Ok(())
    }

    /// 停机排空上限；0 表示不等、直接强制关闭。
    pub fn shutdown_drain(&self) -> Duration {
        self.shutdown_drain_seconds
            .and_then(|s| u64::try_from(s).ok())
            .map_or(DEFAULT_SHUTDOWN_DRAIN, Duration::from_secs)
    }

    pub fn sniff_timeout_ms(&self) -> i64 {
        self.sniff_timeout_ms.unwrap_or(DEFAULT_SNIFF_TIMEOUT_MS)
    }

    /// 把调优项落到进程（Go `runtimeTuning.apply`），生效值打进日志。要先 `validate`。
    pub fn apply(&self) {
        let sniff = self.sniff_timeout_ms();
        if let Err(e) = pdnd_kernel::set_sniff_timeout_ms(sniff) {
            // validate 已挡住越界值，这里只是兜底
            tracing::warn!(err = %e, "嗅探等待设置无效，保持原值");
        }
        tracing::info!(
            停机排空 = ?self.shutdown_drain(),
            嗅探等待毫秒 = sniff,
            "连接回收与停机参数"
        );
        if self.connection_idle_seconds.is_some() || self.half_close_seconds.is_some() {
            tracing::info!(
                "runtime.connection_idle_seconds / half_close_seconds 在 Rust 版暂不生效（内核用固定值）"
            );
        }
        if self.memory_limit_percent.is_some() {
            tracing::info!("runtime.memory_limit_percent 是 Go 运行时的软内存上限，Rust 版不适用");
        }
        pdnd_kernel::set_block_private_destinations(!self.allow_private_destinations);
        if self.allow_private_destinations {
            tracing::warn!("已放开私网目标：用户可经本节点访问回环、内网与链路本地地址");
        } else {
            tracing::info!("私网目标默认拒绝（回环、内网、链路本地、保留段）");
        }
    }
}
