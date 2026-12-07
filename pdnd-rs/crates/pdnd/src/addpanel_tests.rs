use std::sync::{Arc, Mutex};

use super::*;

type Calls = Arc<Mutex<Vec<String>>>;

fn deps(root: bool, enroll_ok: bool, calls: Calls) -> Deps {
    let c1 = calls.clone();
    let c2 = calls;
    Deps {
        enroll: Box::new(move |o| {
            let c = c1.clone();
            Box::pin(async move {
                c.lock()
                    .unwrap()
                    .push(format!("enroll {} {}", o.panel, o.dir.display()));
                if !enroll_ok {
                    bail!("面板拒绝了令牌");
                }
                std::fs::create_dir_all(&o.dir)?;
                std::fs::write(o.dir.join("server_id"), "x")?;
                Ok(Enrolled {
                    server_id: "0190a000-0000-7000-8000-00000000000b".into(),
                    dir: o.dir,
                    not_after_unix: 1_900_000_000,
                })
            })
        }),
        is_root: Box::new(move || root),
        service_user: Box::new(|| Ok((990, 991))),
        chown: Box::new(move |p, u, g| {
            c2.lock()
                .unwrap()
                .push(format!("chown {} {u}:{g}", p.display()));
            Ok(())
        }),
    }
}

fn setup() -> (tempfile::TempDir, PathBuf, PathBuf) {
    let d = tempfile::tempdir().unwrap();
    let state = d.path().join("state");
    let cfg = d.path().join("etc").join("config.json");
    std::fs::create_dir_all(cfg.parent().unwrap()).unwrap();
    std::fs::write(
        &cfg,
        format!(
            r#"{{"cache_dir":{:?},"panel":{{"address":"a.test"}}}}"#,
            state.to_string_lossy()
        ),
    )
    .unwrap();
    (d, cfg, state)
}

fn args(cfg: &Path, name: &str, identity_dir: &str) -> Args {
    Args {
        name: name.into(),
        panel: "b.test:9443".into(),
        channel: String::new(),
        ca_sha256: "sha256:00".into(),
        token: "tok".into(),
        config: cfg.to_path_buf(),
        identity_dir: identity_dir.into(),
        agent_version: "test".into(),
    }
}

#[tokio::test]
async fn enrolls_and_writes_dropin() {
    let (_d, cfg, state) = setup();
    let calls = Calls::default();
    let mut out = Vec::new();
    run(
        args(&cfg, "other", ""),
        &deps(true, true, calls.clone()),
        &mut out,
    )
    .await
    .unwrap();
    let dropin = cfg.parent().unwrap().join("panels.d/other.json");
    let v: serde_json::Value = serde_json::from_slice(&std::fs::read(&dropin).unwrap()).unwrap();
    let id_dir = state.join("panels").join("other").join("identity");
    assert_eq!(v["address"], "b.test:9443");
    assert_eq!(v["identity_dir"], id_dir.to_string_lossy().as_ref());
    assert!(v.get("channels").is_none());
    let calls = calls.lock().unwrap().clone();
    // 身份目录、它的上级直到 <cache_dir>/panels 都交给服务用户；抽屉文件属主 root
    assert!(calls.contains(&format!("chown {} 990:991", id_dir.display())));
    assert!(calls.contains(&format!("chown {} 990:991", state.join("panels").display())));
    assert!(!calls.contains(&format!("chown {} 990:991", state.display())));
    assert!(calls.iter().any(|c| c.ends_with(" 0:991")));
    let text = String::from_utf8(out).unwrap();
    assert!(text.starts_with("added panel other\n"));
    // 再读一次配置，新面板在
    let c = load_config(&cfg).unwrap();
    assert_eq!(c.panel_specs().len(), 2);
}

#[tokio::test]
async fn refuses_before_enrolling_when_invalid() {
    let (_d, cfg, _) = setup();
    for (a, want) in [
        (args(&cfg, "main", ""), "留给主面板"),
        (args(&cfg, "Bad", ""), "不合规"),
        (args(&cfg, "", ""), "必填"),
    ] {
        let calls = Calls::default();
        let e = run(a, &deps(true, true, calls.clone()), &mut Vec::new())
            .await
            .unwrap_err();
        assert!(e.to_string().contains(want), "{e}");
        assert!(calls.lock().unwrap().is_empty());
    }
    // 非 root
    let calls = Calls::default();
    let e = run(
        args(&cfg, "x", ""),
        &deps(false, true, calls.clone()),
        &mut Vec::new(),
    )
    .await
    .unwrap_err();
    assert!(e.to_string().contains("root"));
    assert!(calls.lock().unwrap().is_empty());
    // 身份目录与主面板相同
    let e = run(
        args(&cfg, "x", pdnd_panel::DEFAULT_IDENTITY_DIR),
        &deps(true, true, Calls::default()),
        &mut Vec::new(),
    )
    .await
    .unwrap_err();
    assert!(e.to_string().contains("身份目录相同"));
}

#[tokio::test]
async fn refuses_existing_dropin_and_enroll_failure_leaves_none() {
    let (_d, cfg, _) = setup();
    let dropin = cfg.parent().unwrap().join("panels.d/x.json");
    let e = run(
        args(&cfg, "x", ""),
        &deps(true, false, Calls::default()),
        &mut Vec::new(),
    )
    .await
    .unwrap_err();
    assert!(e.to_string().contains("拒绝"));
    assert!(!dropin.exists());
    std::fs::create_dir_all(dropin.parent().unwrap()).unwrap();
    std::fs::write(&dropin, r#"{"address":"c.test"}"#).unwrap();
    run(
        args(&cfg, "y", ""),
        &deps(true, true, Calls::default()),
        &mut Vec::new(),
    )
    .await
    .unwrap();
    // x 已在配置里（抽屉）
    let e = run(
        args(&cfg, "x", ""),
        &deps(true, true, Calls::default()),
        &mut Vec::new(),
    )
    .await
    .unwrap_err();
    assert!(e.to_string().contains("已经存在"));
}

#[tokio::test]
async fn custom_identity_dir_only_chowns_itself() {
    let (d, cfg, _) = setup();
    let custom = d.path().join("custom").join("id");
    let calls = Calls::default();
    run(
        args(&cfg, "x", &custom.to_string_lossy()),
        &deps(true, true, calls.clone()),
        &mut Vec::new(),
    )
    .await
    .unwrap();
    let calls = calls.lock().unwrap().clone();
    assert!(calls.contains(&format!("chown {} 990:991", custom.display())));
    assert!(
        !calls
            .iter()
            .any(|c| c == &format!("chown {} 990:991", d.path().join("custom").display()))
    );
}

#[test]
fn passwd_lookup() {
    let d = tempfile::tempdir().unwrap();
    let p = d.path().join("passwd");
    std::fs::write(
        &p,
        "root:x:0:0::/root:/bin/sh\npandora:x:990:991::/var/lib/pandora-native:/usr/sbin/nologin\n",
    )
    .unwrap();
    assert_eq!(lookup_user(&p, "pandora").unwrap(), (990, 991));
    assert!(lookup_user(&p, "nobody").is_err());
}
