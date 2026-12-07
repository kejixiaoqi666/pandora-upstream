//! 全量名单分块拼接，与 Go 版 `pdnd/panel/users_chunks.go` 同口径：chunk_index 从 0 起逐块递增，
//! 收齐 chunk_total 块才交出整份；块对不上丢掉这个节点手上的半份。每条新流一个。

use std::collections::HashMap;

use anyhow::{Result, anyhow, bail};

use crate::nodev1::{User, UsersFull};

/// 一版全量名单的块数上限（面板每块 500 人），挡住异常的 chunk_total。
const MAX_USERS_CHUNKS: u32 = 1 << 16;

/// 收齐的一版全量名单。
#[derive(Debug, Clone)]
pub struct FullUsers {
    pub node_id: String,
    pub version: String,
    pub users: Vec<User>,
}

struct Partial {
    version: String,
    total: u32,
    next: u32,
    users: Vec<User>,
}

#[derive(Default)]
pub(crate) struct UsersAssembler {
    parts: HashMap<String, Partial>,
}

impl UsersAssembler {
    /// 收一块。收齐返回整份；还没收齐返回 None；块对不上返回错误。chunk_total 为 0 按 1 算。
    pub(crate) fn add(&mut self, m: UsersFull) -> Result<Option<FullUsers>> {
        if m.node_id.is_empty() {
            bail!("名单块缺少 node_id");
        }
        let total = m.chunk_total.max(1);
        if total > MAX_USERS_CHUNKS {
            self.parts.remove(&m.node_id);
            bail!("名单块数 {total} 超过上限");
        }
        if m.chunk_index == 0 {
            self.parts.insert(
                m.node_id.clone(),
                Partial {
                    version: m.version.clone(),
                    total,
                    next: 0,
                    users: Vec::new(),
                },
            );
        }
        let ok = self
            .parts
            .get(&m.node_id)
            .is_some_and(|p| p.version == m.version && p.total == total && p.next == m.chunk_index);
        if !ok {
            self.parts.remove(&m.node_id);
            return Err(anyhow!(
                "名单块不连续：收到第 {}/{} 块",
                m.chunk_index,
                total
            ));
        }
        let p = self.parts.get_mut(&m.node_id).expect("上面刚核对过");
        p.users.extend(m.users);
        p.next += 1;
        if p.next < p.total {
            return Ok(None);
        }
        let p = self.parts.remove(&m.node_id).expect("上面刚核对过");
        Ok(Some(FullUsers {
            node_id: m.node_id,
            version: p.version,
            users: p.users,
        }))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn chunk(idx: u32, total: u32, ver: &str, uids: &[i64]) -> UsersFull {
        UsersFull {
            node_id: "n1".into(),
            version: ver.into(),
            chunk_index: idx,
            chunk_total: total,
            users: uids
                .iter()
                .map(|&uid| User {
                    uid,
                    uuid: format!("u{uid}"),
                    ..Default::default()
                })
                .collect(),
        }
    }

    #[test]
    fn assembles_in_order_and_rejects_gaps() {
        let mut a = UsersAssembler::default();
        assert!(a.add(chunk(0, 2, "v1", &[1])).unwrap().is_none());
        let full = a.add(chunk(1, 2, "v1", &[2])).unwrap().unwrap();
        assert_eq!(full.users.len(), 2);
        // 空名单也是一块
        let empty = a.add(chunk(0, 0, "v2", &[])).unwrap().unwrap();
        assert!(empty.users.is_empty());
        // 缺块、版本中途变了都拒
        assert!(a.add(chunk(1, 2, "v3", &[1])).is_err());
        assert!(a.add(chunk(0, 3, "v3", &[1])).unwrap().is_none());
        assert!(a.add(chunk(1, 3, "v4", &[2])).is_err());
    }
}
