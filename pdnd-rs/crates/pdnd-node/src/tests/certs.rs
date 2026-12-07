//! 入站证书自动申请的编排（Go `node/certs_test.go` 的口径）：证书没到报 cert_pending、不碰内核；证书一到立即重装；
//! 心跳报 cert 与 cert_expired；换证书名字时旧名字照常续期直到新配置装上；Tombstone 清空；手填证书报到期时间。

use std::collections::HashSet;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::SystemTime;

use super::*;
use crate::certs::{CertManager, CertStatus, CertWant};

#[derive(Default)]
struct FakeCerts {
    have: Mutex<HashSet<String>>,
    wants: Mutex<Vec<Vec<String>>>,
    status: Mutex<HashMap<String, CertStatus>>,
    purged: AtomicBool,
}

impl FakeCerts {
    fn last_want(&self) -> Vec<String> {
        self.wants
            .lock()
            .unwrap()
            .last()
            .cloned()
            .unwrap_or_default()
    }
    fn issue(&self, id: &str, not_after: SystemTime) {
        self.have.lock().unwrap().insert(id.into());
        self.status.lock().unwrap().insert(
            id.into(),
            CertStatus {
                identifier: id.into(),
                not_after: Some(not_after),
                ..Default::default()
            },
        );
    }
}

impl CertManager for FakeCerts {
    fn has_certificate(&self, id: &str) -> bool {
        self.have.lock().unwrap().contains(id)
    }
    fn want(&self, wants: Vec<CertWant>) {
        self.wants
            .lock()
            .unwrap()
            .push(wants.into_iter().map(|w| w.identifier).collect());
    }
    fn status(&self, id: &str) -> CertStatus {
        self.status
            .lock()
            .unwrap()
            .get(id)
            .cloned()
            .unwrap_or_else(|| CertStatus {
                identifier: id.into(),
                ..Default::default()
            })
    }
    fn purge(&self) -> Result<(), String> {
        self.purged.store(true, Ordering::SeqCst);
        Ok(())
    }
}

fn nc_json(id: &str, body: String) -> NodeConfig {
    let body = body.into_bytes();
    NodeConfig {
        node_id: id.into(),
        node_type: "vless".into(),
        content_sha256: content_digest(&body),
        config_json: body,
    }
}

fn nc_acme(id: &str, port: u16, name: &str) -> NodeConfig {
    nc_json(
        id,
        format!(
            r#"{{"server_port":{port},"tls":true,"cert_mode":"ACME","cert_identifier":"{name}"}}"#
        ),
    )
}

fn rig_with(certs: Option<Arc<FakeCerts>>) -> Rig {
    let mut r = Rig::new(None, "s");
    r.s.certs = certs.map(|c| c as crate::certs::SharedCertManager);
    r.welcome();
    r.link.take();
    r
}

fn heartbeat(r: &mut Rig) -> Vec<NodeRuntime> {
    r.s.send_heartbeat();
    runtimes(&r.link.take())
}

fn unix(t: SystemTime) -> i64 {
    t.duration_since(SystemTime::UNIX_EPOCH).unwrap().as_secs() as i64
}

#[test]
fn pending_until_cert_arrives_then_reinstall() {
    let fc = Arc::new(FakeCerts::default());
    fc.status.lock().unwrap().insert(
        "node.example.test".into(),
        CertStatus {
            identifier: "node.example.test".into(),
            error_code: "validation_failed".into(),
            error_detail: "http-01 不通".into(),
            next_attempt: Some(SystemTime::UNIX_EPOCH + Duration::from_secs(1_000)),
            ..Default::default()
        },
    );
    let mut r = rig_with(Some(fc.clone()));
    let c = nc_acme("a", 443, " Node.Example.Test. ");
    r.config(vec![c.clone()]);
    // 需求先交给证书管理（规整过的名字），入站不碰内核，回执 cert_pending
    assert_eq!(fc.last_want(), vec!["node.example.test"]);
    assert!(r.k.st().inbounds.is_empty());
    assert_eq!(
        config_acks(&r.link.take()),
        vec![ack("a", &sha8(&c), ConfigPhase::Failed, "cert_pending")]
    );
    let rt = &heartbeat(&mut r)[0];
    assert_eq!(rt.status, RuntimeStatus::Down as i32);
    assert_eq!(rt.reason, "cert_pending");
    let cert = rt.cert.as_ref().unwrap();
    assert_eq!(cert.identifier, "node.example.test");
    assert_eq!(cert.error_code, "validation_failed");
    assert_eq!(cert.next_attempt_unix, 1_000);
    // 别的名字的证书到了：不动
    r.s.on_cert_ready("other.example.test");
    assert!(r.k.st().inbounds.is_empty());
    // 证书到了：不等台账退避立刻重装
    let exp = SystemTime::now() + Duration::from_secs(86_400);
    fc.issue("node.example.test", exp);
    r.s.on_cert_ready("node.example.test");
    assert!(r.k.st().inbounds.contains_key("a"));
    assert_eq!(
        config_acks(&r.link.take()),
        vec![ack("a", &sha8(&c), ConfigPhase::Switched, "")]
    );
    let rt = &heartbeat(&mut r)[0];
    assert_eq!(rt.status, RuntimeStatus::Running as i32);
    assert_eq!(rt.cert.as_ref().unwrap().not_after_unix, unix(exp));
}

