//! acme 端到端：本地假 ACME 服务端（`fake_ca`）上走完 HTTP-01 / DNS-01 签发、落盘复用、续期、
//! ARI、回收、清空，以及各类失败的原因码。真实 CA 与真域名不在此测（记未验证）。

use std::collections::{BTreeMap, HashMap};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, SystemTime};

use super::dns01::{BoxFut, Provider};
use super::fake_ca::{Fail, FakeCa};
use super::issuer::Issuer;
use super::reason::{self, IssueError};
use super::store::{Store, dir_name};
use super::*;

/// 占一个空闲端口号（随即释放，给 HTTP-01 用）。
fn free_port() -> u16 {
    std::net::TcpListener::bind("[::]:0")
        .unwrap()
        .local_addr()
        .unwrap()
        .port()
}

struct Clock(Arc<AtomicU64>);

impl Clock {
    fn new() -> Self {
        Self(Arc::new(AtomicU64::new(0)))
    }
    fn advance(&self, d: Duration) {
        self.0.fetch_add(d.as_secs(), Ordering::SeqCst);
    }
    fn func(&self) -> Arc<dyn Fn() -> SystemTime + Send + Sync> {
        let off = self.0.clone();
        Arc::new(move || SystemTime::now() + Duration::from_secs(off.load(Ordering::SeqCst)))
    }
}

fn options(ca: &FakeCa, dir: &std::path::Path, port: u16) -> Options {
    Options {
        dir: dir.to_path_buf(),
        directory_url: ca.directory_url.clone(),
        http_port: port,
        ca_pem: ca.ca_pem.clone(),
        roots_only: true,
        dns_no_wait: true,
        ..Default::default()
    }
}

async fn setup() -> (FakeCa, tempfile::TempDir, Options) {
    let port = free_port();
    let ca = FakeCa::start(port).await;
    let dir = tempfile::tempdir().unwrap();
    let opts = options(&ca, dir.path(), port);
    (ca, dir, opts)
}

fn want(id: &str) -> Vec<CertWant> {
    vec![CertWant {
        identifier: id.to_owned(),
        dns: None,
    }]
}

/// 测试用 DNS 托管商：TXT 写进假 CA 的表。
struct FakeDns {
    records: Arc<Mutex<HashMap<String, String>>>,
    cleaned: Arc<Mutex<Vec<String>>>,
}

impl Provider for FakeDns {
    fn present<'a>(&'a self, name: &'a str, value: &'a str) -> BoxFut<'a, Result<(), IssueError>> {
        Box::pin(async move {
            self.records
                .lock()
                .unwrap()
                .insert(name.to_owned(), value.to_owned());
            Ok(())
        })
    }
    fn cleanup<'a>(&'a self, name: &'a str, _value: &'a str) -> BoxFut<'a, Result<(), String>> {
        Box::pin(async move {
            self.records.lock().unwrap().remove(name);
            self.cleaned.lock().unwrap().push(name.to_owned());
            Ok(())
        })
    }
}

#[tokio::test]
async fn http01_issue_persist_and_serve() {
    let (ca, dir, opts) = setup().await;
    let m = Manager::new(opts).unwrap();
    let mut updates = m.take_updates().unwrap();
    assert!(m.take_updates().is_none());
    m.want(want(" Node.Example.TEST. "));
    assert!(m.certificate("node.example.test").is_none());
    m.step().await;
    assert_eq!(updates.try_recv().unwrap(), "node.example.test");
    let ck = m.certificate("NODE.example.test.").expect("签发后可取");
    assert_eq!(ck.cert.len(), 2, "叶子 + CA");
    let st = m.status("node.example.test");
    assert!(st.error_code.is_empty(), "{st:?}");
    assert!(st.not_after.is_some());
    {
        let c = ca.lock();
        assert_eq!(c.accounts_created, 1);
        assert_eq!(c.orders.len(), 1);
        assert_eq!(
            c.orders[0].identifiers[0],
            ("dns".into(), "node.example.test".into())
        );
        assert_eq!(c.orders[0].profile, None, "域名用 CA 缺省档");
        assert!(c.orders[0].replaces.is_none());
    }
    // 落盘：账户 SEC1 PEM、证书目录 bundle.pem（私钥在前）与 meta.json
    let acc = std::fs::read_to_string(dir.path().join("account.json")).unwrap();
    let acc: serde_json::Value = serde_json::from_str(&acc).unwrap();
    assert_eq!(acc["directory_url"], ca.directory_url.as_str());
    assert!(super::der::unpem("EC PRIVATE KEY", acc["key_pem"].as_str().unwrap()).is_ok());
    let cdir = dir.path().join("certs").join(dir_name("node.example.test"));
    let bundle = std::fs::read_to_string(cdir.join("bundle.pem")).unwrap();
    let (k, c) = (
        bundle.find("PRIVATE KEY").unwrap(),
        bundle.find("CERTIFICATE").unwrap(),
    );
    assert!(k < c, "私钥在前、证书链在后");
    let meta: serde_json::Value =
        serde_json::from_str(&std::fs::read_to_string(cdir.join("meta.json")).unwrap()).unwrap();
    assert_eq!(meta["identifier"], "node.example.test");
    assert!(meta.get("profile").is_none());
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let mode = |p: &std::path::Path| std::fs::metadata(p).unwrap().permissions().mode() & 0o777;
        assert_eq!(mode(&dir.path().join("account.json")), 0o600);
        assert_eq!(mode(&cdir.join("bundle.pem")), 0o600);
        assert_eq!(mode(&cdir), 0o700);
    }
    // 新管理器读盘即可用，不联网
    let m2 = Manager::new(options(&ca, dir.path(), 1)).unwrap();
    assert!(m2.certificate("node.example.test").is_some());
}

