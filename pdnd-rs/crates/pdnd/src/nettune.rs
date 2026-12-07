//! 本机网络内核参数检测与调优（Go 版 `pdnd/nettune`）。
//!
//! 规则：拥塞控制还是发行版缺省的 cubic / reno（也就是还没有 bbr）才调；已经是 bbr（含别人配好的）、bbr2、hybla 等
//! 别的一律不动（force 除外）。数值类参数只调大不调小；只写网络类键，不碰 vm.*、透明大页、句柄上限；
//! 应用前保存旧值，可原样还原。所有读写都以 root 目录为前缀，生产传空即 "/"，测试传临时目录。

use std::collections::BTreeMap;
use std::fs;
use std::io;
use std::path::{Path, PathBuf};

use anyhow::{Context, Result, bail};

/// 方案会读到的键（`Snapshot::cur` 里有它们的当前值，读不到的不在表里）。
const PLAN_KEYS: &[&str] = &[
    "net.core.default_qdisc",
    "net.ipv4.tcp_congestion_control",
    "net.core.rmem_max",
    "net.core.wmem_max",
    "net.ipv4.tcp_rmem",
    "net.ipv4.tcp_wmem",
    "net.core.somaxconn",
    "net.core.netdev_max_backlog",
    "net.ipv4.tcp_max_syn_backlog",
    "net.ipv4.tcp_fastopen",
    "net.ipv4.tcp_fin_timeout",
    "net.ipv4.tcp_keepalive_time",
    "net.ipv4.tcp_keepalive_intvl",
    "net.ipv4.tcp_keepalive_probes",
    "net.ipv4.tcp_mtu_probing",
    "net.ipv4.tcp_slow_start_after_idle",
];

pub(crate) const CONF_FILE: &str = "etc/sysctl.d/99-pandora-net.conf";
pub(crate) const MODULES_FILE: &str = "etc/modules-load.d/pandora-bbr.conf";
pub(crate) const BACKUP_FILE: &str = "var/lib/pandora-native/net-backup.json";

/// 一次检测的结果。读不到的项为零值，`partial` 为真（非 Linux 或被裁掉 /proc 的容器）。
#[derive(Debug, Default, Clone)]
pub struct Snapshot {
    pub cc: String,
    pub qdisc: String,
    pub available_cc: String,
    pub rmem_max: i64,
    pub mtu_probing: i64,
    pub mem_mb: i64,
    pub default_iface: String,
    pub default_iface_mtu: i64,
    pub cur: BTreeMap<String, String>,
    pub partial: bool,
}

fn under(root: &Path, rel: &str) -> PathBuf {
    root.join(rel)
}

pub(crate) fn sysctl_path(root: &Path, key: &str) -> PathBuf {
    let mut p = root.join("proc/sys");
    for part in key.split('.') {
        p.push(part);
    }
    p
}

fn read_trim(path: &Path) -> Option<String> {
    fs::read_to_string(path).ok().map(|s| s.trim().to_owned())
}

fn atoi(s: &str) -> i64 {
    s.parse().unwrap_or(0)
}

/// 读本机当前的网络参数。
pub fn read(root: &Path) -> Snapshot {
    let mut s = Snapshot::default();
    for k in PLAN_KEYS {
        match read_trim(&sysctl_path(root, k)) {
            Some(v) => {
                s.cur.insert(
                    (*k).to_owned(),
                    v.split_whitespace().collect::<Vec<_>>().join(" "),
                );
            }
            None => s.partial = true,
        }
    }
    let get = |k: &str| s.cur.get(k).cloned().unwrap_or_default();
    s.cc = get("net.ipv4.tcp_congestion_control");
    s.qdisc = get("net.core.default_qdisc");
    s.rmem_max = atoi(&get("net.core.rmem_max"));
    s.mtu_probing = atoi(&get("net.ipv4.tcp_mtu_probing"));
    match read_trim(&sysctl_path(
        root,
        "net.ipv4.tcp_available_congestion_control",
    )) {
        Some(v) => s.available_cc = v,
        None => s.partial = true,
    }
    s.mem_mb = mem_total_mb(root, &mut s.partial);
    let (iface, mtu) = default_iface(root, &mut s.partial);
    s.default_iface = iface;
    s.default_iface_mtu = mtu;
    s
}

fn mem_total_mb(root: &Path, partial: &mut bool) -> i64 {
    let Ok(text) = fs::read_to_string(under(root, "proc/meminfo")) else {
        *partial = true;
        return 0;
    };
    for line in text.lines() {
        if let Some(rest) = line.strip_prefix("MemTotal:")
            && let Some(Ok(kb)) = rest.split_whitespace().next().map(str::parse::<i64>)
        {
            return kb / 1024;
        }
    }
    *partial = true;
    0
}

