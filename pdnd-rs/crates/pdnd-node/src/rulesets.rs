//! 分流规则集的本机存储（Go 版 `node/rule_sets.go`，落盘格式相同）。
//!
//! 配置文档只写 `rule_sets: {名字: 摘要}`，内容由面板在会话里按摘要另发（只发给 Hello 声明了
//! `rule_sets_v1` 的节点，且只发 Hello 的 `rule_set_sha256` 里没有的）。同一摘要本机只存一份、
//! 内核只编译一次，多个节点共用。布局：`<缓存根>/rulesets/<摘要>.json`，目录 0700、文件 0600、原子写。
//!
//! 清理只在流断开或冷启动之后做：面板按上一条 Hello 认定节点有哪些规则集，流还在时删掉会让面板
//! 以为还在、不再补发。

use std::collections::{BTreeSet, HashSet};
use std::fs;
use std::path::PathBuf;
use std::sync::{Arc, Mutex};

use pdnd_panel::nodev1::RuleSets;
use pdnd_panel::{RuleSetsFn, ensure_private_dir, write_file_atomic};
use serde_json::{Map, Value};

use crate::config::content_digest;
use crate::kernel::Kernel;
use crate::server::Server;

/// 配置引用的规则集本机没有（面板应先发规则集再发配置）的原因码。
pub(crate) const REASON_RULE_SET_MISSING: &str = "rule_set_missing";

/// 取规则集失败：本机没有（等面板补发），或落盘的那份坏了。
#[derive(Debug)]
pub(crate) enum GetErr {
    Missing(String),
    Bad(String),
}

pub(crate) struct RuleSetStore {
    /// None 不落盘（测试用）。
    dir: Option<PathBuf>,
    /// 已交给内核的摘要。只在主循环里读写。
    loaded: HashSet<String>,
    /// Hello 要报的摘要列表：会话任务里读。
    have: Arc<Mutex<Vec<String>>>,
}

fn is_digest(s: &str) -> bool {
    s.len() == 64 && s.bytes().all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'))
}

fn short(sha: &str) -> &str {
    sha.get(..12).unwrap_or(sha)
}

/// 配置文档引用的规则集摘要（格式不对的忽略，装配置时内核会报错）。
pub(crate) fn rule_set_refs(cfg: &Map<String, Value>) -> Vec<String> {
    let Some(Value::Object(m)) = cfg.get("rule_sets") else {
        return Vec::new();
    };
    m.values()
        .filter_map(Value::as_str)
        .filter(|s| is_digest(s))
        .map(str::to_owned)
        .collect()
}

impl RuleSetStore {
    pub(crate) fn new(root: Option<PathBuf>) -> Self {
        let st = Self {
            dir: root.map(|r| r.join("rulesets")),
            loaded: HashSet::new(),
            have: Arc::default(),
        };
        st.refresh_have();
        st
    }

    fn path(&self, sha: &str) -> Option<PathBuf> {
        self.dir.as_ref().map(|d| d.join(format!("{sha}.json")))
    }

    /// 核对摘要、交给内核编译、落盘。内容坏了返回错误，不影响已有的规则集。
    pub(crate) fn put(
        &mut self,
        kernel: &mut dyn Kernel,
        sha: &str,
        content: &[u8],
    ) -> Result<(), String> {
        let sha = sha.to_lowercase();
        if !is_digest(&sha) || content_digest(content) != sha {
            return Err("规则集内容与摘要不符".into());
        }
        if self.loaded.contains(&sha) {
            return Ok(());
        }
        kernel.put_rule_set(&sha, content).map_err(|e| e.message)?;
        self.loaded.insert(sha.clone());
        if let (Some(dir), Some(path)) = (&self.dir, self.path(&sha)) {
            ensure_private_dir(dir).map_err(|e| e.to_string())?;
            write_file_atomic(&path, content).map_err(|e| e.to_string())?;
        }
        self.refresh_have();
        Ok(())
    }

