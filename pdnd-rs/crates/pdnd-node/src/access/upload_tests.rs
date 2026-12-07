//! 上报读取测试（照 Go `upload_test.go`，另加窗口个数上限与文件格式互通）。

use std::fs::{self, OpenOptions};
use std::io::Write;

use flate2::Compression;
use flate2::write::GzEncoder;

use super::store::{SUM_SUFFIX, with_suffix};
use super::tests::{EPOCH, MIN, Rig, at, key, new_rec};
use super::*;

/// 记 n 个不同目标并封存一个窗口，窗口结束于 end。
fn record_window(r: &mut Rig, n: u8, end: i64) {
    for i in 0..n {
        r.rec
            .record(key(1, &format!("h{}.test", char::from(b'a' + i))), false);
    }
    r.set(end);
    r.seal_now(end);
}

fn append(path: &std::path::Path, data: &[u8]) {
    OpenOptions::new()
        .append(true)
        .open(path)
        .unwrap()
        .write_all(data)
        .unwrap();
}

#[test]
fn pending_returns_windows_after_cursor_and_ack_advances() {
    let mut r = new_rec(Config::default());
    record_window(&mut r, 2, EPOCH + 5 * MIN);
    record_window(&mut r, 3, EPOCH + 10 * MIN);

    let p = r.rec.pending(DEFAULT_PANEL, 100, 64);
    assert_eq!(p.windows.len(), 2);
    let counts: Vec<usize> = p.windows.iter().map(|w| w.buckets.len()).collect();
    assert_eq!(counts, vec![2, 3]);
    assert_eq!(p.windows[1].end, EPOCH + 10 * MIN);
    assert_eq!(p.cursor.through, p.windows[1].end);
    // 没确认前再取，同样的内容（至少一次）
    assert_eq!(r.rec.pending(DEFAULT_PANEL, 100, 64).windows.len(), 2);
    r.rec.ack(DEFAULT_PANEL, &p.cursor).unwrap();
    assert!(r.rec.pending(DEFAULT_PANEL, 100, 64).windows.is_empty());
    // 游标停在同一个文件中间：下一个成员从记下的字节位置读起
    record_window(&mut r, 1, EPOCH + 15 * MIN);
    let next = r.rec.pending(DEFAULT_PANEL, 100, 64);
    assert_eq!(next.windows.len(), 1);
    assert_eq!(next.windows[0].buckets.len(), 1);
    assert_eq!(
        next.cursor.off,
        fs::metadata(r.day_file(DEFAULT_PANEL, "2026-11-04"))
            .unwrap()
            .len() as i64
    );
}

#[test]
fn pending_never_splits_a_window_but_stops_between_windows() {
    let mut r = new_rec(Config::default());
    record_window(&mut r, 3, EPOCH + 5 * MIN);
    record_window(&mut r, 3, EPOCH + 10 * MIN);
    let p = r.rec.pending(DEFAULT_PANEL, 4, 64);
    assert_eq!(p.windows.len(), 1);
    assert_eq!(p.windows[0].buckets.len(), 3);
    // 单个窗口超过上限也要整个交付，不能卡住
    let p = r.rec.pending(DEFAULT_PANEL, 1, 64);
    assert_eq!(p.windows.len(), 1, "超大窗口没有整个交付");
    assert_eq!(p.windows[0].buckets.len(), 3);
}

/// 窗口个数上限（Go 版没有，面板一份最多收 64 个窗口）：凑够就停，下一份从停下的地方接着取。
#[test]
fn pending_caps_window_count() {
    let mut r = new_rec(Config::default());
    for i in 1..=5 {
        record_window(&mut r, 1, EPOCH + i * MIN);
    }
    let p = r.rec.pending(DEFAULT_PANEL, 100, 2);
    let ends: Vec<i64> = p.windows.iter().map(|w| w.end).collect();
    assert_eq!(ends, vec![EPOCH + MIN, EPOCH + 2 * MIN]);
    assert_eq!(p.cursor.through, EPOCH + 2 * MIN);
    r.rec.ack(DEFAULT_PANEL, &p.cursor).unwrap();
    let p = r.rec.pending(DEFAULT_PANEL, 100, 2);
    let ends: Vec<i64> = p.windows.iter().map(|w| w.end).collect();
    assert_eq!(ends, vec![EPOCH + 3 * MIN, EPOCH + 4 * MIN]);
    // 上限给 0 也至少取一个窗口
    assert_eq!(r.rec.pending(DEFAULT_PANEL, 100, 0).windows.len(), 1);
}

#[test]
fn pending_carries_gaps_and_survives_day_change() {
    let mut r = new_rec(Config {
        queue_size: 1,
        ..Config::default()
    });
    r.rec.record(key(1, "a.test"), false);
    r.rec.record(key(1, "b.test"), false); // 队列满：缺口
    r.set(EPOCH + 5 * MIN);
    r.seal_now(EPOCH + 5 * MIN);
    let next = at(2026, 11, 5, 0, 10);
    r.agg.win_start = at(2026, 11, 5, 0, 5);
    r.set(next);
    r.rec.record(key(2, "c.test"), true);
    r.seal_now(next);

    let p = r.rec.pending(DEFAULT_PANEL, 100, 64);
    assert_eq!(p.windows.len(), 2);
    assert_eq!(
        p.windows[0].gaps,
        vec![Gap {
            reason: GAP_QUEUE_FULL.into(),
            lost: 1
        }]
    );
    let b = &p.windows[1].buckets[0];
    assert_eq!((b.uid, b.fail, p.cursor.day.as_str()), (2, 1, "2026-11-05"));
    // 只确认第一天：下一次从第二天的窗口取起
    let first = r.rec.pending(DEFAULT_PANEL, 1, 64);
    assert_eq!(first.windows.len(), 1);
    r.rec.ack(DEFAULT_PANEL, &first.cursor).unwrap();
    let rest = r.rec.pending(DEFAULT_PANEL, 100, 64);
    assert_eq!(rest.windows.len(), 1);
    assert_eq!(rest.windows[0].buckets[0].uid, 2);
}

