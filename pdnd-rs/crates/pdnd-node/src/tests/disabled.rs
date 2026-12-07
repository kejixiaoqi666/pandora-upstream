//! 本机关闭的协议（`disabled_protocols`）：这类节点不碰内核、回执 protocol_disabled:<协议>，其余节点照常；到了重试点也不装。

use super::*;

fn fraw_nc(id: &str, port: u16) -> NodeConfig {
    NodeConfig {
        node_type: "fraw".into(),
        ..nc(id, port)
    }
}

#[test]
fn disabled_protocol_skipped_others_served() {
    let mut r = Rig::new(None, "s");
    r.s.disabled_protocols = vec!["fraw".into()];
    r.welcome();
    let (f, a) = (fraw_nc("f", 8443), nc("a", 443));
    r.config(vec![f.clone(), a.clone()]);
    let acks = config_acks(&r.link.take());
    assert!(
        acks.contains(&ack(
            "f",
            &sha8(&f),
            ConfigPhase::Failed,
            "protocol_disabled:fraw"
        )),
        "{acks:?}"
    );
    assert!(
        acks.contains(&ack("a", &sha8(&a), ConfigPhase::Switched, "")),
        "{acks:?}"
    );
    let ids = |r: &Rig| {
        let mut v: Vec<String> = r.k.st().inbounds.keys().cloned().collect();
        v.sort();
        v
    };
    assert_eq!(ids(&r), vec!["a".to_string()]);

    // 过了重试点也仍然不装（开关在进程生命周期内不变）
    r.advance(Duration::from_secs(400));
    r.house();
    assert_eq!(ids(&r), vec!["a".to_string()]);
}

#[test]
fn not_disabled_by_default() {
    let mut r = Rig::new(None, "s");
    r.welcome();
    let f = fraw_nc("f", 8443);
    r.config(vec![f.clone()]);
    assert_eq!(
        config_acks(&r.link.take()),
        vec![ack("f", &sha8(&f), ConfigPhase::Switched, "")]
    );
    assert!(r.k.st().inbounds.contains_key("f"));
}
