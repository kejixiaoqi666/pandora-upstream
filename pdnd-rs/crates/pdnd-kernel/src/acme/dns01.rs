//! DNS-01：经托管商 API 写 `_acme-challenge` TXT 记录，同 Go 版 `certs/dnsproviders.go`。
//! - 凭据变量名校验与 Go 相同（`^[A-Z][A-Z0-9_]{0,63}$`，拒绝 PATH、LD_* 等）；
//!   与 Go 不同：凭据直接交给托管商实现，不写进进程环境变量（Go 是 lego 只认环境变量的权宜做法）。
//! - 托管商：Rust 版先只内置 cloudflare（别名 cf）；Go 版其余 15 家报 dns_config_invalid「暂不支持」，
//!   能力上报只报 `dns:cloudflare`，面板据此提示。
//! - 写完 TXT 等固定 [`PROPAGATION_WAIT`] 再让 CA 验证（Go/lego 是逐级查权威服务器直到可见）。

use std::collections::HashMap;
use std::future::Future;
use std::pin::Pin;
use std::sync::{Arc, Mutex};
use std::time::Duration;

use bytes::Bytes;
use http_body_util::{BodyExt, Full};
use pdnd_reality::rustls;

use super::reason::{self, IssueError};
use super::{DnsChallenge, Options};

/// 写完 TXT 记录后等多久再让 CA 验证。
pub(super) const PROPAGATION_WAIT: Duration = Duration::from_secs(30);

pub(crate) type BoxFut<'a, T> = Pin<Box<dyn Future<Output = T> + Send + 'a>>;

/// DNS 托管商：写入与删除一条 TXT 记录。
pub(crate) trait Provider: Send + Sync {
    fn present<'a>(&'a self, name: &'a str, value: &'a str) -> BoxFut<'a, Result<(), IssueError>>;
    fn cleanup<'a>(&'a self, name: &'a str, value: &'a str) -> BoxFut<'a, Result<(), String>>;
}

/// Go 版内置、Rust 版还没做的托管商（同 Go 注册表键）。
const GO_ONLY: [&str; 15] = [
    "alidns",
    "bunny",
    "desec",
    "digitalocean",
    "duckdns",
    "gandi",
    "godaddy",
    "hetzner",
    "namecheap",
    "namesilo",
    "netlify",
    "ovh",
    "porkbun",
    "tencentcloud",
    "vultr",
];

/// 本版本内置的托管商（能力上报 `dns:<名>` 用）。
pub fn provider_names() -> Vec<&'static str> {
    vec!["cloudflare"]
}

fn canonical(name: &str) -> String {
    let name = name.trim().to_ascii_lowercase();
    match name.as_str() {
        "cf" => "cloudflare".into(),
        "aliyun" => "alidns".into(),
        "tencent" => "tencentcloud".into(),
        "do" => "digitalocean".into(),
        _ => name,
    }
}

fn env_key_ok(k: &str) -> bool {
    let b = k.as_bytes();
    !b.is_empty()
        && b.len() <= 64
        && b[0].is_ascii_uppercase()
        && b[1..]
            .iter()
            .all(|c| c.is_ascii_uppercase() || c.is_ascii_digit() || *c == b'_')
}

fn env_key_denied(k: &str) -> bool {
    matches!(
        k,
        "PATH"
            | "HOME"
            | "USER"
            | "SHELL"
            | "TMPDIR"
            | "TZ"
            | "IFS"
            | "GODEBUG"
            | "GOMAXPROCS"
            | "GOGC"
            | "GOMEMLIMIT"
    ) || [
        "LD_",
        "DYLD_",
        "SSL_",
        "HTTP_PROXY",
        "HTTPS_PROXY",
        "ALL_PROXY",
        "NO_PROXY",
        "REQUESTS_",
        "CURL_",
        "XDG_",
    ]
    .iter()
    .any(|p| k.starts_with(p))
}

fn invalid(msg: impl std::fmt::Display) -> IssueError {
    IssueError::new(reason::DNS_CONFIG_INVALID, msg)
}