#[test]
fn without_manager_acme_stays_pending() {
    let mut r = rig_with(None);
    let c = nc_acme("a", 443, "node.example.test");
    r.config(vec![c.clone()]);
    assert!(r.k.st().inbounds.is_empty());
    assert_eq!(
        config_acks(&r.link.take()),
        vec![ack("a", &sha8(&c), ConfigPhase::Failed, "cert_pending")]
    );
    let rt = &heartbeat(&mut r)[0];
    assert_eq!(rt.reason, "cert_pending");
    assert_eq!(
        rt.cert.as_ref().unwrap(),
        &pdnd_panel::nodev1::CertStatus {
            identifier: "node.example.test".into(),
            ..Default::default()
        }
    );
    // 非 acme 节点照常装
    r.config(vec![nc("b", 8443)]);
    assert!(r.k.st().inbounds.contains_key("b"));
}

#[test]
fn expired_cert_degrades() {
    let fc = Arc::new(FakeCerts::default());
    fc.issue(
        "node.example.test",
        SystemTime::now() - Duration::from_secs(5),
    );
    let mut r = rig_with(Some(fc));
    r.config(vec![nc_acme("a", 443, "node.example.test")]);
    assert!(r.k.st().inbounds.contains_key("a"));
    let rt = &heartbeat(&mut r)[0];
    assert_eq!(rt.status, RuntimeStatus::Degraded as i32);
    assert_eq!(rt.reason, "cert_expired");
}

/// 换证书名字：新证书没到时旧配置继续服务，旧名字也留在需求里照常续期；新的装上后旧名字交回（闲置计时）。
#[test]
fn renamed_cert_keeps_old_until_switched() {
    let fc = Arc::new(FakeCerts::default());
    fc.issue(
        "old.example.test",
        SystemTime::now() + Duration::from_secs(86_400),
    );
    let mut r = rig_with(Some(fc.clone()));
    r.config(vec![nc_acme("a", 443, "old.example.test")]);
    assert_eq!(fc.last_want(), vec!["old.example.test"]);
    let c2 = nc_acme("a", 443, "new.example.test");
    r.config(vec![c2.clone()]);
    assert_eq!(fc.last_want(), vec!["new.example.test", "old.example.test"]);
    // 降级运行：旧配置在服务，原因 cert_pending，cert 报新名字
    let rt = &heartbeat(&mut r)[0];
    assert_eq!(rt.status, RuntimeStatus::Degraded as i32);
    assert_eq!(rt.reason, "cert_pending");
    assert_eq!(rt.cert.as_ref().unwrap().identifier, "new.example.test");
    fc.issue(
        "new.example.test",
        SystemTime::now() + Duration::from_secs(86_400),
    );
    r.s.on_cert_ready("new.example.test");
    assert_eq!(fc.last_want(), vec!["new.example.test"]);
    let rt = &heartbeat(&mut r)[0];
    assert_eq!(rt.status, RuntimeStatus::Running as i32);
    assert_eq!(rt.cert.as_ref().unwrap().identifier, "new.example.test");
}

#[test]
fn tombstone_purges_and_file_cert_reports_expiry() {
    let fc = Arc::new(FakeCerts::default());
    let mut r = rig_with(Some(fc.clone()));
    // 手填证书：报第一张证书的到期时间，不带标识符
    let tmp = tempfile::tempdir().unwrap();
    let cert = rcgen::generate_simple_self_signed(vec!["file.example.test".into()]).unwrap();
    let path = tmp.path().join("cert.pem");
    std::fs::write(&path, cert.cert.pem()).unwrap();
    let body =
        serde_json::json!({"server_port": 443, "tls": true, "cert_path": path, "key_path": "/x"});
    r.config(vec![nc_json("f", body.to_string())]);
    let rt = &heartbeat(&mut r)[0];
    let c = rt.cert.as_ref().unwrap();
    assert!(c.identifier.is_empty());
    assert!(c.not_after_unix > unix(SystemTime::now()), "{c:?}");
    assert_eq!(rt.status, RuntimeStatus::Running as i32);

    r.s.stop_all_for_tombstone("gone");
    assert!(fc.purged.load(Ordering::SeqCst));
}

#[test]
fn identifier_and_want_parsing() {
    use crate::certs::{inbound_cert_want, is_acme, normalize_identifier};
    assert_eq!(normalize_identifier(" [::ffff:10.0.0.1] "), "10.0.0.1");
    assert_eq!(normalize_identifier("[2001:DB8::1]"), "2001:db8::1");
    assert_eq!(normalize_identifier("A.Example.Test."), "a.example.test");
    let doc: serde_json::Map<String, serde_json::Value> =
        serde_json::from_value(serde_json::json!({
            "cert_mode": " acme ", "cert_identifier": "x.test", "cert_challenge": "DNS",
            "dns_provider": " CloudFlare ", "dns_env": {"CF_DNS_API_TOKEN": "t", "n": 1}
        }))
        .unwrap();
    assert!(is_acme(&doc));
    let w = inbound_cert_want(&doc);
    let dns = w.dns.unwrap();
    assert_eq!(dns.provider, "cloudflare");
    assert_eq!(dns.env.len(), 1);
}
