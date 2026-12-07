//! 访问留证测试（照 Go `access_test.go`）：聚合线程不起，测试里直接调 drain / build / seal（单线程、确定性）。

use std::fs;
use std::io::Read;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicI64, Ordering};
use std::sync::{Arc, mpsc};
use std::time::Duration;

use flate2::read::MultiGzDecoder;
use serde_json::Value;
use sha2::{Digest, Sha256};

use super::recorder::{Agg, Window, new_parts, next_boundary};
use super::store::{FILE_SUFFIX, SUM_SUFFIX, with_suffix};
use super::*;

pub(super) const MIN: i64 = 60_000;
/// 2026-11-04 10:00 UTC。
pub(super) const EPOCH: i64 = 1_793_786_400_000;

/// UTC 时刻的 unix 毫秒。
pub(super) fn at(y: i64, m: i64, d: i64, h: i64, min: i64) -> i64 {
    days_from_civil(y, m, d) * DAY_MS + h * 3_600_000 + min * MIN
}

pub(super) struct Rig {
    pub(super) rec: Arc<Recorder>,
    pub(super) agg: Agg,
    clk: Arc<AtomicI64>,
    pub(super) root: PathBuf,
    _dir: tempfile::TempDir,
}

/// 建一个用假时钟的记录器（不起聚合线程）。
pub(super) fn new_rec(cfg: Config) -> Rig {
    let dir = tempfile::tempdir().unwrap();
    let root = dir.path().join("access");
    let clk = Arc::new(AtomicI64::new(EPOCH));
    let c = clk.clone();
    let (rec, agg) = new_parts(
        cfg,
        root.clone(),
        Arc::new(move || c.load(Ordering::SeqCst)),
    )
    .unwrap();
    Rig {
        rec,
        agg,
        clk,
        root,
        _dir: dir,
    }
}

impl Rig {
    /// 把队列里的事件并进桶并封存落盘。
    pub(super) fn seal_now(&mut self, end: i64) {
        self.agg.drain();
        self.agg.seal(end);
    }

    fn build_now(&mut self, end: i64) -> Window {
        self.agg.drain();
        self.agg.build(end)
    }

    fn advance(&self, ms: i64) {
        self.clk.fetch_add(ms, Ordering::SeqCst);
    }

    pub(super) fn set(&self, ms: i64) {
        self.clk.store(ms, Ordering::SeqCst);
    }

    pub(super) fn day_file(&self, panel: &str, day: &str) -> PathBuf {
        self.root.join(panel).join(format!("{day}{FILE_SUFFIX}"))
    }
}

pub(super) fn key(uid: i64, host: &str) -> Key {
    Key {
        user_id: uid,
        src: "203.0.113.7".parse().unwrap(),
        inbound: Arc::from("in-1"),
        host: host.into(),
        port: 443,
        network: "tcp",
    }
}

/// 读一个日文件的全部行（多个 gzip 成员连着读）。
fn read_all(path: &Path) -> Vec<Value> {
    let mut s = String::new();
    MultiGzDecoder::new(fs::File::open(path).unwrap())
        .read_to_string(&mut s)
        .unwrap();
    s.lines()
        .map(|l| serde_json::from_str(l).unwrap_or_else(|e| panic!("坏行 {l:?}: {e}")))
        .collect()
}

fn day_files_in(dir: &Path) -> Vec<PathBuf> {
    let mut out: Vec<PathBuf> = fs::read_dir(dir)
        .unwrap()
        .flatten()
        .map(|e| e.path())
        .filter(|p| p.to_string_lossy().ends_with(FILE_SUFFIX))
        .collect();
    out.sort();
    out
}

fn write_day(root: &Path, panel: &str, day: &str, size: usize) -> PathBuf {
    let dir = root.join(panel);
    fs::create_dir_all(&dir).unwrap();
    let p = dir.join(format!("{day}{FILE_SUFFIX}"));
    fs::write(&p, vec![b'x'; size]).unwrap();
    p
}