/// 按配置建托管商。
pub(super) fn provider(d: &DnsChallenge, opts: &Options) -> Result<Arc<dyn Provider>, IssueError> {
    for k in d.env.keys() {
        if !env_key_ok(k) || env_key_denied(k) {
            return Err(invalid(format!("凭据变量名 {k:?} 不合规")));
        }
    }
    if let Some(p) = &opts.dns_override {
        return Ok(p.clone());
    }
    let name = canonical(&d.provider);
    match name.as_str() {
        "cloudflare" => Ok(Arc::new(Cloudflare::from_env(&d.env)?)),
        n if GO_ONLY.contains(&n) => Err(invalid(format!(
            "节点端（Rust 版）暂不支持 DNS 托管商 {:?}",
            d.provider
        ))),
        _ => Err(invalid(format!("不支持的 DNS 托管商 {:?}", d.provider))),
    }
}

type Client = hyper_util::client::legacy::Client<
    hyper_rustls::HttpsConnector<hyper_util::client::legacy::connect::HttpConnector>,
    Full<Bytes>,
>;

fn https_client() -> Result<Client, IssueError> {
    let provider = Arc::new(rustls::crypto::ring::default_provider());
    let v = rustls_platform_verifier::Verifier::new(provider.clone())
        .map_err(|e| IssueError::new(reason::DNS_PROVIDER_FAILED, e))?;
    let cfg = rustls::ClientConfig::builder_with_provider(provider)
        .with_safe_default_protocol_versions()
        .map_err(|e| IssueError::new(reason::DNS_PROVIDER_FAILED, e))?
        .dangerous()
        .with_custom_certificate_verifier(Arc::new(v))
        .with_no_client_auth();
    let conn = hyper_rustls::HttpsConnectorBuilder::new()
        .with_tls_config(cfg)
        .https_only()
        .enable_http1()
        .build();
    Ok(
        hyper_util::client::legacy::Client::builder(hyper_util::rt::TokioExecutor::new())
            .build(conn),
    )
}

