//! 节点端与面板之间的通道（Rust 版 pdnd）：接入、身份目录、gRPC 会话。
//!
//! 只管协议与线格式，不做编排：会话收到的东西经事件交给编排层，编排层要发的经 `SessionHandle` 交回来。
//! 契约与 Go 版 `pdnd/panel` 相同（仓库 `proto/pandora/node/v1/node.proto` 与 `.claude/rules/pdnd-node-panel*.md`）。

pub mod nodev1 {
    #![allow(clippy::all, clippy::pedantic)]
    tonic::include_proto!("pandora.node.v1");
}

mod backoff;
mod connector;
mod enroll;
mod fingerprint;
mod fsutil;
mod host;
mod identity;
mod metrics;
mod session;
mod tls;
mod users_chunks;

pub use enroll::{EnrollOptions, enroll, panel_host};
pub use fingerprint::parse_ca_fingerprint;
pub use fsutil::{ensure_private_dir, write_file_atomic};
pub use host::host_info;
pub use identity::{Identity, load_identity};
pub use metrics::HostSampler;
pub use session::{
    AppliedFn, Event, LastUpgradeFn, RuleSetsFn, Session, SessionHandle, SessionOptions,
    Tombstoned, USERS_REASON_APPLY_FAILED, USERS_REASON_INCOMPLETE, USERS_REASON_RESYNC,
    USERS_REASON_VERSION_MISMATCH,
};
pub use users_chunks::FullUsers;

/// 面板节点通道的缺省端口（只给主机时补上）。
pub const DEFAULT_PANEL_PORT: &str = "9443";
/// 身份目录缺省位置，与 Go 版相同。
pub const DEFAULT_IDENTITY_DIR: &str = "/var/lib/pandora-native/identity";
