//! 向 CA 注册账户、下单、应答验证、取证书、查 ARI，同 Go 版 `certs/issuer.go`（lego 换成 instant-acme）。

use std::collections::HashMap;
use std::future::Future;
use std::net::{IpAddr, SocketAddr};
use std::pin::Pin;
use std::sync::{Arc, Mutex};
use std::time::{Duration, SystemTime};

use bytes::Bytes;
use instant_acme::{
    Account, AccountBuilder, AuthorizationStatus, BodyWrapper, BytesResponse,
    CertificateIdentifier, ChallengeType, HttpClient, Identifier, NewAccount, NewOrder,
    OrderStatus, RetryPolicy,
};
use pdnd_reality::rustls;
use rustls::pki_types::pem::PemObject;
use rustls::pki_types::{CertificateDer, PrivatePkcs8KeyDer};

use super::reason::{self, IssueError};
use super::schedule::{ARI_POLL_INTERVAL, profile_for};
use super::store::{AccountFile, Store};
use super::{DnsChallenge, LETS_ENCRYPT, Options, der, dns01};

/// 单次 HTTP 请求时限，同 Go `http.Client{Timeout: 30s}`。
const HTTP_TIMEOUT: Duration = Duration::from_secs(30);
/// 等订单就绪 / 出证的轮询时限。
const POLL_TIMEOUT: Duration = Duration::from_secs(180);

pub(super) struct Issuer {
    account: Account,
    /// 最近一次 429/503 响应的 Retry-After（instant-acme 的问题文档不带响应头）
    retry_after: RetrySlot,
    http_port: u16,
    opts: Options,
}

type RetrySlot = Arc<Mutex<Option<Duration>>>;

/// 带总时限的 HTTP 客户端（instant-acme 对 hyper 客户端有现成实现，这里套一层超时，
/// 并记下限流响应的 Retry-After 秒数，供 rate_limited / paused 定下次重试）。
struct Timed<C>(C, RetrySlot);

impl<C: HttpClient> HttpClient for Timed<C> {
    fn request(
        &self,
        req: http::Request<BodyWrapper<Bytes>>,
    ) -> Pin<Box<dyn Future<Output = Result<BytesResponse, instant_acme::Error>> + Send>> {
        let fut = self.0.request(req);
        let slot = self.1.clone();
        Box::pin(async move {
            let rsp = tokio::time::timeout(HTTP_TIMEOUT, fut)
                .await
                .unwrap_or_else(|_| {
                    Err(instant_acme::Error::Other(Box::new(std::io::Error::new(
                        std::io::ErrorKind::TimedOut,
                        "ACME 请求超时",
                    ))))
                })?;
            let status = rsp.parts.status.as_u16();
            if status == 429 || status == 503 {
                let secs = rsp
                    .parts
                    .headers
                    .get(http::header::RETRY_AFTER)
                    .and_then(|v| v.to_str().ok())
                    .and_then(|v| v.trim().parse::<u64>().ok());
                if let Some(s) = secs {
                    *slot.lock().unwrap_or_else(|e| e.into_inner()) = Some(Duration::from_secs(s));
                }
            }
            Ok(rsp)
        })
    }
}

/// 连 CA 的 HTTPS 客户端：系统根（平台验证器）+ `ca_file` 的额外根；TLS ≥ 1.2。
fn http_client(opts: &Options, slot: &RetrySlot) -> Result<Box<dyn HttpClient>, IssueError> {
    let provider = Arc::new(rustls::crypto::ring::default_provider());
    let extra: Vec<CertificateDer<'static>> = CertificateDer::pem_slice_iter(&opts.ca_pem)
        .collect::<Result<_, _>>()
        .map_err(|e| IssueError::new(reason::ACCOUNT_FAILED, format!("acme.ca_file: {e}")))?;
    let builder = rustls::ClientConfig::builder_with_provider(provider.clone())
        .with_safe_default_protocol_versions()
        .map_err(|e| IssueError::new(reason::ACCOUNT_FAILED, e))?;
    let cfg = if opts.roots_only {
        let mut roots = rustls::RootCertStore::empty();
        for c in extra {
            roots
                .add(c)
                .map_err(|e| IssueError::new(reason::ACCOUNT_FAILED, e))?;
        }
        builder.with_root_certificates(roots).with_no_client_auth()
    } else {
        let v = rustls_platform_verifier::Verifier::new_with_extra_roots(extra, provider)
            .map_err(|e| IssueError::new(reason::ACCOUNT_FAILED, e))?;
        builder
            .dangerous()
            .with_custom_certificate_verifier(Arc::new(v))
            .with_no_client_auth()
    };
    let conn = hyper_rustls::HttpsConnectorBuilder::new()
        .with_tls_config(cfg)
        .https_only()
        .enable_http1()
        .enable_http2()
        .build();
    let client = hyper_util::client::legacy::Client::builder(hyper_util::rt::TokioExecutor::new())
        .build::<_, BodyWrapper<Bytes>>(conn);
    Ok(Box::new(Timed(client, slot.clone())))
}

