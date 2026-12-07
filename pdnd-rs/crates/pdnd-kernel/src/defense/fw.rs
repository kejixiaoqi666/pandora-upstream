//! 内核层防火墙桥接（同 Go `kernel/defense_fw.go`、`defense_fw_run.go`）：合成规则文件并在内容变化时原子写出，
//! 读助手导出的检测快照，把被标记的来源变成 syn_scan 信号。
//!
//! 节点进程没有网络管理权限，也不碰 nft：只写 rules.json（固定格式），读 status.json / scanners.json（助手写，0644）。
//! 助手没装、目录写不了、文件被删，都只是内核层不工作，进程内的防御照常。节点退出时不拆表：条目自带 TTL，过期自己消失。
//! 面板规则里 L4 / L5 的丢弃前缀写进 deny；每轮的结论归成状态码给上报（Go `FirewallStateNow`）。

use std::collections::{HashMap, HashSet};
use std::io::Read;
use std::net::{IpAddr, SocketAddr};
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use pdnd_fwhelper::{
    Deny, MAX_DENY, MAX_FLAGGED, MAX_NEVER_BLOCK, MAX_SERVED_PORTS, OffsetDateTime, Rules, Scan,
    Snapshot, Status, VERSION,
};

use super::config::{Config, L4, L5, Mode, Net};
use super::guard::Guard;
use super::rules::{LEVEL_LONG, LEVEL_TEMP, REASON_OBSERVE};
use super::rules_table::Entry;
use super::signal::{Scenario, key};

/// 一轮的间隔（Go `fwTick`）。
const TICK: Duration = Duration::from_secs(5);
/// 两次写规则文件的最小间隔（Go `fwMinWrite`）：认证来源一直在变，没必要每次都让助手重新应用。
const MIN_WRITE: i128 = 15_000_000_000;
/// 快照多久没更新算助手没在工作（Go `fwSnapshotStale`，助手的 timer 60 秒一次）；也容忍 1 分钟的时钟超前。
const STALE: i128 = 300_000_000_000;
const FUTURE: i128 = 60_000_000_000;
const MAX_SNAPSHOT: u64 = 4 << 20;
const MAX_STATUS: u64 = 64 << 10;
/// Go 零值时间 0001-01-01T00:00:00Z 的 Unix 秒：快照里是它等于没给。
const ZERO_TIME: i64 = -62_135_596_800;

/// 永远放行的网段（Go `fwAlwaysNever`）：本机、私网、链路本地、组播。
const ALWAYS_NEVER: [&str; 11] = [
    "0.0.0.0/8",
    "10.0.0.0/8",
    "127.0.0.0/8",
    "169.254.0.0/16",
    "172.16.0.0/12",
    "192.168.0.0/16",
    "224.0.0.0/4",
    "::1/128",
    "fc00::/7",
    "fe80::/10",
    "ff00::/8",
];

const MSG_TRUNCATED: &str =
    "内核层放行名单已满：认证来源超过上限，本轮内核只标记不丢包（进程内防御不受影响）";
const MSG_WRITE: &str = "内核层规则文件写不了，内核层暂不更新（助手没装或目录不可写）";
const MSG_HELPER: &str = "内核层助手没能应用最新规则（内核里仍是上一份）";
const MSG_SNAPSHOT: &str = "内核层检测快照过期，助手可能没在运行";

/// 内核层是否参与（Go `fwActive`）：打开了 `kernel_fw`，且 L4、L5 至少一级没关。
fn active(cfg: &Config) -> bool {
    cfg.kernel_fw && (cfg.effective(L4) != Mode::Off || cfg.effective(L5) != Mode::Off)
}

/// 合成规则（Go `buildFirewallRules`）。第二个返回值表示认证来源放不下、这一轮退化成只标记不丢。
fn build_rules(
    cfg: &Config,
    served: &[u16],
    good: &[IpAddr],
    entries: &[Entry],
    now: Instant,
) -> (Rules, bool) {
    let mut r = Rules {
        version: VERSION,
        ..Rules::default()
    };
    if !active(cfg) {
        return (r, false);
    }
    r.enabled = true;
    let mut ports: Vec<i64> = served.iter().map(|&p| i64::from(p)).collect();
    ports.sort_unstable();
    ports.truncate(MAX_SERVED_PORTS);
    r.served_ports = ports;
    let l4 = cfg.effective(L4);
    r.scan = Scan {
        enabled: l4 != Mode::Off && !r.served_ports.is_empty(),
        drop: l4 == Mode::Enforce,
        ..Scan::default_params()
    };
    let (never, truncated) = never_block(cfg, good);
    r.never_block = never;
    r.deny = deny(cfg, entries, now);
    if truncated {
        // 被挤掉的认证来源在内核里没有豁免，扫描判定照样会丢它们的新连接；与其赌溢出的恰好不被判，
        // 不如这一轮整层只标记、不丢包。进程内的防御按来源判，没有这个上限。
        r.scan.drop = false;
        r.deny = Vec::new();
    }
    (r, truncated)
}

