//! 心跳的主机指标（与 Go 版 `pdnd/panel/heartbeat_metrics.go`、`status.go` 同口径）：
//! CPU 万分比、内存（Total − Available）、根分区磁盘（Blocks − Bavail）、负载 ×100、
//! 网卡累计收发（不含 lo）、TCP 连接（sockstat 的 TCP + TCP6 inuse）、开机秒数。
//! 有数据源读不到（非 Linux、被裁的容器）时对应字段为零、partial 为真；读不到照报，不整组丢。
//!
//! 与 Go 版的一处不同：CPU 不在每次采样时睡 100ms 求差，而是与上一次采样（上一拍心跳）求差，
//! 只有第一次没有上一拍时短暂取两次样。peer_loss（按网段的重传增量）还没做，不带这一项。

use std::time::Duration;

use crate::nodev1::HostMetrics;

/// 主机指标采样器：记着上一次的 CPU 计数，换算成两拍之间的占用。
#[derive(Default)]
pub struct HostSampler {
    last_cpu: Option<(u64, u64)>,
}

#[derive(Default, Debug, PartialEq)]
struct Counters {
    load: [f64; 3],
    uptime_sec: f64,
    rx: u64,
    tx: u64,
    tcp_conns: u64,
    missing: bool,
}

impl HostSampler {
    /// 采一次。第一次调用会睡约 100ms 取 CPU 基线（只此一次）。
    pub fn sample(&mut self) -> HostMetrics {
        let cpu = || read("/proc/stat").as_deref().and_then(parse_cpu_times);
        let mut now = cpu();
        if self.last_cpu.is_none() && now.is_some() {
            self.last_cpu = now;
            std::thread::sleep(Duration::from_millis(100));
            now = cpu();
        }
        let prev = std::mem::replace(&mut self.last_cpu, now);
        let cpu_pct = match (prev, now) {
            (Some(a), Some(b)) => cpu_percent(a, b),
            _ => 0.0,
        };

        let (mem_total, mem_used) = read("/proc/meminfo")
            .as_deref()
            .map_or((0, 0), parse_meminfo);
        let (disk_total, disk_used) = disk_bytes("/");
        let h = read_counters();
        HostMetrics {
            cpu_bp: clamp_round(cpu_pct * 100.0, 0.0, 10000.0) as u32,
            mem_used_bytes: mem_used,
            mem_total_bytes: mem_total,
            disk_used_bytes: disk_used,
            disk_total_bytes: disk_total,
            load1_cp: clamp_round(h.load[0] * 100.0, 0.0, f64::from(u32::MAX)) as u32,
            load5_cp: clamp_round(h.load[1] * 100.0, 0.0, f64::from(u32::MAX)) as u32,
            load15_cp: clamp_round(h.load[2] * 100.0, 0.0, f64::from(u32::MAX)) as u32,
            net_rx_bytes: h.rx,
            net_tx_bytes: h.tx,
            tcp_conns: h.tcp_conns.min(u64::from(u32::MAX)) as u32,
            uptime_sec: clamp_round(h.uptime_sec, 0.0, (1u64 << 53) as f64) as u64,
            partial: h.missing || mem_total == 0 || now.is_none(),
            peer_loss: Vec::new(),
        }
    }
}

fn read(path: &str) -> Option<String> {
    std::fs::read_to_string(path).ok()
}

fn read_counters() -> Counters {
    let mut h = Counters::default();
    match read("/proc/loadavg").as_deref().and_then(parse_loadavg) {
        Some(l) => h.load = l,
        None => h.missing = true,
    }
    match read("/proc/uptime").as_deref().and_then(parse_uptime) {
        Some(u) => h.uptime_sec = u,
        None => h.missing = true,
    }
    match read("/proc/net/dev").as_deref().and_then(parse_net_dev) {
        Some((rx, tx)) => (h.rx, h.tx) = (rx, tx),
        None => h.missing = true,
    }
    let v4 = read("/proc/net/sockstat")
        .as_deref()
        .and_then(|s| parse_sockstat_inuse(s, "TCP:"));
    if v4.is_none() {
        h.missing = true;
    }
    // 没开 IPv6 的机器上 sockstat6 不存在，不算缺数据源。
    let v6 = read("/proc/net/sockstat6")
        .as_deref()
        .and_then(|s| parse_sockstat_inuse(s, "TCP6:"))
        .unwrap_or(0);
    h.tcp_conns = v4.unwrap_or(0) + v6;
    h
}

fn clamp_round(v: f64, lo: f64, hi: f64) -> f64 {
    if v.is_nan() || v < lo {
        return lo;
    }
    v.round().min(hi)
}

/// /proc/stat 第一行：返回 (idle+iowait, 总和)。等 IO 的时间不算忙。
fn parse_cpu_times(s: &str) -> Option<(u64, u64)> {
    let line = s.lines().next()?;
    let mut f = line.split_whitespace();
    if f.next()? != "cpu" {
        return None;
    }
    let (mut idle, mut total, mut n) = (0u64, 0u64, 0);
    for (i, v) in f.enumerate() {
        n += 1;
        let Ok(v) = v.parse::<u64>() else { continue };
        total += v;
        if i == 3 || i == 4 {
            idle += v;
        }
    }
    (n >= 4 && total > 0).then_some((idle, total))
}