    /// 确保内核里有这份规则集：没交过就从落盘读回（冷启动），都没有返回 `Missing`。
    pub(crate) fn ensure(&mut self, kernel: &mut dyn Kernel, sha: &str) -> Result<(), GetErr> {
        if self.loaded.contains(sha) {
            return Ok(());
        }
        let missing = || GetErr::Missing(format!("规则集 {} 本机还没有", short(sha)));
        let Some(path) = self.path(sha) else {
            return Err(missing());
        };
        let Ok(content) = fs::read(&path) else {
            return Err(missing());
        };
        if content_digest(&content) != sha {
            let _ = fs::remove_file(&path);
            self.refresh_have();
            return Err(missing());
        }
        kernel
            .put_rule_set(sha, &content)
            .map_err(|e| GetErr::Bad(format!("落盘规则集 {}: {}", short(sha), e.message)))?;
        self.loaded.insert(sha.to_owned());
        Ok(())
    }

    /// 只留 keep 里的规则集（内核与落盘）。
    pub(crate) fn retain(&mut self, kernel: &mut dyn Kernel, keep: &BTreeSet<String>) {
        self.loaded.retain(|sha| keep.contains(sha));
        kernel.retain_rule_sets(keep);
        if let Some(dir) = &self.dir
            && let Ok(entries) = fs::read_dir(dir)
        {
            for e in entries.flatten() {
                let name = e.file_name();
                let kept = name
                    .to_str()
                    .and_then(|n| n.strip_suffix(".json"))
                    .is_some_and(|sha| keep.contains(sha));
                if !kept {
                    let _ = fs::remove_file(e.path());
                }
            }
        }
        self.refresh_have();
    }

    /// 重建 Hello 要报的摘要列表：落盘的（有落盘时）或已交给内核的。
    fn refresh_have(&self) {
        let mut have: Vec<String> = match &self.dir {
            Some(dir) => fs::read_dir(dir)
                .into_iter()
                .flatten()
                .flatten()
                .filter_map(|e| {
                    let name = e.file_name();
                    let sha = name.to_str()?.strip_suffix(".json")?;
                    is_digest(sha).then(|| sha.to_owned())
                })
                .collect(),
            None => self.loaded.iter().cloned().collect(),
        };
        have.sort();
        *self.have.lock().unwrap_or_else(|e| e.into_inner()) = have;
    }

    /// 给会话取 Hello 的 `rule_set_sha256`，并发安全。
    pub(crate) fn have_fn(&self) -> RuleSetsFn {
        let have = self.have.clone();
        Arc::new(move || have.lock().unwrap_or_else(|e| e.into_inner()).clone())
    }
}

impl Server {
    /// 本机已有的规则集摘要（Hello 用）。
    pub fn rule_sets_fn(&self) -> RuleSetsFn {
        self.rule_sets.have_fn()
    }

    /// 收下面板发来的规则集；有节点因为缺规则集没装上的，立即重试（不等退避）。
    pub(crate) fn on_rule_sets(&mut self, msg: &RuleSets) {
        let mut got = 0;
        for item in &msg.sets {
            match self
                .rule_sets
                .put(&mut *self.kernel, &item.sha256, &item.content)
            {
                Ok(()) => got += 1,
                Err(e) => {
                    tracing::warn!(摘要 = %short(&item.sha256), err = %e, "面板下发的规则集收不下");
                }
            }
        }
        if got == 0 {
            return;
        }
        let now = self.now();
        for n in self.nodes.values_mut() {
            if let Some(f) = n
                .failed
                .as_mut()
                .filter(|f| f.reason == REASON_RULE_SET_MISSING)
            {
                f.next_retry = now;
            }
        }
    }

    /// 只留在服务或待重试的配置引用的规则集。
    pub(crate) fn prune_rule_sets(&mut self) {
        let mut keep = BTreeSet::new();
        for n in self.nodes.values() {
            if let Some(cfg) = &n.active {
                keep.extend(rule_set_refs(cfg));
            }
            if let Some(f) = &n.failed
                && let Ok(Value::Object(cfg)) = serde_json::from_slice(&f.cfg.config_json)
            {
                keep.extend(rule_set_refs(&cfg));
            }
        }
        self.rule_sets.retain(&mut *self.kernel, &keep);
    }
}