/// 停聚合线程，5 秒内没停下算失败。
fn stop_within(runner: Runner) {
    let (tx, rx) = mpsc::channel();
    std::thread::spawn(move || {
        runner.stop();
        let _ = tx.send(());
    });
    rx.recv_timeout(Duration::from_secs(5))
        .expect("聚合线程没有在停止后退出");
}

#[test]
fn days_and_window_boundaries() {
    assert_eq!(at(2026, 11, 4, 10, 0), EPOCH);
    assert_eq!(day_of(EPOCH), "2026-11-04");
    assert_eq!(day_of(0), "1970-01-01");
    assert_eq!(day_of(-1), "1969-12-31");
    assert_eq!(parse_day("2026-11-04"), Some(EPOCH.div_euclid(DAY_MS)));
    assert_eq!(parse_day("2024-02-29"), Some(days_from_civil(2024, 2, 29)));
    for bad in [
        "2026-02-30",
        "2026-13-01",
        "2026-+1-04",
        "2026-1-04",
        "20261104xx",
        "",
    ] {
        assert_eq!(parse_day(bad), None, "{bad}");
    }
    // 窗口边界同 Go 的 Truncate：恰在边界上取下一个；不能整除一天的窗口按 Go 零时刻对齐
    assert_eq!(next_boundary(EPOCH, 5 * MIN), EPOCH + 5 * MIN);
    assert_eq!(next_boundary(EPOCH + 150_000, 5 * MIN), EPOCH + 5 * MIN);
    assert_eq!(next_boundary(0, 7 * MIN), 6 * MIN);
}

#[test]
fn unknown_user_is_noop() {
    let mut r = new_rec(Config::default());
    r.rec.record(key(0, "a.example"), false);
    r.rec.record(key(-5, "a.example"), false);
    let w = r.build_now(EPOCH + MIN);
    assert!(
        w.records.is_empty() && w.gaps.is_empty(),
        "账号未知不该记录: {w:?}"
    );
}

#[test]
fn aggregates_same_key() {
    let mut r = new_rec(Config::default());
    r.rec.record(key(7, "a.example"), false);
    r.advance(30_000);
    r.rec.record(key(7, "a.example"), true);
    r.advance(30_000);
    r.rec.record(key(7, "b.example"), false);
    let w = r.build_now(EPOCH + 5 * MIN);
    assert_eq!(w.records.len(), 2, "{:?}", w.records);
    let a = &w.records[0];
    assert_eq!(
        (a.dst.as_str(), a.conns, a.fail, a.first, a.last),
        ("a.example", 2, 1, EPOCH, EPOCH + 30_000)
    );
    assert_eq!(
        (a.uid, a.src.as_str(), a.inbound.as_str(), a.port),
        (7, "203.0.113.7", "in-1", 443)
    );
    assert_eq!(
        (a.network.as_str(), a.panel.as_str(), a.kind.as_str()),
        ("tcp", DEFAULT_PANEL, "b")
    );
    assert_eq!((a.ws, a.we), (EPOCH, EPOCH + 5 * MIN));
}

/// 不省略：同一账号 2000 个不同目标全部各自成桶，没有「其他」桶、没有丢弃。
#[test]
fn nothing_is_merged_or_dropped() {
    let mut r = new_rec(Config {
        seal_buckets: MAX_SEAL_BUCKETS,
        queue_size: 4096,
        ..Config::default()
    });
    for i in 0..2000 {
        r.rec.record(key(9, &format!("h{i}.example")), false);
    }
    let w = r.build_now(EPOCH + MIN);
    assert_eq!((w.records.len(), w.gaps.len()), (2000, 0));
    assert!(w.records.iter().all(|x| x.dst != "*" && x.conns == 1));
}

/// 队列满：转发路径不等待，少记的次数写成缺口。
#[test]
fn queue_full_becomes_gap() {
    let mut r = new_rec(Config {
        queue_size: 2,
        ..Config::default()
    });
    for i in 0..5 {
        r.rec.record(key(1, &format!("h{i}")), false);
    }
    let st = r.rec.stats();
    assert_eq!((st.queued, st.lost_queue_full), (2, 3));
    let w = r.build_now(EPOCH + MIN);
    assert_eq!(w.records.len(), 2);
    assert_eq!(
        w.gaps,
        vec![Gap {
            reason: GAP_QUEUE_FULL.into(),
            lost: 3
        }]
    );
    let w2 = r.build_now(EPOCH + 2 * MIN);
    assert!(w2.gaps.is_empty(), "缺口计数封存后应清零: {:?}", w2.gaps);
}

