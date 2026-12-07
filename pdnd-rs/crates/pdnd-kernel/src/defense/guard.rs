//! 按来源的探测降级引擎（同 Go 版 `kernel/source_guard.go`，L0–L3）。
//!
//! 按来源累计敌意信号的加权分数，分数决定级别，级别决定处置：
//! L1（≥5）只记；L2（≥30）握手并发 128→4、回落并发 32→2 并加令牌桶；L3（≥100）认证前先拖延。
//! 只管认证之前；认证成功过的来源 7 天内完全免限；分数 10 分钟半衰期；UDP 来源只计数（可伪造）。
//! 状态只在内存，条目数有上限，有在途连接的条目不淘汰。
//!
//! 与 Go 的差别：Go 每个对外方法都 recover panic 并在累计 10 次后整层熄火；Rust 发布版
//! `panic = "abort"` 兜不住 panic，这里的代码不做会 panic 的操作（不索引越界、不 unwrap）。

use std::collections::HashMap;
use std::net::{IpAddr, SocketAddr};
use std::sync::atomic::{AtomicU64, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex, RwLock};
use std::time::{Duration, Instant};

use super::config::{Config, L2, L3, Mode, PanelDefense};
use super::report::{Agg, Extra, Rec, wall_ms};
use super::rules::{LEVEL_DEGRADE, LEVEL_TARPIT};
use super::rules_table::Store;
use super::signal::{SCENARIOS, Scenario, key, tag_hash};

const HALF_LIFE: Duration = Duration::from_secs(10 * 60);
const WATCH_SCORE: f64 = 5.0;
const DEGRADE_SCORE: f64 = 30.0;
const TARPIT_SCORE: f64 = 100.0;
/// 条目可以删掉的分数下限。不能取 1：一次失败后分数略有衰减就会小于 1，逐个来的探测永远累计不起来。
const IDLE_SCORE: f64 = 0.5;
/// 级别最短停留：被敌意信号确认过的级别在这段时间内不下降。
const MIN_DWELL: Duration = Duration::from_secs(2 * 60);
const GOOD_TTL: Duration = Duration::from_secs(7 * 24 * 3600);

const HANDSHAKE_MAX: u32 = 128;
const HANDSHAKE_MAX_DEGRADED: u32 = 4;
const FALLBACK_MAX: u32 = 32;
const FALLBACK_MAX_DEGRADED: u32 = 2;
const FALLBACK_RATE: f64 = 1.0;
const FALLBACK_BURST: f64 = 4.0;

const MULTI_PORT_WINDOW: Duration = Duration::from_secs(60);
const MULTI_PORT_TAGS: usize = 3;

const SHARDS: usize = 16;
/// 级别变化日志的全局最小间隔。
const LOG_EVERY: Duration = Duration::from_secs(10);

/// 从 `t` 到 `now` 过了多久；没有记录当作很久以前（Go 零值时间的口径）。
fn since(now: Instant, t: Option<Instant>) -> Duration {
    t.map_or(Duration::MAX, |t| now.saturating_duration_since(t))
}

struct Entry {
    score: f64,
    score_at: Instant,
    good_till: Option<Instant>,
    touched: Instant,
    hs: u32,
    fb: u32,
    /// 正在被拖延的连接数。
    tp: u32,
    tokens: f64,
    token_at: Instant,
    /// 已记过日志的级别。
    level: u8,
    /// 最近一次被敌意信号确认的级别，最短停留期内不低于它。
    peak: u8,
    peak_at: Option<Instant>,
    tags: [u32; MULTI_PORT_TAGS],
    tag_n: usize,
    tag_at: Option<Instant>,
    multi_hit: Option<Instant>,
}

impl Entry {
    fn new(now: Instant) -> Self {
        Self {
            score: 0.0,
            score_at: now,
            good_till: None,
            touched: now,
            hs: 0,
            fb: 0,
            tp: 0,
            tokens: FALLBACK_BURST,
            token_at: now,
            level: 0,
            peak: 0,
            peak_at: None,
            tags: [0; MULTI_PORT_TAGS],
            tag_n: 0,
            tag_at: None,
            multi_hit: None,
        }
    }