/// 注册账户阶段的错误：连不上照原码，其余算 account_failed（同 Go `wrapAccountErr`）。
fn account_err(e: &instant_acme::Error) -> IssueError {
    let c = reason::classify(e);
    if c.code == reason::ACME_UNREACHABLE {
        c
    } else {
        IssueError {
            code: reason::ACCOUNT_FAILED,
            ..c
        }
    }
}

fn store_err(e: impl std::fmt::Display) -> IssueError {
    IssueError::new(reason::STORE_FAILED, e)
}

impl Issuer {
    /// 复用落盘账户（目录地址一致时），否则注册新账户（无邮箱、同意订户协议）并写回。
    pub async fn new(st: &Store, opts: &Options, force: bool) -> Result<Self, IssueError> {
        let dir_url = match opts.directory_url.trim() {
            "" => LETS_ENCRYPT.to_owned(),
            s => s.to_owned(),
        };
        let http_port = if opts.http_port == 0 {
            80
        } else {
            opts.http_port
        };
        let slot = RetrySlot::default();
        if !force {
            if let Some(acc) = st.load_account().map_err(store_err)? {
                if acc.directory_url == dir_url && !acc.key_pem.is_empty() && !acc.uri.is_empty() {
                    let sec1 = der::unpem("EC PRIVATE KEY", &acc.key_pem).map_err(store_err)?;
                    let p8 = der::pkcs8_from_sec1(&sec1).map_err(store_err)?;
                    let account = AccountBuilder::from_parts(
                        Account::builder_with_http(http_client(opts, &slot)?),
                        acc.uri,
                        PrivatePkcs8KeyDer::from(p8),
                        dir_url,
                    )
                    .await
                    .map_err(|e| account_err(&e))?;
                    return Ok(Self {
                        account,
                        retry_after: slot,
                        http_port,
                        opts: opts.clone(),
                    });
                }
            }
        }
        let (account, creds) = Account::builder_with_http(http_client(opts, &slot)?)
            .create(
                &NewAccount {
                    contact: &[],
                    terms_of_service_agreed: true,
                    only_return_existing: false,
                },
                dir_url.clone(),
                None,
            )
            .await
            .map_err(|e| account_err(&e))?;
        let sec1 =
            der::sec1_from_pkcs8(creds.private_key().secret_pkcs8_der()).map_err(store_err)?;
        st.save_account(&AccountFile {
            directory_url: dir_url,
            uri: account.id().to_owned(),
            key_pem: der::pem("EC PRIVATE KEY", &sec1),
        })
        .map_err(store_err)?;
        Ok(Self {
            account,
            retry_after: slot,
            http_port,
            opts: opts.clone(),
        })
    }

    /// 申请一张证书；`previous` 是要替换的旧叶子（带 ARI replaces）。返回（证书链 PEM, 私钥 PEM）。
    pub async fn obtain(
        &self,
        id: &str,
        previous: Option<&[u8]>,
        dns: Option<&DnsChallenge>,
    ) -> Result<(String, String), IssueError> {
        *self.retry_after.lock().unwrap_or_else(|e| e.into_inner()) = None;
        let mut res = self.obtain_inner(id, previous, dns).await;
        if let Err(e) = &mut res {
            if e.retry_after.is_none()
                && (e.code == reason::RATE_LIMITED || e.code == reason::PAUSED)
            {
                e.retry_after = self
                    .retry_after
                    .lock()
                    .unwrap_or_else(|e| e.into_inner())
                    .take();
            }
        }
        res
    }

    async fn obtain_inner(
        &self,
        id: &str,
        previous: Option<&[u8]>,
        dns: Option<&DnsChallenge>,
    ) -> Result<(String, String), IssueError> {
        let ip: Option<IpAddr> = id.parse().ok();
        match dns {
            None => {
                // 同一进程里多个管理器（每个面板一个）共用 80 端口：串行
                let _guard = HTTP01_LOCK.lock().await;
                let tokens = Arc::new(Mutex::new(HashMap::new()));
                let server = Http01::start(self.http_port, tokens.clone())?;
                let res = self.order(id, ip, previous, Solver::Http(&tokens)).await;
                // 等监听真正关掉再放锁：abort 只是排队取消，紧接着的下一单会撞上 challenge_port_busy
                server.stop().await;
                res
            }
            Some(_) if ip.is_some() => Err(IssueError::new(
                reason::DNS_CONFIG_INVALID,
                "DNS-01 只能给域名申请证书，IP 地址请用 HTTP-01",
            )),
            Some(d) => {
                let provider = dns01::provider(d, &self.opts)?;
                self.order(id, ip, previous, Solver::Dns(provider.as_ref(), &self.opts))
                    .await
            }
        }
    }

