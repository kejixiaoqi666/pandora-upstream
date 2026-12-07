//! 节点端编排（Rust 版 pdnd）：把面板会话（`pdnd_panel::Session`）与内核（`Kernel`）粘起来。
//!
//! 与 Go 版 `pdnd/node` 同一套不变式（仓库 `.claude/rules/pdnd-node-panel.md`「编排不变式」）：
//! - 一台服务器一个 `Server`，全部状态只在它的主循环里改（会话事件、上报、心跳、内务节拍串行处理），不加锁；
//!   唯一例外是给 Hello 用的已应用版本快照（`Server::applied_fn`）。
//! - ServerConfig 全量、按列表顺序装；版本身份只认 content_sha256；坏版本台账每节点一个槽。
//! - 用户镜像（known + user_version）只经 `reset_user_mirror` 一起作废；先有名单、再开 accept。
//! - 流量按 (节点, uid) 合并，inflight 收到 TrafficAck 才丢，每个上报节拍与每次 Welcome 原样重发。
//! - 落盘缓存冷启动；Tombstone 停掉全部入站并清缓存。
//!
//! 第一阶段没做：REALITY 目标站自测。

pub mod access;
mod access_report;
mod audit;
mod cache;
pub mod certs;
mod config;
mod defense_report;
mod kernel;
mod rulesets;
mod scoped;
mod server;
mod status;
mod traffic;
pub mod upgrade;
mod users;

#[cfg(test)]
mod tests;

pub use cache::DEFAULT_CACHE_DIR;
pub use kernel::{
    AuditHit, DefenseBucket, DefenseStats, DefenseWindow, GroupMemberHealth, InboundConfig,
    KResult, Kernel, KernelError, PanelDefenseRules, PanelDefenseSettings, RulesError, RulesResult,
    User, UserTraffic,
};
pub use scoped::{ScopedKernel, TAG_SCOPE_LEN, tag_scope_prefix};
pub use server::{Link, Options, Server};
