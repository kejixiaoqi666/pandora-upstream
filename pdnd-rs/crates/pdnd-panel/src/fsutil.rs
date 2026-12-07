//! 身份目录与缓存用的落盘小工具：原子写（临时文件 + rename），文件 0600、目录 0700。

use std::fs;
use std::io::Write;
use std::path::Path;

use anyhow::{Context, Result};

/// 建目录并收紧到 0700（已有目录也收紧：里面放私钥）。
pub fn ensure_private_dir(dir: &Path) -> Result<()> {
    fs::create_dir_all(dir).with_context(|| format!("建目录 {}", dir.display()))?;
    set_mode(dir, 0o700)
}

/// 原子写：同目录临时文件写完 fsync 再 rename，文件权限 0600。
pub fn write_file_atomic(path: &Path, body: &[u8]) -> Result<()> {
    let dir = path.parent().unwrap_or(Path::new("."));
    let name = path.file_name().and_then(|n| n.to_str()).unwrap_or("file");
    let tmp = dir.join(format!(".{name}.{}.tmp", uuid::Uuid::new_v4().simple()));
    let result = (|| -> Result<()> {
        let mut f = fs::File::create(&tmp)?;
        set_mode(&tmp, 0o600)?;
        f.write_all(body)?;
        f.sync_all()?;
        drop(f);
        fs::rename(&tmp, path)?;
        Ok(())
    })();
    if result.is_err() {
        let _ = fs::remove_file(&tmp);
    }
    result.with_context(|| format!("写 {}", path.display()))
}

#[cfg(unix)]
fn set_mode(path: &Path, mode: u32) -> Result<()> {
    use std::os::unix::fs::PermissionsExt;
    fs::set_permissions(path, fs::Permissions::from_mode(mode))?;
    Ok(())
}

#[cfg(not(unix))]
fn set_mode(_path: &Path, _mode: u32) -> Result<()> {
    // 非 Unix 只用于开发，权限交给系统缺省。
    Ok(())
}
