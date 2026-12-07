//! `net-tune` / `net-restore` 子命令（Go 版 `net_tune_cmd.go`）。

use std::io::{self, Write};
use std::path::Path;

use anyhow::{Result, bail};

use crate::nettune::{self, Runner};

/// `pandora-native net-tune`：检测本机网络参数，没开 BBR 才调（已开则不动），不重启。
///
/// `check` 只检测、打印方案，不改任何东西（不需要 root）；`force` 已开 BBR 也按方案重写。
/// root 是文件系统前缀，生产为 "/"；run 用来 modprobe，测试可替换。
pub fn net_tune(
    check: bool,
    force: bool,
    is_root: bool,
    out: &mut dyn Write,
    root: &Path,
    run: Option<Runner<'_>>,
) -> Result<()> {
    if !check {
        if !is_root {
            bail!("net-tune 应用参数需要 root（只看现状用 --check）");
        }
        nettune::load_bbr(run);
    }
    let snap = nettune::read(root);
    writeln!(
        out,
        "net: cc={} qdisc={} rmem_max={} mem={}MB iface={} mtu={} mtu_probing={} partial={}",
        snap.cc,
        snap.qdisc,
        snap.rmem_max,
        snap.mem_mb,
        snap.default_iface,
        snap.default_iface_mtu,
        snap.mtu_probing,
        snap.partial
    )?;
    let plan = nettune::build_plan(&snap, force);
    if plan.skip {
        writeln!(out, "net-tune: 跳过：{}", plan.reason)?;
        return Ok(());
    }
    if check {
        writeln!(
            out,
            "net-tune: 将调整 {} 项（--check 未改动）",
            plan.settings.len()
        )?;
        for st in &plan.settings {
            writeln!(out, "  {} = {}", st.key, st.value)?;
        }
        return Ok(());
    }
    let res = nettune::apply(root, &plan)?;
    let after = nettune::read(root);
    writeln!(
        out,
        "net-tune: 已调整 {} 项，跳过 {} 项；现在 cc={} qdisc={} rmem_max={}（还原：pandora-native net-restore）",
        res.applied.len(),
        res.skipped.len(),
        after.cc,
        after.qdisc,
        after.rmem_max
    )?;
    Ok(())
}

/// `pandora-native net-restore`：把 net-tune 之前的旧参数写回并删掉持久化配置。
pub fn net_restore(is_root: bool, out: &mut dyn Write, root: &Path) -> Result<()> {
    if !is_root {
        bail!("net-restore 需要 root");
    }
    let n = nettune::restore(root)?;
    writeln!(out, "net-restore: 已还原 {n} 项")?;
    Ok(())
}

/// 用真实命令执行 modprobe（结果只看退出码，输出丢弃）。
pub fn exec_runner(name: &str, args: &[&str]) -> io::Result<()> {
    let st = std::process::Command::new(name)
        .args(args)
        .stdin(std::process::Stdio::null())
        .stdout(std::process::Stdio::null())
        .stderr(std::process::Stdio::null())
        .status()?;
    if st.success() {
        Ok(())
    } else {
        Err(io::Error::other(format!("{name} 退出 {st}")))
    }
}
