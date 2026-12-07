//! 节点侧的规则匹配表、断路器与验签（同 Go 版 `nodeapi/defrules/matcher.go`、`table.go`、`sign.go`），
//! 以及按面板分开的规则状态（Go `kernel/defense_rules.go` 的 `panelRuleSets`）。

use std::collections::HashMap;
use std::net::IpAddr;
use std::sync::{Arc, Mutex, RwLock};
use std::time::Instant;

use sha2::{Digest, Sha256};

use super::rules::{
    Bundle, Kind, LEVEL_DEGRADE, LEVEL_TARPIT, Op, Prefix, REASON_OBSERVE, RulesErr, decode,
};

/// 节点上同时生效的规则条数上限（一个面板的各个包合并之后）。
pub(crate) const MAX_TABLE_RULES: usize = 200_000;
/// 断路器错误里最多带几个命中来源。
const BREAKER_SAMPLE_MAX: usize = 3;
/// 签名的域前缀：同一把钥匙签别的东西时，签名不能被拿来冒充规则包。
pub(crate) const SIGN_DOMAIN: &[u8] = b"pandora-defense-rules-v1\x00";
const PUBLIC_KEY_LEN: usize = 32;

/// 装进匹配表的一条规则：到期时刻用本机单调时钟；另记墙钟到期秒数给内核层助手（每次合成结果稳定）。
#[derive(Debug, Clone, Copy)]
pub(crate) struct Entry {
    pub(crate) id: u64,
    pub(crate) level: u8,
    pub(crate) prefix: Prefix,
    pub(crate) reason: u16,
    pub(crate) deadline: Instant,
    pub(crate) expires_unix: i64,
}

#[derive(Debug, Clone, Copy)]
struct Slot {
    id: u64,
    level: u8,
    reason: u16,
    deadline: Instant,
}

/// 一次命中的结果。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) struct Match {
    pub(crate) id: u64,
    pub(crate) level: u8,
    pub(crate) reason: u16,
}

/// 不可变的匹配表：按前缀长度分层的精确匹配，查询从最长的前缀往短的找，命中第一条没过期的就返回。
#[derive(Default)]
pub(crate) struct Set {
    v4: Vec<(u8, HashMap<u32, Slot>)>,
    v6: Vec<(u8, HashMap<u128, Slot>)>,
    n: usize,
}

/// 同一前缀有多条时：级别高的优先，同级留到期最晚的。
fn better(a: &Slot, b: &Slot) -> bool {
    if a.level != b.level {
        return a.level > b.level;
    }
    a.deadline > b.deadline
}

fn mask4(k: u32, bits: u8) -> u32 {
    k & u32::MAX.checked_shl(32 - u32::from(bits)).unwrap_or(0)
}

fn mask6(k: u128, bits: u8) -> u128 {
    k & u128::MAX.checked_shl(128 - u32::from(bits)).unwrap_or(0)
}

fn put<K: std::hash::Hash + Eq>(m: &mut HashMap<K, Slot>, k: K, sl: Slot) {
    match m.get(&k) {
        Some(old) if !better(&sl, old) => {}
        _ => {
            m.insert(k, sl);
        }
    }
}

