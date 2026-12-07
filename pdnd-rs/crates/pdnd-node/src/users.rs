//! 名单（Go 版 `node/users.go`）：全量按 uid 对比算增量落到内核，增量只在本地确是 from_version 时打。
//! 先删、再加、再改：内核按用户号断线，同一号换凭据时先断旧凭据的连接、再装新凭据。

use std::collections::HashMap;

use pdnd_panel::nodev1::{UsersAck, UsersDelta, session_request};
use pdnd_panel::{
    FullUsers, USERS_REASON_APPLY_FAILED, USERS_REASON_RESYNC, USERS_REASON_VERSION_MISMATCH,
};

use crate::kernel::{KResult, User};
use crate::server::{Node, Server};

/// 面板名单换成内核口径。
fn users_from_proto(v: Vec<pdnd_panel::nodev1::User>) -> Vec<User> {
    v.into_iter()
        .map(|u| User {
            id: u.uid,
            uuid: u.uuid,
            speed_limit_kbps: u.speed_limit_kbps,
            device_limit: u.device_limit,
            conn_limit: u.conn_limit,
            chain_code: 0,
        })
        .collect()
}

/// 去掉没有凭据的记录；同一 uid 出现多次只留最后一条（位置按第一次出现）。
pub(crate) fn normalize_users(users: Vec<User>) -> Vec<User> {
    let mut out: Vec<User> = Vec::with_capacity(users.len());
    let mut at: HashMap<i64, usize> = HashMap::with_capacity(users.len());
    for u in users {
        if u.uuid.is_empty() {
            continue;
        }
        if let Some(&i) = at.get(&u.id) {
            out[i] = u;
            continue;
        }
        at.insert(u.id, out.len());
        out.push(u);
    }
    out
}

pub(crate) fn mirror_of(users: &[User]) -> HashMap<i64, User> {
    users.iter().map(|u| (u.id, u.clone())).collect()
}

/// 宣告「内核里的用户表已被清空」：known 与 user_version 一起作废；作废前有版本的回 resync。
pub(crate) fn reset_user_mirror(n: &mut Node) {
    let prev = std::mem::take(&mut n.user_version);
    n.known.clear();
    if !prev.is_empty() {
        n.pending_users_ack = Some(UsersAck {
            node_id: n.id.clone(),
            version: prev,
            ok: false,
            reason_code: USERS_REASON_RESYNC.into(),
        });
    }
}

/// 增量化成「每个涉及的 uid 一条终态记录」：removed 的终态是空凭据，upserted 覆盖它；同一 uid 以最后一条为准。
fn delta_targets(upserted: Vec<User>, removed: &[i64]) -> Vec<User> {
    let all = removed
        .iter()
        .map(|&id| User {
            id,
            ..User::default()
        })
        .chain(upserted);
    let mut out: Vec<User> = Vec::new();
    let mut at: HashMap<i64, usize> = HashMap::new();
    for u in all {
        if let Some(&i) = at.get(&u.id) {
            out[i] = u;
        } else {
            at.insert(u.id, out.len());
            out.push(u);
        }
    }
    out
}

impl Server {
    /// 一批名单变更落到内核：先删、再加、再改。
    fn apply_kernel_users(
        &mut self,
        tag: &str,
        removed: &[String],
        added: &[User],
        updated: &[User],
    ) -> KResult {
        if !removed.is_empty() {
            self.kernel.del_users(tag, removed)?;
        }
        if !added.is_empty() {
            self.kernel.add_users(tag, added)?;
        }
        if !updated.is_empty() {
            self.kernel.upsert_users(tag, updated)?;
        }
        Ok(())
    }

    /// 把一份完整名单对到内核（只对比差异，全量重推会打断所有在线连接）。
    fn apply_users(&mut self, n: &mut Node, users: &[User]) -> KResult {
        let want: HashMap<i64, User> = users
            .iter()
            .filter(|u| !u.uuid.is_empty())
            .map(|u| (u.id, u.clone()))
            .collect();
        let removed: Vec<String> = n
            .known
            .iter()
            .filter(|(id, before)| want.get(id).is_none_or(|u| u.uuid != before.uuid))
            .map(|(_, b)| b.uuid.clone())
            .collect();
        let (mut added, mut updated) = (Vec::new(), Vec::new());
        for (id, u) in &want {
            match n.known.get(id) {
                Some(b) if b.uuid == u.uuid => {
                    if b != u {
                        updated.push(u.clone());
                    }
                }
                _ => added.push(u.clone()),
            }
        }
        self.apply_kernel_users(&n.id, &removed, &added, &updated)?;
        if !(added.is_empty() && updated.is_empty() && removed.is_empty()) {
            tracing::info!(node = %n.id, 总数 = want.len(), 新增 = added.len(), 更新 = updated.len(), 移除 = removed.len(), "用户已同步");
        }
        n.known = want;
        n.users_dirty = true;
        Ok(())
    }

