//! `config.json` 与多面板（Go 版 `main.go` 的 config、`panels.go`、`acme_config.go`、`runtime_tuning.go` 的校验部分）。
//!
//! 主面板是 `panel` 段（名字固定 `main`）；其余面板写在 `panels` 数组，或一个面板一个文件放配置文件同目录的
//! `panels.d/<名字>.json`。接入顺序：主面板、数组、抽屉文件（按文件名排序）。未知字段一律报错（同 Go `DisallowUnknownFields`）。

use std::collections::BTreeMap;
use std::path::{Component, Path, PathBuf};

use anyhow::{Context, Result, anyhow, bail};
use serde::Deserialize;

use crate::runtime_tuning::RuntimeTuning;

/// 缺省配置文件（与发布包 `pandora-native.service` 的 ExecStart 一致）。
pub const DEFAULT_CONFIG_PATH: &str = "/etc/pandora-native/config.json";
/// 主面板在日志与诊断里的名字，不许用作额外面板的名字。
pub const PRIMARY_PANEL_NAME: &str = "main";
/// 额外面板的抽屉目录名，位于配置文件所在目录。
pub const PANEL_DROPIN_DIR: &str = "panels.d";
/// 备用通道缺省端口（Go `channelHost`）。
const DEFAULT_CHANNEL_PORT: &str = "9444";

#[derive(Debug, Default, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Config {
    /// debug / info / warn / error
    #[serde(default)]
    pub log_level: String,
    /// 状态目录：落盘缓存、身份（缺省）、各面板子目录。
    #[serde(default)]
    pub cache_dir: String,
    #[serde(default)]
    pub panel: PanelSection,
    #[serde(default)]
    pub runtime: RuntimeTuning,
    #[serde(default)]
    pub upgrade: UpgradeConfig,
    #[serde(default)]
    pub acme: AcmeConfig,
    #[serde(default)]
    pub panels: Vec<PanelEntry>,
    /// 本机关闭的协议（Rust 版独有，Go 没有这项）：目前只认 `fraw`。关掉的协议 Hello 不报能力名，
    /// 面板仍下发的这类节点跳过不装（回执 `protocol_disabled:<协议>`），其余节点照常。缺省不关。
    #[serde(default)]
    pub disabled_protocols: Vec<String>,
}

/// 能在本机关闭的协议：只放不成熟、关掉也不影响其他协议的。
pub const DISABLEABLE_PROTOCOLS: &[&str] = &["fraw"];

/// `disabled_protocols` 只许列 [`DISABLEABLE_PROTOCOLS`] 里的名字（写错就启动失败，免得以为关了其实没关）。
pub(crate) fn validate_disabled_protocols(list: &[String]) -> Result<()> {
    for p in list {
        if !DISABLEABLE_PROTOCOLS.contains(&p.as_str()) {
            bail!(
                "disabled_protocols: 不支持关闭 {p:?}（可关：{}）",
                DISABLEABLE_PROTOCOLS.join("、")
            );
        }
    }
    Ok(())
}

#[derive(Debug, Default, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct PanelSection {
    #[serde(default)]
    pub address: String,
    #[serde(default)]
    pub channels: String,
    #[serde(default)]
    pub identity_dir: String,
}

/// `upgrade` 段（Go `upgradeConfig`）。
#[derive(Debug, Default, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct UpgradeConfig {
    /// 允许经明文 http 下载升级包，只给开发与验收环境。
    #[serde(default)]
    pub allow_http: bool,
}

/// `acme` 段（Go `acmeConfig`）：自动申请入站证书的可选设置，生产上整段不写（Let's Encrypt 生产、本机 80、系统根证书）；
/// 这几项只给验收与测试（pebble、LE staging）改。
#[derive(Debug, Default, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct AcmeConfig {
    #[serde(default)]
    pub directory_url: String,
    #[serde(default)]
    pub http_port: i64,
    #[serde(default)]
    pub ca_file: String,
}

/// 一个额外面板（`panels` 数组的一项，或 `panels.d/` 里的一个文件）。
#[derive(Debug, Default, Clone, Deserialize, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub struct PanelEntry {
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub address: String,
    #[serde(default)]
    pub channels: String,
    #[serde(default)]
    pub identity_dir: String,
}

/// 备用通道（Go `panel.Channel`）。
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Channel {
    /// "websocket" / "https"
    pub kind: &'static str,
    pub via_cdn: bool,
    pub address: String,
}

/// 启动时要接入的一个面板，主面板在最前。
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PanelSpec {
    pub name: String,
    pub primary: bool,
    pub address: String,
    pub channels: Vec<Channel>,
    pub identity_dir: PathBuf,
    /// 这个面板的落盘缓存根目录：主面板就是 cache_dir，其余在 `<cache_dir>/panels/<名字>`。
    pub state_dir: PathBuf,
}

pub fn panel_state_dir(root: &Path, name: &str) -> PathBuf {
    root.join("panels").join(name)
}