    fn good(&self, now: Instant) -> bool {
        self.good_till.is_some_and(|t| t > now)
    }

    /// 当前级别（0..3），认证成功过的来源恒为 0。
    fn level_of(&self, now: Instant) -> u8 {
        if self.good(now) {
            return 0;
        }
        let lvl = if self.score >= TARPIT_SCORE {
            3
        } else if self.score >= DEGRADE_SCORE {
            2
        } else {
            u8::from(self.score >= WATCH_SCORE)
        };
        if lvl < self.peak && since(now, self.peak_at) < MIN_DWELL {
            return self.peak;
        }
        lvl
    }

    fn busy(&self) -> bool {
        self.hs != 0 || self.fb != 0 || self.tp != 0
    }

    fn idle(&self, now: Instant) -> bool {
        !self.busy() && !self.good(now) && self.score < IDLE_SCORE
    }
}

type Shard = HashMap<IpAddr, Entry>;

/// 取（必要时建）条目并按时间衰减分数。
fn get(s: &mut Shard, k: IpAddr, now: Instant, max: usize) -> &mut Entry {
    let limit = max / SHARDS;
    if !s.contains_key(&k) && s.len() >= limit {
        evict(s, now, limit);
    }
    let e = s.entry(k).or_insert_with(|| Entry::new(now));
    if e.score > 0.0 {
        let dt = now.saturating_duration_since(e.score_at);
        if !dt.is_zero() {
            e.score *= (-dt.as_secs_f64() / HALF_LIFE.as_secs_f64()).exp2();
            e.score_at = now;
        }
        if e.score < 0.01 {
            e.score = 0.0;
        }
    }
    e.touched = now;
    e
}

/// 分片满时腾位置：先删不活跃的，还满就删任意一批不忙的；有在途连接的永远不删。
fn evict(s: &mut Shard, now: Instant, limit: usize) {
    s.retain(|_, e| e.busy() || !(e.idle(now) || since(now, Some(e.touched)) > HALF_LIFE));
    let target = limit * 3 / 4;
    let mut over = (s.len() + 1).saturating_sub(target);
    s.retain(|_, e| {
        if over > 0 && !e.busy() {
            over -= 1;
            return false;
        }
        true
    });
}

/// 条目没有状态时立即删掉，正常流量因此不在表里留东西。
fn drop_idle(s: &mut Shard, k: IpAddr, now: Instant) {
    if s.get(&k).is_some_and(|e| e.idle(now)) {
        s.remove(&k);
    }
}

/// 记一个入站标签；窗口内凑满 3 个不同入站且上次触发已过窗口时返回 true（合成 multi_port）。
fn multi_port(e: &mut Entry, h: u32, now: Instant) -> bool {
    if since(now, e.tag_at) > MULTI_PORT_WINDOW {
        e.tag_n = 0;
        e.tag_at = Some(now);
    }
    let seen = e.tags.iter().take(e.tag_n).any(|&t| t == h);
    if seen || e.tag_n >= MULTI_PORT_TAGS {
        return false;
    }
    if let Some(slot) = e.tags.get_mut(e.tag_n) {
        *slot = h;
    }
    e.tag_n += 1;
    if e.tag_n >= MULTI_PORT_TAGS && since(now, e.multi_hit) > MULTI_PORT_WINDOW {
        e.multi_hit = Some(now);
        return true;
    }
    false
}

/// 累计计数（上报用；monitor 状态下的「本来会处置」也在这里）。
#[derive(Default)]
pub(crate) struct Counters {
    pub(crate) throttled_handshakes: AtomicU64,
    pub(crate) refused_fallbacks: AtomicU64,
    pub(crate) tarpitted: AtomicU64,
    pub(crate) degraded_events: AtomicU64,
    pub(crate) would_degrade: AtomicU64,
    pub(crate) would_tarpit: AtomicU64,
    pub(crate) udp_observed: AtomicU64,
    /// 按场景编号计的信号条数。
    pub(crate) scenarios: [AtomicU64; SCENARIOS],
    pub(crate) rule_drops: AtomicU64,
    pub(crate) would_rule_drop: AtomicU64,
    pub(crate) rules_rejected: AtomicU64,
    pub(crate) breaker_trips: AtomicU64,
    pub(crate) grey_applied: AtomicU64,
    pub(crate) would_grey: AtomicU64,
    /// 内核层助手标记过的扫描来源累计数（桥接写）。
    pub(crate) fw_scan_flags: AtomicU64,
}

