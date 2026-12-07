//! 节点侧来源防御（D5a，同 Go 版 `kernel/source_guard.go`、`defense_signal.go`、`defense_config.go`）。
//!
//! 只对认证之前的 TCP 连接按来源处置，已认证连接与已建立会话完全不经过这里。信号只在连接失败漏斗
//! （[`crate::connerr::Sink::report`]）里发一处；接入点：TLS / REALITY 握手前取握手名额与 L3 拖延
//! （[`admit`]），回落取回落名额（[`Source`]），设备入场记认证成功（[`crate::stats::Stats::enter`]）。
//! 面板设置、上报、规则与灰名单在 [`panel`]（D5b）；内核层助手桥接在 `fw`。

mod config;
mod fp;
mod fw;
mod guard;
mod panel;
mod report;
mod rules;
mod rules_table;
mod signal;

use std::net::SocketAddr;
use std::path::PathBuf;
use std::sync::Arc;
use std::time::Duration;

use tokio::sync::watch;

pub(crate) use guard::Guard;
use guard::{Denied, Slot};
pub(crate) use report::Extra;
pub(crate) use signal::{reality_reject, replayed, scenario_for};

use crate::connerr::Stage;
use crate::stats::Stats;

/// 配置文件的检查间隔（同 Go `WatchDefenseConfig` 的 15 秒）。
const WATCH_EVERY: Duration = Duration::from_secs(15);

impl crate::NativeKernel {
    /// 读取并监视本机防御配置 `defense.json`（同 Go `WatchDefenseConfig`）：启动读一次，之后每 15 秒
    /// 按修改时间与大小判断是否重读；文件不存在用缺省，坏文件保留上一份有效配置。返回的任务随调用方丢弃。
    #[must_use]
    pub fn watch_defense_config(&self, path: PathBuf) -> tokio::task::JoinHandle<()> {
        let guard = self.errs.guard().clone();
        self.rt
            .spawn(async move { config::watch(&path, WATCH_EVERY, guard).await })
    }
}

/// REALITY / TLS 入站握手前看到的 ClientHello 原文交给扫描器指纹观测（Go observeRealityHello / observeTLSHello）。
pub(crate) fn observe_hello(stats: &Stats, peer: SocketAddr, raw: &[u8]) {
    if let Some(g) = stats.guard() {
        g.observe_hello(peer, raw);
    }
}

/// accept 之后、握手之前按面板规则丢弃来源（Go `denyBySourceRules`）；返回 true 时调用方立即关连接。
/// 带 PROXY 头的入站要在解析出真实来源后再调一次。
pub(crate) fn deny_by_rules(stats: &Stats, peer: SocketAddr) -> bool {
    stats.guard().is_some_and(|g| g.deny_by_rules(peer.ip()))
}

/// 握手前的来源闸门（Go `withHandshakeDeadline` 前半段）：取握手名额，L3 来源先拖延。
/// `Err` 表示不握手直接关：名额超限（已上报 handshake_throttled）或拖延中入站关了。
/// 返回的名额在握手结束（成败都算）时丢弃。
pub(crate) async fn admit(
    stats: &Stats,
    peer: SocketAddr,
    closed: &watch::Receiver<bool>,
) -> Result<Option<Slot>, Denied> {
    let Some(g) = stats.guard() else {
        return Ok(None);
    };
    let slot = match g.acquire_handshake(peer) {
        Ok(s) => s,
        Err(d) => {
            stats.report(Stage::Tls, peer, &signal::throttled());
            return Err(d);
        }
    };
    if let Some((delay, tarpit)) = g.tarpit(peer) {
        tokio::select! {
            () = tokio::time::sleep(delay) => {}
            () = crate::wait_true(closed.clone()) => return Err(Denied),
        }
        drop(tarpit);
    }
    Ok(slot)
}

/// 回落会话的来源（防御层没接时为空）：取回落名额，撞上字节上限时记 fallback_abuse。
#[derive(Clone, Default)]
pub(crate) struct Source(Option<(Arc<Guard>, SocketAddr)>);

impl Source {
    pub(crate) fn of(stats: &Stats, peer: SocketAddr) -> Self {
        Self(stats.guard().map(|g| (g, peer)))
    }

    /// 占一个回落名额（Go `acquireFallback`）。
    pub(crate) fn acquire(&self) -> Result<Option<Slot>, Denied> {
        self.0
            .as_ref()
            .map_or(Ok(None), |(g, peer)| g.acquire_fallback(*peer))
    }

    /// 回落通道撞上字节上限（Go `noteFallbackAbuse`）：正常探测不会往回落站点灌几十 MB。
    pub(crate) fn abuse(&self) {
        if let Some((g, peer)) = &self.0 {
            g.signal(*peer, false, signal::Scenario::FallbackAbuse, "");
        }
    }
}

#[cfg(test)]
#[path = "defense/tests.rs"]
mod tests;