/// 从 /proc/net/route 找默认路由的网卡及其 MTU。
fn default_iface(root: &Path, partial: &mut bool) -> (String, i64) {
    let Ok(text) = fs::read_to_string(under(root, "proc/net/route")) else {
        *partial = true;
        return (String::new(), 0);
    };
    for line in text.lines().skip(1) {
        let f: Vec<&str> = line.split_whitespace().collect();
        if f.len() > 1 && f[1] == "00000000" {
            let mtu = read_trim(&root.join("sys/class/net").join(f[0]).join("mtu"));
            if mtu.is_none() {
                *partial = true;
            }
            return (f[0].to_owned(), mtu.as_deref().map_or(0, atoi));
        }
    }
    (String::new(), 0)
}

/// 一条要写的内核参数。
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Setting {
    pub key: String,
    pub value: String,
}

/// 调优方案。`skip` 为真时 `settings` 为空，`reason` 写明原因。
#[derive(Debug, Default, Clone)]
pub struct Plan {
    pub skip: bool,
    pub reason: String,
    pub settings: Vec<Setting>,
}

fn skip(reason: impl Into<String>) -> Plan {
    Plan {
        skip: true,
        reason: reason.into(),
        settings: Vec::new(),
    }
}

/// 按本机现状出方案。只有拥塞控制是 cubic / reno 才调（force 除外）；内核没有 BBR 也不动。
pub fn build_plan(s: &Snapshot, force: bool) -> Plan {
    if s.cc.is_empty() {
        return skip("读不到拥塞控制设置（非 Linux、容器或只读 /proc/sys）");
    }
    if !force && s.cc != "cubic" && s.cc != "reno" {
        return skip(format!("拥塞控制已是 {}，不去动", s.cc));
    }
    if !s.available_cc.split_whitespace().any(|w| w == "bbr") {
        return skip("内核没有 BBR 可用，未改动");
    }
    Plan {
        settings: build(s),
        ..Plan::default()
    }
}

/// TCP 缓冲上限（字节），按内存分档：小内存机器不放大。
fn buf_max(mem_mb: i64) -> i64 {
    match mem_mb {
        4096.. => 64 << 20,
        1024.. => 16 << 20,
        _ => 4 << 20,
    }
}

/// 数值只调大：当前值更大就用当前值。
fn raise_int(cur: &str, want: i64) -> String {
    match cur.parse::<i64>() {
        Ok(n) if n > want => cur.to_owned(),
        _ => want.to_string(),
    }
}

/// 三段式「最小 缺省 最大」只把最大值放大到 want；读不到或格式不对返回空串（不写）。
fn raise_triple(cur: &str, want: i64) -> String {
    let f: Vec<&str> = cur.split_whitespace().collect();
    if f.len() != 3 {
        return String::new();
    }
    match f[2].parse::<i64>() {
        Ok(n) if n < want => format!("{} {} {want}", f[0], f[1]),
        _ => cur.to_owned(),
    }
}

/// 按现状生成各键的目标值：数值只调大不调小，队列只替换老式 FIFO / fq_codel，三段式只放大最大值。
fn build(s: &Snapshot) -> Vec<Setting> {
    let buf = buf_max(s.mem_mb);
    let (somax, backlog, syn) = if s.mem_mb < 1024 {
        (1024, 1000, 1024)
    } else {
        (8192, 250_000, 8192)
    };
    let cur = |k: &str| s.cur.get(k).map_or("", String::as_str);
    let has = |k: &str| s.cur.contains_key(k);
    let mut out = Vec::new();
    let mut add = |k: &str, v: String| {
        if !v.is_empty() {
            out.push(Setting {
                key: k.to_owned(),
                value: v,
            });
        }
    };
    add("net.ipv4.tcp_congestion_control", "bbr".into());
    if matches!(
        s.qdisc.as_str(),
        "pfifo_fast" | "pfifo" | "bfifo" | "fq_codel"
    ) {
        add("net.core.default_qdisc", "fq".into());
    }
    add(
        "net.core.rmem_max",
        raise_int(cur("net.core.rmem_max"), buf),
    );
    add(
        "net.core.wmem_max",
        raise_int(cur("net.core.wmem_max"), buf),
    );
    add(
        "net.ipv4.tcp_rmem",
        raise_triple(cur("net.ipv4.tcp_rmem"), buf),
    );
    add(
        "net.ipv4.tcp_wmem",
        raise_triple(cur("net.ipv4.tcp_wmem"), buf),
    );
    add(
        "net.core.somaxconn",
        raise_int(cur("net.core.somaxconn"), somax),
    );
    add(
        "net.core.netdev_max_backlog",
        raise_int(cur("net.core.netdev_max_backlog"), backlog),
    );
    add(
        "net.ipv4.tcp_max_syn_backlog",
        raise_int(cur("net.ipv4.tcp_max_syn_backlog"), syn),
    );
    if has("net.ipv4.tcp_slow_start_after_idle") {
        add("net.ipv4.tcp_slow_start_after_idle", "0".into());
    }
    if s.mtu_probing == 0 {
        add("net.ipv4.tcp_mtu_probing", "1".into());
    }
    if let Ok(fo) = cur("net.ipv4.tcp_fastopen").parse::<i64>()
        && fo < 3
    {
        add("net.ipv4.tcp_fastopen", "3".into());
    }
    for (k, v) in [
        ("net.ipv4.tcp_fin_timeout", "10"),
        ("net.ipv4.tcp_keepalive_time", "300"),
        ("net.ipv4.tcp_keepalive_intvl", "30"),
        ("net.ipv4.tcp_keepalive_probes", "5"),
    ] {
        if has(k) {
            add(k, v.into());
        }
    }
    out
}

