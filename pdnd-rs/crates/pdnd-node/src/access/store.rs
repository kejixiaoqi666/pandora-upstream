//! 留证目录（Go `store.go` 与 `upload.go`）：`<根>/<面板>/<UTC 日期>.ndjson.gz`，每个窗口追加一个 gzip 成员（整个文件仍是合法的 gzip）。
//!
//! 日期早于今天（UTC）的文件封存：旁边写 `<文件名>.sum`（sha256sum 格式）。只有超过保留期的天才会被删；
//! 目录到总量上限时不删已有证据，新窗口写不进去（暂存、告警、必要时记缺口），由运维调大上限或清理。
//! 上报只读文件：按游标取出还没确认交付的窗口，不碰聚合线程与转发路径。

use std::collections::BTreeMap;
use std::fs::{self, File, OpenOptions};
use std::io::{self, BufRead, BufReader, Read, Seek, SeekFrom, Write};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};

use flate2::Compression;
use flate2::bufread::GzDecoder;
use flate2::write::GzEncoder;
use sha2::{Digest, Sha256};

use super::recorder::Window;
use super::{
    Config, Cursor, DAY_MS, DEFAULT_PANEL, Gap, Pending, Record, WindowData, day_of, parse_day,
};

pub(super) const FILE_SUFFIX: &str = ".ndjson.gz";
pub(super) const SUM_SUFFIX: &str = ".sum";
const CURSOR_FILE: &str = "cursor.json";
const ERR_DISK_FULL: &str = "access: 留证目录已到总量上限";

pub(super) struct Store {
    root: PathBuf,
    cfg: Config,
    pub(super) windows: AtomicU64,
    pub(super) write_errors: AtomicU64,
    pub(super) pruned: AtomicU64,
    /// 上报读文件时遇到的损坏成员数。
    pub(super) read_errors: AtomicU64,
    /// 最近一次写盘因目录到总量上限被拒。
    pub(super) disk_full: AtomicBool,
}

struct FileEntry {
    path: PathBuf,
    panel: String,
    /// 自 1970-01-01 起的天数（UTC）。
    day: i64,
}

/// 一次 [`Store::pending`] 的累计：已取的窗口、桶数与两个上限。
struct Batch {
    out: Pending,
    buckets: usize,
    max_buckets: usize,
    max_windows: usize,
}

impl Store {
    pub(super) fn new(root: PathBuf, cfg: Config) -> Result<Store, String> {
        if root.as_os_str().is_empty() {
            return Err("access: 留证目录为空".into());
        }
        mkdir_all(&root).map_err(|e| format!("access: 建留证目录: {e}"))?;
        Ok(Store {
            root,
            cfg,
            windows: AtomicU64::new(0),
            write_errors: AtomicU64::new(0),
            pruned: AtomicU64::new(0),
            read_errors: AtomicU64::new(0),
            disk_full: AtomicBool::new(false),
        })
    }

    /// 把窗口按面板追加进当天的文件：每个面板一个 gzip 成员，只含该面板的桶；缺口说明（不含账号信息）写进每个有数据的面板，
    /// 窗口里没有桶时写进所有已有的面板目录（还没有目录就写 default）。没有桶也没有缺口不写文件。
    pub(super) fn write(&self, w: &Window) -> io::Result<()> {
        if w.records.is_empty() && w.gaps.is_empty() {
            return Ok(());
        }
        // 按结束时刻前一毫秒所在的 UTC 日归档：恰在零点结束的窗口属于前一天，跨零点的窗口算后一天。
        let day = day_of(w.end - 1);
        let mut groups: BTreeMap<String, Vec<&Record>> = BTreeMap::new();
        for r in &w.records {
            groups.entry(r.panel.clone()).or_default().push(r);
        }
        if groups.is_empty() {
            for p in self.panels() {
                groups.insert(p, Vec::new());
            }
            if groups.is_empty() {
                groups.insert(DEFAULT_PANEL.into(), Vec::new());
            }
        }
        let mut first_err = None;
        for (panel, recs) in &groups {
            match self.append_member(panel, &day, recs, w) {
                Ok(()) => {
                    self.windows.fetch_add(1, Ordering::Relaxed);
                }
                Err(e) => {
                    self.write_errors.fetch_add(1, Ordering::Relaxed);
                    first_err.get_or_insert(e);
                }
            }
        }
        first_err.map_or(Ok(()), Err)
    }

