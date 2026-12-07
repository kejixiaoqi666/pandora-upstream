//! `add-panel`（Go 版 `addpanel.go`）：用一次性令牌 enroll 出另一个面板的身份，并在配置目录的 `panels.d/` 写
//! `<名字>.json`。重启服务后生效；主面板与别的面板的配置、身份、缓存都不动。要以 root 运行。

use std::future::Future;
use std::io::Write;
use std::path::{Path, PathBuf};
use std::pin::Pin;
use std::time::Duration;

use anyhow::{Context, Result, anyhow, bail};
use serde::Serialize;

use crate::config::{PANEL_DROPIN_DIR, PanelEntry, config_dir, load_config, panel_state_dir};

/// enroll 的结果里 add-panel 要用到的部分。
pub struct Enrolled {
    pub server_id: String,
    pub dir: PathBuf,
    pub not_after_unix: i64,
}

pub type EnrollFn = Box<
    dyn Fn(pdnd_panel::EnrollOptions) -> Pin<Box<dyn Future<Output = Result<Enrolled>> + Send>>
        + Send
        + Sync,
>;

/// 改属主（路径, uid, gid）。
pub type ChownFn = dyn Fn(&Path, u32, u32) -> std::io::Result<()> + Send + Sync;

/// add-panel 碰到系统的几处，测试里替换。
pub struct Deps {
    pub enroll: EnrollFn,
    pub is_root: Box<dyn Fn() -> bool + Send + Sync>,
    /// 服务用户 pandora 的 (uid, gid)：身份目录要归它，服务才读写得了。
    pub service_user: Box<dyn Fn() -> Result<(u32, u32)> + Send + Sync>,
    pub chown: Box<ChownFn>,
}

/// add-panel 的参数（名字同 Go）。
pub struct Args {
    pub name: String,
    pub panel: String,
    pub channel: String,
    pub ca_sha256: String,
    pub token: String,
    pub config: PathBuf,
    pub identity_dir: String,
    pub agent_version: String,
}

pub fn real_deps() -> Deps {
    Deps {
        enroll: Box::new(|o| {
            Box::pin(async move {
                let id = pdnd_panel::enroll(o).await?;
                Ok(Enrolled {
                    server_id: id.server_id.clone(),
                    dir: id.dir.clone(),
                    not_after_unix: id.not_after_unix,
                })
            })
        }),
        is_root: Box::new(crate::is_root),
        service_user: Box::new(|| lookup_user(Path::new("/etc/passwd"), "pandora")),
        chown: Box::new(chown),
    }
}

#[cfg(unix)]
fn chown(p: &Path, uid: u32, gid: u32) -> std::io::Result<()> {
    std::os::unix::fs::chown(p, Some(uid), Some(gid))
}

#[cfg(not(unix))]
fn chown(_: &Path, _: u32, _: u32) -> std::io::Result<()> {
    Err(std::io::Error::other("本平台不支持 chown"))
}

/// 从 passwd 文件查用户的 uid、gid（不经 NSS：服务用户由安装器建在本地 passwd 里）。
pub fn lookup_user(passwd: &Path, name: &str) -> Result<(u32, u32)> {
    let raw =
        std::fs::read_to_string(passwd).with_context(|| format!("读 {}", passwd.display()))?;
    for line in raw.lines() {
        let f: Vec<&str> = line.split(':').collect();
        if f.len() >= 4 && f[0] == name {
            return Ok((f[2].parse()?, f[3].parse()?));
        }
    }
    bail!("用户 {name} 不存在")
}