/// 放行名单（Go `fwNeverBlock`）：固定网段、配置的 `never_block`、基础设施、PROXY 可信前置、认证来源（排序后
/// IPv4 /32、IPv6 /64），逐条掩码去重，至多 [`MAX_NEVER_BLOCK`] 条；认证来源放不下时第二个返回值为真。
fn never_block(cfg: &Config, good: &[IpAddr]) -> (Vec<String>, bool) {
    let mut seen = HashSet::new();
    let mut out = Vec::new();
    let mut add = |n: Net| {
        if seen.contains(&n) {
            return true;
        }
        if out.len() >= MAX_NEVER_BLOCK {
            return false;
        }
        seen.insert(n);
        out.push(n.to_string());
        true
    };
    for n in ALWAYS_NEVER.iter().filter_map(|s| Net::parse(s)) {
        add(n);
    }
    let configured = cfg
        .never_block
        .iter()
        .chain(&cfg.infrastructure)
        .chain(&cfg.proxy_protocol_from);
    for n in configured {
        add(*n);
    }
    let mut srcs: Vec<IpAddr> = good.iter().map(IpAddr::to_canonical).collect();
    srcs.sort_unstable();
    let mut truncated = false;
    for a in srcs {
        let bits = if a.is_ipv4() { 32 } else { 64 };
        if let Some(n) = Net::new(a, bits) {
            truncated |= !add(n);
        }
    }
    (out, truncated)
}

/// 面板规则里要进内核的丢弃前缀（Go `fwDeny`）：只取 L4 / L5、该级 enforce、不带观察标记、没过期的；
/// 超过上限时留到期最晚的（同到期按前缀地址排），输出按前缀字符串再按到期排，保证结果稳定。
fn deny(cfg: &Config, entries: &[Entry], now: Instant) -> Vec<Deny> {
    let mut picked: Vec<&Entry> = entries
        .iter()
        .filter(|e| {
            (e.level == LEVEL_TEMP || e.level == LEVEL_LONG)
                && cfg.effective(usize::from(e.level)) == Mode::Enforce
                && e.reason & REASON_OBSERVE == 0
                && now < e.deadline
        })
        .collect();
    picked.sort_by(|a, b| {
        b.deadline
            .cmp(&a.deadline)
            .then_with(|| a.prefix.addr.cmp(&b.prefix.addr))
    });
    picked.truncate(MAX_DENY);
    let mut out: Vec<Deny> = picked
        .iter()
        .map(|e| Deny {
            prefix: e.prefix.masked().to_string(),
            expires_unix: e.expires_unix,
        })
        .collect();
    out.sort_by(|a, b| {
        a.prefix
            .cmp(&b.prefix)
            .then_with(|| a.expires_unix.cmp(&b.expires_unix))
    });
    out
}

/// 规则的规范写法（seq 置 0），用来判断内容变没变。
fn canonical(r: &Rules) -> Vec<u8> {
    let mut r = r.clone();
    r.seq = 0;
    serde_json::to_vec(&r).unwrap_or_default()
}

/// 读文件，超过上限或读不了返回 None。
fn read_limited(path: &Path, limit: u64) -> Option<Vec<u8>> {
    let f = std::fs::File::open(path).ok()?;
    let mut data = Vec::new();
    f.take(limit + 1).read_to_end(&mut data).ok()?;
    u64::try_from(data.len())
        .is_ok_and(|n| n <= limit)
        .then_some(data)
}

/// 快照里的来源（Go `parseFlaggedAddr`）：IPv4 地址，或 IPv6 /64 的网络地址（可带或不带 `/64`），归一成来源键。
fn parse_flagged_addr(s: &str) -> Option<IpAddr> {
    let s = s.trim();
    let a: IpAddr = s.strip_suffix("/64").unwrap_or(s).parse().ok()?;
    let a = a.to_canonical();
    (!a.is_unspecified() && !a.is_multicast()).then(|| key(a))
}

type NowFn = Box<dyn Fn() -> OffsetDateTime + Send>;