    /// 已有的面板目录名。
    fn panels(&self) -> Vec<String> {
        let Ok(ents) = fs::read_dir(&self.root) else {
            return Vec::new();
        };
        ents.flatten()
            .filter(|e| e.file_type().is_ok_and(|t| t.is_dir()))
            .filter_map(|e| e.file_name().into_string().ok())
            .collect()
    }

    fn append_member(
        &self,
        panel: &str,
        day: &str,
        recs: &[&Record],
        w: &Window,
    ) -> io::Result<()> {
        let mut plain = Vec::new();
        let head = Record {
            kind: "w".into(),
            ws: w.start,
            we: w.end,
            ..Record::default()
        };
        write_line(&mut plain, &head)?;
        for g in &w.gaps {
            let gap = Record {
                kind: "g".into(),
                ws: w.start,
                we: w.end,
                reason: g.reason.clone(),
                lost: g.lost,
                ..Record::default()
            };
            write_line(&mut plain, &gap)?;
        }
        for r in recs {
            write_line(&mut plain, r)?;
        }
        let mut zw = GzEncoder::new(Vec::new(), Compression::default());
        zw.write_all(&plain)?;
        let member = zw.finish()?;
        if let Ok(used) = self.usage()
            && used + member.len() as i64 > self.cfg.max_bytes
        {
            self.disk_full.store(true, Ordering::Relaxed);
            return Err(io::Error::other(ERR_DISK_FULL));
        }
        self.disk_full.store(false, Ordering::Relaxed);
        let dir = self.root.join(panel);
        mkdir_all(&dir)?;
        let mut opts = OpenOptions::new();
        opts.append(true).create(true);
        private_file(&mut opts);
        let mut f = opts.open(dir.join(format!("{day}{FILE_SUFFIX}")))?;
        f.write_all(&member)?;
        f.sync_all()
    }

    /// 所有日文件（不含 .sum），按日期升序、面板名升序。
    fn list(&self) -> io::Result<Vec<FileEntry>> {
        let mut out = Vec::new();
        for p in fs::read_dir(&self.root)?.flatten() {
            if !p.file_type().is_ok_and(|t| t.is_dir()) {
                continue;
            }
            let Ok(panel) = p.file_name().into_string() else {
                continue;
            };
            let Ok(files) = fs::read_dir(p.path()) else {
                continue;
            };
            for f in files.flatten() {
                let Ok(name) = f.file_name().into_string() else {
                    continue;
                };
                let Some(day) = name.strip_suffix(FILE_SUFFIX).and_then(parse_day) else {
                    continue;
                };
                out.push(FileEntry {
                    path: f.path(),
                    panel: panel.clone(),
                    day,
                });
            }
        }
        out.sort_by(|a, b| (a.day, &a.panel).cmp(&(b.day, &b.panel)));
        Ok(out)
    }

    /// 留证目录里全部文件（日文件、摘要、游标）的总字节数。
    fn usage(&self) -> io::Result<i64> {
        fn walk(dir: &Path, total: &mut i64) -> io::Result<()> {
            for e in fs::read_dir(dir)? {
                let e = e?;
                if e.file_type()?.is_dir() {
                    walk(&e.path(), total)?;
                } else if let Ok(m) = e.metadata() {
                    *total += m.len() as i64;
                }
            }
            Ok(())
        }
        let mut total = 0;
        walk(&self.root, &mut total)?;
        Ok(total)
    }

    /// 封存早于今天的日文件、删超过保留期的。总量超限不在这里删（见 write）：留证目录满了，旧证据比新证据先保住。
    /// 今天的文件任何时候都不删。
    pub(super) fn housekeep(&self, now: i64) {
        let files = match self.list() {
            Ok(f) => f,
            Err(e) => {
                tracing::warn!(err = %e, "访问留证列目录失败");
                return;
            }
        };
        let today = now.div_euclid(DAY_MS);
        let cutoff = today - self.cfg.retention_days;
        for f in files {
            if f.day >= today {
                continue;
            }
            if f.day < cutoff {
                self.remove(&f);
                continue;
            }
            if let Err(e) = seal_file(&f.path) {
                tracing::warn!(file = %f.path.display(), err = %e, "访问留证封存摘要失败");
            }
        }
    }