/// 执行外部命令（只用来 modprobe）；生产用真命令，测试传假的。
pub type Runner<'a> = &'a dyn Fn(&str, &[&str]) -> io::Result<()>;

/// 应用结果。
#[derive(Debug, Default)]
pub struct ApplyResult {
    pub applied: Vec<Setting>,
    /// 本机内核不支持而没写的键
    pub skipped: Vec<String>,
}

fn write_atomic(path: &Path, data: &[u8], mode: u32) -> io::Result<()> {
    if let Some(dir) = path.parent() {
        fs::create_dir_all(dir)?;
    }
    let mut tmp = path.as_os_str().to_owned();
    tmp.push(".new");
    let tmp = PathBuf::from(tmp);
    fs::write(&tmp, data)?;
    set_mode(&tmp, mode)?;
    fs::rename(&tmp, path)
}

#[cfg(unix)]
fn set_mode(p: &Path, mode: u32) -> io::Result<()> {
    use std::os::unix::fs::PermissionsExt;
    fs::set_permissions(p, fs::Permissions::from_mode(mode))
}

#[cfg(not(unix))]
fn set_mode(_: &Path, _: u32) -> io::Result<()> {
    Ok(())
}

/// 写一个已存在的内核参数文件（不新建：键在本机内核里不存在就失败，同 Go 的 os.WriteFile 写 /proc/sys）。
fn write_sysctl(root: &Path, key: &str, value: &str) -> io::Result<()> {
    let p = sysctl_path(root, key);
    if !p.parent().is_some_and(Path::is_dir) {
        return Err(io::Error::new(io::ErrorKind::NotFound, "no such key"));
    }
    fs::write(p, value)
}

/// 尽力加载 tcp_bbr 模块（已内建或已加载时无副作用），失败不报错：之后 `read` 看可用列表即可。
pub fn load_bbr(run: Option<Runner<'_>>) {
    if let Some(run) = run {
        let _ = run("modprobe", &["tcp_bbr"]);
    }
}

/// 把方案写进内核并持久化：先存旧值（已有备份不覆盖，保证还原回到最初状态），再逐键写 /proc/sys，
/// 最后写 sysctl.d 配置，只含真正写成功的键。不重启、不动网卡。
pub fn apply(root: &Path, plan: &Plan) -> Result<ApplyResult> {
    let mut res = ApplyResult::default();
    if plan.skip || plan.settings.is_empty() {
        bail!("方案为空，没有可应用的参数");
    }
    let bak = under(root, BACKUP_FILE);
    if !bak.exists() {
        let old: BTreeMap<&str, String> = plan
            .settings
            .iter()
            .filter_map(|st| read_trim(&sysctl_path(root, &st.key)).map(|v| (st.key.as_str(), v)))
            .collect();
        write_atomic(&bak, serde_json::to_string_pretty(&old)?.as_bytes(), 0o600)
            .context("保存旧参数失败")?;
    }
    for st in &plan.settings {
        if write_sysctl(root, &st.key, &st.value).is_ok() {
            res.applied.push(st.clone());
        } else {
            res.skipped.push(st.key.clone());
        }
    }
    let mut conf =
        String::from("# 由 pandora-native net-tune 生成；还原用 pandora-native net-restore\n");
    for st in &res.applied {
        conf.push_str(&format!("{} = {}\n", st.key, st.value));
    }
    write_atomic(&under(root, CONF_FILE), conf.as_bytes(), 0o644).context("写 sysctl 配置失败")?;
    if res
        .applied
        .iter()
        .any(|st| st.key == "net.ipv4.tcp_congestion_control")
    {
        write_atomic(&under(root, MODULES_FILE), b"tcp_bbr\n", 0o644)
            .context("写模块自启配置失败")?;
    }
    Ok(res)
}

/// 把 `apply` 前的旧值写回，并删除配置与模块自启文件、备份。没有备份时返回错误（说明没调过）。
pub fn restore(root: &Path) -> Result<usize> {
    let raw = fs::read(under(root, BACKUP_FILE))
        .with_context(|| format!("没有可还原的备份（/{BACKUP_FILE}）"))?;
    let old: BTreeMap<String, String> = serde_json::from_slice(&raw).context("备份文件损坏")?;
    let n = old
        .iter()
        .filter(|(k, v)| write_sysctl(root, k, v).is_ok())
        .count();
    for p in [CONF_FILE, MODULES_FILE, BACKUP_FILE] {
        match fs::remove_file(under(root, p)) {
            Ok(()) => {}
            Err(e) if e.kind() == io::ErrorKind::NotFound => {}
            Err(e) => return Err(e.into()),
        }
    }
    Ok(n)
}
