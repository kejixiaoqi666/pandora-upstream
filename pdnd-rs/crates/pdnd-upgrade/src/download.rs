//! 下载升级二进制（Go 版 `upgrade/download.go`）：只走 https（allow_http 只给验收），最多 5 次跳转且不跟随到非 https，
//! 整体 5 分钟、上限 128 MiB；日志与错误里的地址去掉查询串（可能带令牌）。

use std::path::Path;
use std::sync::Arc;
use std::time::Duration;

use http::Uri;
use http_body_util::{BodyExt, Empty};
use hyper::body::Bytes;
use hyper_util::rt::TokioIo;
use sha2::{Digest, Sha256};
use tokio::io::AsyncWriteExt;
use tokio::net::TcpStream;

use crate::{Error, REASON_DOWNLOAD_FAILED};

const DOWNLOAD_TIMEOUT: Duration = Duration::from_secs(5 * 60);
const MAX_REDIRECTS: usize = 5;

fn dl_err(detail: impl Into<String>) -> Error {
    Error::new(REASON_DOWNLOAD_FAILED, detail)
}

/// 只留 scheme、host、path。
pub(crate) fn redact(u: &Uri) -> String {
    let path = if u.path().is_empty() { "/" } else { u.path() };
    format!(
        "{}://{}{}",
        u.scheme_str().unwrap_or(""),
        u.authority().map_or("", |a| a.as_str()),
        path
    )
}

pub(crate) fn scheme_allowed(scheme: Option<&str>, allow_http: bool) -> bool {
    match scheme {
        Some("https") => true,
        Some("http") => allow_http,
        _ => false,
    }
}

/// 解析下载地址；错误里不带原地址。
pub(crate) fn parse_url(raw: &str) -> Result<Uri, Error> {
    raw.parse::<Uri>().map_err(|_| dl_err("下载地址无效"))
}

pub(crate) struct Downloader {
    pub allow_http: bool,
    /// None 时用系统根证书。
    pub roots: Option<Arc<rustls::RootCertStore>>,
}

impl Downloader {
    /// 把地址指向的内容下载到 dst（0600），返回 sha256 小写 hex。失败时不留 dst。
    pub(crate) async fn fetch(&self, raw_url: &str, dst: &Path, max: u64) -> Result<String, Error> {
        let u = parse_url(raw_url)?;
        match tokio::time::timeout(DOWNLOAD_TIMEOUT, self.fetch_inner(u.clone(), dst, max)).await {
            Ok(r) => r.inspect_err(|_| {
                let _ = std::fs::remove_file(dst);
            }),
            Err(_) => {
                let _ = std::fs::remove_file(dst);
                Err(dl_err(format!("下载失败：{}：超时", redact(&u))))
            }
        }
    }

    async fn fetch_inner(&self, first: Uri, dst: &Path, max: u64) -> Result<String, Error> {
        let shown = redact(&first);
        let mut u = first;
        let mut hops = 0;
        loop {
            let resp = self
                .get(&u)
                .await
                .map_err(|e| dl_err(format!("下载失败：{shown}：{e}")))?;
            let status = resp.status();
            if status.is_redirection() {
                if hops >= MAX_REDIRECTS {
                    return Err(dl_err(format!("下载失败：{shown}：跳转次数超过上限")));
                }
                hops += 1;
                let next = resp
                    .headers()
                    .get(http::header::LOCATION)
                    .and_then(|v| v.to_str().ok())
                    .and_then(|loc| resolve(&u, loc))
                    .ok_or_else(|| dl_err(format!("下载失败：{shown}：跳转地址无效")))?;
                if !scheme_allowed(next.scheme_str(), self.allow_http) {
                    return Err(dl_err(format!(
                        "下载失败：{shown}：不跟随到非 https 的跳转"
                    )));
                }
                u = next;
                continue;
            }
            if status != http::StatusCode::OK {
                return Err(dl_err(format!("下载返回 HTTP {}", status.as_u16())));
            }
            let too_big = || dl_err(format!("超过上限 {max} 字节"));
            if resp
                .headers()
                .get(http::header::CONTENT_LENGTH)
                .and_then(|v| v.to_str().ok()?.parse::<u64>().ok())
                .is_some_and(|n| n > max)
            {
                return Err(too_big());
            }
            let mut f = open_dst(dst)
                .await
                .map_err(|e| dl_err(format!("打开暂存文件失败：{e}")))?;
            let mut h = Sha256::new();
            let mut written: u64 = 0;
            let mut body = resp.into_body();
            while let Some(frame) = body.frame().await {
                let frame = frame.map_err(|e| dl_err(format!("下载失败：{shown}：{e}")))?;
                if let Ok(chunk) = frame.into_data() {
                    written += chunk.len() as u64;
                    if written > max {
                        return Err(too_big());
                    }
                    h.update(&chunk);
                    f.write_all(&chunk)
                        .await
                        .map_err(|e| dl_err(format!("下载失败：{shown}：{e}")))?;
                }
            }
            f.sync_all()
                .await
                .map_err(|e| dl_err(format!("同步暂存文件失败：{e}")))?;
            return Ok(hex::encode(h.finalize()));
        }
    }