    fn remove(&self, f: &FileEntry) {
        if let Err(e) = fs::remove_file(&f.path) {
            tracing::warn!(file = %f.path.display(), err = %e, "访问留证删旧文件失败");
            return;
        }
        let _ = fs::remove_file(with_suffix(&f.path, SUM_SUFFIX));
        self.pruned.fetch_add(1, Ordering::Relaxed);
    }

    fn panel_dir(&self, panel: &str) -> PathBuf {
        self.root.join(panel)
    }

    pub(super) fn read_cursor(&self, panel: &str) -> Cursor {
        fs::read(self.panel_dir(panel).join(CURSOR_FILE))
            .ok()
            .and_then(|raw| serde_json::from_slice(&raw).ok())
            .unwrap_or_default()
    }

    /// 记下 `c` 之前的窗口已交付。游标只前进；空游标不写。
    pub(super) fn ack(&self, panel: &str, c: &Cursor) -> io::Result<()> {
        if c.through == 0 && c.day.is_empty() {
            return Ok(());
        }
        if c.through < self.read_cursor(panel).through {
            return Ok(());
        }
        let raw = serde_json::to_vec(c)?;
        let dir = self.panel_dir(panel);
        mkdir_all(&dir)?;
        let tmp = dir.join(format!("{CURSOR_FILE}.tmp"));
        write_private(&tmp, &raw)?;
        fs::rename(&tmp, dir.join(CURSOR_FILE))
    }

    /// 面板目录里的日文件名（去掉后缀，按完整文件名升序：日期格式下字典序即时间序）。
    fn day_files(&self, panel: &str) -> Vec<String> {
        let Ok(ents) = fs::read_dir(self.panel_dir(panel)) else {
            return Vec::new();
        };
        let mut names: Vec<String> = ents
            .flatten()
            .filter(|e| e.file_type().is_ok_and(|t| !t.is_dir()))
            .filter_map(|e| e.file_name().into_string().ok())
            .filter(|n| n.ends_with(FILE_SUFFIX))
            .collect();
        names.sort();
        names
            .into_iter()
            .map(|n| n[..n.len() - FILE_SUFFIX.len()].to_string())
            .collect()
    }

    /// 取游标之后的窗口：累计桶数不超过 `max_buckets`、窗口数不超过 `max_windows`（至少取一个窗口；窗口不拆）。
    /// 正在写的文件尾部不完整时停在上一个完整窗口。没有新窗口返回空批（游标原样）。
    pub(super) fn pending(&self, panel: &str, max_buckets: usize, max_windows: usize) -> Pending {
        let cur = self.read_cursor(panel);
        let mut b = Batch {
            out: Pending {
                windows: Vec::new(),
                cursor: cur.clone(),
            },
            buckets: 0,
            max_buckets,
            max_windows: max_windows.max(1),
        };
        for day in self.day_files(panel) {
            if day < cur.day {
                continue;
            }
            let off = if day == cur.day { cur.off } else { 0 };
            if !self.read_members(panel, &day, off, cur.through, &mut b) {
                break; // 凑够了，或尾部还没写完
            }
        }
        b.out
    }