impl Set {
    /// 把规则编成匹配表（Go `Compile`）。
    pub(crate) fn compile<'a>(entries: impl IntoIterator<Item = &'a Entry>) -> Self {
        let mut l4: HashMap<u8, HashMap<u32, Slot>> = HashMap::new();
        let mut l6: HashMap<u8, HashMap<u128, Slot>> = HashMap::new();
        for e in entries {
            let p = e.prefix.masked();
            let sl = Slot {
                id: e.id,
                level: e.level,
                reason: e.reason,
                deadline: e.deadline,
            };
            match p.addr {
                IpAddr::V4(v) => put(l4.entry(p.bits).or_default(), u32::from(v), sl),
                IpAddr::V6(v) => put(l6.entry(p.bits).or_default(), u128::from(v), sl),
            }
        }
        let n = l4.values().map(HashMap::len).sum::<usize>()
            + l6.values().map(HashMap::len).sum::<usize>();
        let mut v4: Vec<_> = l4.into_iter().collect();
        let mut v6: Vec<_> = l6.into_iter().collect();
        v4.sort_unstable_by_key(|e| std::cmp::Reverse(e.0));
        v6.sort_unstable_by_key(|e| std::cmp::Reverse(e.0));
        Self { v4, v6, n }
    }

    /// 表里的前缀条数（同前缀合并后）。
    pub(crate) fn len(&self) -> usize {
        self.n
    }

    /// 查地址是否被一条没过期的规则覆盖；IPv4 映射的 IPv6 地址按 IPv4 查。
    pub(crate) fn lookup(&self, a: IpAddr, now: Instant) -> Option<Match> {
        let hit = |sl: &Slot| {
            (now < sl.deadline).then_some(Match {
                id: sl.id,
                level: sl.level,
                reason: sl.reason,
            })
        };
        match a.to_canonical() {
            IpAddr::V4(v) => {
                let k = u32::from(v);
                self.v4
                    .iter()
                    .find_map(|(bits, m)| m.get(&mask4(k, *bits)).and_then(hit))
            }
            IpAddr::V6(v) => {
                let k = u128::from(v);
                self.v6
                    .iter()
                    .find_map(|(bits, m)| m.get(&mask6(k, *bits)).and_then(hit))
            }
        }
    }
}

/// 断路器（Go `AuthBreaker`）：候选丢弃表命中的近期认证成功来源占比超过 0.5%（命中数 × 200 > 来源数）就拒收；
/// 来源列表为空或候选表为空时放行。
pub(crate) fn auth_breaker(cand: &Set, sources: &[IpAddr], now: Instant) -> Result<(), RulesErr> {
    if cand.len() == 0 {
        return Ok(());
    }
    let mut hits = 0;
    let mut sample = Vec::new();
    for &a in sources {
        if cand.lookup(a, now).is_some() {
            hits += 1;
            if sample.len() < BREAKER_SAMPLE_MAX {
                sample.push(a);
            }
        }
    }
    if hits > 0 && hits * 200 > sources.len() {
        return Err(RulesErr::Breaker(hits, sources.len(), sample));
    }
    Ok(())
}

fn is_grey(level: u8) -> bool {
    level == LEVEL_DEGRADE || level == LEVEL_TARPIT
}

/// 一次应用的结果。
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub(crate) struct Applied {
    pub(crate) seq: u64,
    /// 合并同前缀之前的有效规则数。
    pub(crate) rules: usize,
    pub(crate) added: usize,
    pub(crate) removed: usize,
}

#[derive(Default)]
struct TableState {
    seq: u64,
    rules: HashMap<u64, Entry>,
}

/// 一个面板的规则表（Go `defrules.Table`）：串行应用，换表原子，丢弃规则与灰名单分开存、分开查。
#[derive(Default)]
pub(crate) struct Table {
    st: Mutex<TableState>,
    deny: RwLock<Arc<Set>>,
    grey: RwLock<Arc<Set>>,
}

impl Table {
    pub(crate) fn current(&self) -> Arc<Set> {
        self.deny.read().unwrap_or_else(|e| e.into_inner()).clone()
    }

    pub(crate) fn grey(&self) -> Arc<Set> {
        self.grey.read().unwrap_or_else(|e| e.into_inner()).clone()
    }

    pub(crate) fn seq(&self) -> u64 {
        crate::lock(&self.st).seq
    }

    /// 此刻没过期的丢弃规则（内核层助手据此生成 deny 集合）。
    pub(crate) fn entries(&self, now: Instant) -> Vec<Entry> {
        crate::lock(&self.st)
            .rules
            .values()
            .filter(|e| now < e.deadline && !is_grey(e.level))
            .copied()
            .collect()
    }

