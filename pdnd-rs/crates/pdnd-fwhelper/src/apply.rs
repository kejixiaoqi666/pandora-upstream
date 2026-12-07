//! 助手一次运行：读规则、校验、干跑、应用、写状态与快照（同 Go `fwhelper/apply.go`）。

use std::collections::BTreeSet;
use std::fs::{self, File, OpenOptions};
use std::io::{ErrorKind, Read, Write};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};

use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use time::OffsetDateTime;

use crate::render::{render, render_reset};
use crate::rules::{BadRules, MAX_FILE_BYTES, parse};
use crate::snapshot::Snapshot;

/// 规则文件（节点进程写，助手以 root 读）。
pub const DEFAULT_RULES_FILE: &str = "/var/lib/pandora-native/defense/rules.json";
/// 状态文件（助手写、节点读）。
pub const DEFAULT_STATUS_FILE: &str = "/var/lib/pandora-native/defense/status.json";
/// 助手导出的检测快照（被标记的来源与计数器），节点读它来上报。
pub const DEFAULT_SCANNERS_FILE: &str = "/var/lib/pandora-native/defense/scanners.json";
/// 助手自己的状态目录（节点进程碰不到），存上一份成功应用的规则。
pub const DEFAULT_STATE_DIR: &str = "/var/lib/pandora-native-defense";
const LAST_GOOD_NAME: &str = "last-good.json";

/// 助手对 nft 的全部需求。
pub trait Runner {
    /// 读出内核里已被标记的来源与几个计数器；表不存在时调用方不会调它。
    ///
    /// # Errors
    /// nft 调用或输出解析失败。
    fn snapshot(&self) -> Result<Snapshot, String>;
    /// 干跑：脚本整体能不能被内核接受，不改任何东西（nft -c）。
    ///
    /// # Errors
    /// 脚本不被接受。
    fn check(&self, script: &str) -> Result<(), String>;
    /// 一次事务应用脚本：要么全部生效，要么全部不生效，失败时内核里原有的规则原封不动。
    ///
    /// # Errors
    /// 应用失败。
    fn apply(&self, script: &str) -> Result<(), String>;
    /// 报告防御表现在是否在内核里。
    ///
    /// # Errors
    /// 查询失败（不是「表不存在」）。
    fn table_exists(&self) -> Result<bool, String>;
}

/// 助手每次运行后写下的结果，节点据此回报面板。
/// 从 `seq` 起到 `inputs_sha256` 描述的是内核里现在生效的那份规则；最近一次尝试被拒绝时沿用上一次成功的。
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct Status {
    #[serde(with = "time::serde::rfc3339")]
    pub at: OffsetDateTime,
    /// 最近一次尝试是否成功
    pub ok: bool,
    /// 最近一次尝试的失败原因（成功时为空）
    #[serde(skip_serializing_if = "String::is_empty")]
    pub error: String,
    pub seq: u64,
    /// 这次是否真的改了内核
    pub applied: bool,
    /// rules / last-good
    #[serde(skip_serializing_if = "String::is_empty")]
    pub source: String,
    /// 因集合类型对不上删表重建过（已标记的来源丢了）
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub reset: bool,
    pub enabled: bool,
    #[serde(rename = "served_ports")]
    pub served: usize,
    #[serde(rename = "never_block")]
    pub never: usize,
    pub deny: usize,
    /// 规则文件内容加本机监听端口的摘要：输入没变就不动内核（deny 的剩余时间由内核自己的计时走）。
    #[serde(rename = "inputs_sha256", skip_serializing_if = "String::is_empty")]
    pub inputs: String,
}

impl Default for Status {
    fn default() -> Self {
        Self {
            at: OffsetDateTime::UNIX_EPOCH,
            ok: false,
            error: String::new(),
            seq: 0,
            applied: false,
            source: String::new(),
            reset: false,
            enabled: false,
            served: 0,
            never: 0,
            deny: 0,
            inputs: String::new(),
        }
    }
}

type NowFn = Box<dyn Fn() -> OffsetDateTime>;
type ListenFn = Box<dyn Fn() -> Result<Vec<u16>, String>>;

/// 一次运行所需的全部依赖，便于测试替换。
pub struct Helper {
    pub rules_file: PathBuf,
    pub status_file: PathBuf,
    /// 为 None 时不导出快照。
    pub scanners_file: Option<PathBuf>,
    pub state_dir: PathBuf,
    pub table: String,
    pub runner: Box<dyn Runner>,
    pub now: NowFn,
    /// 本机处于监听状态的 TCP 端口；失败时助手拒绝应用（宁可不动也不能把服务端口漏掉）。
    pub listening: ListenFn,
}

