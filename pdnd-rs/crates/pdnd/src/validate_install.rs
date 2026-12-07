//! `validate-install`（Go 版 `validateInstallCommand`）：安装后自检配置、身份与 systemd 单元。

use std::collections::BTreeMap;
use std::io::Write;
use std::path::{Path, PathBuf};

use anyhow::{Result, anyhow, bail};

use crate::config::load_config;

pub fn run(config: &Path, identity_dir: &str, unit: &str, out: &mut dyn Write) -> Result<()> {
    if unit.is_empty() {
        bail!("unit is required");
    }
    let cfg = load_config(config).map_err(|e| anyhow!("config validation failed: {e:#}"))?;
    let dir = if identity_dir.is_empty() {
        cfg.identity_dir()
    } else {
        PathBuf::from(identity_dir)
    };
    pdnd_panel::load_identity(&dir).map_err(|e| anyhow!("identity validation failed: {e:#}"))?;
    let text = std::fs::read_to_string(unit).map_err(|e| anyhow!("unit validation failed: {e}"))?;
    check_unit(&text)?;
    writeln!(out, "install validation passed: config identity unit")?;
    Ok(())
}

/// 单元文件的几条硬要求（同 Go）：User/Group=pandora、NoNewPrivileges 为真、有 ExecStart、不含 --token。
pub fn check_unit(text: &str) -> Result<()> {
    let mut d: BTreeMap<&str, &str> = BTreeMap::new();
    for line in text.lines() {
        let line = line.trim();
        if line.is_empty() || line.starts_with('#') || line.starts_with(';') {
            continue;
        }
        if let Some((k, v)) = line.split_once('=') {
            // systemd 的后出现者胜
            d.insert(k.trim(), v.trim());
        }
    }
    for key in ["User", "Group"] {
        if d.get(key).copied() != Some("pandora") {
            bail!("unit validation failed: missing {key}=pandora");
        }
    }
    let nnp = d
        .get("NoNewPrivileges")
        .map(|v| v.to_ascii_lowercase())
        .unwrap_or_default();
    if !matches!(nnp.as_str(), "1" | "yes" | "true" | "on") {
        bail!("unit validation failed: missing NoNewPrivileges=true");
    }
    if d.get("ExecStart").is_none_or(|v| v.is_empty()) {
        bail!("unit validation failed: missing ExecStart=");
    }
    if text.contains("--token") {
        bail!("unit validation failed: token in ExecStart");
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    const GOOD: &str = "[Service]\nUser=pandora\nGroup=pandora\nNoNewPrivileges=yes\nExecStart=/usr/local/bin/pandora-native -c /etc/pandora-native/config.json\n";

    #[test]
    fn unit_checks() {
        check_unit(GOOD).unwrap();
        assert!(check_unit(&GOOD.replace("User=pandora", "User=root")).is_err());
        assert!(check_unit(&format!("{GOOD}NoNewPrivileges=false\n")).is_err());
        assert!(check_unit(&format!("{GOOD}ExecStart=\n")).is_err());
        assert!(
            check_unit(&GOOD.replace("config.json", "config.json --token x"))
                .unwrap_err()
                .to_string()
                .contains("token")
        );
        // 注释里的不算
        assert!(check_unit(&format!("{GOOD}# User=root\n")).is_ok());
    }

    #[test]
    fn packaged_unit_passes() {
        let unit = include_str!("../../../../pdnd/release/pandora-native.service");
        check_unit(unit).unwrap();
    }
}
