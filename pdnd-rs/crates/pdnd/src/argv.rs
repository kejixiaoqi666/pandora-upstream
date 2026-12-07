//! Go `flag` 包的写法兼容：Go 的长参数单横线、双横线都认（`-version`、`-panel x`、`-config=/x`），clap 只认双横线。
//! 这里把已知的长参数名前补一个横线；`-c`、`-h` 这类单字母不动，`--` 之后原样保留。

use std::ffi::OsString;

/// Go 版各命令的长参数名（加上 Rust 版测试入口的几个）。只改这些，免得把参数值误当成参数。
const LONG_FLAGS: &[&str] = &[
    "version",
    "capabilities",
    "self-check",
    "build-info",
    "panel",
    "channel",
    "ca-sha256",
    "token-file",
    "token-stdin",
    "identity-dir",
    "config",
    "unit",
    "name",
    "check",
    "force",
    "help",
    "table",
    "defense-dir",
    "state-dir",
    "cache-dir",
    "access-config",
    "defense-config",
    "defense-fw-dir",
];

pub fn normalize(args: impl IntoIterator<Item = OsString>) -> Vec<OsString> {
    let mut out = Vec::new();
    let mut rest = false;
    for (i, a) in args.into_iter().enumerate() {
        if i == 0 || rest {
            out.push(a);
            continue;
        }
        let Some(s) = a.to_str() else {
            out.push(a);
            continue;
        };
        if s == "--" {
            rest = true;
            out.push(a);
            continue;
        }
        if let Some(body) = s.strip_prefix('-')
            && !body.starts_with('-')
            && LONG_FLAGS.contains(&body.split('=').next().unwrap_or_default())
        {
            out.push(format!("-{s}").into());
            continue;
        }
        out.push(a);
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    fn n(v: &[&str]) -> Vec<String> {
        normalize(v.iter().map(OsString::from))
            .into_iter()
            .map(|s| s.into_string().unwrap())
            .collect()
    }

    #[test]
    fn single_dash_long_flags_become_double() {
        assert_eq!(
            n(&["pdnd", "-version", "-c", "/x", "-config=/y", "--panel", "a"]),
            [
                "pdnd",
                "--version",
                "-c",
                "/x",
                "--config=/y",
                "--panel",
                "a"
            ]
        );
    }

    #[test]
    fn values_and_unknown_untouched() {
        assert_eq!(
            n(&["pdnd", "enroll", "-panel", "-x", "--", "-version"]),
            ["pdnd", "enroll", "--panel", "-x", "--", "-version"]
        );
    }
}
