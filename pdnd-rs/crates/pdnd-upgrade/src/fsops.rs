//! 助手的文件操作（Go 版 `upgrade/helper_fs.go`）。
//!
//! 暂存目录归 pandora 所有、内容不可信：Unix 上经目录 fd（openat 系列，等同 Go 的 `os.Root`）访问，
//! 子目录与文件都不跟随符号链接；文件只认普通文件、大小上限、打开后与 lstat 同一 inode、链接数为 1（防硬链接）。
//! 工作区与 `/usr/local/bin` 归 root，路径可信，按路径操作。
//! 非 Unix 只为本机跑单测：按路径做同样的检查（没有 inode 与链接数核对）。

use std::fs::File;
use std::io::{self, Read, Write};
use std::path::{Path, PathBuf};

use sha2::{Digest, Sha256};

use crate::STATE_SUBDIR;

fn other(msg: String) -> io::Error {
    io::Error::other(msg)
}

/// 已打开的暂存目录。
pub(crate) struct StateDir {
    #[cfg(unix)]
    fd: std::os::fd::OwnedFd,
    #[cfg(not(unix))]
    path: PathBuf,
}

#[cfg(unix)]
mod imp {
    use super::*;
    use rustix::fs::{AtFlags, FileType, Mode, OFlags};
    use std::os::fd::OwnedFd;

    pub(super) fn open(parent: &Path) -> io::Result<OwnedFd> {
        let p = rustix::fs::open(
            parent,
            OFlags::RDONLY | OFlags::DIRECTORY | OFlags::CLOEXEC,
            Mode::empty(),
        )?;
        // 子目录不跟随符号链接（Go：Root 里的符号链接指向根外时拒绝）
        Ok(rustix::fs::openat(
            &p,
            STATE_SUBDIR,
            OFlags::RDONLY | OFlags::DIRECTORY | OFlags::NOFOLLOW | OFlags::CLOEXEC,
            Mode::empty(),
        )?)
    }

    pub(super) fn exists(fd: &OwnedFd, name: &str) -> io::Result<bool> {
        match rustix::fs::statat(fd, name, AtFlags::SYMLINK_NOFOLLOW) {
            Ok(_) => Ok(true),
            Err(rustix::io::Errno::NOENT) => Ok(false),
            Err(e) => Err(e.into()),
        }
    }

    pub(super) fn open_file(fd: &OwnedFd, name: &str, max: u64) -> io::Result<File> {
        let fi = rustix::fs::statat(fd, name, AtFlags::SYMLINK_NOFOLLOW)?;
        if FileType::from_raw_mode(fi.st_mode) != FileType::RegularFile {
            return Err(other(format!("{name}: 不是普通文件")));
        }
        if fi.st_size as u64 > max {
            return Err(other(format!("{name}: 超过大小上限")));
        }
        // NOFOLLOW：lstat 与打开之间被换成符号链接也打不开；NONBLOCK：被换成 FIFO 不会卡住
        let f = rustix::fs::openat(
            fd,
            name,
            OFlags::RDONLY | OFlags::NOFOLLOW | OFlags::NONBLOCK | OFlags::CLOEXEC,
            Mode::empty(),
        )?;
        let st = rustix::fs::fstat(&f)?;
        if st.st_dev != fi.st_dev
            || st.st_ino != fi.st_ino
            || FileType::from_raw_mode(st.st_mode) != FileType::RegularFile
            || st.st_size as u64 > max
        {
            return Err(other(format!("{name}: 打开后与 Lstat 不一致或非普通文件")));
        }
        // 硬链接：fs.protected_hardlinks=0 的机器上 pandora 能把 root 才能读的文件链进暂存目录
        if st.st_nlink != 1 {
            return Err(other(format!("{name}: 有多个硬链接")));
        }
        Ok(File::from(f))
    }

    pub(super) fn write(fd: &OwnedFd, name: &str, data: &[u8]) -> io::Result<()> {
        let tmp = format!(".{name}.tmp");
        let _ = rustix::fs::unlinkat(fd, tmp.as_str(), AtFlags::empty());
        // EXCL：被抢先放了符号链接也失败
        let f = rustix::fs::openat(
            fd,
            tmp.as_str(),
            OFlags::WRONLY | OFlags::CREATE | OFlags::EXCL | OFlags::NOFOLLOW | OFlags::CLOEXEC,
            Mode::from_raw_mode(0o644),
        )?;
        let mut file = File::from(f);
        let r = (|| {
            file.write_all(data)?;
            // 显式设权限，不受单元 UMask=0077 影响，pandora 才读得到
            rustix::fs::fchmod(&file, Mode::from_raw_mode(0o644))?;
            file.sync_all()?;
            drop(file);
            rustix::fs::renameat(fd, tmp.as_str(), fd, name)?;
            Ok(())
        })();
        if r.is_err() {
            let _ = rustix::fs::unlinkat(fd, tmp.as_str(), AtFlags::empty());
        }
        r
    }