    async fn get(&self, u: &Uri) -> Result<hyper::Response<hyper::body::Incoming>, String> {
        let host = u.host().ok_or("地址缺主机")?;
        let https = u.scheme_str() == Some("https");
        let port = u.port_u16().unwrap_or(if https { 443 } else { 80 });
        let bare = host
            .trim_start_matches('[')
            .trim_end_matches(']')
            .to_owned();
        let tcp = TcpStream::connect((bare.as_str(), port))
            .await
            .map_err(|e| e.to_string())?;
        let path = u.path_and_query().map_or("/", |p| p.as_str()).to_owned();
        let authority = u.authority().map_or(host, |a| a.as_str()).to_owned();
        let req = hyper::Request::get(path)
            .header(http::header::HOST, authority)
            .header(http::header::USER_AGENT, "pandora-native-upgrade")
            .body(Empty::<Bytes>::new())
            .map_err(|e| e.to_string())?;
        if https {
            let cfg = rustls::ClientConfig::builder_with_provider(Arc::new(
                rustls::crypto::ring::default_provider(),
            ))
            .with_safe_default_protocol_versions()
            .map_err(|e| e.to_string())?
            .with_root_certificates(self.root_store())
            .with_no_client_auth();
            let name = rustls::pki_types::ServerName::try_from(bare).map_err(|e| e.to_string())?;
            let tls = tokio_rustls::TlsConnector::from(Arc::new(cfg))
                .connect(name, tcp)
                .await
                .map_err(|e| e.to_string())?;
            send(TokioIo::new(tls), req).await
        } else {
            send(TokioIo::new(tcp), req).await
        }
    }

    fn root_store(&self) -> Arc<rustls::RootCertStore> {
        if let Some(r) = &self.roots {
            return r.clone();
        }
        let mut store = rustls::RootCertStore::empty();
        let found = rustls_native_certs::load_native_certs();
        for c in found.certs {
            let _ = store.add(c);
        }
        Arc::new(store)
    }
}

async fn send<T>(
    io: TokioIo<T>,
    req: hyper::Request<Empty<Bytes>>,
) -> Result<hyper::Response<hyper::body::Incoming>, String>
where
    T: tokio::io::AsyncRead + tokio::io::AsyncWrite + Unpin + Send + 'static,
{
    let (mut sender, conn) = hyper::client::conn::http1::handshake(io)
        .await
        .map_err(|e| e.to_string())?;
    tokio::spawn(async move {
        let _ = conn.await;
    });
    sender.send_request(req).await.map_err(|e| e.to_string())
}

async fn open_dst(dst: &Path) -> std::io::Result<tokio::fs::File> {
    let mut o = tokio::fs::OpenOptions::new();
    o.write(true).create(true).truncate(true);
    #[cfg(unix)]
    o.mode(0o600);
    o.open(dst).await
}

/// 跳转地址：绝对地址原样，`/` 开头的沿用当前 scheme 与主机。
fn resolve(base: &Uri, loc: &str) -> Option<Uri> {
    if let Ok(u) = loc.parse::<Uri>()
        && u.scheme().is_some()
        && u.authority().is_some()
    {
        return Some(u);
    }
    if loc.starts_with('/') && !loc.starts_with("//") {
        let s = format!(
            "{}://{}{loc}",
            base.scheme_str()?,
            base.authority()?.as_str()
        );
        return s.parse().ok();
    }
    None
}