/// 面板名：`^[a-z0-9][a-z0-9-]{0,31}$`。
fn valid_panel_name(s: &str) -> bool {
    let b = s.as_bytes();
    !b.is_empty()
        && b.len() <= 32
        && (b[0].is_ascii_lowercase() || b[0].is_ascii_digit())
        && b.iter()
            .all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || *c == b'-')
}

/// 同 Go `filepath.Clean` 的比较口径：去掉多余的分隔符、`.` 与结尾斜杠。
pub fn clean_path(p: &Path) -> PathBuf {
    let mut out = PathBuf::new();
    for c in p.components() {
        match c {
            Component::CurDir => {}
            Component::ParentDir => {
                if !out.pop() {
                    out.push("..");
                }
            }
            other => out.push(other.as_os_str()),
        }
    }
    out
}

/// 解析备用通道串 `ws=<host:port>,https=<host:port>`（可写 `wscdn=`），同 Go `panel.ParseChannels`。
pub fn parse_channels(s: &str) -> Result<Vec<Channel>> {
    let mut out: Vec<Channel> = Vec::new();
    for item in s.trim().split(',') {
        let item = item.trim();
        if item.is_empty() {
            continue;
        }
        let Some((name, addr)) = item.split_once('=') else {
            bail!("通道 {item:?} 应写成 <类型>=<host:port>");
        };
        let (kind, via_cdn) = match name.trim().to_ascii_lowercase().as_str() {
            "ws" | "websocket" => ("websocket", false),
            "wscdn" => ("websocket", true),
            "https" => ("https", false),
            _ => bail!("通道类型 {name:?} 不认识（只有 ws、wscdn、https）"),
        };
        let address =
            host_with_port(addr, DEFAULT_CHANNEL_PORT).map_err(|e| anyhow!("通道 {name}: {e}"))?;
        if out.iter().any(|c| c.kind == kind) {
            bail!("通道 {kind} 给了不止一次");
        }
        out.push(Channel {
            kind,
            via_cdn,
            address,
        });
    }
    Ok(out)
}

/// host 或 host:port 补缺省端口（同 Go `channelHost`）。
fn host_with_port(addr: &str, default_port: &str) -> Result<String> {
    let addr = addr.trim();
    if addr.is_empty() {
        bail!("地址为空");
    }
    if addr.contains("://") || addr.contains(['/', '?', '#', '@', ' ']) {
        bail!("地址 {addr:?} 应为 host 或 host:port");
    }
    let (host, port) = match split_host_port(addr) {
        Some((h, p)) => (h, p),
        None => {
            let h = addr.trim_start_matches('[').trim_end_matches(']');
            if h.contains(':') && h.parse::<std::net::Ipv6Addr>().is_err() {
                bail!("地址 {addr:?} 不合法");
            }
            (h.to_owned(), default_port.to_owned())
        }
    };
    if host.is_empty() {
        bail!("地址 {addr:?} 缺主机");
    }
    if port.is_empty() {
        bail!("地址 {addr:?} 缺端口");
    }
    Ok(if host.contains(':') {
        format!("[{host}]:{port}")
    } else {
        format!("{host}:{port}")
    })
}

/// 同 Go `net.SplitHostPort` 的常见形状：`host:port`、`[v6]:port`；裸 v6 或没有端口返回 None。
fn split_host_port(s: &str) -> Option<(String, String)> {
    if let Some(rest) = s.strip_prefix('[') {
        let (h, tail) = rest.split_once(']')?;
        let p = tail.strip_prefix(':')?;
        return Some((h.to_owned(), p.to_owned()));
    }
    let (h, p) = s.rsplit_once(':')?;
    if h.contains(':') {
        return None;
    }
    Some((h.to_owned(), p.to_owned()))
}

impl AcmeConfig {
    fn validate(&self) -> Result<()> {
        let s = self.directory_url.trim();
        if !s.is_empty() {
            let ok = s
                .strip_prefix("https://")
                .and_then(|rest| rest.split(['/', '?', '#']).next())
                .is_some_and(|host| !host.is_empty());
            if !ok {
                bail!("acme.directory_url 必须是 https:// 开头的完整地址");
            }
        }
        if !(0..=65535).contains(&self.http_port) {
            bail!("acme.http_port 超出范围：{}", self.http_port);
        }
        Ok(())
    }
}

impl PanelEntry {
    pub fn validate(&self) -> Result<()> {
        if self.name == PRIMARY_PANEL_NAME {
            bail!("面板名 {PRIMARY_PANEL_NAME:?} 留给主面板（panel 段）");
        }
        if !valid_panel_name(&self.name) {
            bail!(
                "面板名 {:?} 不合规：只许小写字母、数字和连字符，以字母或数字开头，最长 32 位",
                self.name
            );
        }
        pdnd_panel::panel_host(&self.address)
            .map_err(|e| anyhow!("面板 {} 的 address: {e}", self.name))?;
        parse_channels(&self.channels)
            .map_err(|e| anyhow!("面板 {} 的 channels: {e}", self.name))?;
        Ok(())
    }
}

impl Config {
    pub fn state_dir(&self) -> PathBuf {
        if self.cache_dir.trim().is_empty() {
            PathBuf::from(pdnd_node::DEFAULT_CACHE_DIR)
        } else {
            PathBuf::from(&self.cache_dir)
        }
    }

