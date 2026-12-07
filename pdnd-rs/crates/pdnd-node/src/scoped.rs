//! 多面板共用一个内核（Go 版 `core/scoped.go`）。
//!
//! 一个进程可以同时接入多个面板（每个面板一个身份、一条会话、一个 `Server`），共用同一个内核：端口登记表是进程级的。
//! 内核按 tag 记账，tag 默认就是面板下发的节点 id，所以共用时每个面板拿到自己的视图，进出内核的 tag 一律带上该面板的
//! 固定长度前缀 `hex(sha256("pandora-tag\n"+server_id)[:4]) + "/"`（9 个字符，各面板的 tag 空间互不相交）。
//!
//! 只接一个面板时前缀为空，视图把每个调用原样转给内核，行为与多面板支持加入之前一致。
//! 访问留证与 Go 一样只在单面板时上报（Go 的 `ScopedCore` 不实现 `AccessReporter`）。
//! 防御层的取数方名带面板前缀（开关、规则表按面板分开存）；窗口只带本面板入站的桶，统计是整机的。

use std::collections::{BTreeMap, BTreeSet};
use std::sync::{Arc, Mutex, MutexGuard};

use sha2::{Digest, Sha256};

use crate::access::{Cursor, Pending, Stats};
use crate::{
    AuditHit, DefenseWindow, GroupMemberHealth, InboundConfig, KResult, Kernel, PanelDefenseRules,
    PanelDefenseSettings, RulesError, RulesResult, User, UserTraffic,
};

/// [`tag_scope_prefix`] 的长度（8 位十六进制加一个斜杠）。
pub const TAG_SCOPE_LEN: usize = 9;

/// 由服务器身份派生该面板在内核里的 tag 前缀。
#[must_use]
pub fn tag_scope_prefix(server_id: &str) -> String {
    let sum = Sha256::digest(format!("pandora-tag\n{server_id}").as_bytes());
    format!("{}/", hex::encode(&sum[..4]))
}

/// 共享内核上某个面板的视图。
pub struct ScopedKernel<K> {
    inner: Arc<Mutex<K>>,
    prefix: String,
}

impl<K> ScopedKernel<K> {
    /// 单面板：不加前缀，留证照常。
    pub fn whole(inner: Arc<Mutex<K>>) -> Self {
        Self {
            inner,
            prefix: String::new(),
        }
    }

    /// 多面板中的一个：tag 带上 `prefix`（通常来自 [`tag_scope_prefix`]）。
    pub fn scoped(inner: Arc<Mutex<K>>, prefix: String) -> Self {
        Self { inner, prefix }
    }

    #[must_use]
    pub fn prefix(&self) -> &str {
        &self.prefix
    }

    fn tag(&self, tag: &str) -> String {
        format!("{}{tag}", self.prefix)
    }

    fn lock(&self) -> MutexGuard<'_, K> {
        self.inner.lock().unwrap_or_else(|e| e.into_inner())
    }

    fn retag(&self, cfg: &InboundConfig) -> InboundConfig {
        let mut c = cfg.clone();
        c.tag = self.tag(&cfg.tag);
        c
    }
}

impl<K: Kernel> Kernel for ScopedKernel<K> {
    fn set_inbound_owner(&mut self, tag: &str, scope: &str, node_id: &str) {
        let t = self.tag(tag);
        self.lock().set_inbound_owner(&t, scope, node_id);
    }

    fn apply_inbound_with_users(&mut self, cfg: &InboundConfig, users: &[User]) -> KResult {
        let c = self.retag(cfg);
        self.lock().apply_inbound_with_users(&c, users)
    }

    fn apply_inbound(&mut self, cfg: &InboundConfig) -> KResult {
        let c = self.retag(cfg);
        self.lock().apply_inbound(&c)
    }

    fn del_inbound(&mut self, tag: &str) -> KResult {
        let t = self.tag(tag);
        self.lock().del_inbound(&t)
    }

    fn add_users(&mut self, tag: &str, users: &[User]) -> KResult {
        let t = self.tag(tag);
        self.lock().add_users(&t, users)
    }

    fn upsert_users(&mut self, tag: &str, users: &[User]) -> KResult {
        let t = self.tag(tag);
        self.lock().upsert_users(&t, users)
    }