#[test]
fn pending_stops_at_incomplete_tail() {
    let mut r = new_rec(Config::default());
    record_window(&mut r, 1, EPOCH + 5 * MIN);
    append(
        &r.day_file(DEFAULT_PANEL, "2026-11-04"),
        &[0x1f, 0x8b, 0x08, 0x00, 0x00], // 半个成员头：正在写
    );
    let p = r.rec.pending(DEFAULT_PANEL, 100, 64);
    assert_eq!(p.windows.len(), 1);
    assert_eq!(r.rec.stats().read_errors, 0, "正在写的尾部不算损坏");
}

#[test]
fn sealed_file_with_corrupt_member_is_skipped_and_counted() {
    let mut r = new_rec(Config::default());
    record_window(&mut r, 1, EPOCH + 5 * MIN);
    let path = r.day_file(DEFAULT_PANEL, "2026-11-04");
    append(
        &path,
        b"not gzip at all, long enough to look like garbage........",
    );
    fs::write(with_suffix(&path, SUM_SUFFIX), b"x").unwrap();
    let p = r.rec.pending(DEFAULT_PANEL, 100, 64);
    assert_eq!(p.windows.len(), 1);
    assert_eq!(r.rec.stats().read_errors, 1);
}

#[test]
fn ack_never_moves_backwards_and_other_panels_are_independent() {
    let r = new_rec(Config::default());
    let c = |through, off| Cursor {
        through,
        day: "2026-11-04".into(),
        off,
    };
    r.rec.ack("aaaa1111", &c(200, 9)).unwrap();
    r.rec.ack("aaaa1111", &c(100, 1)).unwrap();
    assert_eq!(r.rec.store.read_cursor("aaaa1111"), c(200, 9), "游标回退了");
    assert_eq!(r.rec.store.read_cursor("bbbb2222"), Cursor::default());
    // 空游标不写
    r.rec.ack("cccc3333", &Cursor::default()).unwrap();
    assert!(!r.root.join("cccc3333").exists());
}

/// 两版互通：Go 写的行（同样的键名与省略规则）能读回，Rust 写的行与 Go 编码逐字一致。
#[test]
fn file_format_matches_go() {
    let rec = Record {
        kind: "b".into(),
        ws: 1,
        we: 2,
        first: 1,
        last: 2,
        uid: 9,
        src: "198.51.100.9".into(),
        inbound: "node-1".into(),
        dst: "x.example".into(),
        port: 443,
        network: "tcp".into(),
        conns: 4,
        ..Record::default()
    };
    assert_eq!(
        serde_json::to_string(&rec).unwrap(),
        r#"{"k":"b","ws":1,"we":2,"first":1,"last":2,"uid":9,"src":"198.51.100.9","in":"node-1","dst":"x.example","port":443,"net":"tcp","conns":4}"#
    );
    let r = new_rec(Config::default());
    let go_lines = concat!(
        r#"{"k":"w","ws":1000,"we":2000}"#,
        "\n",
        r#"{"k":"g","ws":1000,"we":2000,"reason":"queue_full","lost":3}"#,
        "\n",
        r#"{"k":"b","ws":1000,"we":2000,"first":1500,"last":1600,"uid":9,"src":"198.51.100.9","in":"node-1","dst":"x.example","port":443,"net":"tcp","conns":4,"fail":1}"#,
        "\n"
    );
    let mut zw = GzEncoder::new(Vec::new(), Compression::default());
    zw.write_all(go_lines.as_bytes()).unwrap();
    let dir = r.root.join(DEFAULT_PANEL);
    fs::create_dir_all(&dir).unwrap();
    fs::write(dir.join("1970-01-01.ndjson.gz"), zw.finish().unwrap()).unwrap();
    let p = r.rec.pending(DEFAULT_PANEL, 100, 64);
    assert_eq!(p.windows.len(), 1);
    let w = &p.windows[0];
    assert_eq!((w.start, w.end), (1000, 2000));
    assert_eq!(
        w.gaps,
        vec![Gap {
            reason: GAP_QUEUE_FULL.into(),
            lost: 3
        }]
    );
    let b = &w.buckets[0];
    assert_eq!(
        (b.uid, b.src.as_str(), b.inbound.as_str(), b.dst.as_str()),
        (9, "198.51.100.9", "node-1", "x.example")
    );
    assert_eq!(
        (b.port, b.network.as_str(), b.conns, b.fail, b.first, b.last),
        (443, "tcp", 4, 1, 1500, 1600)
    );
    assert_eq!(p.cursor.day, "1970-01-01");
}
