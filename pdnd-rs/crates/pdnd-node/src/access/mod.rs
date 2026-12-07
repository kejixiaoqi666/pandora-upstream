//! 访问留证（Go `pdnd/access`，docs/pdnd-access-log.md）：记各账号的访问并按时间窗落盘，供面板追根溯源。
//!
//! 铁律同 Go：
//! 1. 不影响转发：转发路径只做一次读时钟加一次非阻塞入队（[`Recorder::record`]），聚合、落盘都在独立线程里。
//! 2. 不省略：节点不合并目标、不按上限丢桶；内存到阈值就提前封存。仅有的丢失（队列瞬时满、写不下盘）都写成「缺口」。
//! 3. 节点只记事实，判断与报告在面板。
//!
//! 文件格式、目录、JSON 键、游标与 Go 版完全一致，两版可互换：`<根>/<面板>/<UTC 日期>.ndjson.gz`，
//! 每个窗口追加一个 gzip 成员；早于今天的日文件旁边写 sha256sum 格式的 `.sum`。

mod recorder;
mod store;

use std::io;
use std::net::IpAddr;
use std::path::Path;
use std::sync::Arc;

use serde::{Deserialize, Serialize};

pub use recorder::{Clock, Recorder, Runner, start, start_with_clock};

/// 缺省值与硬上限（同 Go）。
pub const DEFAULT_WINDOW_SECONDS: i64 = 300;
pub const DEFAULT_RETENTION_DAYS: i64 = 30;
pub const DEFAULT_MAX_BYTES: i64 = 2 << 30;
pub const DEFAULT_SEAL_BUCKETS: i64 = 10_000;
/// 封存阈值的上限：一个窗口的桶数不超过它，一份上报才装得下整个窗口（窗口不拆）。
pub const MAX_SEAL_BUCKETS: i64 = 10_000;
pub const DEFAULT_QUEUE_SIZE: i64 = 65_536;
pub const DEFAULT_MAX_PENDING: i64 = 200_000;
/// 单面板部署（入站标签没有面板前缀）的目录名。
pub const DEFAULT_PANEL: &str = "default";

/// 缺口的原因（同 Go）。
pub const GAP_QUEUE_FULL: &str = "queue_full";
pub const GAP_DISK_ERROR: &str = "disk_error";
pub const GAP_DISK_FULL: &str = "disk_full";

/// 本机配置（Go 与 config.json 同目录的 access.json）。缺省关闭。
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Config {
    pub enabled: bool,
    /// 留证目录；空则用状态目录下的 access/。
    pub dir: String,
    pub window_seconds: i64,
    pub retention_days: i64,
    pub max_bytes: i64,
    pub seal_buckets: i64,
    pub queue_size: i64,
    pub max_pending_buckets: i64,
}

impl Config {
    /// 读 `path` 处的配置：文件不存在是关闭的缺省配置；文件坏了报错（调用方记日志并保持关闭）。
    pub fn load(path: &Path) -> Result<Config, String> {
        let raw = match std::fs::read(path) {
            Ok(r) => r,
            Err(e) if e.kind() == io::ErrorKind::NotFound => return Ok(Config::default()),
            Err(e) => return Err(e.to_string()),
        };
        let c: Config = serde_json::from_slice(&raw).map_err(|e| format!("access.json: {e}"))?;
        c.normalized()
    }