    pub(super) fn remove(fd: &OwnedFd, name: &str) -> io::Result<()> {
        match rustix::fs::unlinkat(fd, name, AtFlags::empty()) {
            Ok(()) | Err(rustix::io::Errno::NOENT) => Ok(()),
            // 同 Go os.Remove：是目录时按空目录删
            Err(rustix::io::Errno::ISDIR | rustix::io::Errno::PERM) => {
                match rustix::fs::unlinkat(fd, name, AtFlags::REMOVEDIR) {
                    Ok(()) | Err(rustix::io::Errno::NOENT) => Ok(()),
                    Err(e) => Err(e.into()),
                }
            }
            Err(e) => Err(e.into()),
        }
    }
}

#[cfg(not(unix))]
mod imp {
    use super::*;

    pub(super) fn open(parent: &Path) -> io::Result<PathBuf> {
        let p = parent.join(STATE_SUBDIR);
        let md = std::fs::symlink_metadata(&p)?;
        if md.file_type().is_symlink() || !md.is_dir() {
            return Err(other(format!("{}: 不是目录", p.display())));
        }
        Ok(p)
    }

    pub(super) fn exists(dir: &Path, name: &str) -> io::Result<bool> {
        match std::fs::symlink_metadata(dir.join(name)) {
            Ok(_) => Ok(true),
            Err(e) if e.kind() == io::ErrorKind::NotFound => Ok(false),
            Err(e) => Err(e),
        }
    }

    pub(super) fn open_file(dir: &Path, name: &str, max: u64) -> io::Result<File> {
        let p = dir.join(name);
        let md = std::fs::symlink_metadata(&p)?;
        if !md.file_type().is_file() {
            return Err(other(format!("{name}: 不是普通文件")));
        }
        if md.len() > max {
            return Err(other(format!("{name}: 超过大小上限")));
        }
        File::open(p)
    }

    pub(super) fn write(dir: &Path, name: &str, data: &[u8]) -> io::Result<()> {
        let tmp = dir.join(format!(".{name}.tmp"));
        let _ = std::fs::remove_file(&tmp);
        let r = (|| {
            let mut f = std::fs::OpenOptions::new()
                .write(true)
                .create_new(true)
                .open(&tmp)?;
            f.write_all(data)?;
            f.sync_all()?;
            drop(f);
            std::fs::rename(&tmp, dir.join(name))
        })();
        if r.is_err() {
            let _ = std::fs::remove_file(&tmp);
        }
        r
    }

    pub(super) fn remove(dir: &Path, name: &str) -> io::Result<()> {
        let p = dir.join(name);
        let r = match std::fs::symlink_metadata(&p) {
            Ok(md) if md.is_dir() => std::fs::remove_dir(&p),
            Ok(_) => std::fs::remove_file(&p),
            Err(e) => Err(e),
        };
        match r {
            Err(e) if e.kind() == io::ErrorKind::NotFound => Ok(()),
            r => r,
        }
    }
}

impl StateDir {
    /// 打开 `<parent>/upgrade`；不存在时错误的 kind 是 NotFound。
    pub(crate) fn open(parent: &Path) -> io::Result<Self> {
        #[cfg(unix)]
        {
            Ok(Self {
                fd: imp::open(parent)?,
            })
        }
        #[cfg(not(unix))]
        {
            Ok(Self {
                path: imp::open(parent)?,
            })
        }
    }

    #[cfg(unix)]
    fn h(&self) -> &std::os::fd::OwnedFd {
        &self.fd
    }

    #[cfg(not(unix))]
    fn h(&self) -> &Path {
        &self.path
    }

    pub(crate) fn exists(&self, name: &str) -> io::Result<bool> {
        imp::exists(self.h(), name)
    }

    pub(crate) fn read(&self, name: &str, max: u64) -> io::Result<Vec<u8>> {
        let f = imp::open_file(self.h(), name, max)?;
        let mut data = Vec::new();
        f.take(max + 1).read_to_end(&mut data)?;
        if data.len() as u64 > max {
            return Err(other(format!("{name}: 内容超过大小上限")));
        }
        Ok(data)
    }