    /// 应用一个已验签、已解码的包（Go `Table.Apply`）：先在副本上算出候选表、过断路器，都通过才原子换表。
    /// `wall` 是此刻的 Unix 秒，只用来记墙钟到期点。
    pub(crate) fn apply(
        &self,
        b: &Bundle,
        now: Instant,
        wall: i64,
        breaker: impl FnOnce(&Set, Instant) -> Result<(), RulesErr>,
    ) -> Result<Applied, RulesErr> {
        let mut st = crate::lock(&self.st);
        if b.seq <= st.seq {
            return Err(RulesErr::Stale);
        }
        let mut next: HashMap<u64, Entry> = HashMap::with_capacity(st.rules.len() + b.rules.len());
        let mut res = Applied::default();
        match b.kind {
            Kind::Snapshot => {}
            Kind::Delta => {
                if b.base_seq != st.seq {
                    return Err(RulesErr::NeedSnapshot);
                }
                // 到期的顺手清掉
                next.extend(
                    st.rules
                        .iter()
                        .filter(|(_, e)| now < e.deadline)
                        .map(|(k, e)| (*k, *e)),
                );
            }
            Kind::Unknown(k) => {
                return Err(RulesErr::Key(format!("defrules: 未知的包种类 {k}")));
            }
        }
        for r in &b.rules {
            match r.op {
                Op::Deny | Op::Grey => {
                    let secs = i64::try_from(r.ttl.as_secs()).unwrap_or(i64::MAX);
                    next.insert(
                        r.id,
                        Entry {
                            id: r.id,
                            level: r.level,
                            prefix: r.prefix,
                            reason: r.reason,
                            deadline: now + r.ttl,
                            expires_unix: wall.saturating_add(secs),
                        },
                    );
                    res.added += 1;
                }
                Op::Remove => {
                    if next.remove(&r.id).is_some() {
                        res.removed += 1;
                    }
                }
                Op::Unknown(_) => {}
            }
        }
        if next.len() > MAX_TABLE_RULES {
            return Err(RulesErr::TableFull);
        }
        let cand = Set::compile(next.values().filter(|e| !is_grey(e.level)));
        let grey = Set::compile(next.values().filter(|e| is_grey(e.level)));
        breaker(&cand, now)?;
        st.seq = b.seq;
        st.rules = next;
        res.seq = b.seq;
        res.rules = st.rules.len();
        *self.deny.write().unwrap_or_else(|e| e.into_inner()) = Arc::new(cand);
        *self.grey.write().unwrap_or_else(|e| e.into_inner()) = Arc::new(grey);
        Ok(res)
    }
}

/// 公钥的短标识（SHA-256 前 8 字节的十六进制，Go `KeyID`）。
pub(crate) fn key_id(public: &[u8]) -> String {
    Sha256::digest(public)
        .iter()
        .take(8)
        .map(|b| format!("{b:02x}"))
        .collect()
}

/// 用钉住的公钥验签（Go `Verify`）：长度不对也按无效处理。
pub(crate) fn verify(public: &[u8], bundle: &[u8], sig: &[u8]) -> Result<(), RulesErr> {
    if public.len() != PUBLIC_KEY_LEN || sig.len() != 64 {
        return Err(RulesErr::BadSignature);
    }
    let mut msg = Vec::with_capacity(SIGN_DOMAIN.len() + bundle.len());
    msg.extend_from_slice(SIGN_DOMAIN);
    msg.extend_from_slice(bundle);
    ring::signature::UnparsedPublicKey::new(&ring::signature::ED25519, public)
        .verify(&msg, sig)
        .map_err(|_| RulesErr::BadSignature)
}

/// 面板下发的一份规则（`DefenseRules` 的内容）。
pub(crate) struct PanelRules<'a> {
    pub(crate) bundle: &'a [u8],
    pub(crate) signature: &'a [u8],
    pub(crate) key_id: &'a str,
    pub(crate) public_key: &'a [u8],
}

struct Panel {
    table: Arc<Table>,
    public: Option<Vec<u8>>,
}

/// 各面板的规则状态。写入串行（`panels` 锁），热路径只读 `active` 这份快照。
#[derive(Default)]
pub(crate) struct Store {
    panels: Mutex<HashMap<String, Panel>>,
    active: RwLock<Arc<Vec<Arc<Table>>>>,
}

impl Store {
    /// 当前生效的各面板规则表；没有任何面板钉过公钥时为空。
    pub(crate) fn tables(&self) -> Arc<Vec<Arc<Table>>> {
        self.active
            .read()
            .unwrap_or_else(|e| e.into_inner())
            .clone()
    }