/// 转发路径绝不等待：没有消费者、队列只有 1，十万次 record 也在瞬间返回。
#[test]
fn record_never_blocks() {
    let r = new_rec(Config {
        queue_size: 1,
        ..Config::default()
    });
    let rec = r.rec.clone();
    let (tx, rx) = mpsc::channel();
    std::thread::spawn(move || {
        for _ in 0..100_000 {
            rec.record(key(1, "a"), false);
        }
        let _ = tx.send(());
    });
    rx.recv_timeout(Duration::from_secs(5))
        .expect("record 阻塞了");
    let st = r.rec.stats();
    assert_eq!((st.queued, st.lost_queue_full), (1, 99_999));
}

/// 内存到阈值提前封存：25 个不同键、阈值 10，一个都不少地落盘，且窗口被切成多段。
#[test]
fn early_seal_keeps_everything() {
    let dir = tempfile::tempdir().unwrap();
    let root = dir.path().join("access");
    let (rec, runner) = start(
        Config {
            seal_buckets: 10,
            ..Config::default()
        },
        root.clone(),
    )
    .unwrap();
    for i in 0..25 {
        rec.record(key(3, &format!("h{i:02}")), false);
    }
    stop_within(runner);
    let files = day_files_in(&root.join(DEFAULT_PANEL));
    assert_eq!(files.len(), 1, "{files:?}");
    let lines = read_all(&files[0]);
    let count = |k: &str| lines.iter().filter(|l| l["k"] == k).count();
    assert_eq!(count("b"), 25);
    assert!(count("w") >= 3, "窗口 {}（想要至少 3）", count("w"));
}

/// 并发：每一次入队的连接都进了文件，入队数 + 队列满数 = 总次数。
#[test]
fn concurrent_record_accounts_for_every_call() {
    let dir = tempfile::tempdir().unwrap();
    let root = dir.path().join("access");
    let (rec, runner) = start(
        Config {
            queue_size: 1024,
            ..Config::default()
        },
        root.clone(),
    )
    .unwrap();
    let workers: Vec<_> = (0..8i64)
        .map(|g| {
            let rec = rec.clone();
            std::thread::spawn(move || {
                for i in 0..1000 {
                    rec.record(key(g % 4 + 1, &format!("h{}", i % 10)), i % 50 == 0);
                }
            })
        })
        .collect();
    for w in workers {
        w.join().unwrap();
    }
    stop_within(runner);
    let st = rec.stats();
    assert_eq!(st.queued + st.lost_queue_full, 8000);
    let (mut conns, mut lost) = (0u64, 0u64);
    for f in day_files_in(&root.join(DEFAULT_PANEL)) {
        for l in read_all(&f) {
            if l["k"] == "b" {
                conns += l["conns"].as_u64().unwrap();
            }
            if l["k"] == "g" {
                lost += l["lost"].as_u64().unwrap();
            }
        }
    }
    assert_eq!((conns, lost), (st.queued, st.lost_queue_full));
}

#[test]
fn panel_of_splits_scoped_tags() {
    for (tag, panel, inbound) in [
        ("in-1", DEFAULT_PANEL, "in-1"),
        ("0a1b2c3d/node-9", "0a1b2c3d", "node-9"),
        ("0A1B2C3D/node-9", DEFAULT_PANEL, "0A1B2C3D/node-9"), // 前缀是小写十六进制
        ("0a1b2c3d/", DEFAULT_PANEL, "0a1b2c3d/"),
        ("short/x", DEFAULT_PANEL, "short/x"),
    ] {
        assert_eq!(panel_of(tag), (panel, inbound), "{tag}");
    }
}