    /// 拷进 root 自己的工作区：写 dst.tmp（0600）→ sync → 改名。
    pub(crate) fn copy_to(&self, name: &str, dst: &Path, max: u64) -> io::Result<()> {
        let f = imp::open_file(self.h(), name, max)?;
        let tmp = tmp_of(dst);
        let r = (|| {
            let mut out = create_mode(&tmp, 0o600)?;
            let n = io::copy(&mut f.take(max + 1), &mut out)?;
            if n > max {
                return Err(other(format!("{name}: 拷贝超过大小上限")));
            }
            out.sync_all()?;
            drop(out);
            rename_sync(&tmp, dst)
        })();
        if r.is_err() {
            let _ = std::fs::remove_file(&tmp);
        }
        r
    }

    /// 原子写（result、applying 用）。
    pub(crate) fn write(&self, name: &str, data: &[u8]) -> io::Result<()> {
        imp::write(self.h(), name, data)
    }

    /// 删除；不存在不算错。
    pub(crate) fn remove(&self, name: &str) -> io::Result<()> {
        imp::remove(self.h(), name)
    }
}

fn tmp_of(p: &Path) -> PathBuf {
    let mut s = p.as_os_str().to_owned();
    s.push(".tmp");
    PathBuf::from(s)
}

fn create_mode(p: &Path, mode: u32) -> io::Result<File> {
    let mut o = std::fs::OpenOptions::new();
    o.write(true).create(true).truncate(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        o.mode(mode);
    }
    #[cfg(not(unix))]
    let _ = mode;
    o.open(p)
}

fn set_mode(f: &File, mode: u32) -> io::Result<()> {
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        f.set_permissions(std::fs::Permissions::from_mode(mode))
    }
    #[cfg(not(unix))]
    {
        let _ = (f, mode);
        Ok(())
    }
}

/// 工作区：建成 0700、不能是符号链接。
pub(crate) fn ensure_work_dir(dir: &Path) -> io::Result<()> {
    std::fs::create_dir_all(dir)?;
    let md = std::fs::symlink_metadata(dir)?;
    if md.file_type().is_symlink() {
        return Err(other(format!("{}: 是符号链接", dir.display())));
    }
    if !md.is_dir() {
        return Err(other(format!("{}: 不是目录", dir.display())));
    }
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        std::fs::set_permissions(dir, std::fs::Permissions::from_mode(0o700))?;
    }
    Ok(())
}

/// root 自己目录里的原子写。
pub(crate) fn write_file_sync(path: &Path, data: &[u8], mode: u32) -> io::Result<()> {
    let tmp = tmp_of(path);
    let r = (|| {
        let mut f = create_mode(&tmp, mode)?;
        f.write_all(data)?;
        set_mode(&f, mode)?;
        f.sync_all()?;
        drop(f);
        rename_sync(&tmp, path)
    })();
    if r.is_err() {
        let _ = std::fs::remove_file(&tmp);
    }
    r
}

/// 拷贝普通文件到 dst（经 dst.tmp 改名），用于 `/usr/local/bin` 下的 .prev / .new。
pub(crate) fn copy_file_sync(src: &Path, dst: &Path, mode: u32) -> io::Result<()> {
    let md = std::fs::symlink_metadata(src)?;
    if !md.file_type().is_file() {
        return Err(other(format!("{}: 不是普通文件", src.display())));
    }
    let mut input = File::open(src)?;
    let tmp = tmp_of(dst);
    let r = (|| {
        let mut out = create_mode(&tmp, mode)?;
        io::copy(&mut input, &mut out)?;
        set_mode(&out, mode)?;
        out.sync_all()?;
        drop(out);
        rename_sync(&tmp, dst)
    })();
    if r.is_err() {
        let _ = std::fs::remove_file(&tmp);
    }
    r
}

/// 改名后 fsync 父目录：工作区与 `/usr/local/bin` 可能分属两个文件系统，掉电后两边落盘先后没有保证。
pub(crate) fn rename_sync(old: &Path, new: &Path) -> io::Result<()> {
    std::fs::rename(old, new)?;
    #[cfg(unix)]
    {
        if let Some(dir) = new.parent() {
            File::open(dir)?.sync_all()?;
        }
    }
    Ok(())
}

/// 普通文件的 sha256 小写 hex。
pub(crate) fn sha256_file(path: &Path) -> io::Result<String> {
    let md = std::fs::symlink_metadata(path)?;
    if !md.file_type().is_file() {
        return Err(other(format!("{}: 不是普通文件", path.display())));
    }
    let mut f = File::open(path)?;
    let mut h = Sha256::new();
    let mut buf = vec![0u8; 64 << 10];
    loop {
        let n = f.read(&mut buf)?;
        if n == 0 {
            break;
        }
        h.update(&buf[..n]);
    }
    Ok(hex::encode(h.finalize()))
}