    async fn order(
        &self,
        id: &str,
        ip: Option<IpAddr>,
        previous: Option<&[u8]>,
        solver: Solver<'_>,
    ) -> Result<(String, String), IssueError> {
        let ident = [match ip {
            Some(ip) => Identifier::Ip(ip),
            None => Identifier::Dns(id.to_owned()),
        }];
        let profile = profile_for(id);
        let prev_der = previous.map(|p| CertificateDer::from(p.to_vec()));
        let replaces = prev_der
            .as_ref()
            .and_then(|d| CertificateIdentifier::try_from(d).ok());
        let mk = |with_replaces: bool| {
            let mut o = NewOrder::new(&ident);
            if !profile.is_empty() {
                o = o.profile(profile);
            }
            if let (true, Some(r)) = (with_replaces, replaces.clone()) {
                o = o.replaces(r);
            }
            o
        };
        let mut order = match self.account.new_order(&mk(true)).await {
            Ok(o) => o,
            // 旧证书已被别的订单替换过，或 CA 不支持 ARI：去掉 replaces 重下（同 Go）
            Err(e) if replaces.is_some() && replaced_or_unsupported(&e) => self
                .account
                .new_order(&mk(false))
                .await
                .map_err(|e| reason::classify(&e))?,
            Err(e) => return Err(reason::classify(&e)),
        };

        let mut published: Vec<(String, String)> = Vec::new();
        let res = async {
            let mut authzs = order.authorizations();
            while let Some(a) = authzs.next().await {
                let mut a = a.map_err(|e| reason::classify(&e))?;
                match a.status {
                    AuthorizationStatus::Valid => continue,
                    AuthorizationStatus::Pending => {}
                    s => return Err(IssueError::new(reason::UNKNOWN, format!("授权状态 {s:?}"))),
                }
                let kind = match solver {
                    Solver::Http(_) => ChallengeType::Http01,
                    Solver::Dns(..) => ChallengeType::Dns01,
                };
                let label = format!("{kind:?}");
                let mut ch = a.challenge(kind).ok_or_else(|| {
                    IssueError::new(reason::UNKNOWN, format!("CA 没有提供 {label} 验证"))
                })?;
                let ka = ch.key_authorization();
                match solver {
                    Solver::Http(tokens) => {
                        tokens
                            .lock()
                            .unwrap_or_else(|e| e.into_inner())
                            .insert(ch.token.clone(), ka.as_str().to_owned());
                    }
                    Solver::Dns(p, _) => {
                        let name = format!("_acme-challenge.{id}");
                        let value = ka.dns_value();
                        p.present(&name, &value).await?;
                        published.push((name, value));
                    }
                }
                ch.set_ready().await.map_err(|e| reason::classify(&e))?;
            }
            if let Solver::Dns(_, opts) = solver {
                if !opts.dns_no_wait && !published.is_empty() {
                    tokio::time::sleep(dns01::PROPAGATION_WAIT).await;
                }
            }
            let policy = RetryPolicy::new().timeout(POLL_TIMEOUT);
            let status = order
                .poll_ready(&policy)
                .await
                .map_err(|e| reason::classify(&e))?;
            if status != OrderStatus::Ready {
                return Err(self.failed_reason(&mut order).await);
            }
            let key_pem = order.finalize().await.map_err(|e| reason::classify(&e))?;
            let cert_pem = order
                .poll_certificate(&policy)
                .await
                .map_err(|e| reason::classify(&e))?;
            Ok((cert_pem, key_pem))
        }
        .await;
        if let Solver::Dns(p, _) = solver {
            for (name, value) in &published {
                if let Err(e) = p.cleanup(name, value).await {
                    tracing::debug!(err = %e, "清理 DNS-01 TXT 记录失败");
                }
            }
        }
        res
    }

    /// 订单失败：取验证失败的问题文档分类（CA 的 challenge.error）。
    async fn failed_reason(&self, order: &mut instant_acme::Order) -> IssueError {
        let mut authzs = order.authorizations();
        while let Some(Ok(mut a)) = authzs.next().await {
            if a.refresh().await.is_err() {
                continue;
            }
            if let Some(p) = a.challenges.iter().find_map(|c| c.error.as_ref()) {
                return reason::from_problem(p);
            }
        }
        IssueError::new(reason::VALIDATION_FAILED, "订单验证未通过")
    }