/// 桥接的状态（Go `fwBridge`）。
struct Bridge {
    rules_file: PathBuf,
    status_file: PathBuf,
    scanners_file: PathBuf,
    now: NowFn,
    guard: Arc<Guard>,
    served: Arc<Mutex<Vec<u16>>>,
    seq: u64,
    /// 上次确认过的文件内容（规范写法）。
    last: Option<Vec<u8>>,
    last_write: Option<OffsetDateTime>,
    /// 来源 → 上次看到的标记剩余秒数；变大说明过期后又被重新标记。
    seen: HashMap<IpAddr, i64>,
    last_snap: Option<OffsetDateTime>,
    warned: HashMap<&'static str, &'static str>,
    flagged_total: u64,
}

impl Bridge {
    fn new(dir: &Path, guard: Arc<Guard>, served: Arc<Mutex<Vec<u16>>>, now: NowFn) -> Self {
        let seq = u64::try_from(now().unix_timestamp()).unwrap_or(0);
        Self {
            rules_file: dir.join("rules.json"),
            status_file: dir.join("status.json"),
            scanners_file: dir.join("scanners.json"),
            now,
            guard,
            served,
            seq,
            last: None,
            last_write: None,
            seen: HashMap::new(),
            last_snap: None,
            warned: HashMap::new(),
            flagged_total: 0,
        }
    }

    /// 同一个键下同一条文案只记一次，恢复后（文案为空）清掉；返回是否该写这条日志。
    fn warn_once(&mut self, key: &'static str, msg: &'static str) -> bool {
        if self.warned.get(key).copied().unwrap_or("") == msg {
            return false;
        }
        self.warned.insert(key, msg);
        !msg.is_empty()
    }

    /// 一轮：同步规则；参与时再看助手状态与检测快照。
    fn tick(&mut self) {
        let cfg = self.guard.config();
        self.sync_rules(&cfg);
        if active(&cfg) {
            self.read_status();
            self.read_scanners();
        } else {
            self.seen.clear();
        }
        *crate::lock(&self.guard.fw_state) = self.state(&cfg);
    }