    fn del_users(&mut self, tag: &str, credentials: &[String]) -> KResult {
        let t = self.tag(tag);
        self.lock().del_users(&t, credentials)
    }

    fn get_traffic(&mut self, tag: &str) -> KResult<Vec<UserTraffic>> {
        let t = self.tag(tag);
        self.lock().get_traffic(&t)
    }

    fn online_ips(&mut self, tag: &str) -> BTreeMap<i64, Vec<String>> {
        let t = self.tag(tag);
        self.lock().online_ips(&t)
    }

    fn inbound_ready(&self, tag: &str) -> KResult {
        let t = self.tag(tag);
        self.lock().inbound_ready(&t)
    }

    fn put_rule_set(&mut self, sha: &str, content: &[u8]) -> KResult {
        self.lock().put_rule_set(sha, content)
    }

    fn retain_rule_sets(&mut self, keep: &BTreeSet<String>) {
        // 规则集按摘要进程级共用：多面板时只留自己的会删掉别的面板要的，所以只在单面板时清理
        if self.prefix.is_empty() {
            self.lock().retain_rule_sets(keep);
        }
    }

    /// 按本面板的 tag 前缀转给内层（Go `ScopedCore.GroupHealth`）；组与成员是出站标签，不改写。
    fn group_health(&self, tag: &str) -> Vec<GroupMemberHealth> {
        let t = self.tag(tag);
        self.lock().group_health(&t)
    }

    fn take_audit_hits(&mut self, tag: &str) -> Vec<AuditHit> {
        let t = self.tag(tag);
        self.lock().take_audit_hits(&t)
    }

    fn pending_access(&mut self, max_buckets: usize, max_windows: usize) -> Pending {
        if self.prefix.is_empty() {
            self.lock().pending_access(max_buckets, max_windows)
        } else {
            Pending::default()
        }
    }

    fn ack_access(&mut self, cursor: &Cursor) -> std::io::Result<()> {
        if self.prefix.is_empty() {
            self.lock().ack_access(cursor)
        } else {
            Ok(())
        }
    }

    fn access_stats(&self) -> Stats {
        if self.prefix.is_empty() {
            self.lock().access_stats()
        } else {
            Stats::default()
        }
    }

    /// 只带属于本面板入站的桶（tag 还原成面板自己的节点 id），别的面板的入站被扫描的情况不外泄；
    /// 没有入站标签的桶（监听层的失败）保留（Go `ScopedCore.DrainDefenseWindow`）。
    fn drain_defense(&mut self, consumer: &str) -> Option<DefenseWindow> {
        let c = self.tag(consumer);
        let mut w = self.lock().drain_defense(&c)?;
        w.buckets.retain_mut(|b| {
            if b.inbound.is_empty() {
                return true;
            }
            match b.inbound.strip_prefix(self.prefix.as_str()) {
                Some(own) => {
                    b.inbound = own.to_owned();
                    true
                }
                None => false,
            }
        });
        Some(w)
    }

    fn apply_panel_defense(
        &mut self,
        consumer: &str,
        s: &PanelDefenseSettings,
    ) -> Option<Result<(), String>> {
        let c = self.tag(consumer);
        self.lock().apply_panel_defense(&c, s)
    }

    fn apply_panel_rules(
        &mut self,
        consumer: &str,
        r: &PanelDefenseRules,
    ) -> Option<Result<RulesResult, RulesError>> {
        let c = self.tag(consumer);
        self.lock().apply_panel_rules(&c, r)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn prefix_shape_and_disjoint() {
        let a = tag_scope_prefix("0190a000-0000-7000-8000-00000000000a");
        let b = tag_scope_prefix("0190a000-0000-7000-8000-00000000000b");
        assert_eq!(a.len(), TAG_SCOPE_LEN);
        assert!(a.ends_with('/'));
        assert!(a[..8].bytes().all(|c| c.is_ascii_hexdigit()));
        assert_ne!(a, b);
        assert!(!a.starts_with(&b) && !b.starts_with(&a));
    }

    #[test]
    fn prefix_matches_go_formula() {
        // Go：hex(sha256("pandora-tag\n"+id)[:4])+"/"
        let sum = Sha256::digest(b"pandora-tag\nsrv-1");
        assert_eq!(
            tag_scope_prefix("srv-1"),
            format!("{}/", hex::encode(&sum[..4]))
        );
    }
}