    /// 查 ARI：返回（续期时刻, 下次查询间隔）。同 lego `ShouldRenewAt`：在建议窗口里随机取一刻，
    /// 已过就现在续、6 小时内就按它、更晚则先记窗口起点。
    pub async fn renewal_info(
        &self,
        leaf: &[u8],
        now: SystemTime,
    ) -> Result<(SystemTime, Duration), IssueError> {
        let der = CertificateDer::from(leaf.to_vec());
        let cid = CertificateIdentifier::try_from(&der)
            .map_err(|e| IssueError::new(reason::UNKNOWN, e))?;
        let (info, retry) = self
            .account
            .renewal_info(&cid)
            .await
            .map_err(|e| reason::classify(&e))?;
        let start: SystemTime = info.suggested_window.start.into();
        let end: SystemTime = info.suggested_window.end.into();
        let span = end.duration_since(start).unwrap_or_default();
        let pick = start + span.mul_f64(rand::random::<f64>());
        let renew_at = if pick <= now {
            now
        } else if pick < now + ARI_POLL_INTERVAL {
            pick
        } else {
            start
        };
        let poll = if retry.is_zero() {
            ARI_POLL_INTERVAL
        } else {
            retry
        };
        Ok((renew_at, poll))
    }
}

fn replaced_or_unsupported(e: &instant_acme::Error) -> bool {
    match e {
        instant_acme::Error::Unsupported(_) => true,
        instant_acme::Error::Api(p) => p
            .r#type
            .as_deref()
            .is_some_and(|t| t.ends_with(":alreadyReplaced")),
        _ => false,
    }
}

#[derive(Clone, Copy)]
enum Solver<'a> {
    Http(&'a Arc<Mutex<HashMap<String, String>>>),
    Dns(&'a dyn dns01::Provider, &'a Options),
}

static HTTP01_LOCK: tokio::sync::Mutex<()> = tokio::sync::Mutex::const_new(());

/// HTTP-01 临时应答服务：先绑端口（绑不上 = challenge_port_busy，不消耗 CA 额度），
/// 只应答 `/.well-known/acme-challenge/<token>`；drop 即停。
struct Http01 {
    task: tokio::task::JoinHandle<()>,
}

impl Drop for Http01 {
    fn drop(&mut self) {
        self.task.abort();
    }
}

impl Http01 {
    async fn stop(mut self) {
        self.task.abort();
        let _ = (&mut self.task).await;
    }

    fn start(port: u16, tokens: Arc<Mutex<HashMap<String, String>>>) -> Result<Self, IssueError> {
        let busy = |e: std::io::Error| IssueError::new(reason::CHALLENGE_PORT_BUSY, e);
        // 双栈监听（同 Go net.Listen("tcp", ":80")）
        let sock = socket2::Socket::new(socket2::Domain::IPV6, socket2::Type::STREAM, None)
            .map_err(busy)?;
        let _ = sock.set_only_v6(false);
        // 只在 unix 设 SO_REUSEADDR（同 Go）：Windows 上它允许抢占已被占用的端口
        #[cfg(unix)]
        sock.set_reuse_address(true).map_err(busy)?;
        sock.bind(&SocketAddr::from(([0u16; 8], port)).into())
            .map_err(busy)?;
        sock.listen(128).map_err(busy)?;
        sock.set_nonblocking(true).map_err(busy)?;
        let l = tokio::net::TcpListener::from_std(sock.into()).map_err(busy)?;
        let task = tokio::spawn(async move {
            while let Ok((s, _)) = l.accept().await {
                let tokens = tokens.clone();
                tokio::spawn(async move {
                    let svc = hyper::service::service_fn(
                        move |req: http::Request<hyper::body::Incoming>| {
                            let body = req
                                .uri()
                                .path()
                                .strip_prefix("/.well-known/acme-challenge/")
                                .and_then(|t| {
                                    tokens
                                        .lock()
                                        .unwrap_or_else(|e| e.into_inner())
                                        .get(t)
                                        .cloned()
                                });
                            async move {
                                match body {
                                    Some(b) => http::Response::builder()
                                        .header("content-type", "text/plain")
                                        .body(http_body_util::Full::new(Bytes::from(b))),
                                    None => http::Response::builder()
                                        .status(404)
                                        .body(http_body_util::Full::new(Bytes::new())),
                                }
                            }
                        },
                    );
                    let _ = hyper::server::conn::http1::Builder::new()
                        .serve_connection(hyper_util::rt::TokioIo::new(s), svc)
                        .await;
                });
            }
        });
        Ok(Self { task })
    }
}