    /// 这一轮的结论（Go `state`）。顺序即严重程度：写不了文件 > 助手应用失败 > 放行名单被截断 > 还没有快照。
    fn state(&self, cfg: &Config) -> &'static str {
        let warned = |k| !self.warned.get(k).copied().unwrap_or("").is_empty();
        if !cfg.kernel_fw {
            "off"
        } else if !active(cfg) {
            "idle"
        } else if warned("write") {
            "no_helper"
        } else if warned("helper") {
            "helper_error"
        } else if warned("neverblock-truncated") {
            "truncated"
        } else if self.last_snap.is_none() || warned("snapshot") {
            "no_snapshot"
        } else {
            "ok"
        }
    }

    /// 合成规则，内容与上次不同才写（Go `syncRules`）。关闭时：从没启用过且文件不存在（或本来就是关的）什么都不做；
    /// 否则把文件改成 enabled=false，让助手拆表。
    fn sync_rules(&mut self, cfg: &Config) {
        let now = (self.now)();
        let good = self.guard.good_sources();
        let served = crate::lock(&self.served).clone();
        let mono = self.guard.now();
        let entries = self.guard.rules.entries(mono);
        let (mut rules, truncated) = build_rules(cfg, &served, &good, &entries, mono);
        if truncated {
            if self.warn_once("neverblock-truncated", MSG_TRUNCATED) {
                tracing::warn!(
                    limit = MAX_NEVER_BLOCK,
                    good = good.len(),
                    "{MSG_TRUNCATED}"
                );
            }
        } else {
            self.warn_once("neverblock-truncated", "");
        }
        let canon = canonical(&rules);
        if self.last.as_deref() == Some(canon.as_slice()) {
            return;
        }
        if !rules.enabled && self.last.is_none() {
            let off = std::fs::read(&self.rules_file).map_or(true, |d| {
                pdnd_fwhelper::parse(&d).is_ok_and(|old| !old.enabled)
            });
            if off {
                self.last = Some(canon);
                return;
            }
        }
        if self.last.is_some()
            && self
                .last_write
                .is_some_and(|w| (now - w).whole_nanoseconds() < MIN_WRITE)
        {
            return;
        }
        self.seq += 1;
        rules.seq = self.seq;
        let Ok(data) = serde_json::to_vec(&rules) else {
            return;
        };
        if let Err(e) = pdnd_fwhelper::write_file_atomic(&self.rules_file, &data, 0o600) {
            if self.warn_once("write", MSG_WRITE) {
                tracing::warn!(path = %self.rules_file.display(), err = %e, "{MSG_WRITE}");
            }
            return;
        }
        self.warn_once("write", "");
        self.last = Some(canon);
        self.last_write = Some(now);
        if rules.enabled {
            tracing::info!(
                seq = rules.seq,
                never_block = rules.never_block.len(),
                deny = rules.deny.len(),
                served_ports = rules.served_ports.len(),
                scan = rules.scan.enabled,
                drop = rules.scan.drop,
                "内核层规则已更新"
            );
        } else {
            tracing::info!(seq = rules.seq, "内核层已关闭，通知助手拆表");
        }
    }

    /// 看助手上一次应用的结果（Go `readStatus`）：失败记一条（同一条只记一次）；助手没跑过不算错。
    fn read_status(&mut self) {
        let Some(data) = read_limited(&self.status_file, MAX_STATUS) else {
            return;
        };
        let Ok(st) = serde_json::from_slice::<Status>(&data) else {
            return;
        };
        if st.ok {
            self.warn_once("helper", "");
        } else if self.warn_once("helper", MSG_HELPER) {
            tracing::warn!(
                seq = st.seq,
                applied = st.applied,
                source = %st.source,
                err = %st.error,
                "{MSG_HELPER}"
            );
        }
    }

    /// 读检测快照（Go `readScanners`），新出现的被标记来源各发一条 syn_scan 信号。快照没更新（at 相同）不重复处理；
    /// at 太旧说明助手没在工作，记一条提示。
    fn read_scanners(&mut self) {
        let Some(data) = read_limited(&self.scanners_file, MAX_SNAPSHOT) else {
            return;
        };
        let Ok(snap) = serde_json::from_slice::<Snapshot>(&data) else {
            return;
        };
        if snap.at.unix_timestamp() == ZERO_TIME && snap.at.nanosecond() == 0 {
            return;
        }
        let age = ((self.now)() - snap.at).whole_nanoseconds();
        if !(-FUTURE..=STALE).contains(&age) {
            if self.warn_once("snapshot", MSG_SNAPSHOT) {
                tracing::warn!(at = %snap.at, "{MSG_SNAPSHOT}");
            }
            return;
        }
        self.warn_once("snapshot", "");
        if self.last_snap == Some(snap.at) {
            return;
        }
        self.last_snap = Some(snap.at);
        let mut next = HashMap::new();
        let mut fresh = 0u64;
        for f in snap.flagged.iter().take(MAX_FLAGGED) {
            let Some(a) = parse_flagged_addr(&f.addr) else {
                continue;
            };
            next.insert(a, f.expires_sec);
            if self.seen.get(&a).is_some_and(|&prev| f.expires_sec <= prev) {
                continue;
            }
            fresh += 1;
            self.guard
                .signal(SocketAddr::new(a, 0), false, Scenario::SynScan, "");
        }
        self.seen = next;
        if fresh > 0 {
            self.flagged_total += fresh;
            self.guard
                .counters
                .fw_scan_flags
                .store(self.flagged_total, std::sync::atomic::Ordering::Relaxed);
            tracing::info!(
                fresh,
                flagged = self.seen.len(),
                total = self.flagged_total,
                "内核层标记了端口扫描来源"
            );
        }
    }
}

impl crate::NativeKernel {
    /// 起内核层防火墙桥接（同 Go `RunKernelFirewall`）：每 5 秒同步一次 `dir` 下的规则文件与检测快照。
    /// 配置里没打开 `kernel_fw` 时每轮只是读一次配置。返回的任务随调用方丢弃。
    #[must_use]
    pub fn run_kernel_firewall(&self, dir: &Path) -> tokio::task::JoinHandle<()> {
        let mut b = Bridge::new(
            dir,
            self.errs.guard().clone(),
            self.served.clone(),
            Box::new(OffsetDateTime::now_utc),
        );
        self.rt.spawn(async move {
            let mut t = tokio::time::interval(TICK);
            t.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
            loop {
                t.tick().await;
                // 读写的都是小文件，但仍是阻塞 IO，放到阻塞线程池里做
                match tokio::task::spawn_blocking(move || {
                    b.tick();
                    b
                })
                .await
                {
                    Ok(back) => b = back,
                    Err(_) => return,
                }
            }
        })
    }

    /// 重算本机在服务的 TCP 端口（Go `ServedTCPPorts`，去重升序），入站装上或删掉后调。
    pub(crate) fn refresh_served(&self) {
        let mut v: Vec<u16> = self
            .inbounds
            .values()
            .filter(|i| i.l4.contains("tcp"))
            .map(|i| i.port)
            .collect();
        v.sort_unstable();
        v.dedup();
        *crate::lock(&self.served) = v;
    }
}

#[cfg(test)]
#[path = "fw_tests.rs"]
mod tests;