pub async fn run(a: Args, deps: &Deps, out: &mut dyn Write) -> Result<()> {
    let entry = PanelEntry {
        name: a.name.trim().into(),
        address: a.panel.trim().into(),
        channels: a.channel.trim().into(),
        identity_dir: a.identity_dir.trim().into(),
    };
    if entry.name.is_empty() || entry.address.is_empty() || a.ca_sha256.trim().is_empty() {
        bail!("--name、--panel 与 --ca-sha256 必填");
    }
    entry.validate()?;
    let cfg = load_config(&a.config).map_err(|e| anyhow!("读取配置失败: {e}"))?;
    if cfg.panels.iter().any(|p| p.name == entry.name) {
        bail!("面板名 {:?} 已经存在（配置里已有这个面板）", entry.name);
    }
    let state = cfg.state_dir();
    let mut entry = entry;
    if entry.identity_dir.is_empty() {
        entry.identity_dir = panel_state_dir(&state, &entry.name)
            .join("identity")
            .to_string_lossy()
            .into_owned();
    }
    // 身份目录不能和任何已有面板的相同
    let mut probe = crate::config::Config {
        cache_dir: cfg.cache_dir.clone(),
        panel: crate::config::PanelSection {
            address: cfg.panel.address.clone(),
            channels: cfg.panel.channels.clone(),
            identity_dir: cfg.panel.identity_dir.clone(),
        },
        panels: cfg.panels.clone(),
        ..Default::default()
    };
    probe.panels.push(entry.clone());
    probe.validate_panels()?;
    if !(deps.is_root)() {
        bail!("add-panel 要以 root 运行：它写配置目录，并把身份目录交给 pandora 用户");
    }
    let (uid, gid) = (deps.service_user)()
        .map_err(|e| anyhow!("找不到服务用户 pandora（身份目录要归它，服务才读写得了）: {e}"))?;
    let dropin = config_dir(&a.config)
        .join(PANEL_DROPIN_DIR)
        .join(format!("{}.json", entry.name));
    if dropin.exists() {
        bail!(
            "{} 已存在：这个面板名已经接入过，先确认再删掉那个文件",
            dropin.display()
        );
    }
    let identity_dir = PathBuf::from(&entry.identity_dir);
    let id = (deps.enroll)(pdnd_panel::EnrollOptions {
        panel: entry.address.clone(),
        ca_fingerprint: a.ca_sha256.clone(),
        token: a.token,
        dir: identity_dir.clone(),
        agent_version: a.agent_version,
        host: Some(pdnd_panel::host_info()),
        timeout: Duration::from_secs(60),
    })
    .await?;
    // 默认身份目录建在 <cache_dir>/panels/<名字>/ 下：这几层都交给 pandora；自己指定在别处时只动它自己那一棵
    let panels_root = state.join("panels");
    let stop = if identity_dir.starts_with(&panels_root) && identity_dir != panels_root {
        panels_root
    } else {
        identity_dir.clone()
    };
    chown_tree(&*deps.chown, &stop, &identity_dir, uid, gid).map_err(|e| {
        anyhow!(
            "已 enroll（server id {}），但把身份目录交给 pandora 失败: {e}",
            id.server_id
        )
    })?;
    #[derive(Serialize)]
    struct Dropin<'a> {
        address: &'a str,
        #[serde(skip_serializing_if = "str::is_empty")]
        channels: &'a str,
        identity_dir: &'a str,
    }
    let body = serde_json::to_string_pretty(&Dropin {
        address: &entry.address,
        channels: &entry.channels,
        identity_dir: &entry.identity_dir,
    })?;
    if let Err(e) = write_dropin(&dropin, format!("{body}\n").as_bytes(), gid, &*deps.chown) {
        bail!(
            "已 enroll（server id {}），但写 {} 失败: {e}\n手工把下面的内容存成这个文件即可：\n{body}",
            id.server_id,
            dropin.display()
        );
    }
    writeln!(
        out,
        "added panel {}\n  server id: {}\n  identity: {}\n  config: {}\n  certificate expires: {}\n重启 pandora-native 后生效：systemctl restart pandora-native",
        entry.name,
        id.server_id,
        id.dir.display(),
        dropin.display(),
        crate::rfc3339(id.not_after_unix)
    )?;
    Ok(())
}

/// 把 identity_dir 及其上直到 stop（含）的目录、以及身份目录里的全部文件改成 uid:gid。
pub fn chown_tree(
    chown: &ChownFn,
    stop: &Path,
    identity_dir: &Path,
    uid: u32,
    gid: u32,
) -> std::io::Result<()> {
    let mut dir = identity_dir.to_path_buf();
    loop {
        chown(&dir, uid, gid)?;
        if dir == stop {
            break;
        }
        match dir.parent() {
            Some(p) if p != dir && !p.as_os_str().is_empty() => dir = p.to_path_buf(),
            _ => break,
        }
    }
    walk(identity_dir, &mut |p| chown(p, uid, gid))
}

fn walk(p: &Path, f: &mut dyn FnMut(&Path) -> std::io::Result<()>) -> std::io::Result<()> {
    f(p)?;
    if std::fs::symlink_metadata(p)?.is_dir() {
        let mut ents: Vec<_> = std::fs::read_dir(p)?.collect::<Result<_, _>>()?;
        ents.sort_by_key(std::fs::DirEntry::file_name);
        for e in ents {
            walk(&e.path(), f)?;
        }
    }
    Ok(())
}

/// 原子地写抽屉文件：同目录临时文件再改名，属主 root、属组 gid，0640。
pub fn write_dropin(path: &Path, body: &[u8], gid: u32, chown: &ChownFn) -> std::io::Result<()> {
    let dir = path.parent().unwrap_or(Path::new("."));
    std::fs::create_dir_all(dir)?;
    let tmp = dir.join(format!(".panel-{}.json", std::process::id()));
    let res = (|| {
        let mut f = std::fs::File::create(&tmp)?;
        f.write_all(body)?;
        f.sync_all()?;
        drop(f);
        set_mode(&tmp, 0o640)?;
        chown(&tmp, 0, gid)?;
        std::fs::rename(&tmp, path)
    })();
    if res.is_err() {
        let _ = std::fs::remove_file(&tmp);
    }
    res
}

#[cfg(unix)]
fn set_mode(p: &Path, mode: u32) -> std::io::Result<()> {
    use std::os::unix::fs::PermissionsExt;
    std::fs::set_permissions(p, std::fs::Permissions::from_mode(mode))
}

#[cfg(not(unix))]
fn set_mode(_: &Path, _: u32) -> std::io::Result<()> {
    Ok(())
}

#[cfg(test)]
#[path = "addpanel_tests.rs"]
mod tests;