/// Cloudflare：同 lego 的变量名。API 令牌 `CF_DNS_API_TOKEN`（或 `CLOUDFLARE_DNS_API_TOKEN`，
/// 可另给只读区域的 `CF_ZONE_API_TOKEN`），或全局密钥 `CF_API_EMAIL` + `CF_API_KEY`。
struct Cloudflare {
    auth: Vec<(&'static str, String)>,
    zone_auth: Vec<(&'static str, String)>,
    client: Client,
    /// (记录名, 值) → (zone id, record id)，删除用
    records: Mutex<HashMap<(String, String), (String, String)>>,
}

const CF_API: &str = "https://api.cloudflare.com/client/v4";

impl Cloudflare {
    fn from_env(env: &std::collections::BTreeMap<String, String>) -> Result<Self, IssueError> {
        let get = |k: &str| {
            env.get(k)
                .map(|v| v.trim().to_owned())
                .filter(|v| !v.is_empty())
        };
        let auth =
            if let Some(t) = get("CF_DNS_API_TOKEN").or_else(|| get("CLOUDFLARE_DNS_API_TOKEN")) {
                vec![("authorization", format!("Bearer {t}"))]
            } else if let (Some(mail), Some(key)) = (
                get("CF_API_EMAIL").or_else(|| get("CLOUDFLARE_EMAIL")),
                get("CF_API_KEY").or_else(|| get("CLOUDFLARE_API_KEY")),
            ) {
                vec![("x-auth-email", mail), ("x-auth-key", key)]
            } else {
                return Err(invalid(
                    "cloudflare：缺少 CF_DNS_API_TOKEN（或 CF_API_EMAIL + CF_API_KEY）",
                ));
            };
        let zone_auth = get("CF_ZONE_API_TOKEN")
            .or_else(|| get("CLOUDFLARE_ZONE_API_TOKEN"))
            .map_or_else(
                || auth.clone(),
                |t| vec![("authorization", format!("Bearer {t}"))],
            );
        Ok(Self {
            auth,
            zone_auth,
            client: https_client()?,
            records: Mutex::new(HashMap::new()),
        })
    }

    async fn call(
        &self,
        method: http::Method,
        url: String,
        auth: &[(&'static str, String)],
        body: Option<serde_json::Value>,
    ) -> Result<serde_json::Value, String> {
        let mut req = http::Request::builder().method(method).uri(&url);
        for (k, v) in auth {
            req = req.header(*k, v);
        }
        let req = req
            .header("content-type", "application/json")
            .body(Full::new(Bytes::from(
                body.map(|b| b.to_string()).unwrap_or_default(),
            )))
            .map_err(|e| e.to_string())?;
        let rsp = tokio::time::timeout(Duration::from_secs(30), self.client.request(req))
            .await
            .map_err(|_| "cloudflare API 超时".to_owned())?
            .map_err(|e| format!("cloudflare API: {e}"))?;
        let status = rsp.status();
        let bytes = rsp
            .into_body()
            .collect()
            .await
            .map_err(|e| e.to_string())?
            .to_bytes();
        let v: serde_json::Value = serde_json::from_slice(&bytes)
            .map_err(|e| format!("cloudflare API 返回 {status}: {e}"))?;
        if !status.is_success() || v.get("success") != Some(&serde_json::Value::Bool(true)) {
            return Err(format!(
                "cloudflare API 返回 {status}: {}",
                v.get("errors").unwrap_or(&v)
            ));
        }
        Ok(v)
    }

    /// 从完整名逐级去掉最左一段，找到第一个存在的区域。
    async fn zone_id(&self, fqdn: &str) -> Result<String, String> {
        let labels: Vec<&str> = fqdn.trim_end_matches('.').split('.').collect();
        for i in 1..labels.len().saturating_sub(0) {
            let zone = labels[i..].join(".");
            if !zone.contains('.') {
                break;
            }
            let v = self
                .call(
                    http::Method::GET,
                    format!("{CF_API}/zones?name={zone}"),
                    &self.zone_auth,
                    None,
                )
                .await?;
            if let Some(id) = v["result"][0]["id"].as_str() {
                return Ok(id.to_owned());
            }
        }
        Err(format!("cloudflare 里找不到 {fqdn} 所在的区域"))
    }
}

impl Provider for Cloudflare {
    fn present<'a>(&'a self, name: &'a str, value: &'a str) -> BoxFut<'a, Result<(), IssueError>> {
        Box::pin(async move {
            let fail = |e: String| IssueError::new(reason::DNS_PROVIDER_FAILED, e);
            let zone = self.zone_id(name).await.map_err(fail)?;
            let v = self
                .call(
                    http::Method::POST,
                    format!("{CF_API}/zones/{zone}/dns_records"),
                    &self.auth,
                    Some(serde_json::json!({"type": "TXT", "name": name, "content": value, "ttl": 120})),
                )
                .await
                .map_err(fail)?;
            let rid = v["result"]["id"].as_str().unwrap_or_default().to_owned();
            self.records
                .lock()
                .unwrap_or_else(|e| e.into_inner())
                .insert((name.to_owned(), value.to_owned()), (zone, rid));
            Ok(())
        })
    }

    fn cleanup<'a>(&'a self, name: &'a str, value: &'a str) -> BoxFut<'a, Result<(), String>> {
        Box::pin(async move {
            let rec = self
                .records
                .lock()
                .unwrap_or_else(|e| e.into_inner())
                .remove(&(name.to_owned(), value.to_owned()));
            let Some((zone, rid)) = rec else {
                return Ok(());
            };
            self.call(
                http::Method::DELETE,
                format!("{CF_API}/zones/{zone}/dns_records/{rid}"),
                &self.auth,
                None,
            )
            .await
            .map(|_| ())
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn dns(p: &str, env: &[(&str, &str)]) -> DnsChallenge {
        DnsChallenge {
            provider: p.into(),
            env: env
                .iter()
                .map(|(k, v)| (k.to_string(), v.to_string()))
                .collect(),
        }
    }

    fn err(d: &DnsChallenge) -> IssueError {
        match provider(d, &Options::default()) {
            Ok(_) => panic!("应失败"),
            Err(e) => e,
        }
    }

    #[test]
    fn provider_config_rules() {
        let e = err(&dns("cloudflare", &[("LD_PRELOAD", "x")]));
        assert_eq!(e.code, reason::DNS_CONFIG_INVALID);
        assert!(
            err(&dns("cloudflare", &[("cf_token", "x")]))
                .detail
                .contains("不合规")
        );
        assert!(
            err(&dns("nope", &[]))
                .detail
                .contains("不支持的 DNS 托管商")
        );
        assert!(err(&dns("aliyun", &[])).detail.contains("暂不支持"));
        assert!(err(&dns("CF", &[])).detail.contains("CF_DNS_API_TOKEN"));
        assert!(
            provider(
                &dns("cf", &[("CF_DNS_API_TOKEN", "t0ken-abc")]),
                &Options::default()
            )
            .is_ok()
        );
        assert_eq!(provider_names(), vec!["cloudflare"]);
    }
}