    /// 补缺省值并查范围，报错文字同 Go。
    pub fn normalized(mut self) -> Result<Config, String> {
        if self.window_seconds == 0 {
            self.window_seconds = DEFAULT_WINDOW_SECONDS;
        }
        if !(60..=3600).contains(&self.window_seconds) {
            return Err(format!(
                "access.json: window_seconds {} out of range [60, 3600]",
                self.window_seconds
            ));
        }
        if self.retention_days == 0 {
            self.retention_days = DEFAULT_RETENTION_DAYS;
        }
        if !(1..=365).contains(&self.retention_days) {
            return Err(format!(
                "access.json: retention_days {} out of range [1, 365]",
                self.retention_days
            ));
        }
        if self.max_bytes == 0 {
            self.max_bytes = DEFAULT_MAX_BYTES;
        }
        if self.max_bytes < 1 << 20 {
            return Err(format!(
                "access.json: max_bytes {} below 1 MiB",
                self.max_bytes
            ));
        }
        if self.seal_buckets == 0 {
            self.seal_buckets = DEFAULT_SEAL_BUCKETS;
        }
        if !(1..=MAX_SEAL_BUCKETS).contains(&self.seal_buckets) {
            return Err(format!(
                "access.json: seal_buckets {} out of range [1, {MAX_SEAL_BUCKETS}]",
                self.seal_buckets
            ));
        }
        if self.queue_size == 0 {
            self.queue_size = DEFAULT_QUEUE_SIZE;
        }
        if self.queue_size < 1 {
            return Err(format!(
                "access.json: queue_size {} must be positive",
                self.queue_size
            ));
        }
        if self.max_pending_buckets == 0 {
            self.max_pending_buckets = DEFAULT_MAX_PENDING;
        }
        if self.max_pending_buckets < 1 {
            return Err(format!(
                "access.json: max_pending_buckets {} must be positive",
                self.max_pending_buckets
            ));
        }
        Ok(self)
    }

    fn window_ms(&self) -> i64 {
        self.window_seconds * 1000
    }
}

/// 一个访问桶的键。账号号小于等于 0 表示账号未知，不记录。
#[derive(Clone, Debug, PartialEq, Eq, Hash)]
pub struct Key {
    pub user_id: i64,
    /// 来源 IP（完整地址，不并 /64）。
    pub src: IpAddr,
    /// 完整入站标签，多面板时带面板前缀（落盘时拆开）。
    pub inbound: Arc<str>,
    /// 目标域名（小写）；没有域名时是目标 IP 的文本。
    pub host: String,
    pub port: u16,
    pub network: &'static str,
}

/// 落盘的一行：桶（k = "b"）或缺口（k = "g"）。panel 只用来分目录，不写进文件。键名与省略规则同 Go。
#[derive(Clone, Debug, Default, PartialEq, Serialize, Deserialize)]
#[serde(default)]
pub struct Record {
    #[serde(skip)]
    pub panel: String,
    #[serde(rename = "k")]
    pub kind: String,
    pub ws: i64,
    pub we: i64,
    #[serde(skip_serializing_if = "zero_i64")]
    pub first: i64,
    #[serde(skip_serializing_if = "zero_i64")]
    pub last: i64,
    #[serde(skip_serializing_if = "zero_i64")]
    pub uid: i64,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub src: String,
    #[serde(rename = "in", skip_serializing_if = "String::is_empty")]
    pub inbound: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub dst: String,
    #[serde(skip_serializing_if = "zero_u16")]
    pub port: u16,
    #[serde(rename = "net", skip_serializing_if = "String::is_empty")]
    pub network: String,
    #[serde(skip_serializing_if = "zero_u32")]
    pub conns: u32,
    #[serde(skip_serializing_if = "zero_u32")]
    pub fail: u32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub reason: String,
    #[serde(skip_serializing_if = "zero_u64")]
    pub lost: u64,
}

fn zero_i64(v: &i64) -> bool {
    *v == 0
}
fn zero_u16(v: &u16) -> bool {
    *v == 0
}
fn zero_u32(v: &u32) -> bool {
    *v == 0
}
fn zero_u64(v: &u64) -> bool {
    *v == 0
}

/// 一段记录不完整的说明：lost 是少记的连接次数。
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Gap {
    pub reason: String,
    pub lost: u64,
}

/// 自进程启动起的累计计数，也是记录器的健康状态（上报面板用）。
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Stats {
    pub queued: u64,
    pub lost_queue_full: u64,
    pub lost_disk: u64,
    pub windows_written: u64,
    pub write_errors: u64,
    pub pending_buckets: i64,
    pub pruned_files: u64,
    pub read_errors: u64,
}

