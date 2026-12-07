//! 内核层防火墙助手（同 Go `pdnd/fwhelper`）：以 root 运行，读节点写的规则文件（固定 JSON，不是 nft 语法），
//! 严格校验后生成 nft 脚本，干跑通过再一次事务应用；结果写进状态文件，检测快照导出给节点上报。
//!
//! 表名可配（缺省 `pandora_defense`），便于在测试实例上用独立的表、不与生产共用。

mod apply;
mod nft;
mod prefix;
mod render;
mod rules;
mod snapshot;

#[cfg(test)]
mod tests;

pub use apply::{
    DEFAULT_RULES_FILE, DEFAULT_SCANNERS_FILE, DEFAULT_STATE_DIR, DEFAULT_STATUS_FILE, Helper,
    Runner, Status, write_file_atomic,
};
pub use nft::{ExecRunner, find_nft, listening_tcp_ports};
pub use prefix::Prefix;
pub use render::{render, render_reset};
pub use rules::{
    BadRules, Compiled, Deny, DenyElem, MAX_DENY, MAX_FILE_BYTES, MAX_NEVER_BLOCK,
    MAX_SERVED_PORTS, Rules, Scan, VERSION, parse,
};
pub use snapshot::{
    FlaggedSource, MAX_FLAGGED, Snapshot, parse_snapshot_counters, parse_snapshot_set,
};

pub use time::OffsetDateTime;

/// 状态的 JSON 写法（与状态文件同）。
///
/// # Errors
/// 序列化失败。
pub fn status_json(st: &Status) -> Result<String, String> {
    serde_json::to_string(st).map_err(|e| e.to_string())
}

/// 生产用的表名。
pub const TABLE_NAME: &str = "pandora_defense";

/// 表名会原样写进 nft 脚本，只许字母开头、字母数字下划线、至多 32 个字符。
#[must_use]
pub fn valid_table_name(name: &str) -> bool {
    let mut chars = name.chars();
    chars.next().is_some_and(|c| c.is_ascii_alphabetic())
        && name.len() <= 32
        && chars.all(|c| c.is_ascii_alphanumeric() || c == '_')
}