#[test]
fn write_appends_members_and_splits_panels() {
    let mut r = new_rec(Config::default());
    let ka = Key {
        user_id: 1,
        src: "198.51.100.1".parse().unwrap(),
        inbound: Arc::from("aaaaaaaa/node-1"),
        host: "x.example".into(),
        port: 443,
        network: "tcp",
    };
    let kb = Key {
        user_id: 2,
        src: "198.51.100.2".parse().unwrap(),
        inbound: Arc::from("bbbbbbbb/node-1"),
        host: "y.example".into(),
        port: 80,
        network: "udp",
    };
    r.rec.record(ka.clone(), false);
    r.rec.record(kb, true);
    r.seal_now(EPOCH + 5 * MIN);
    r.rec.record(ka, false);
    r.seal_now(EPOCH + 10 * MIN);

    // 每个窗口一行窗口头 + 一行桶，两个窗口共 4 行（两个 gzip 成员连读）
    let a = read_all(&r.day_file("aaaaaaaa", "2026-11-04"));
    assert_eq!(a.len(), 4, "{a:?}");
    assert_eq!(
        (&a[0]["k"], &a[1]["k"]),
        (&Value::from("w"), &Value::from("b"))
    );
    assert_eq!(
        (&a[1]["in"], &a[1]["uid"]),
        (&Value::from("node-1"), &Value::from(1))
    );
    let b = read_all(&r.day_file("bbbbbbbb", "2026-11-04"));
    assert_eq!(b.len(), 2, "{b:?}");
    assert_eq!(
        (&b[1]["dst"], &b[1]["fail"], &b[1]["net"]),
        (
            &Value::from("y.example"),
            &Value::from(1),
            &Value::from("udp")
        )
    );
    assert!(
        a.iter().all(|l| l["uid"] != 2),
        "别的面板的账号出现在这个面板的目录里"
    );
    let st = r.rec.stats();
    assert_eq!((st.windows_written, st.write_errors), (3, 0));
}

/// 缺口写进每个有数据的面板（不带账号信息）；窗口里没有桶时写进所有已有的面板目录。
#[test]
fn gap_is_written_to_panels() {
    let mut r = new_rec(Config {
        queue_size: 1,
        ..Config::default()
    });
    let ka = Key {
        user_id: 1,
        src: "198.51.100.1".parse().unwrap(),
        inbound: Arc::from("aaaaaaaa/n"),
        host: "x".into(),
        port: 1,
        network: "tcp",
    };
    r.rec.record(ka.clone(), false);
    r.rec.record(ka.clone(), false); // 队列只有 1：这条记缺口
    r.seal_now(EPOCH + MIN);
    let lines = read_all(&r.day_file("aaaaaaaa", "2026-11-04"));
    assert_eq!(lines.len(), 3, "{lines:?}");
    assert_eq!(lines[1]["k"], "g");
    assert_eq!(lines[1]["reason"], GAP_QUEUE_FULL);
    assert_eq!(lines[1]["lost"], 1);
    assert!(lines[1].get("uid").is_none(), "缺口行不带账号信息");
    // 只有缺口的窗口：写进已有的面板目录
    r.rec.record(ka.clone(), false);
    r.rec.record(ka, false);
    r.agg.drain();
    r.agg.buckets.clear(); // 模拟这个窗口里没有桶，只剩缺口
    r.agg.seal(EPOCH + 2 * MIN);
    let lines = read_all(&r.day_file("aaaaaaaa", "2026-11-04"));
    assert_eq!(lines.len(), 5, "只有缺口的窗口没写进已有目录: {lines:?}");
    assert_eq!(lines[4]["k"], "g");
}

#[cfg(unix)]
#[test]
fn file_permissions() {
    use std::os::unix::fs::PermissionsExt;
    let mut r = new_rec(Config::default());
    r.rec.record(key(1, "a"), false);
    r.seal_now(EPOCH + 5 * MIN);
    let mode = |p: &Path| fs::metadata(p).unwrap().permissions().mode() & 0o777;
    assert_eq!(mode(&r.root), 0o700);
    assert_eq!(mode(&r.root.join(DEFAULT_PANEL)), 0o700);
    assert_eq!(mode(&r.day_file(DEFAULT_PANEL, "2026-11-04")), 0o600);
}

