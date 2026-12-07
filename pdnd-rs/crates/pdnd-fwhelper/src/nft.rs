//! 经 nft 命令行执行，以及读本机监听端口（同 Go `fwhelper/nft.go`）。

use std::collections::BTreeSet;
use std::io::{ErrorKind, Read, Write};
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};
use std::thread;
use std::time::{Duration, Instant};

use crate::apply::Runner;
use crate::snapshot::{MAX_FLAGGED, Snapshot, parse_snapshot_counters, parse_snapshot_set};

/// 助手会用的 nft 路径：固定列表，不查 PATH（助手以 root 运行，不能被环境变量牵着走）。
const NFT_BINARIES: [&str; 3] = ["/usr/sbin/nft", "/sbin/nft", "/usr/bin/nft"];
const DEFAULT_TIMEOUT: Duration = Duration::from_secs(30);
/// 合并输出最多保留的字节数（同 Go 的 600）。
const MAX_OUTPUT: usize = 600;

/// 返回本机的 nft 可执行文件；没有返回 None。
#[must_use]
pub fn find_nft() -> Option<PathBuf> {
    NFT_BINARIES.iter().map(PathBuf::from).find(|p| is_exec(p))
}

#[cfg(unix)]
fn is_exec(p: &Path) -> bool {
    use std::os::unix::fs::PermissionsExt;
    std::fs::metadata(p).is_ok_and(|m| m.is_file() && m.permissions().mode() & 0o111 != 0)
}

#[cfg(not(unix))]
fn is_exec(p: &Path) -> bool {
    std::fs::metadata(p).is_ok_and(|m| m.is_file())
}

/// 经 nft 命令行执行。脚本走标准输入，环境清空。
#[derive(Debug, Clone)]
pub struct ExecRunner {
    pub bin: PathBuf,
    pub table: String,
    /// 为零时用 30 秒。
    pub timeout: Duration,
}

/// 一次命令的结果：是否成功、失败说明（退出码或被杀）、标准输出、标准错误。
struct Output {
    status: Result<(), String>,
    stdout: Vec<u8>,
    stderr: Vec<u8>,
}

impl ExecRunner {
    fn exec(&self, stdin: &str, args: &[&str]) -> Result<Output, String> {
        let timeout = if self.timeout.is_zero() {
            DEFAULT_TIMEOUT
        } else {
            self.timeout
        };
        let mut child = Command::new(&self.bin)
            .args(args)
            .env_clear()
            .env("PATH", "/usr/sbin:/usr/bin:/sbin:/bin")
            .env("LC_ALL", "C")
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::piped())
            .spawn()
            .map_err(|e| e.to_string())?;
        let input = stdin.as_bytes().to_vec();
        let mut pipe = child.stdin.take();
        // 写标准输入、读两路输出各用一个线程，避免管道写满互相等
        let writer = thread::spawn(move || {
            if let Some(p) = pipe.as_mut() {
                let _ = p.write_all(&input);
            }
        });
        let out = spawn_reader(child.stdout.take());
        let err = spawn_reader(child.stderr.take());
        let status = wait_deadline(&mut child, timeout);
        let _ = writer.join();
        Ok(Output {
            status,
            stdout: out.join().unwrap_or_default(),
            stderr: err.join().unwrap_or_default(),
        })
    }

    /// 返回合并、去空白、截断后的输出；失败时错误里带上它。
    fn run(&self, stdin: &str, args: &[&str]) -> Result<String, (String, String)> {
        let o = self.exec(stdin, args).map_err(|e| (String::new(), e))?;
        let mut all = o.stdout;
        all.extend_from_slice(&o.stderr);
        let text = truncate(String::from_utf8_lossy(&all).trim());
        match o.status {
            Ok(()) => Ok(text),
            Err(e) => Err((text.clone(), format!("{e}: {text}"))),
        }
    }

    /// 只返回标准输出（JSON 不能混进标准错误），不截断。
    fn run_raw(&self, args: &[&str]) -> Result<Vec<u8>, String> {
        let o = self.exec("", args)?;
        match o.status {
            Ok(()) => Ok(o.stdout),
            Err(e) => Err(format!(
                "{e}: {}",
                String::from_utf8_lossy(&o.stderr).trim()
            )),
        }
    }
}

fn spawn_reader<R: Read + Send + 'static>(r: Option<R>) -> thread::JoinHandle<Vec<u8>> {
    thread::spawn(move || {
        let mut buf = Vec::new();
        if let Some(mut r) = r {
            let _ = r.read_to_end(&mut buf);
        }
        buf
    })
}

fn wait_deadline(child: &mut Child, timeout: Duration) -> Result<(), String> {
    let deadline = Instant::now() + timeout;
    loop {
        match child.try_wait() {
            Ok(Some(st)) if st.success() => return Ok(()),
            Ok(Some(st)) => {
                return Err(st.code().map_or_else(
                    || "signal: killed".to_string(),
                    |c| format!("exit status {c}"),
                ));
            }
            Ok(None) if Instant::now() >= deadline => {
                let _ = child.kill();
                let _ = child.wait();
                return Err("signal: killed".into());
            }
            Ok(None) => thread::sleep(Duration::from_millis(10)),
            Err(e) => return Err(e.to_string()),
        }
    }
}