/// 一个面板目录里「已确认交付到哪里」：只由 ack 推进；丢了或回退只会让窗口重发（面板按窗口起止去重）。
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct Cursor {
    /// 最后一个已确认窗口的结束时刻（unix 毫秒）。
    pub through: i64,
    /// 所在日文件（UTC 日期）。
    pub day: String,
    /// 该日文件里最后一个已确认窗口之后的字节位置。
    pub off: i64,
}

/// 从文件里读出的一个窗口。
#[derive(Clone, Debug, Default, PartialEq)]
pub struct WindowData {
    pub start: i64,
    pub end: i64,
    pub buckets: Vec<Record>,
    pub gaps: Vec<Gap>,
}

/// 一批待交付的窗口；cursor 是交付这批之后的游标，确认后交回 ack。
#[derive(Clone, Debug, Default, PartialEq)]
pub struct Pending {
    pub windows: Vec<WindowData>,
    pub cursor: Cursor,
}

/// 把完整入站标签拆成（面板目录名, 面板自己的标签）：多面板时标签带「8 位小写十六进制 + 斜杠」前缀。
pub fn panel_of(tag: &str) -> (&str, &str) {
    let b = tag.as_bytes();
    if b.len() > 9
        && b[8] == b'/'
        && b[..8]
            .iter()
            .all(|c| matches!(c, b'0'..=b'9' | b'a'..=b'f'))
    {
        return (&tag[..8], &tag[9..]);
    }
    (DEFAULT_PANEL, tag)
}

/// 当前 unix 毫秒。
pub fn now_ms() -> i64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.as_millis() as i64)
        .unwrap_or(0)
}

const DAY_MS: i64 = 86_400_000;

/// unix 毫秒所在的 UTC 日期（YYYY-MM-DD）。
fn day_of(ms: i64) -> String {
    let (y, m, d) = civil_from_days(ms.div_euclid(DAY_MS));
    format!("{y:04}-{m:02}-{d:02}")
}

/// YYYY-MM-DD 转成自 1970-01-01 起的天数；格式不对返回 None。
fn parse_day(s: &str) -> Option<i64> {
    let b = s.as_bytes();
    let shape_ok = b.len() == 10
        && b.iter().enumerate().all(|(i, c)| match i {
            4 | 7 => *c == b'-',
            _ => c.is_ascii_digit(),
        });
    if !shape_ok {
        return None;
    }
    let y: i64 = s[..4].parse().ok()?;
    let m: i64 = s[5..7].parse().ok()?;
    let d: i64 = s[8..].parse().ok()?;
    let days = days_from_civil(y, m, d);
    // 回转一遍核对（挡住 2 月 30 日这类不存在的日期）
    (civil_from_days(days) == (y, m, d)).then_some(days)
}

// 公历与天数互转（Howard Hinnant 的算法）。
fn days_from_civil(y: i64, m: i64, d: i64) -> i64 {
    let y = if m <= 2 { y - 1 } else { y };
    let era = y.div_euclid(400);
    let yoe = y - era * 400;
    let mp = (m + 9) % 12;
    let doy = (153 * mp + 2) / 5 + d - 1;
    let doe = yoe * 365 + yoe / 4 - yoe / 100 + doy;
    era * 146_097 + doe - 719_468
}

fn civil_from_days(z: i64) -> (i64, i64, i64) {
    let z = z + 719_468;
    let era = z.div_euclid(146_097);
    let doe = z - era * 146_097;
    let yoe = (doe - doe / 1460 + doe / 36_524 - doe / 146_096) / 365;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let d = doy - (153 * mp + 2) / 5 + 1;
    let m = if mp < 10 { mp + 3 } else { mp - 9 };
    (
        if m <= 2 {
            yoe + era * 400 + 1
        } else {
            yoe + era * 400
        },
        m,
        d,
    )
}

#[cfg(test)]
mod tests;
#[cfg(test)]
mod upload_tests;