#[test]
fn midnight_window_belongs_to_previous_day() {
    let mut r = new_rec(Config::default());
    r.agg.win_start = at(2026, 11, 4, 23, 55);
    r.rec.record(key(1, "a"), false);
    r.seal_now(at(2026, 11, 5, 0, 0));
    assert!(
        r.day_file(DEFAULT_PANEL, "2026-11-04").exists(),
        "零点结束的窗口应归前一天"
    );
    assert!(
        !r.day_file(DEFAULT_PANEL, "2026-11-05").exists(),
        "不该产生后一天的文件"
    );
}

#[test]
fn housekeep_seals_and_retains_by_age_only() {
    let r = new_rec(Config {
        retention_days: 3,
        max_bytes: 1 << 20,
        ..Config::default()
    });
    let old = write_day(&r.root, DEFAULT_PANEL, "2026-10-20", 10); // 超过保留期
    let edge = write_day(&r.root, DEFAULT_PANEL, "2026-11-01", 100); // 保留期内（11-04 往前 3 天含 11-01）
    let yest = write_day(&r.root, DEFAULT_PANEL, "2026-11-03", 2 << 20); // 昨天：封存；即使总量超过上限也不删
    let today = write_day(&r.root, DEFAULT_PANEL, "2026-11-04", 100); // 今天：不动
    r.rec.store.housekeep(EPOCH);
    assert!(
        !old.exists() && !with_suffix(&old, SUM_SUFFIX).exists(),
        "超过保留期的文件没删"
    );
    assert!(
        edge.exists() && yest.exists() && today.exists(),
        "保留期内的文件被误删（总量超限不该删已有证据）"
    );
    assert!(
        !with_suffix(&today, SUM_SUFFIX).exists(),
        "今天的文件不该封存"
    );
    // 摘要是 sha256sum 格式，内容与文件一致
    let sum_path = with_suffix(&yest, SUM_SUFFIX);
    let sum = fs::read_to_string(&sum_path).unwrap();
    let want = format!(
        "{}  2026-11-03{FILE_SUFFIX}\n",
        hex::encode(Sha256::digest(fs::read(&yest).unwrap()))
    );
    assert_eq!(sum, want);
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let mode = fs::metadata(&sum_path).unwrap().permissions().mode() & 0o777;
        assert_eq!(mode, 0o600);
    }
    assert_eq!(r.rec.stats().pruned_files, 1);
    // 封存后不重写摘要：改动文件，摘要不跟着变，篡改才看得出来
    fs::write(&yest, b"tampered").unwrap();
    r.rec.store.housekeep(EPOCH);
    assert_eq!(
        fs::read_to_string(&sum_path).unwrap(),
        sum,
        "已封存的摘要被重写，篡改就看不出来了"
    );
}

/// 目录满：写入被拒、窗口留在暂存里、不删已有证据；腾出空间后下一次补写，一条不少。
#[test]
fn disk_full_keeps_windows_pending_then_catches_up() {
    let mut r = new_rec(Config {
        max_bytes: 1 << 20,
        ..Config::default()
    });
    let filler = write_day(&r.root, DEFAULT_PANEL, "2026-11-01", 1 << 20); // 已经把上限用满
    r.rec.record(key(1, "a"), false);
    r.seal_now(EPOCH + MIN);
    assert!(
        r.rec.store.disk_full.load(Ordering::Relaxed),
        "目录满应拒写"
    );
    assert_eq!((r.agg.backlog.len(), r.rec.stats().pending_buckets), (1, 1));
    assert!(filler.exists(), "目录满不该删已有证据");
    r.rec.record(key(2, "b"), false);
    r.seal_now(EPOCH + 2 * MIN);
    assert_eq!(r.agg.backlog.len(), 2, "第二个窗口也应暂存");
    // 运维腾出空间
    fs::remove_file(&filler).unwrap();
    r.seal_now(EPOCH + 3 * MIN);
    assert!(r.agg.backlog.is_empty(), "腾出空间后应补写完");
    assert!(!r.rec.store.disk_full.load(Ordering::Relaxed));
    assert_eq!(r.rec.stats().pending_buckets, 0);
    let uids: Vec<i64> = read_all(&r.day_file(DEFAULT_PANEL, "2026-11-04"))
        .iter()
        .filter(|l| l["k"] == "b")
        .map(|l| l["uid"].as_i64().unwrap())
        .collect();
    assert_eq!(uids, vec![1, 2], "补写的顺序或内容不对");
}