impl Helper {
    /// 读规则文件并应用。规则不合规是预期内的拒绝：写进状态、返回 Ok（内核里原有规则不动）；
    /// 只有写状态文件这类自身故障才返回错误。节点从没写过规则文件、内核里也没有表时安静地返回 Ok(None)。
    ///
    /// # Errors
    /// 写状态文件失败。
    pub fn run(&self) -> Result<Option<Status>, String> {
        let now = (self.now)().to_offset(time::UtcOffset::UTC);
        let prev = self.read_status();
        let last_good = self.state_dir.join(LAST_GOOD_NAME);
        let result = match read_limited(&self.rules_file) {
            Ok(data) => self.apply_bytes(now, &prev, &data, "rules"),
            Err(ReadErr::Io(e)) if e.kind() == ErrorKind::NotFound => {
                // 节点没启用内核层：定时器每分钟都会来，什么都没有时安静地退出，不写状态也不报错
                if matches!(self.runner.table_exists(), Ok(false)) && !last_good.exists() {
                    return Ok(None);
                }
                Err("规则文件不存在".into())
            }
            Err(ReadErr::Io(e)) => Err(format!("读规则文件：{e}")),
            Err(ReadErr::Bad(b)) => Err(format!("读规则文件：{b}")),
        };
        let st = match result {
            Ok(st) => st,
            Err(e) => self.fallback(now, prev, &last_good, e),
        };
        self.write_status(&st)?;
        self.export_snapshot(now);
        Ok(Some(st))
    }

    /// 新规则没换上：状态沿用上一次的描述；内核里没有这张表（开机、被人手工删过）时退回上一份成功应用的规则。
    fn fallback(&self, now: OffsetDateTime, prev: Status, last_good: &Path, err: String) -> Status {
        let mut st = Status {
            at: now,
            ok: false,
            applied: false,
            reset: false,
            error: err.clone(),
            ..prev.clone()
        };
        if matches!(self.runner.table_exists(), Ok(false))
            && let Ok(last) = read_limited(last_good)
            && let Ok(mut fb) = self.apply_bytes(now, &prev, &last, "last-good")
        {
            fb.error = format!("新规则未应用，已退回上一份：{err}");
            fb.ok = false;
            st = fb;
        }
        st
    }

    /// 校验、渲染并应用一份规则。成功返回描述「内核里现在是这份」的状态；失败返回错误，调用方沿用 prev 的描述。
    fn apply_bytes(
        &self,
        now: OffsetDateTime,
        prev: &Status,
        data: &[u8],
        source: &str,
    ) -> Result<Status, String> {
        let mut c = parse(data)
            .and_then(|r| r.compile(now))
            .map_err(|e| e.to_string())?;
        if c.enabled {
            let ports = (self.listening)().map_err(|e| format!("读本机监听端口：{e}"))?;
            c.served = union_ports(&c.served, &ports);
        }
        let mut sum = Sha256::new();
        sum.update(data);
        sum.update(format!("\n{}", go_slice(&c.served)).as_bytes());
        let mut st = Status {
            at: now,
            source: source.into(),
            seq: c.seq,
            enabled: c.enabled,
            inputs: hex::encode(sum.finalize()),
            served: c.served.len(),
            never: c.never4.len() + c.never6.len(),
            deny: c.deny4.len() + c.deny6.len(),
            ..Status::default()
        };
        let exists = self
            .runner
            .table_exists()
            .map_err(|e| format!("查询 nft 表：{e}"))?;
        // prev 描述的是内核里现在的规则（被拒绝的尝试不会改它），输入相同、表也在，就不用再动内核
        if prev.inputs == st.inputs && exists == c.enabled {
            st.ok = true;
            return Ok(st);
        }
        let mut script = render(&c, &self.table);
        if let Err(e) = self.runner.check(&script) {
            // 已有的表和这一版助手的集合定义对不上：只在整体重建能通过干跑时才重建
            let reset = render_reset(&c, &self.table);
            if self.runner.check(&reset).is_err() {
                return Err(format!("nft 干跑失败：{e}"));
            }
            script = reset;
            st.reset = true;
        }
        self.runner
            .apply(&script)
            .map_err(|e| format!("nft 应用失败（内核里原有规则未变）：{e}"))?;
        st.ok = true;
        st.applied = true;
        if source == "rules" {
            // 内核已经换成了新规则；存不下 last-good 只影响以后的回退，记在状态里，不当作应用失败
            if let Err(e) = write_file_atomic(&self.state_dir.join(LAST_GOOD_NAME), data, 0o600) {
                st.error = format!("保存上一份成功规则失败：{e}");
            }
        }
        Ok(st)
    }

