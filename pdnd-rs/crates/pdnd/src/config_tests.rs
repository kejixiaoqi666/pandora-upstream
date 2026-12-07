use std::path::Path;

use super::*;

fn write(p: &Path, body: &str) {
    std::fs::create_dir_all(p.parent().unwrap()).unwrap();
    std::fs::write(p, body).unwrap();
}

fn load_in(dir: &Path, body: &str) -> Result<Config> {
    let p = dir.join("config.json");
    write(&p, body);
    load_config(&p)
}

#[test]
fn default_paths_match_release_unit() {
    assert_eq!(DEFAULT_CONFIG_PATH, "/etc/pandora-native/config.json");
    assert_eq!(
        pdnd_panel::DEFAULT_IDENTITY_DIR,
        "/var/lib/pandora-native/identity"
    );
    let unit = include_str!("../../../../pdnd/release/pandora-native.service");
    assert!(unit.contains(&format!("-c {DEFAULT_CONFIG_PATH}")));
}

#[test]
fn identity_dir_default_and_override() {
    let d = tempfile::tempdir().unwrap();
    let c = load_in(d.path(), r#"{"panel":{"address":"panel.example.test"}}"#).unwrap();
    assert_eq!(
        c.identity_dir(),
        PathBuf::from(pdnd_panel::DEFAULT_IDENTITY_DIR)
    );
    let c = load_in(
        d.path(),
        r#"{"panel":{"address":"panel.example.test","identity_dir":"/srv/pandora/identity"}}"#,
    )
    .unwrap();
    assert_eq!(c.identity_dir(), PathBuf::from("/srv/pandora/identity"));
}

#[test]
fn requires_panel_address_and_rejects_removed_fields() {
    let d = tempfile::tempdir().unwrap();
    assert!(load_in(d.path(), r#"{"panel":{}}"#).is_err());
    for body in [
        r#"{"panel":{"address":"p.example.test","url":"https://p.example.test"}}"#,
        r#"{"panel":{"address":"p.example.test","signed_required":true}}"#,
        r#"{"panel":{"address":"p.example.test"},"nodes":[{"node_id":"n1"}]}"#,
        r#"{"native_only":true,"panel":{"address":"p.example.test"}}"#,
    ] {
        assert!(load_in(d.path(), body).is_err(), "应拒绝: {body}");
    }
}

#[test]
fn full_go_config_parses() {
    let d = tempfile::tempdir().unwrap();
    let c = load_in(
        d.path(),
        r#"{"log_level":"warn","cache_dir":"/srv/state","panel":{"address":"a.test:9443","channels":"ws=a.test,https=a.test:8443","identity_dir":""},
            "runtime":{"connection_idle_seconds":600,"half_close_seconds":2,"shutdown_drain_seconds":8,"memory_limit_percent":60,"allow_private_destinations":false,"sniff_timeout_ms":1000},
            "upgrade":{"allow_http":true},"acme":{"directory_url":"https://acme.example.test/dir","http_port":8080,"ca_file":""}}"#,
    )
    .unwrap();
    assert_eq!(
        c.runtime.shutdown_drain(),
        std::time::Duration::from_secs(8)
    );
    assert_eq!(c.runtime.sniff_timeout_ms(), 1000);
    assert!(c.upgrade.allow_http);
    assert_eq!(c.state_dir(), PathBuf::from("/srv/state"));
    let chs = &c.panel_specs()[0].channels;
    assert_eq!(chs.len(), 2);
    assert_eq!(chs[0].address, "a.test:9444");
    assert_eq!(chs[1].address, "a.test:8443");
}

#[test]
fn runtime_and_acme_ranges() {
    let d = tempfile::tempdir().unwrap();
    for (body, want) in [
        (r#"{"sniff_timeout_ms":0}"#, "sniff_timeout_ms"),
        (r#"{"sniff_timeout_ms":5001}"#, "sniff_timeout_ms"),
        (r#"{"half_close_seconds":0}"#, "half_close_seconds"),
        (
            r#"{"shutdown_drain_seconds":86401}"#,
            "shutdown_drain_seconds",
        ),
        (r#"{"memory_limit_percent":101}"#, "memory_limit_percent"),
    ] {
        let cfg = format!(r#"{{"panel":{{"address":"a.test"}},"runtime":{body}}}"#);
        let e = load_in(d.path(), &cfg).unwrap_err().to_string();
        assert!(e.contains(want), "{e}");
    }
    let e = load_in(
        d.path(),
        r#"{"panel":{"address":"a.test"},"acme":{"directory_url":"http://x.test"}}"#,
    )
    .unwrap_err()
    .to_string();
    assert!(e.contains("https://"));
    let c = load_in(
        d.path(),
        r#"{"panel":{"address":"a.test"},"runtime":{"shutdown_drain_seconds":0}}"#,
    )
    .unwrap();
    assert_eq!(c.runtime.shutdown_drain(), std::time::Duration::ZERO);
}

#[test]
fn single_panel_specs_unchanged() {
    let d = tempfile::tempdir().unwrap();
    let c = load_in(
        d.path(),
        r#"{"cache_dir":"/srv/s","panel":{"address":"a.test"}}"#,
    )
    .unwrap();
    let specs = c.panel_specs();
    assert_eq!(specs.len(), 1);
    assert_eq!(specs[0].name, "main");
    assert!(specs[0].primary);
    assert_eq!(specs[0].state_dir, PathBuf::from("/srv/s"));
}

#[test]
fn panels_inline_then_dropins_sorted() {
    let d = tempfile::tempdir().unwrap();
    write(
        &d.path().join("panels.d/zeta.json"),
        r#"{"address":"z.test"}"#,
    );
    write(
        &d.path().join("panels.d/alpha.json"),
        r#"{"name":"alpha","address":"y.test","identity_dir":"/srv/alpha-id"}"#,
    );
    write(&d.path().join("panels.d/notes.txt"), "ignored");
    let c = load_in(
        d.path(),
        r#"{"cache_dir":"/srv/s","panel":{"address":"a.test"},"panels":[{"name":"inline","address":"b.test"}]}"#,
    )
    .unwrap();
    let specs = c.panel_specs();
    let names: Vec<_> = specs.iter().map(|s| s.name.as_str()).collect();
    assert_eq!(names, ["main", "inline", "alpha", "zeta"]);
    assert_eq!(
        specs[1].state_dir,
        PathBuf::from("/srv/s").join("panels").join("inline")
    );
    assert_eq!(
        specs[1].identity_dir,
        PathBuf::from("/srv/s")
            .join("panels")
            .join("inline")
            .join("identity")
    );
    assert_eq!(specs[2].identity_dir, PathBuf::from("/srv/alpha-id"));
}

#[test]
fn rejects_bad_panels() {
    type Case<'a> = (&'a str, &'a [(&'a str, &'a str)], &'a str);
    let cases: &[Case] = &[
        (
            r#"{"panel":{"address":"a.test"},"panels":[{"name":"Bad_Name","address":"b.test"}]}"#,
            &[],
            "不合规",
        ),
        (
            r#"{"panel":{"address":"a.test"},"panels":[{"name":"main","address":"b.test"}]}"#,
            &[],
            "留给主面板",
        ),
        (
            r#"{"panel":{"address":"a.test"},"panels":[{"name":"x","address":"b.test"},{"name":"x","address":"c.test"}]}"#,
            &[],
            "不止一次",
        ),
        (
            r#"{"panel":{"address":"a.test"},"panels":[{"name":"x","address":"not a host"}]}"#,
            &[],
            "address",
        ),
        (
            r#"{"panel":{"address":"a.test","identity_dir":"/srv/id"},"panels":[{"name":"x","address":"b.test","identity_dir":"/srv/id/"}]}"#,
            &[],
            "身份目录相同",
        ),
        (
            r#"{"panel":{"address":"a.test"},"panels":[{"name":"x","address":"b.test","adress":"oops"}]}"#,
            &[],
            "unknown field",
        ),
        (
            r#"{"panel":{"address":"a.test"}}"#,
            &[("one.json", r#"{"name":"two","address":"b.test"}"#)],
            "不一致",
        ),
        (
            r#"{"panel":{"address":"a.test"}}"#,
            &[("one.json", r#"{"address":"b.test","identity":"/x"}"#)],
            "unknown field",
        ),
        (
            r#"{"panel":{"address":"a.test"},"panels":[{"name":"one","address":"c.test"}]}"#,
            &[("one.json", r#"{"address":"b.test"}"#)],
            "不止一次",
        ),
    ];
    for (cfg, dropins, want) in cases {
        let d = tempfile::tempdir().unwrap();
        for (name, body) in *dropins {
            write(&d.path().join("panels.d").join(name), body);
        }
        let e = load_in(d.path(), cfg).map(|_| ()).unwrap_err();
        assert!(
            format!("{e:#}").contains(want),
            "{cfg}: {e:#}，期望含 {want}"
        );
    }
}

#[test]
fn channels_parse_like_go() {
    let c = parse_channels(" ws=a.test , wscdn=b.test:443 ").unwrap_err();
    assert!(c.to_string().contains("不止一次"));
    let c = parse_channels("wscdn=b.test:443,https=[2001:db8::1]").unwrap();
    assert!(c[0].via_cdn);
    assert_eq!(c[1].address, "[2001:db8::1]:9444");
    assert!(parse_channels("ftp=a.test").is_err());
    assert!(parse_channels("ws").is_err());
    assert!(parse_channels("ws=https://a.test").is_err());
    assert!(parse_channels("").unwrap().is_empty());
}

#[test]
fn clean_path_like_go() {
    assert_eq!(
        clean_path(Path::new("/srv/id/")),
        clean_path(Path::new("/srv/./id"))
    );
    assert_eq!(
        clean_path(Path::new("/srv/x/../id")),
        PathBuf::from("/srv/id")
    );
}

#[test]
fn disabled_protocols_default_and_validation() {
    let d = tempfile::tempdir().unwrap();
    let c = load_in(d.path(), r#"{"panel":{"address":"panel.example.test"}}"#).unwrap();
    assert!(c.disabled_protocols.is_empty());
    let c = load_in(
        d.path(),
        r#"{"panel":{"address":"panel.example.test"},"disabled_protocols":["fraw"]}"#,
    )
    .unwrap();
    assert_eq!(c.disabled_protocols, vec!["fraw".to_string()]);
    // 只许关可关的协议，写错直接启动失败
    for bad in [r#"["vless"]"#, r#"["FRAW"]"#, r#"[""]"#] {
        let e = load_in(
            d.path(),
            &format!(
                r#"{{"panel":{{"address":"panel.example.test"}},"disabled_protocols":{bad}}}"#
            ),
        )
        .unwrap_err();
        assert!(e.to_string().contains("disabled_protocols"), "{e}");
    }
}