    /// 在现有名单上打增量。uuid 为空 = 这个号已没有可用凭据（删旧不加）；uuid 变了 = 删旧凭据再加。
    fn apply_user_delta(&mut self, n: &mut Node, upserted: Vec<User>, removed: &[i64]) -> KResult {
        let next = delta_targets(upserted, removed);
        let (mut dropped, mut added, mut updated) = (Vec::new(), Vec::new(), Vec::new());
        for u in &next {
            let before = n.known.get(&u.id);
            let changed = before.is_none_or(|b| b.uuid != u.uuid);
            if let Some(b) = before
                && changed
            {
                dropped.push(b.uuid.clone());
            }
            if u.uuid.is_empty() {
                continue;
            }
            if changed {
                added.push(u.clone());
            } else if before != Some(u) {
                updated.push(u.clone());
            }
        }
        self.apply_kernel_users(&n.id, &dropped, &added, &updated)?;
        for u in next {
            if u.uuid.is_empty() {
                n.known.remove(&u.id);
            } else {
                n.known.insert(u.id, u);
            }
        }
        n.users_dirty = true;
        tracing::info!(node = %n.id, 总数 = n.known.len(), 新增 = added.len(), 更新 = updated.len(), 移除 = dropped.len(), "用户增量已应用");
        Ok(())
    }

    /// 全量名单。入站还没起来时先存着，装入站时一起装；节点还不存在时建占位节点（不进 order）。
    pub(crate) fn on_users_full(&mut self, full: FullUsers) {
        if full.node_id.is_empty() {
            return;
        }
        let id = full.node_id.clone();
        let mut n = self
            .nodes
            .remove(&id)
            .unwrap_or_else(|| self.new_node(&id, ""));
        let users = normalize_users(users_from_proto(full.users));
        if !n.started {
            tracing::info!(node = %id, 版本 = %full.version, 用户数 = users.len(), "入站还没起来，名单先存着，装入站时一起装");
            n.staged = Some((full.version, users));
            self.nodes.insert(id, n);
            return;
        }
        match self.apply_users(&mut n, &users) {
            Err(e) => {
                // 内核没装齐：作废增量基准，面板收到 apply_failed 会重发全量。
                n.user_version.clear();
                self.send_users_ack(&id, &full.version, false, USERS_REASON_APPLY_FAILED);
                tracing::error!(node = %id, 版本 = %full.version, err = %e, "名单装进内核失败，等面板重发全量");
            }
            Ok(()) => {
                self.send_users_ack(&id, &full.version, true, "");
                n.user_version = full.version;
                n.staged = None;
            }
        }
        self.flush_users_ack(&mut n);
        self.nodes.insert(id, n);
        self.publish_applied();
    }

    /// 名单增量：只在本地确是 from_version 时打，否则回 version_mismatch。
    pub(crate) fn on_users_delta(&mut self, d: UsersDelta) {
        let id = d.node_id.clone();
        let base_ok = self.nodes.get(&id).is_some_and(|n| {
            n.started && !n.user_version.is_empty() && n.user_version == d.from_version
        });
        if !base_ok {
            let local = self
                .nodes
                .get(&id)
                .map(|n| n.user_version.clone())
                .unwrap_or_default();
            tracing::info!(node = %id, 基准 = %d.from_version, 本地 = %local, "增量基准版本对不上，等面板发全量");
            self.send_users_ack(&id, &d.to_version, false, USERS_REASON_VERSION_MISMATCH);
            return;
        }
        let Some(mut n) = self.nodes.remove(&id) else {
            return;
        };
        match self.apply_user_delta(&mut n, users_from_proto(d.upserted), &d.removed_uids) {
            Err(e) => {
                n.user_version.clear();
                self.send_users_ack(&id, &d.to_version, false, USERS_REASON_APPLY_FAILED);
                tracing::error!(node = %id, err = %e, "名单增量装进内核失败，等面板重发全量");
            }
            Ok(()) => {
                self.send_users_ack(&id, &d.to_version, true, "");
                n.user_version = d.to_version;
            }
        }
        self.flush_users_ack(&mut n);
        self.nodes.insert(id, n);
        self.publish_applied();
    }

    fn send_users_ack(&self, node_id: &str, version: &str, ok: bool, reason: &str) -> bool {
        self.send(session_request::Body::UsersAck(UsersAck {
            node_id: node_id.to_owned(),
            version: version.to_owned(),
            ok,
            reason_code: reason.to_owned(),
        }))
    }

    /// 把有变化的名单落盘（每个上报节拍与退出时各写一次）。
    pub(crate) fn flush_users_cache(&mut self) {
        for n in self.nodes.values_mut() {
            if !n.users_dirty || !n.started {
                continue;
            }
            let Some(c) = &n.cache else { continue };
            if let Err(e) = c.save_users(&n.user_version, &n.known) {
                tracing::warn!(node = %n.id, err = %e, "名单落盘失败（不影响服务，只是面板不可达时重启无法用缓存）");
                continue;
            }
            n.users_dirty = false;
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn u(id: i64, uuid: &str) -> User {
        User {
            id,
            uuid: uuid.into(),
            ..User::default()
        }
    }

    #[test]
    fn normalize_and_delta_targets() {
        let n = normalize_users(vec![u(1, "a"), u(2, ""), u(1, "b"), u(3, "c")]);
        assert_eq!(n, vec![u(1, "b"), u(3, "c")]);
        let t = delta_targets(vec![u(2, "x"), u(5, "y")], &[2, 3]);
        assert_eq!(t, vec![u(2, "x"), u(3, ""), u(5, "y")]);
    }
}
