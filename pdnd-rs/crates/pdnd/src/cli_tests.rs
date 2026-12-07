//! 命令行与 Go 版对齐：子命令名、参数名。

use std::ffi::OsString;

use clap::{CommandFactory, Parser};

use super::*;

fn parse(v: &[&str]) -> Result<Cli, clap::Error> {
    Cli::try_parse_from(argv::normalize(v.iter().map(OsString::from)))
}

/// Go 版每个命令的长参数名（`pdnd/main.go`、`addpanel.go`、`net_tune_cmd.go`、`upgrade_cmd.go`、`defense_apply_cmd.go`）。
pub(crate) const GO_COMMANDS: &[(&str, &[&str])] = &[
    ("upgrade-apply", &[]),
    ("net-tune", &["check", "force"]),
    ("net-restore", &[]),
    (
        "",
        &["c", "version", "capabilities", "self-check", "build-info"],
    ),
    (
        "enroll",
        &[
            "panel",
            "channel",
            "ca-sha256",
            "token-file",
            "token-stdin",
            "identity-dir",
        ],
    ),
    (
        "add-panel",
        &[
            "name",
            "panel",
            "channel",
            "ca-sha256",
            "token-file",
            "token-stdin",
            "config",
            "identity-dir",
        ],
    ),
    ("validate-install", &["config", "identity-dir", "unit"]),
    ("defense-apply", &[]),
];

fn names(cmd: &clap::Command) -> Vec<String> {
    cmd.get_arguments()
        .filter(|a| a.get_id() != "help")
        .filter_map(|a| {
            a.get_long()
                .map(str::to_owned)
                .or_else(|| a.get_short().map(String::from))
        })
        .collect()
}

#[test]
fn go_flag_names_all_present() {
    let root = Cli::command();
    for (sub, flags) in GO_COMMANDS {
        let cmd = if sub.is_empty() {
            root.clone()
        } else {
            root.find_subcommand(sub)
                .unwrap_or_else(|| panic!("缺子命令 {sub}"))
                .clone()
        };
        let have = names(&cmd);
        for f in *flags {
            assert!(
                have.iter().any(|h| h == f),
                "{sub} 缺参数 {f}，现有 {have:?}"
            );
        }
    }
}

#[test]
fn go_style_invocations_parse() {
    let c = parse(&["pandora-native", "-c", "/etc/x.json"]).unwrap();
    assert!(c.cmd.is_none());
    assert_eq!(c.config, PathBuf::from("/etc/x.json"));
    assert!(parse(&["pandora-native", "-version"]).unwrap().version);
    assert!(
        parse(&["pandora-native", "--build-info"])
            .unwrap()
            .build_info
    );
    let c = parse(&["pandora-native"]).unwrap();
    assert_eq!(c.config, PathBuf::from(DEFAULT_CONFIG_PATH));
    let c = parse(&[
        "pandora-native",
        "enroll",
        "-panel",
        "p.test:9443",
        "-ca-sha256",
        "sha256:00",
        "-token-stdin",
    ])
    .unwrap();
    assert!(matches!(
        c.cmd,
        Some(Cmd::Enroll {
            token_stdin: true,
            ..
        })
    ));
    let c = parse(&[
        "pandora-native",
        "add-panel",
        "--name",
        "two",
        "--panel",
        "b.test",
        "--ca-sha256",
        "sha256:00",
        "--token-file",
        "/tmp/t",
    ])
    .unwrap();
    assert!(matches!(c.cmd, Some(Cmd::AddPanel { .. })));
    // 令牌不收命令行参数
    assert!(
        parse(&[
            "pandora-native",
            "enroll",
            "--panel",
            "p",
            "--ca-sha256",
            "x",
            "--token",
            "t"
        ])
        .is_err()
    );
    // 位置参数不收（Go：多余的参数）
    assert!(parse(&["pandora-native", "defense-apply", "extra"]).is_err());
}

#[test]
fn token_sources() {
    assert!(
        read_token(None, false)
            .unwrap_err()
            .to_string()
            .contains("--token-file")
    );
    let d = tempfile::tempdir().unwrap();
    let f = d.path().join("t");
    std::fs::write(&f, "  abc \n").unwrap();
    assert_eq!(read_token(Some(f.clone()), false).unwrap(), "abc");
    assert!(read_token(Some(f.clone()), true).is_err());
    std::fs::write(&f, " \n").unwrap();
    assert!(
        read_token(Some(f), false)
            .unwrap_err()
            .to_string()
            .contains("为空")
    );
}

#[test]
fn rfc3339_format() {
    assert_eq!(rfc3339(0), "1970-01-01T00:00:00Z");
}

#[test]
fn run_disabled_protocols_flag() {
    let get = |c: Cli| match c.cmd {
        Some(Cmd::Run {
            disabled_protocols, ..
        }) => disabled_protocols,
        _ => panic!("不是 run"),
    };
    // 缺省不关
    assert!(get(parse(&["pandora-native", "run", "--panel", "p.test:9443"]).unwrap()).is_empty());
    // 逗号分隔与重复给都行
    let c = parse(&[
        "pandora-native",
        "run",
        "--panel",
        "p.test:9443",
        "--disabled-protocols",
        "fraw",
    ])
    .unwrap();
    assert_eq!(get(c), vec!["fraw".to_string()]);
    let c = parse(&[
        "pandora-native",
        "run",
        "--panel",
        "p.test:9443",
        "--disabled-protocols=fraw,fraw",
    ])
    .unwrap();
    assert_eq!(get(c), vec!["fraw".to_string(), "fraw".to_string()]);
    // 写错值：启动前就失败，提示带参数名（不起运行时、不碰面板）
    for bad in ["FRAW", "vless", ""] {
        let c = parse(&[
            "pandora-native",
            "run",
            "--panel",
            "p.test:9443",
            "--disabled-protocols",
            bad,
        ])
        .unwrap();
        let (label, r) = dispatch(c);
        assert_eq!(label, "pdnd-rs");
        let e = format!("{:#}", r.unwrap_err());
        assert!(
            e.contains("--disabled-protocols") && e.contains("不支持关闭"),
            "{e}"
        );
    }
}