pub(super) fn bump(c: &AtomicU64) {
    c.fetch_add(1, Ordering::Relaxed);
}

/// 名额超限，调用方关连接。
#[derive(Debug)]
pub(crate) struct Denied;

#[derive(Clone, Copy)]
enum Kind {
    Handshake,
    Fallback,
    Tarpit,
}

/// 一次占用的凭据，丢弃即归还。
pub(crate) struct Slot {
    g: Arc<Guard>,
    key: IpAddr,
    kind: Kind,
}

impl Drop for Slot {
    fn drop(&mut self) {
        let now = self.g.now();
        let mut s = self.g.shard(self.key);
        if let Some(e) = s.get_mut(&self.key) {
            let n = match self.kind {
                Kind::Handshake => &mut e.hs,
                Kind::Fallback => &mut e.fb,
                Kind::Tarpit => &mut e.tp,
            };
            *n = n.saturating_sub(1);
        }
        if matches!(self.kind, Kind::Tarpit) {
            self.g.tarpit_total.fetch_sub(1, Ordering::Relaxed);
        }
        drop_idle(&mut s, self.key, now);
    }
}

type Clock = Box<dyn Fn() -> Instant + Send + Sync>;

/// 本机配置与各面板设置；生效配置由两者合并（Go localDefense + panelDefenses）。
struct Sources {
    local: Config,
    panels: HashMap<String, PanelDefense>,
}

/// 来源守卫，每个内核一份（Go 是进程级；pdnd 一个进程一个内核，效果相同，测试互不干扰）。
pub(crate) struct Guard {
    now: Clock,
    cfg: RwLock<Arc<Config>>,
    sources: Mutex<Sources>,
    /// 上报窗口聚合。
    pub(super) agg: Agg,
    /// 各面板的规则表。
    pub(super) rules: Store,
    /// 内核层桥接最近一轮的状态码（Go FirewallStateNow）；桥接没跑过时为空。
    pub(super) fw_state: Mutex<&'static str>,
    shards: [Mutex<Shard>; SHARDS],
    pub(crate) counters: Counters,
    tarpit_total: AtomicUsize,
    last_log: Mutex<Option<Instant>>,
}

impl Guard {
    pub(crate) fn new(now: Clock) -> Self {
        // 同 Go 测试包的 TestMain：单元测试里缺省关掉，防御用例显式打开
        let cfg = if cfg!(test) {
            Config {
                master: Mode::Off,
                ..Config::default()
            }
        } else {
            Config::default()
        };
        Self {
            now,
            cfg: RwLock::new(Arc::new(cfg.clone())),
            sources: Mutex::new(Sources {
                local: cfg,
                panels: HashMap::new(),
            }),
            agg: Agg::default(),
            rules: Store::default(),
            fw_state: Mutex::new(""),
            shards: Default::default(),
            counters: Counters::default(),
            tarpit_total: AtomicUsize::new(0),
            last_log: Mutex::new(None),
        }
    }

    pub(super) fn now(&self) -> Instant {
        (self.now)()
    }

    pub(crate) fn config(&self) -> Arc<Config> {
        self.cfg.read().unwrap_or_else(|e| e.into_inner()).clone()
    }

    /// 换本机配置（defense.json），与面板设置合并后生效。
    pub(crate) fn set_config(&self, c: Config) {
        let mut s = crate::lock(&self.sources);
        s.local = c;
        self.publish(&s);
    }