    /// 从 `off` 起逐个读 gzip 成员并收进 `b`；再收一个就超过上限时停在它之前（返回 false）。读到文件尾返回 true；
    /// 尾部成员不完整（正在写）视为读到尾。已封存（有摘要）的日文件里读不出的成员是坏数据：跳过该文件剩余部分并计数，不让上传卡死。
    fn read_members(&self, panel: &str, day: &str, off: i64, through: i64, b: &mut Batch) -> bool {
        let path = self.panel_dir(panel).join(format!("{day}{FILE_SUFFIX}"));
        let Ok(f) = File::open(&path) else {
            return true;
        };
        let Ok(off) = u64::try_from(off) else {
            return true;
        };
        let mut br = BufReader::new(f);
        if br.seek(SeekFrom::Start(off)).is_err() {
            return true;
        }
        loop {
            if b.out.windows.len() >= b.max_windows {
                return false;
            }
            match br.fill_buf() {
                Ok([]) => return true,
                Ok(_) => {}
                Err(e) => {
                    self.bad_member(&path, &e);
                    return true;
                }
            }
            // bufread 版解码器只读一个成员、不多读，读完后位置正好在下一个成员开头
            let mut data = Vec::new();
            if let Err(e) = GzDecoder::new(&mut br).read_to_end(&mut data) {
                self.bad_member(&path, &e);
                return true;
            }
            let Some(w) = parse_window(&data) else {
                self.bad_member(&path, &io::Error::other("窗口行无法解析"));
                return true;
            };
            let after = match br.stream_position() {
                Ok(p) => p as i64,
                Err(e) => {
                    self.bad_member(&path, &e);
                    return true;
                }
            };
            if w.end <= through {
                continue;
            }
            let buckets = b.buckets + w.buckets.len();
            if !b.out.windows.is_empty() && buckets > b.max_buckets {
                return false;
            }
            b.buckets = buckets;
            b.out.cursor = Cursor {
                through: w.end,
                day: day.to_string(),
                off: after,
            };
            b.out.windows.push(w);
        }
    }

    /// 读不出的成员：尾部（半个成员）正常结束；封存文件里的真损坏计数并告警。
    fn bad_member(&self, path: &Path, e: &io::Error) {
        if e.kind() == io::ErrorKind::UnexpectedEof {
            return;
        }
        if fs::metadata(with_suffix(path, SUM_SUFFIX)).is_err() {
            return; // 还在写的文件：下次再读
        }
        self.read_errors.fetch_add(1, Ordering::Relaxed);
        tracing::warn!(file = %path.display(), err = %e, "访问留证文件有读不出的成员，已跳过该文件剩余部分");
    }
}

fn parse_window(data: &[u8]) -> Option<WindowData> {
    let mut w = WindowData::default();
    let mut have = false;
    for line in data.split(|c| *c == b'\n') {
        if line.is_empty() {
            continue;
        }
        let rec: Record = serde_json::from_slice(line).ok()?;
        match rec.kind.as_str() {
            "w" => {
                w.start = rec.ws;
                w.end = rec.we;
                have = true;
            }
            "g" => w.gaps.push(Gap {
                reason: rec.reason,
                lost: rec.lost,
            }),
            "b" => w.buckets.push(rec),
            _ => {}
        }
    }
    have.then_some(w)
}

fn write_line(buf: &mut Vec<u8>, rec: &Record) -> io::Result<()> {
    serde_json::to_writer(&mut *buf, rec)?;
    buf.push(b'\n');
    Ok(())
}

/// 给早于今天的日文件写 SHA-256 摘要（已有就不重写：文件封存后不再追加，篡改才看得出来）。
fn seal_file(path: &Path) -> io::Result<()> {
    let sum = with_suffix(path, SUM_SUFFIX);
    if fs::metadata(&sum).is_ok() {
        return Ok(());
    }
    let mut h = Sha256::new();
    io::copy(&mut File::open(path)?, &mut h)?;
    let name = path
        .file_name()
        .map(|n| n.to_string_lossy().into_owned())
        .unwrap_or_default();
    let tmp = with_suffix(&sum, ".tmp");
    write_private(
        &tmp,
        format!("{}  {name}\n", hex::encode(h.finalize())).as_bytes(),
    )?;
    fs::rename(&tmp, &sum)
}

pub(super) fn with_suffix(p: &Path, suffix: &str) -> PathBuf {
    let mut s = p.as_os_str().to_owned();
    s.push(suffix);
    PathBuf::from(s)
}

fn write_private(path: &Path, data: &[u8]) -> io::Result<()> {
    let mut opts = OpenOptions::new();
    opts.write(true).create(true).truncate(true);
    private_file(&mut opts);
    opts.open(path)?.write_all(data)
}

/// 新建的文件只有属主可读写（0600）。
fn private_file(opts: &mut OpenOptions) {
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        opts.mode(0o600);
    }
    #[cfg(not(unix))]
    let _ = opts;
}

/// 逐级建目录，新建的只有属主可进（0700）。
fn mkdir_all(dir: &Path) -> io::Result<()> {
    let mut b = fs::DirBuilder::new();
    b.recursive(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::DirBuilderExt;
        b.mode(0o700);
    }
    b.create(dir)
}