    fn publish(&self, panels: &HashMap<String, Panel>) {
        let tabs: Vec<Arc<Table>> = panels.values().map(|p| p.table.clone()).collect();
        *self.active.write().unwrap_or_else(|e| e.into_inner()) = Arc::new(tabs);
    }

    /// 钉公钥、验签、解码、过断路器、换表（Go `applyPanelRules`）。公钥第一次收到时钉住，之后只认这把；
    /// bundle 为空表示只同步公钥。
    pub(crate) fn apply(
        &self,
        consumer: &str,
        r: &PanelRules<'_>,
        now: Instant,
        wall: i64,
        good: impl FnOnce() -> Vec<IpAddr>,
    ) -> Result<Applied, RulesErr> {
        let mut panels = crate::lock(&self.panels);
        if !r.public_key.is_empty() {
            if r.public_key.len() != PUBLIC_KEY_LEN {
                return Err(RulesErr::Key(format!(
                    "rules: 公钥长度 {}",
                    r.public_key.len()
                )));
            }
            if !r.key_id.is_empty() && r.key_id != key_id(r.public_key) {
                return Err(RulesErr::Key("rules: key_id 与公钥对不上".into()));
            }
            if let Some(old) = panels.get(consumer).and_then(|p| p.public.as_deref())
                && old != r.public_key
            {
                return Err(RulesErr::Key(
                    "rules: 面板的签名公钥与已钉住的不一致".into(),
                ));
            }
        }
        if panels.get(consumer).is_none_or(|p| p.public.is_none()) {
            if r.public_key.is_empty() {
                return Err(RulesErr::Key(
                    "rules: 还没钉住面板的签名公钥，且这次也没带".into(),
                ));
            }
            panels
                .entry(consumer.to_owned())
                .or_insert_with(|| Panel {
                    table: Arc::new(Table::default()),
                    public: None,
                })
                .public = Some(r.public_key.to_vec());
            self.publish(&panels);
        }
        let Some(p) = panels.get(consumer) else {
            return Err(RulesErr::Key(
                "rules: 还没钉住面板的签名公钥，且这次也没带".into(),
            ));
        };
        let table = p.table.clone();
        let public = p.public.clone().unwrap_or_default();
        drop(panels);
        if r.bundle.is_empty() {
            return Ok(Applied {
                seq: table.seq(),
                rules: table.current().len(),
                ..Applied::default()
            });
        }
        verify(&public, r.bundle, r.signature)?;
        let b = decode(r.bundle)?;
        table.apply(&b, now, wall, |cand, now| auth_breaker(cand, &good(), now))
    }

    /// 上报用：consumer 已应用的 seq、所有面板合计的有效丢弃规则数（Go `ruleStats`）。
    pub(crate) fn stats(&self, consumer: &str) -> (u64, u32) {
        let panels = crate::lock(&self.panels);
        let seq = panels.get(consumer).map_or(0, |p| p.table.seq());
        let n: usize = panels.values().map(|p| p.table.current().len()).sum();
        (seq, u32::try_from(n).unwrap_or(u32::MAX))
    }

    /// 所有面板此刻没过期的丢弃规则（内核层助手用）。
    pub(crate) fn entries(&self, now: Instant) -> Vec<Entry> {
        self.tables().iter().flat_map(|t| t.entries(now)).collect()
    }
}

/// 两个面板的规则同时命中同一来源时听谁的（Go `ruleOutranks`）：级别高的优先；同级时会真正处置的压过只观察的。
pub(crate) fn outranks(a: &Match, b: &Match) -> bool {
    if a.level != b.level {
        return a.level > b.level;
    }
    b.reason & REASON_OBSERVE != 0 && a.reason & REASON_OBSERVE == 0
}

/// 在多张表里找排名最高的命中。
pub(crate) fn best_match(
    tabs: &[Arc<Table>],
    a: IpAddr,
    now: Instant,
    grey: bool,
) -> Option<Match> {
    let mut best: Option<Match> = None;
    for t in tabs {
        let set = if grey { t.grey() } else { t.current() };
        if let Some(m) = set.lookup(a, now)
            && best.as_ref().is_none_or(|b| outranks(&m, b))
        {
            best = Some(m);
        }
    }
    best
}