    pub fn identity_dir(&self) -> PathBuf {
        if self.panel.identity_dir.trim().is_empty() {
            PathBuf::from(pdnd_panel::DEFAULT_IDENTITY_DIR)
        } else {
            PathBuf::from(&self.panel.identity_dir)
        }
    }

    /// 要接入的全部面板，主面板在前。配置已在加载时校验过，这里的解析不会失败。
    pub fn panel_specs(&self) -> Vec<PanelSpec> {
        let root = self.state_dir();
        let mut specs = vec![PanelSpec {
            name: PRIMARY_PANEL_NAME.into(),
            primary: true,
            address: self.panel.address.clone(),
            channels: parse_channels(&self.panel.channels).unwrap_or_default(),
            identity_dir: self.identity_dir(),
            state_dir: root.clone(),
        }];
        for e in &self.panels {
            let state_dir = panel_state_dir(&root, &e.name);
            let dir = e.identity_dir.trim();
            let identity_dir = if dir.is_empty() {
                state_dir.join("identity")
            } else {
                PathBuf::from(dir)
            };
            specs.push(PanelSpec {
                name: e.name.clone(),
                primary: false,
                address: e.address.clone(),
                channels: parse_channels(&e.channels).unwrap_or_default(),
                identity_dir,
                state_dir,
            });
        }
        specs
    }

    /// 只给开发与验收环境的开关：开着就打进日志。
    pub fn note_unsupported(&self) {
        if self.upgrade.allow_http {
            tracing::warn!("upgrade.allow_http 已开：只给开发与验收环境");
        }
    }

    /// 额外面板的形状与相互冲突：名字不重、身份目录不重。
    pub fn validate_panels(&self) -> Result<()> {
        let mut names = std::collections::BTreeSet::new();
        for e in &self.panels {
            e.validate()?;
            if !names.insert(e.name.as_str()) {
                bail!("面板名 {:?} 出现了不止一次", e.name);
            }
        }
        let mut dirs: BTreeMap<PathBuf, String> = BTreeMap::new();
        for s in self.panel_specs() {
            let key = clean_path(&s.identity_dir);
            if let Some(other) = dirs.get(&key) {
                bail!(
                    "面板 {} 与 {other} 的身份目录相同（{}）：每个面板要有自己的身份",
                    s.name,
                    key.display()
                );
            }
            dirs.insert(key, s.name);
        }
        Ok(())
    }
}

/// 读并校验配置（同 Go `loadConfig`）：严格解析、主面板地址、通道、runtime、acme、抽屉面板。
pub fn load_config(path: &Path) -> Result<Config> {
    let raw = std::fs::read(path).with_context(|| format!("读 {}", path.display()))?;
    let mut cfg: Config = serde_json::from_slice(&raw)?;
    pdnd_panel::panel_host(&cfg.panel.address).map_err(|e| anyhow!("panel.address: {e}"))?;
    parse_channels(&cfg.panel.channels).map_err(|e| anyhow!("panel.channels: {e}"))?;
    cfg.runtime.validate()?;
    cfg.acme.validate()?;
    validate_disabled_protocols(&cfg.disabled_protocols)?;
    let dropins = load_panel_dropins(&config_dir(path).join(PANEL_DROPIN_DIR))?;
    cfg.panels.extend(dropins);
    cfg.validate_panels()?;
    Ok(cfg)
}

/// 配置文件所在目录（defense.json、access.json、panels.d/ 都在这里）。
pub fn config_dir(path: &Path) -> PathBuf {
    match path.parent() {
        Some(p) if !p.as_os_str().is_empty() => p.to_path_buf(),
        _ => PathBuf::from("."),
    }
}

/// 读 dir 下的 `*.json`，每个文件是一个面板；目录不存在算没有。文件名（去掉 .json）就是面板名，文件里写了 name 的必须一致。
pub fn load_panel_dropins(dir: &Path) -> Result<Vec<PanelEntry>> {
    let rd = match std::fs::read_dir(dir) {
        Ok(rd) => rd,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(Vec::new()),
        Err(e) => return Err(anyhow!("读 {}: {e}", dir.display())),
    };
    let mut names: Vec<String> = Vec::new();
    for ent in rd {
        let ent = ent?;
        let name = ent.file_name().to_string_lossy().into_owned();
        if !ent.file_type()?.is_dir() && name.ends_with(".json") {
            names.push(name);
        }
    }
    names.sort();
    let mut out = Vec::new();
    for name in names {
        let path = dir.join(&name);
        let raw = std::fs::read(&path)?;
        let mut e: PanelEntry =
            serde_json::from_slice(&raw).map_err(|err| anyhow!("{}: {err}", path.display()))?;
        let stem = name.trim_end_matches(".json");
        if e.name.is_empty() {
            e.name = stem.to_owned();
        } else if e.name != stem {
            bail!(
                "{}: 文件名 {stem:?} 与里面的 name {:?} 不一致",
                path.display(),
                e.name
            );
        }
        out.push(e);
    }
    Ok(out)
}

#[cfg(test)]
#[path = "config_tests.rs"]
mod tests;