#[tokio::test]
async fn ip_identifier_uses_shortlived() {
    let (ca, _dir, opts) = setup().await;
    let m = Manager::new(opts).unwrap();
    m.want(want("[::ffff:127.0.0.1]"));
    m.step().await;
    assert!(m.certificate("127.0.0.1").is_some());
    let c = ca.lock();
    assert_eq!(
        c.orders[0].identifiers[0],
        ("ip".into(), "127.0.0.1".into())
    );
    assert_eq!(c.orders[0].profile.as_deref(), Some(PROFILE_SHORTLIVED));
}

#[tokio::test]
async fn renew_reuses_account_and_sends_replaces() {
    let (ca, dir, opts) = setup().await;
    let m = Manager::new(opts.clone()).unwrap();
    m.want(want("a.example.test"));
    m.step().await;
    let first = m.certificate("a.example.test").unwrap();
    drop(m);

    // 新进程：读盘账户与证书；时钟推到续期点之后（90 天证书过三分之二）
    let clock = Clock::new();
    clock.advance(Duration::from_secs(61 * 86400));
    let m = Manager::new(Options {
        now: Some(clock.func()),
        ..opts.clone()
    })
    .unwrap();
    let mut updates = m.take_updates().unwrap();
    m.want(want("a.example.test"));
    m.step().await;
    assert!(
        updates.try_recv().is_ok(),
        "{:?}",
        m.status("a.example.test")
    );
    let second = m.certificate("a.example.test").unwrap();
    assert_ne!(first.cert[0], second.cert[0], "已换新证书");
    // 已建立连接手里的旧证书仍完整可用（Arc 不受换证影响）
    assert_eq!(first.cert.len(), 2);
    {
        let c = ca.lock();
        assert_eq!(c.accounts_created, 1, "复用落盘账户");
        assert_eq!(c.orders.len(), 2);
        assert!(c.orders[1].replaces.is_some(), "续期带 ARI replaces");
    }

    // CA 拒绝 replaces（alreadyReplaced）：去掉 replaces 重下
    ca.lock().reject_replaces = true;
    clock.advance(Duration::from_secs(61 * 86400));
    m.step().await;
    assert!(
        updates.try_recv().is_ok(),
        "{:?} {:?}",
        m.status("a.example.test"),
        ca.lock().orders
    );
    let c = ca.lock();
    assert_eq!(c.orders.len(), 4);
    assert!(c.orders[2].replaces.is_some());
    assert!(c.orders[3].replaces.is_none());
    drop(c);
    drop(dir);
}

#[tokio::test]
async fn ari_window_drives_renewal() {
    let (ca, _dir, opts) = setup().await;
    let m = Manager::new(opts).unwrap();
    m.want(want("ari.example.test"));
    m.step().await;
    let first = m.certificate("ari.example.test").unwrap();
    // 下一步查 ARI：窗口在 30–31 天后 → 续期时刻记窗口起点，不立即续
    m.step().await;
    assert_eq!(ca.lock().ari_queries, 1);
    let st = m.status("ari.example.test");
    let at = st.next_attempt.unwrap();
    let d = at.duration_since(SystemTime::now()).unwrap();
    assert!(
        d > Duration::from_secs(29 * 86400) && d < Duration::from_secs(31 * 86400),
        "{d:?}"
    );
    assert_eq!(ca.lock().orders.len(), 1);

    // 6 小时内不重复查
    m.step().await;
    assert_eq!(ca.lock().ari_queries, 1);
    assert!(Arc::ptr_eq(
        &first,
        &m.certificate("ari.example.test").unwrap()
    ));
}