    fn read_status(&self) -> Status {
        read_limited(&self.status_file)
            .ok()
            .and_then(|d| serde_json::from_slice(&d).ok())
            .unwrap_or_default()
    }

    fn write_status(&self, st: &Status) -> Result<(), String> {
        let mut data = serde_json::to_vec(st).map_err(|e| e.to_string())?;
        data.push(b'\n');
        // 状态不含机密，节点（pandora 用户）要读，所以 0644；助手的 UMask 是 0077，不显式设置会读不了
        write_file_atomic(&self.status_file, &data, 0o644).map_err(|e| e.to_string())
    }

    /// 把快照写到 `scanners_file`。表不在就删掉旧文件（节点据此知道内核层没在跑）；读快照失败只保留旧文件，
    /// 文件里的 at 会越来越旧，节点据此判定过期——快照坏了不能让规则应用的结果也跟着报错。
    fn export_snapshot(&self, now: OffsetDateTime) {
        let Some(path) = &self.scanners_file else {
            return;
        };
        match self.runner.table_exists() {
            Err(_) => {}
            Ok(false) => {
                let _ = fs::remove_file(path);
            }
            Ok(true) => {
                if let Ok(mut snap) = self.runner.snapshot() {
                    snap.at = now;
                    if let Ok(mut data) = serde_json::to_vec(&snap) {
                        data.push(b'\n');
                        let _ = write_file_atomic(path, &data, 0o644);
                    }
                }
            }
        }
    }
}

/// Go `fmt.Sprintf("%v", []uint16{...})` 的写法：`[1 2 3]`。
fn go_slice(ports: &[u16]) -> String {
    let items: Vec<String> = ports.iter().map(u16::to_string).collect();
    format!("[{}]", items.join(" "))
}

/// 两组端口的并集，去掉 0，升序。
pub(crate) fn union_ports(a: &[u16], b: &[u16]) -> Vec<u16> {
    let mut set: BTreeSet<u16> = a.iter().chain(b).copied().collect();
    set.remove(&0);
    set.into_iter().collect()
}

enum ReadErr {
    Io(std::io::Error),
    Bad(BadRules),
}

fn read_limited(path: &Path) -> Result<Vec<u8>, ReadErr> {
    let f = File::open(path).map_err(ReadErr::Io)?;
    let mut data = Vec::new();
    f.take(MAX_FILE_BYTES as u64 + 1)
        .read_to_end(&mut data)
        .map_err(ReadErr::Io)?;
    if data.len() > MAX_FILE_BYTES {
        return Err(ReadErr::Bad(BadRules(format!(
            "规则文件超过 {MAX_FILE_BYTES} 字节"
        ))));
    }
    Ok(data)
}

static TMP_SEQ: AtomicU64 = AtomicU64::new(0);

/// 同目录临时文件、设权限、落盘、改名。不建目录：规则与状态所在目录归 pandora 用户，root 建出来节点就写不进去了。
pub fn write_file_atomic(path: &Path, data: &[u8], mode: u32) -> std::io::Result<()> {
    let dir = path.parent().unwrap_or(Path::new("."));
    let name = format!(
        ".tmp-{}-{}",
        std::process::id(),
        TMP_SEQ.fetch_add(1, Ordering::Relaxed)
    );
    let tmp = dir.join(name);
    let result = (|| {
        let mut f = OpenOptions::new().write(true).create_new(true).open(&tmp)?;
        f.write_all(data)?;
        set_mode(&f, mode)?;
        f.sync_all()?;
        drop(f);
        fs::rename(&tmp, path)
    })();
    if result.is_err() {
        let _ = fs::remove_file(&tmp);
    }
    result
}

#[cfg(unix)]
fn set_mode(f: &File, mode: u32) -> std::io::Result<()> {
    use std::os::unix::fs::PermissionsExt;
    f.set_permissions(fs::Permissions::from_mode(mode))
}

#[cfg(not(unix))]
fn set_mode(_f: &File, _mode: u32) -> std::io::Result<()> {
    Ok(())
}
