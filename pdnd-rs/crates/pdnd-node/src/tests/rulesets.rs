//! 分流规则集：按摘要收、落盘、Hello 上报、缺了报 rule_set_missing 并在补发后立即重试、断流后清理。

use super::*;

fn set(body: &str) -> RuleSet {
    RuleSet {
        sha256: content_digest(body.as_bytes()),
        content: body.as_bytes().to_vec(),
    }
}

/// 引用若干规则集的节点配置。
fn nc_sets(id: &str, port: u16, sets: &[&RuleSet]) -> NodeConfig {
    let refs: Vec<String> = sets
        .iter()
        .enumerate()
        .map(|(i, s)| format!(r#""s{i}":"{}""#, s.sha256))
        .collect();
    let body = format!(
        r#"{{"server_port":{port},"rule_sets":{{{}}}}}"#,
        refs.join(",")
    )
    .into_bytes();
    NodeConfig {
        node_id: id.into(),
        node_type: "vless".into(),
        content_sha256: content_digest(&body),
        config_json: body,
    }
}

fn push(r: &mut Rig, sets: Vec<RuleSet>) {
    r.s.handle_event(Event::RuleSets(RuleSets { sets }));
}

#[test]
fn rule_set_missing_then_delivered_retries_at_once() {
    let mut r = Rig::new(None, "s");
    r.welcome();
    let a = set(r#"{"domain_suffix":["a.test"]}"#);
    let c = nc_sets("n", 443, &[&a]);
    r.config(vec![c.clone()]);
    assert_eq!(
        config_acks(&r.link.take()),
        vec![ack("n", &sha8(&c), ConfigPhase::Failed, "rule_set_missing")]
    );
    assert!(r.k.st().inbounds.is_empty());

    // 摘要对不上、内容不合法的都收不下，不触发重试
    push(
        &mut r,
        vec![
            RuleSet {
                sha256: a.sha256.clone(),
                content: b"{}".to_vec(),
            },
            set("[]"),
        ],
    );
    r.house();
    assert!(r.k.st().inbounds.is_empty());
    assert!(r.s.rule_sets_fn()().is_empty());

    // 补发到了：不等退避，下一个内务节拍就装上；摘要大写也认
    push(
        &mut r,
        vec![RuleSet {
            sha256: a.sha256.to_uppercase(),
            content: a.content.clone(),
        }],
    );
    assert_eq!(r.s.rule_sets_fn()(), vec![a.sha256.clone()]);
    r.house();
    assert!(r.k.st().inbounds.contains_key("n"));
    assert_eq!(
        config_acks(&r.link.take()),
        vec![ack("n", &sha8(&c), ConfigPhase::Switched, "")]
    );
}

#[test]
fn rule_sets_persist_prune_and_cold_start() {
    let tmp = tempfile::tempdir().unwrap();
    let (a, b) = (
        set(r#"{"domain":["a.test"]}"#),
        set(r#"{"domain":["b.test"]}"#),
    );
    let c = nc_sets("n", 443, &[&a]);
    let file = |s: &RuleSet| {
        tmp.path()
            .join("rulesets")
            .join(format!("{}.json", s.sha256))
    };
    {
        let mut r = Rig::new(Some(tmp.path()), "s");
        r.welcome();
        push(&mut r, vec![a.clone(), b.clone()]);
        assert_eq!(std::fs::read(file(&a)).unwrap(), a.content);
        let mut both = vec![a.sha256.clone(), b.sha256.clone()];
        both.sort();
        assert_eq!(r.s.rule_sets_fn()(), both);
        r.config(vec![c.clone()]);
        assert!(r.k.st().inbounds.contains_key("n"));

        // 流还在时不清理（面板以为节点还有）；断流后只留在服务的配置引用的
        assert!(file(&b).exists());
        r.s.handle_event(Event::Disconnected("x".into()));
        assert!(!file(&b).exists());
        assert_eq!(r.s.rule_sets_fn()(), vec![a.sha256.clone()]);
        assert_eq!(r.k.st().rule_sets.len(), 1);
    }

    // 冷启动：规则集从落盘读回交给内核，节点照常起服务
    {
        let mut r = Rig::new(Some(tmp.path()), "s");
        r.s.start();
        assert!(r.k.st().inbounds.contains_key("n"));
        assert!(r.k.st().rule_sets.contains(&a.sha256));
        assert_eq!(r.s.rule_sets_fn()(), vec![a.sha256.clone()]);
    }

    // 落盘内容被改坏：删掉这份，按缺规则集记台账等面板补发；待重试的配置引用的摘要不被清理掉
    std::fs::write(file(&a), b"{}").unwrap();
    let mut r = Rig::new(Some(tmp.path()), "s");
    r.s.start();
    assert!(r.k.st().inbounds.is_empty());
    assert!(!file(&a).exists());
    assert_eq!(
        r.s.nodes["n"].failed.as_ref().unwrap().reason,
        "rule_set_missing"
    );
    r.welcome();
    push(&mut r, vec![a.clone()]);
    r.house();
    assert!(r.k.st().inbounds.contains_key("n"));
}