    /// 记下面板的开关设置并重算生效配置（Go SetPanelDefense）；修订号比已记下的小的忽略。
    pub(crate) fn set_panel(&self, consumer: &str, p: PanelDefense) {
        let mut s = crate::lock(&self.sources);
        if s.panels
            .get(consumer)
            .is_some_and(|old| old.revision > p.revision)
        {
            return;
        }
        s.panels.insert(consumer.to_owned(), p);
        self.publish(&s);
    }

    /// consumer 已应用的设置修订号；没有为 0。
    pub(crate) fn panel_revision(&self, consumer: &str) -> u64 {
        crate::lock(&self.sources)
            .panels
            .get(consumer)
            .map_or(0, |p| p.revision)
    }

    fn publish(&self, s: &Sources) {
        let merged = s.local.merged(s.panels.values());
        *self.cfg.write().unwrap_or_else(|e| e.into_inner()) = Arc::new(merged);
    }

    fn shard(&self, k: IpAddr) -> std::sync::MutexGuard<'_, Shard> {
        let b = match k {
            IpAddr::V4(v4) => v4.to_ipv6_mapped().octets(),
            IpAddr::V6(v6) => v6.octets(),
        };
        let h = b.iter().fold(2_166_136_261u32, |h, &c| {
            (h ^ u32::from(c)).wrapping_mul(16_777_619)
        });
        crate::lock(&self.shards[h as usize % SHARDS])
    }

    /// 记一次认证成功（Go `markGood`）。
    pub(crate) fn mark_good(&self, ip: IpAddr) {
        let cfg = self.config();
        if cfg.master == Mode::Off {
            return;
        }
        let k = key(ip);
        let now = self.now();
        let mut s = self.shard(k);
        get(&mut s, k, now, cfg.max_sources).good_till = Some(now + GOOD_TTL);
    }

    /// 登记一条开始握手的连接（Go `acquireHandshake`）。防御层没开时返回 `Ok(None)`。
    pub(crate) fn acquire_handshake(
        self: &Arc<Self>,
        peer: SocketAddr,
    ) -> Result<Option<Slot>, Denied> {
        let cfg = self.config();
        if cfg.master == Mode::Off {
            return Ok(None);
        }
        let k = key(peer.ip());
        let now = self.now();
        let mut s = self.shard(k);
        let e = get(&mut s, k, now, cfg.max_sources);
        if !e.good(now) {
            let mut limit = HANDSHAKE_MAX;
            if e.level_of(now) >= 2 {
                match cfg.effective(L2) {
                    Mode::Enforce => limit = HANDSHAKE_MAX_DEGRADED,
                    Mode::Monitor if e.hs >= HANDSHAKE_MAX_DEGRADED => {
                        bump(&self.counters.would_degrade);
                    }
                    _ => {}
                }
            }
            if e.hs >= limit {
                drop_idle(&mut s, k, now);
                drop(s);
                bump(&self.counters.throttled_handshakes);
                return Err(Denied);
            }
        }
        e.hs += 1;
        Ok(Some(self.slot(k, Kind::Handshake)))
    }

    /// L3 且 L3 为 enforce 时占一个拖延名额并返回要等多久（Go `tarpit`）；名额满了、认证成功过的来源
    /// 与 monitor 状态都返回 None（monitor 只计数）。
    pub(crate) fn tarpit(self: &Arc<Self>, peer: SocketAddr) -> Option<(Duration, Slot)> {
        let cfg = self.config();
        let mode = cfg.effective(L3);
        if cfg.master == Mode::Off || mode == Mode::Off {
            return None;
        }
        let k = key(peer.ip());
        let now = self.now();
        let mut s = self.shard(k);
        let e = get(&mut s, k, now, cfg.max_sources);
        if e.good(now) || e.level_of(now) < 3 {
            drop_idle(&mut s, k, now);
            return None;
        }
        if mode == Mode::Monitor {
            drop(s);
            bump(&self.counters.would_tarpit);
            return None;
        }
        let per = usize::try_from(e.tp).unwrap_or(usize::MAX);
        if per >= cfg.max_tarpit_per
            || self.tarpit_total.load(Ordering::Relaxed) >= cfg.max_tarpit_total
        {
            return None;
        }
        e.tp += 1;
        self.tarpit_total.fetch_add(1, Ordering::Relaxed);
        drop(s);
        bump(&self.counters.tarpitted);
        Some((cfg.tarpit_delay, self.slot(k, Kind::Tarpit)))
    }

    /// 登记一条要占回落名额的连接（Go `acquireFallback`）。
    pub(crate) fn acquire_fallback(
        self: &Arc<Self>,
        peer: SocketAddr,
    ) -> Result<Option<Slot>, Denied> {
        let cfg = self.config();
        if cfg.master == Mode::Off {
            return Ok(None);
        }
        let k = key(peer.ip());
        let now = self.now();
        let mut s = self.shard(k);
        let e = get(&mut s, k, now, cfg.max_sources);
        if !e.good(now) {
            let degraded = e.level_of(now) >= 2;
            let mode = cfg.effective(L2);
            let enforce = degraded && mode == Mode::Enforce;
            let limit = if enforce {
                FALLBACK_MAX_DEGRADED
            } else {
                FALLBACK_MAX
            };
            let mut refuse = e.fb >= limit;
            if !refuse && degraded && mode == Mode::Monitor && e.fb >= FALLBACK_MAX_DEGRADED {
                bump(&self.counters.would_degrade);
            }
            if !refuse && enforce {
                let dt = now.saturating_duration_since(e.token_at).as_secs_f64();
                e.tokens = FALLBACK_BURST.min(e.tokens + FALLBACK_RATE * dt);
                e.token_at = now;
                if e.tokens < 1.0 {
                    refuse = true;
                } else {
                    e.tokens -= 1.0;
                }
            }
            if refuse {
                drop_idle(&mut s, k, now);
                drop(s);
                bump(&self.counters.refused_fallbacks);
                return Err(Denied);
            }
        }
        e.fb += 1;
        Ok(Some(self.slot(k, Kind::Fallback)))
    }

    fn slot(self: &Arc<Self>, key: IpAddr, kind: Kind) -> Slot {
        Slot {
            g: self.clone(),
            key,
            kind,
        }
    }

    /// 记一条敌意信号（Go `signalEx`）。`udp`：来源在握手校验前可伪造，只计数不进表；
    /// `tag` 是入站标签，用来数「碰了几个不同入站」。
    pub(crate) fn signal(&self, peer: SocketAddr, udp: bool, sc: Scenario, tag: &str) {
        self.signal_ex(peer, udp, sc, tag, Extra::default());
    }

    /// 同 [`Self::signal`]，另带细分原因（Go signalEx），并累加进上报窗口。
    pub(crate) fn signal_ex(&self, peer: SocketAddr, udp: bool, sc: Scenario, tag: &str, x: Extra) {
        let cfg = self.config();
        if cfg.master == Mode::Off {
            return;
        }
        let k = key(peer.ip());
        self.count(sc);
        let rec = |src, level, authenticated, observe_only, port, infrastructure| Rec {
            src,
            sc,
            tag,
            level,
            authenticated,
            observe_only,
            port,
            x,
            infrastructure,
        };
        // 基础设施来源（中转入口、探针）：不计分、不进来源表，按网段折成一桶只供面板看
        if let Some(net) = cfg.infrastructure(k) {
            self.agg
                .record(&rec(net, 0, false, udp, 0, true), wall_ms());
            return;
        }
        if udp {
            bump(&self.counters.udp_observed);
            self.agg
                .record(&rec(k, 0, false, true, 0, false), wall_ms());
            return;
        }
        let now = self.now();
        let mut s = self.shard(k);
        let e = get(&mut s, k, now, cfg.max_sources);
        e.score += sc.weight();
        e.score_at = now;
        let multi = !tag.is_empty() && multi_port(e, tag_hash(tag), now);
        if multi {
            self.count(Scenario::MultiPort);
            e.score += Scenario::MultiPort.weight();
        }
        let lvl = e.level_of(now);
        if lvl >= e.peak || since(now, e.peak_at) >= MIN_DWELL {
            e.peak = lvl;
            e.peak_at = Some(now);
        }
        let changed = lvl != e.level;
        e.level = lvl;
        let authenticated = e.good(now);
        drop(s);
        let wall = wall_ms();
        self.agg
            .record(&rec(k, lvl, authenticated, false, peer.port(), false), wall);
        if multi {
            // 同一条连接触发的合成信号，端口已在上一行采样过，不重复算
            self.agg.record(
                &Rec {
                    src: k,
                    sc: Scenario::MultiPort,
                    tag: "",
                    level: lvl,
                    authenticated,
                    observe_only: false,
                    port: 0,
                    x: Extra::default(),
                    infrastructure: false,
                },
                wall,
            );
        }
        if changed && lvl >= 2 {
            bump(&self.counters.degraded_events);
            self.log_level(k, lvl, &cfg, now);
        }
    }

    fn count(&self, sc: Scenario) {
        if let Some(c) = self.counters.scenarios.get(sc as usize) {
            bump(c);
        }
    }

    fn log_level(&self, k: IpAddr, lvl: u8, cfg: &Config, now: Instant) {
        {
            let mut last = crate::lock(&self.last_log);
            if since(now, *last) < LOG_EVERY {
                return;
            }
            *last = Some(now);
        }
        let c = &self.counters;
        let load = |a: &AtomicU64| a.load(Ordering::Relaxed);
        tracing::info!(
            source = %k,
            级别 = lvl,
            状态 = cfg.effective(usize::from(lvl)).as_str(),
            累计握手限流 = load(&c.throttled_handshakes),
            累计回落拒绝 = load(&c.refused_fallbacks),
            累计拖延 = load(&c.tarpitted),
            累计升级来源 = load(&c.degraded_events),
            "来源升级（只限制未认证连接，已认证连接不受影响）"
        );
    }

    /// 认证成功、还在保护期内的来源键（Go `goodSourceList`），给内核层放行名单用。
    pub(crate) fn good_sources(&self) -> Vec<IpAddr> {
        let now = self.now();
        let mut out = Vec::new();
        for s in &self.shards {
            out.extend(
                crate::lock(s)
                    .iter()
                    .filter(|(_, e)| e.good(now))
                    .map(|(k, _)| *k),
            );
        }
        out
    }

    /// 来源是否认证成功过、还在保护期内（Go isGood），不建条目。
    pub(crate) fn is_good(&self, ip: IpAddr) -> bool {
        let k = key(ip);
        let now = self.now();
        self.shard(k).get(&k).is_some_and(|e| e.good(now))
    }

    /// 把来源的分数抬到灰名单级别的门槛（Go seedFloor）：只抬不降、不累加，认证成功过的不动。返回是否改了分数。
    pub(crate) fn seed_floor(&self, ip: IpAddr, level: u8) -> bool {
        let floor = match level {
            LEVEL_DEGRADE => DEGRADE_SCORE,
            LEVEL_TARPIT => TARPIT_SCORE,
            _ => return false,
        };
        let cfg = self.config();
        let k = key(ip);
        let now = self.now();
        let mut s = self.shard(k);
        let e = get(&mut s, k, now, cfg.max_sources);
        if e.good(now) || e.score >= floor {
            return false;
        }
        e.score = floor;
        e.score_at = now;
        let lvl = e.level_of(now);
        if lvl >= e.peak || since(now, e.peak_at) >= MIN_DWELL {
            e.peak = lvl;
            e.peak_at = Some(now);
        }
        true
    }

    /// 来源表的条目数（上报的 tracked_sources）。
    pub(crate) fn entries(&self) -> usize {
        self.shards.iter().map(|s| crate::lock(s).len()).sum()
    }

    /// 来源当前级别与分数（测试用）。
    #[cfg(test)]
    pub(crate) fn level(&self, ip: IpAddr) -> (u8, f64) {
        let k = key(ip);
        let now = self.now();
        let mut s = self.shard(k);
        let e = get(&mut s, k, now, usize::MAX);
        let out = (e.level_of(now), e.score);
        drop_idle(&mut s, k, now);
        out
    }
}