#[tokio::test]
async fn ari_past_window_renews_now() {
    let (ca, _dir, opts) = setup().await;
    let m = Manager::new(opts).unwrap();
    m.want(want("early.example.test"));
    m.step().await;
    let past = SystemTime::now() - Duration::from_secs(3600);
    ca.lock().ari_window = Some((past - Duration::from_secs(60), past));
    m.step().await; // 查 ARI：窗口已过 → 续期时刻 = 现在
    m.step().await; // 续期
    assert_eq!(ca.lock().orders.len(), 2);
}

#[tokio::test]
async fn dns01_issue_and_cleanup() {
    let (ca, _dir, mut opts) = setup().await;
    let cleaned = Arc::new(Mutex::new(Vec::new()));
    opts.dns_override = Some(Arc::new(FakeDns {
        records: ca.lock().dns.clone(),
        cleaned: cleaned.clone(),
    }));
    let m = Manager::new(opts).unwrap();
    let mut env = BTreeMap::new();
    env.insert(
        "CF_DNS_API_TOKEN".to_owned(),
        "token-value-123456".to_owned(),
    );
    m.want(vec![
        CertWant {
            identifier: "dns.example.test".into(),
            dns: None,
        },
        // 同一标识符带 DNS 配置的优先
        CertWant {
            identifier: "DNS.example.test".into(),
            dns: Some(DnsChallenge {
                provider: "cloudflare".into(),
                env,
            }),
        },
    ]);
    m.step().await;
    assert!(
        m.certificate("dns.example.test").is_some(),
        "{:?}",
        m.status("dns.example.test")
    );
    assert_eq!(
        *cleaned.lock().unwrap(),
        vec!["_acme-challenge.dns.example.test".to_owned()]
    );
    assert!(ca.lock().dns.lock().unwrap().is_empty());
}

#[tokio::test]
async fn failure_reason_codes() {
    let (ca, dir, opts) = setup().await;
    let store = Store::new(dir.path()).unwrap();
    let is = Issuer::new(&store, &opts, false).await.unwrap();

    let mut f = Fail::new(429, "rateLimited", "too many certificates");
    f.retry_after = Some(7200);
    ca.lock().fail_order = Some(f);
    let e = is.obtain("r.example.test", None, None).await.unwrap_err();
    assert_eq!(e.code, reason::RATE_LIMITED);
    assert_eq!(e.retry_after, Some(Duration::from_secs(7200)));

    ca.lock().fail_order = Some(Fail::new(400, "rejectedIdentifier", "forbidden name"));
    let e = is.obtain("r.example.test", None, None).await.unwrap_err();
    assert_eq!(e.code, reason::REJECTED_IDENTIFIER);
    assert_eq!(e.detail, "forbidden name");

    ca.lock().fail_challenge = Some(Fail::new(403, "caa", "CAA record forbids issuance"));
    let e = is.obtain("r.example.test", None, None).await.unwrap_err();
    assert_eq!(e.code, reason::CAA_FORBIDDEN, "{e:?}");
    ca.lock().fail_challenge = None;

    // 端口被占：不下单直接报 challenge_port_busy
    let hold = socket2::Socket::new(socket2::Domain::IPV6, socket2::Type::STREAM, None).unwrap();
    hold.set_only_v6(false).unwrap();
    hold.bind(&std::net::SocketAddr::from(([0u16; 8], opts.http_port)).into())
        .unwrap();
    hold.listen(1).unwrap();
    let e = is.obtain("r.example.test", None, None).await.unwrap_err();
    assert_eq!(e.code, reason::CHALLENGE_PORT_BUSY, "{e:?}");
    drop(hold);

    // DNS-01 给 IP
    let d = DnsChallenge {
        provider: "cloudflare".into(),
        env: BTreeMap::new(),
    };
    let e = is.obtain("127.0.0.1", None, Some(&d)).await.unwrap_err();
    assert_eq!(e.code, reason::DNS_CONFIG_INVALID);

    // 账户在 CA 那边不存在
    ca.lock().forget_accounts = true;
    let e = is.obtain("r.example.test", None, None).await.unwrap_err();
    assert!(e.account_missing, "{e:?}");

    // CA 连不上
    let dead = Options {
        directory_url: "https://127.0.0.1:1/dir".into(),
        ..opts.clone()
    };
    let Err(e) = Issuer::new(&Store::new(&dir.path().join("x")).unwrap(), &dead, false).await
    else {
        panic!("CA 连不上却注册成功");
    };
    assert_eq!(e.code, reason::ACME_UNREACHABLE, "{e:?}");
}