fn truncate(s: &str) -> String {
    if s.len() <= MAX_OUTPUT {
        return s.to_string();
    }
    let mut end = MAX_OUTPUT;
    while !s.is_char_boundary(end) {
        end -= 1;
    }
    format!("{}…", &s[..end])
}

impl Runner for ExecRunner {
    fn check(&self, script: &str) -> Result<(), String> {
        self.run(script, &["-c", "-f", "-"])
            .map(|_| ())
            .map_err(|e| e.1)
    }

    fn apply(&self, script: &str) -> Result<(), String> {
        self.run(script, &["-f", "-"]).map(|_| ()).map_err(|e| e.1)
    }

    fn table_exists(&self) -> Result<bool, String> {
        match self.run("", &["list", "table", "inet", &self.table]) {
            Ok(_) => Ok(true),
            Err((text, _)) if text.contains("No such file or directory") => Ok(false),
            Err((_, e)) => Err(e),
        }
    }

    fn snapshot(&self) -> Result<Snapshot, String> {
        let mut snap = Snapshot::default();
        for name in ["scanners4", "scanners6"] {
            let out = self.run_raw(&["-j", "list", "set", "inet", &self.table, name])?;
            snap.flagged.extend(parse_snapshot_set(&out)?);
        }
        let out = self.run_raw(&["-j", "list", "counters", "table", "inet", &self.table])?;
        (snap.deny_dropped, snap.scan_flagged, snap.scan_dropped) = parse_snapshot_counters(&out)?;
        snap.flagged.truncate(MAX_FLAGGED);
        Ok(snap)
    }
}

/// 读 `proc_root/net/tcp` 与 `tcp6`，返回处于 LISTEN 状态的本地端口（去重、升序）。
/// 读不到 tcp 是错误；tcp6 不存在（内核没开 IPv6）不算错。
///
/// # Errors
/// tcp 读不到，或 tcp6 存在但读失败。
pub fn listening_tcp_ports(proc_root: &Path) -> Result<Vec<u16>, String> {
    let mut seen = BTreeSet::new();
    for (i, name) in ["tcp", "tcp6"].into_iter().enumerate() {
        let path = proc_root.join("net").join(name);
        match std::fs::read_to_string(&path) {
            Ok(text) => seen.extend(listen_ports(&text)),
            Err(e) if i == 1 && e.kind() == ErrorKind::NotFound => {}
            Err(e) => return Err(format!("open {}: {e}", path.display())),
        }
    }
    seen.remove(&0);
    Ok(seen.into_iter().collect())
}

fn listen_ports(text: &str) -> impl Iterator<Item = u16> + '_ {
    text.lines().filter_map(|line| {
        // 表头那一行第 4 列是 "st"，不是 "0A"，和别的杂行一起被滤掉
        let fields: Vec<&str> = line.split_whitespace().collect();
        if fields.len() < 4 || fields[3] != "0A" {
            return None;
        }
        let (_, port) = fields[1].rsplit_once(':')?;
        u16::from_str_radix(port, 16).ok()
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn listening_ports_from_proc() {
        let dir = tempfile::tempdir().unwrap();
        let net = dir.path().join("net");
        std::fs::create_dir(&net).unwrap();
        let tcp = "  sl  local_address rem_address   st tx_queue rx_queue\n\
   0: 00000000:01BB 00000000:0000 0A 00000000:00000000\n\
   1: 0100007F:1F90 00000000:0000 0A 00000000:00000000\n\
   2: 0A000001:01BB 0A000002:C350 01 00000000:00000000\n\
   3: 00000000:0000 00000000:0000 0A 00000000:00000000\n\
   4: zz\n";
        std::fs::write(net.join("tcp"), tcp).unwrap();
        // 没有 tcp6 不算错
        assert_eq!(listening_tcp_ports(dir.path()).unwrap(), vec![443, 8080]);
        let tcp6 = "   0: 00000000000000000000000000000000:0016 00000000000000000000000000000000:0000 0A x\n\
   1: 00000000000000000000000000000000:01BB 00000000000000000000000000000000:0000 0A x\n";
        std::fs::write(net.join("tcp6"), tcp6).unwrap();
        assert_eq!(
            listening_tcp_ports(dir.path()).unwrap(),
            vec![22, 443, 8080]
        );
        // 没有 tcp 是错误
        std::fs::remove_file(net.join("tcp")).unwrap();
        assert!(listening_tcp_ports(dir.path()).is_err());
    }

    #[test]
    fn truncate_keeps_char_boundary() {
        let s = "防".repeat(300);
        let t = truncate(&s);
        assert!(t.ends_with('…'));
        assert!(t.len() <= MAX_OUTPUT + '…'.len_utf8());
        assert_eq!(truncate("short"), "short");
    }
}
