//! 调真的 systemctl 重启主服务（Go 版 `upgrade/systemctl.go`）。

use std::io::Read;
use std::process::{Command, Stdio};
use std::time::{Duration, Instant};

use crate::helper::ServiceManager;

/// `bin` 空即 `systemctl`。
#[derive(Debug, Clone, Default)]
pub struct Systemctl {
    pub bin: String,
}

const RESTART_TIMEOUT: Duration = Duration::from_secs(90);

impl ServiceManager for Systemctl {
    /// 90 秒上限；先 `reset-failed`（结果忽略：主单元有 StartLimitBurst，撞了限制后不复位 restart 会被拒），再 `restart`，
    /// 失败时带退出原因与输出的前 200 字节。
    fn restart(&self, unit: &str) -> Result<(), String> {
        let bin = if self.bin.is_empty() {
            "systemctl"
        } else {
            &self.bin
        };
        let deadline = Instant::now() + RESTART_TIMEOUT;
        let _ = run(bin, &["reset-failed", unit], deadline);
        let (ok, out) = run(bin, &["restart", unit], deadline)?;
        if ok {
            return Ok(());
        }
        let msg = String::from_utf8_lossy(&out[..out.len().min(200)]).into_owned();
        Err(format!("systemctl restart {unit}: 退出码非 0: {msg}"))
    }
}

/// 跑一条命令直到结束或到点（到点杀掉）；返回 (成功, 合并后的输出)。
fn run(bin: &str, args: &[&str], deadline: Instant) -> Result<(bool, Vec<u8>), String> {
    let mut child = Command::new(bin)
        .args(args)
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .map_err(|e| format!("{bin} {}: {e}", args.join(" ")))?;
    loop {
        match child.try_wait() {
            Ok(Some(st)) => {
                let mut out = Vec::new();
                if let Some(mut s) = child.stdout.take() {
                    let _ = s.read_to_end(&mut out);
                }
                if let Some(mut s) = child.stderr.take() {
                    let _ = s.read_to_end(&mut out);
                }
                return Ok((st.success(), out));
            }
            Ok(None) if Instant::now() >= deadline => {
                let _ = child.kill();
                let _ = child.wait();
                return Err(format!("{bin} {}: 超时", args.join(" ")));
            }
            Ok(None) => std::thread::sleep(Duration::from_millis(100)),
            Err(e) => return Err(e.to_string()),
        }
    }
}