#[tokio::test]
async fn manager_backoff_and_reregister() {
    let (ca, _dir, opts) = setup().await;
    let clock = Clock::new();
    let m = Manager::new(Options {
        now: Some(clock.func()),
        ..opts
    })
    .unwrap();
    ca.lock().fail_order = Some(Fail::new(400, "rejectedIdentifier", "nope"));
    m.want(want("b.example.test"));
    m.step().await;
    let st = m.status("b.example.test");
    assert_eq!(st.error_code, reason::REJECTED_IDENTIFIER);
    let wait = st
        .next_attempt
        .unwrap()
        .duration_since(SystemTime::now())
        .unwrap();
    assert!(
        wait > Duration::from_secs(13 * 60) && wait < Duration::from_secs(17 * 60),
        "{wait:?}"
    );
    // 退避期间不再下单
    m.step().await;
    assert_eq!(ca.lock().orders.len(), 1);

    // 账户被 CA 遗忘 → 下次强制重新注册后成功
    {
        let mut c = ca.lock();
        c.forget_accounts = true;
    }
    clock.advance(Duration::from_secs(20 * 60));
    m.step().await;
    assert!(!m.status("b.example.test").error_code.is_empty());
    ca.lock().forget_accounts = false;
    clock.advance(Duration::from_secs(40 * 60));
    m.step().await;
    assert!(
        m.certificate("b.example.test").is_some(),
        "{:?}",
        m.status("b.example.test")
    );
    assert_eq!(ca.lock().accounts_created, 2);
    assert!(m.status("b.example.test").error_code.is_empty());
}

#[tokio::test]
async fn dns_change_clears_backoff() {
    let (ca, _dir, mut opts) = setup().await;
    opts.dns_override = Some(Arc::new(FakeDns {
        records: ca.lock().dns.clone(),
        cleaned: Arc::default(),
    }));
    let m = Manager::new(opts).unwrap();
    ca.lock().fail_order = Some(Fail::new(400, "rejectedIdentifier", "nope"));
    m.want(want("c.example.test"));
    m.step().await;
    assert!(m.status("c.example.test").next_attempt.is_some());
    // 改成 DNS-01：立即重试
    m.want(vec![CertWant {
        identifier: "c.example.test".into(),
        dns: Some(DnsChallenge {
            provider: "cloudflare".into(),
            env: BTreeMap::new(),
        }),
    }]);
    assert!(m.status("c.example.test").next_attempt.is_none());
    m.step().await;
    assert!(m.certificate("c.example.test").is_some());
}

#[tokio::test]
async fn unused_recycled_after_seven_days_and_purge() {
    let (ca, dir, opts) = setup().await;
    let clock = Clock::new();
    let m = Manager::new(Options {
        now: Some(clock.func()),
        ..opts
    })
    .unwrap();
    m.want(want("d.example.test"));
    m.step().await;
    m.want(want("e.example.test"));
    m.step().await;
    let ddir = dir.path().join("certs").join(dir_name("d.example.test"));
    assert!(ddir.exists());
    // 不想要了：7 天内仍保留
    clock.advance(Duration::from_secs(6 * 86400));
    m.step().await;
    assert!(m.certificate("d.example.test").is_some());
    clock.advance(Duration::from_secs(2 * 86400));
    m.step().await;
    assert!(m.certificate("d.example.test").is_none());
    assert!(!ddir.exists());
    assert!(m.certificate("e.example.test").is_some());

    m.purge().unwrap();
    assert!(m.certificate("e.example.test").is_none());
    assert!(!dir.path().join("account.json").exists());
    assert!(
        !dir.path()
            .join("certs")
            .join(dir_name("e.example.test"))
            .exists()
    );
    drop(ca);
}

#[tokio::test]
async fn run_loop_issues_in_background() {
    let (_ca, _dir, opts) = setup().await;
    let m = Manager::new(opts).unwrap();
    let mut updates = m.take_updates().unwrap();
    let task = tokio::spawn(m.clone().run());
    m.want(want("bg.example.test"));
    let id = tokio::time::timeout(Duration::from_secs(30), updates.recv())
        .await
        .unwrap()
        .unwrap();
    assert_eq!(id, "bg.example.test");
    task.abort();
}