fn cpu_percent((idle1, total1): (u64, u64), (idle2, total2): (u64, u64)) -> f64 {
    if total2 <= total1 {
        return 0.0;
    }
    let dt = (total2 - total1) as f64;
    let busy = dt - idle2.saturating_sub(idle1) as f64;
    (busy * 100.0 / dt).clamp(0.0, 100.0)
}

/// 返回 (MemTotal, MemTotal − MemAvailable)，字节。
fn parse_meminfo(s: &str) -> (u64, u64) {
    let get = |key: &str| {
        s.lines()
            .find_map(|l| l.strip_prefix(key)?.strip_prefix(':'))
            .and_then(|v| v.split_whitespace().next()?.parse::<u64>().ok())
            .map(|kb| kb * 1024)
    };
    let total = get("MemTotal").unwrap_or(0);
    let used = get("MemAvailable")
        .filter(|a| *a <= total)
        .map_or(0, |a| total - a);
    (total, used)
}

fn parse_loadavg(s: &str) -> Option<[f64; 3]> {
    let f: Vec<f64> = s
        .split_whitespace()
        .take(3)
        .map(str::parse)
        .collect::<Result<_, _>>()
        .ok()?;
    (f.len() == 3).then(|| [f[0], f[1], f[2]])
}

fn parse_uptime(s: &str) -> Option<f64> {
    s.split_whitespace().next()?.parse().ok()
}

/// 汇总除 lo 外各网卡的收发字节；本机进程之间的流量会在 lo 上各记一遍，算进去会虚高。
fn parse_net_dev(s: &str) -> Option<(u64, u64)> {
    let (mut rx, mut tx, mut ok) = (0u64, 0u64, false);
    for line in s.lines() {
        let Some((name, rest)) = line.split_once(':') else {
            continue;
        };
        let f: Vec<&str> = rest.split_whitespace().collect();
        if f.len() < 16 {
            continue;
        }
        let (Ok(r), Ok(t)) = (f[0].parse::<u64>(), f[8].parse::<u64>()) else {
            continue;
        };
        ok = true;
        if name.trim() == "lo" {
            continue;
        }
        rx += r;
        tx += t;
    }
    ok.then_some((rx, tx))
}

fn parse_sockstat_inuse(s: &str, prefix: &str) -> Option<u64> {
    let line = s.lines().find_map(|l| l.strip_prefix(prefix))?;
    let f: Vec<&str> = line.split_whitespace().collect();
    f.chunks(2)
        .find(|c| c.len() == 2 && c[0] == "inuse")
        .and_then(|c| c[1].parse().ok())
}

/// 根分区 (总字节, 已用字节)；已用 = 总 − 非 root 可用，与 df 一致。读不到为 (0, 0)。
#[cfg(unix)]
pub(crate) fn disk_bytes(path: &str) -> (u64, u64) {
    let Ok(c) = std::ffi::CString::new(path) else {
        return (0, 0);
    };
    // SAFETY: statvfs 只写入我们给的结构体；c 是以 NUL 结尾的合法路径。
    let st = unsafe {
        let mut st: libc::statvfs = std::mem::zeroed();
        if libc::statvfs(c.as_ptr(), &mut st) != 0 {
            return (0, 0);
        }
        st
    };
    let bs = st.f_frsize as u64;
    let total = st.f_blocks as u64 * bs;
    let avail = st.f_bavail as u64 * bs;
    (total, total.saturating_sub(avail))
}

#[cfg(not(unix))]
pub(crate) fn disk_bytes(_path: &str) -> (u64, u64) {
    (0, 0)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_proc_fixtures() {
        assert_eq!(
            parse_cpu_times("cpu  100 0 50 800 50 0 0 0 0 0\ncpu0 1 2 3 4\n"),
            Some((850, 1000))
        );
        assert!((cpu_percent((850, 1000), (1300, 1500)) - 10.0).abs() < 1e-9);
        assert_eq!(cpu_percent((0, 10), (0, 10)), 0.0);
        assert_eq!(
            parse_meminfo("MemTotal:       2000 kB\nMemFree: 1 kB\nMemAvailable:   500 kB\n"),
            (2000 * 1024, 1500 * 1024)
        );
        assert_eq!(
            parse_loadavg("0.50 1.25 2.00 1/100 42"),
            Some([0.5, 1.25, 2.0])
        );
        assert_eq!(parse_uptime("123.45 678.9"), Some(123.45));
        let dev = "Inter-|   Receive |  Transmit\n face |bytes packets\n    lo: 999 1 0 0 0 0 0 0 999 1 0 0 0 0 0 0\n  eth0: 100 1 0 0 0 0 0 0 200 1 0 0 0 0 0 0\n  eth1: 10 1 0 0 0 0 0 0 20 1 0 0 0 0 0 0\n";
        assert_eq!(parse_net_dev(dev), Some((110, 220)));
        let ss = "sockets: used 10\nTCP: inuse 7 orphan 0 tw 3 alloc 9 mem 1\nUDP: inuse 2\n";
        assert_eq!(parse_sockstat_inuse(ss, "TCP:"), Some(7));
        assert_eq!(parse_sockstat_inuse("TCP6: inuse 3\n", "TCP6:"), Some(3));
        assert_eq!(clamp_round(f64::NAN, 0.0, 1.0), 0.0);
        assert_eq!(clamp_round(1e12, 0.0, 10000.0), 10000.0);
    }
}
