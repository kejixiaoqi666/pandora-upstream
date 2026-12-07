//! 审计规则命中计数（Go 版 `kernel/audit_hits.go`，批 1e）。
//!
//! 分流规则带审计编号（配置文档 `routes[].audit`）时，连接的首条命中规则是它就给（入站, 账号, 编号）计一次：
//! 只记编号和次数，不记目标、来源。计数在建上游处做——TCP 拨号前、UDP 会话定出站时，嗅探过的按嗅探后的
//! 结果算；出站照常由规则决定（多半是 block）。账号未知（用户号不大于 0）不计。
//! 计数只在内存里，按入站 tag 分开，上报节拍经 `take_audit_hits` 取走并清零；进程重启丢一个节拍的计数。

use std::collections::HashMap;
use std::sync::{Arc, Mutex};

use pdnd_node::AuditHit;

use crate::lock;

/// 全部入站合计的（入站, 账号, 编号）条目上限；超了新出现的组合不计（已有的照常累加），只记丢弃次数。
const MAX_KEYS: usize = 1 << 16;

/// 内核一份：按入站 tag 分开的命中次数。
#[derive(Default)]
pub(crate) struct AuditStore(Mutex<Inner>);

#[derive(Default)]
struct Inner {
    by_tag: HashMap<Arc<str>, HashMap<(i64, i64), u64>>,
    /// 各入站条目数之和
    keys: usize,
    dropped: u64,
}

impl AuditStore {
    fn add(&self, tag: &Arc<str>, uid: i64, id: i64) {
        let mut g = lock(&self.0);
        let Inner {
            by_tag,
            keys,
            dropped,
        } = &mut *g;
        if let Some(n) = by_tag.get_mut(tag).and_then(|m| m.get_mut(&(uid, id))) {
            *n += 1;
            return;
        }
        if *keys >= MAX_KEYS {
            *dropped += 1;
            let d = *dropped;
            drop(g);
            // 丢到第 1、2、4、8… 次各记一笔：日志量随丢弃次数取对数，日志写在锁外
            if d.is_power_of_two() {
                tracing::warn!(
                    累计丢弃 = d,
                    "审计计数条目超过上限，新出现的（账号, 编号）组合不再计数"
                );
            }
            return;
        }
        by_tag.entry(tag.clone()).or_default().insert((uid, id), 1);
        *keys += 1;
    }

    /// 取出并清零 `tag` 的计数，按（账号, 编号）排序。
    pub(crate) fn take(&self, tag: &str) -> Vec<AuditHit> {
        let m = {
            let mut g = lock(&self.0);
            let Some(m) = g.by_tag.remove(tag) else {
                return Vec::new();
            };
            g.keys -= m.len();
            m
        };
        let mut out: Vec<AuditHit> = m
            .into_iter()
            .map(|((uid, audit_id), hits)| AuditHit {
                uid,
                audit_id,
                hits,
            })
            .collect();
        out.sort_unstable_by_key(|h| (h.uid, h.audit_id));
        out
    }
}

/// 一个入站的计数入口，挂在这个入站的每一代分流上：只换分流时照常计到同一个 tag。
pub(crate) struct AuditSink {
    store: Arc<AuditStore>,
    tag: Arc<str>,
}

impl AuditSink {
    pub(crate) fn new(store: &Arc<AuditStore>, tag: &str) -> Self {
        Self {
            store: store.clone(),
            tag: tag.into(),
        }
    }

    pub(crate) fn add(&self, uid: i64, id: i64) {
        self.store.add(&self.tag, uid, id);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn got(s: &AuditStore, tag: &str) -> Vec<(i64, i64, u64)> {
        s.take(tag)
            .iter()
            .map(|h| (h.uid, h.audit_id, h.hits))
            .collect()
    }

    #[test]
    fn counts_per_tag_sorted_and_cleared() {
        let s = Arc::new(AuditStore::default());
        let (a, b) = (AuditSink::new(&s, "a"), AuditSink::new(&s, "b"));
        a.add(2, 7);
        a.add(1, 9);
        a.add(1, 7);
        a.add(2, 7);
        b.add(1, 7);
        assert_eq!(got(&s, "a"), [(1, 7, 1), (1, 9, 1), (2, 7, 2)]);
        assert!(got(&s, "a").is_empty(), "取出即清零");
        assert_eq!(got(&s, "b"), [(1, 7, 1)]);
        assert!(got(&s, "nope").is_empty());
        assert_eq!(lock(&s.0).keys, 0);
    }

    #[test]
    fn caps_keys_across_tags() {
        let s = Arc::new(AuditStore::default());
        let (a, b) = (AuditSink::new(&s, "a"), AuditSink::new(&s, "b"));
        let half = (MAX_KEYS / 2) as i64;
        for uid in 0..half {
            a.add(uid, 1);
            b.add(uid, 1);
        }
        // 满了：新组合丢弃、已有的照常累加（两个入站合计）
        a.add(-1, 1);
        b.add(0, 2);
        a.add(0, 1);
        assert_eq!(lock(&s.0).dropped, 2);
        let ga = got(&s, "a");
        assert_eq!(ga.len(), MAX_KEYS / 2);
        assert_eq!(ga[0], (0, 1, 2));
        // 取走一个入站的就腾出名额
        b.add(0, 2);
        assert_eq!(got(&s, "b").len(), MAX_KEYS / 2 + 1);
        assert_eq!(lock(&s.0).dropped, 2);
    }
}