/// 暂存超过上限：最旧的窗口改记缺口（连接次数照实写），不静默。
#[test]
fn pending_overflow_becomes_gap() {
    let mut r = new_rec(Config {
        max_bytes: 1 << 20,
        max_pending_buckets: 2,
        ..Config::default()
    });
    write_day(&r.root, DEFAULT_PANEL, "2026-11-01", 1 << 20);
    for i in 1..=3 {
        r.rec.record(key(i, "a"), false);
        r.rec.record(key(i, "a"), false);
        r.seal_now(EPOCH + i * MIN);
    }
    // 三个窗口各 1 个桶、2 次连接；暂存上限 2 个桶 → 最旧的窗口改记缺口
    assert_eq!(r.agg.backlog.len(), 3);
    assert!(r.agg.backlog[0].records.is_empty());
    assert_eq!(
        r.agg.backlog[0].gaps,
        vec![Gap {
            reason: GAP_DISK_FULL.into(),
            lost: 2
        }]
    );
    let st = r.rec.stats();
    assert_eq!((st.lost_disk, st.pending_buckets), (2, 2));
}

#[test]
fn run_writes_final_window_on_stop() {
    let dir = tempfile::tempdir().unwrap();
    let root = dir.path().join("access");
    let (rec, runner) = start(Config::default(), root.clone()).unwrap();
    rec.record(key(5, "z.example"), false);
    stop_within(runner);
    let files = day_files_in(&root.join(DEFAULT_PANEL));
    assert_eq!(files.len(), 1, "{files:?}");
    let lines = read_all(&files[0]);
    assert_eq!(lines.len(), 2, "最后一个窗口没写出来: {lines:?}");
    assert_eq!(lines[1]["dst"], "z.example");
}

#[test]
fn load_config() {
    let dir = tempfile::tempdir().unwrap();
    let c = Config::load(&dir.path().join("none.json")).unwrap();
    assert!(!c.enabled, "文件不存在应是关闭的缺省");
    let p = dir.path().join("access.json");
    fs::write(&p, r#"{"enabled":true}"#).unwrap();
    let c = Config::load(&p).unwrap();
    assert!(c.enabled);
    assert_eq!(
        (c.window_seconds, c.retention_days, c.max_bytes),
        (
            DEFAULT_WINDOW_SECONDS,
            DEFAULT_RETENTION_DAYS,
            DEFAULT_MAX_BYTES
        )
    );
    assert_eq!(
        (c.seal_buckets, c.queue_size, c.max_pending_buckets),
        (
            DEFAULT_SEAL_BUCKETS,
            DEFAULT_QUEUE_SIZE,
            DEFAULT_MAX_PENDING
        )
    );
    for (bad, want) in [
        ("{", "access.json: "),
        (
            r#"{"window_seconds":10}"#,
            "access.json: window_seconds 10 out of range [60, 3600]",
        ),
        (r#"{"window_seconds":99999}"#, "out of range [60, 3600]"),
        (
            r#"{"retention_days":-1}"#,
            "access.json: retention_days -1 out of range [1, 365]",
        ),
        (r#"{"retention_days":999}"#, "out of range [1, 365]"),
        (
            r#"{"max_bytes":100}"#,
            "access.json: max_bytes 100 below 1 MiB",
        ),
        (
            r#"{"seal_buckets":-1}"#,
            "access.json: seal_buckets -1 out of range [1, 10000]",
        ),
        (
            r#"{"queue_size":-1}"#,
            "access.json: queue_size -1 must be positive",
        ),
        (
            r#"{"max_pending_buckets":-1}"#,
            "access.json: max_pending_buckets -1 must be positive",
        ),
    ] {
        fs::write(&p, bad).unwrap();
        let err = Config::load(&p).expect_err(bad);
        assert!(err.contains(want), "坏配置 {bad}：{err}");
    }
}
