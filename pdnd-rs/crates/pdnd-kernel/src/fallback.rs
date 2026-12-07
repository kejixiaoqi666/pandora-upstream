//! 认证失败的回落，与 Go 版 `kernel/probe_fallback*.go`、`vless_fallback.go` 同口径：
//! 认证判定失败时不立刻断开（0 秒断连本身就是代理指纹）。配了入站 raw `fallback`（"host:port"）
//! 就把认证判定前读到的字节补发给回落站点、再双向转发，由回落站点自己应答；没配或拨不通，
//! 由中性 HTTP/1.x 页面接住（同 Go 标准库 `http.NotFound` 的 404）。
//!
//! 上限同 Go 版：一条会话最长 5 分钟、上行 4MB、下行 32MB，全进程同时至多 1024 条，满了直接关。
//! 另有按来源的回落名额（来源防御，[`crate::defense::Source`]）；撞上字节上限记 fallback_abuse。
//! 普通 TLS 协商出 h2 时改由本地 HTTP/2 服务接住（`fallback_h2.rs`）。

use std::sync::atomic::{AtomicUsize, Ordering};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::net::TcpStream;

pub(crate) const DIAL_TIMEOUT: Duration = Duration::from_secs(5);
const MAX_DURATION: Duration = Duration::from_secs(5 * 60);
pub(crate) const MAX_UPLOAD: u64 = 4 << 20;
pub(crate) const MAX_DOWNLOAD: u64 = 32 << 20;
const MAX_CONCURRENT: usize = 1024;
/// 第一条请求头的读取上限（Go 版 `inboundHandshakeTimeout`）。
const HEADER_TIMEOUT: Duration = Duration::from_secs(10);
/// keep-alive 空闲上限（同 nginx 默认量级）。
pub(crate) const IDLE_TIMEOUT: Duration = Duration::from_secs(75);
/// 请求头上限：Go `MaxHeaderBytes` 64KB 加 4096 余量。
const MAX_HEADER_BYTES: usize = (64 << 10) + 4096;
/// 请求体在这以内读掉后继续 keep-alive，超过就回完响应关连接（Go 服务端同样只替 handler 丢 256KB）。
const MAX_DISCARD: u64 = 256 << 10;
const BUF: usize = 16 * 1024;

pub(crate) const NOT_FOUND_BODY: &[u8] = b"404 page not found\n";
const BAD_REQUEST: &[u8] = b"HTTP/1.1 400 Bad Request\r\nContent-Type: text/plain; charset=utf-8\r\nConnection: close\r\n\r\n400 Bad Request";
const TOO_LARGE: &[u8] = b"HTTP/1.1 431 Request Header Fields Too Large\r\nContent-Type: text/plain; charset=utf-8\r\nConnection: close\r\n\r\n431 Request Header Fields Too Large";

static ACTIVE: AtomicUsize = AtomicUsize::new(0);

struct Slot;

impl Drop for Slot {
    fn drop(&mut self) {
        ACTIVE.fetch_sub(1, Ordering::Relaxed);
    }
}

fn acquire() -> Option<Slot> {
    ACTIVE
        .fetch_update(Ordering::AcqRel, Ordering::Relaxed, |n| {
            (n < MAX_CONCURRENT).then_some(n + 1)
        })
        .ok()
        .map(|_| Slot)
}

/// 读入站 raw 配置里可选的 `fallback`：没配或空串返回 None；只收显式的主机加端口，不收 URL、空主机。
pub(crate) fn parse_addr(v: Option<&serde_json::Value>) -> Result<Option<String>, String> {
    let text = match v {
        None | Some(serde_json::Value::Null) => return Ok(None),
        Some(serde_json::Value::String(s)) => s.trim(),
        Some(_) => return Err("fallback 必须是 \"host:port\" 字符串".into()),
    };
    if text.is_empty() {
        return Ok(None);
    }
    let bad = || format!("fallback 必须是 \"host:port\"，收到 {text:?}");
    if text.contains("://") || text.contains(['/', '?', '#', '@', ' ', '\t', '\r', '\n']) {
        return Err(bad());
    }
    let (host, port) = text.rsplit_once(':').ok_or_else(bad)?;
    let host = match host.strip_prefix('[') {
        Some(h) => h.strip_suffix(']').ok_or_else(bad)?,
        None if host.contains(':') => return Err(bad()),
        None => host,
    };
    if host.trim().is_empty() {
        return Err("fallback 的主机为空".into());
    }
    match port.parse::<u16>() {
        Ok(p) if p != 0 => Ok(Some(text.to_owned())),
        _ => Err("fallback 的端口不对".into()),
    }
}

/// 接住一条认证失败的连接，阻塞到会话结束。`prefix` 是认证判定前已从连接读走的字节。
/// `h2`：TLS 协商出了 h2，交给 HTTP/2 服务（配了回落就逐请求反代）。`src`：来源（先占来源的回落名额）。
pub(crate) async fn serve<S>(
    s: S,
    prefix: Vec<u8>,
    h2: bool,
    addr: Option<&str>,
    src: &crate::defense::Source,
) where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let Ok(_source) = src.acquire() else { return };
    let Some(_slot) = acquire() else { return };
    let _ = tokio::time::timeout(MAX_DURATION, async {
        if h2 {
            crate::fallback_h2::serve(s, prefix, addr, src).await;
            return;
        }
        if let Some(a) = addr
            && let Ok(Ok(t)) = tokio::time::timeout(DIAL_TIMEOUT, TcpStream::connect(a)).await
        {
            relay(s, prefix, t, src).await;
            return;
        }
        neutral(s, prefix).await;
    })
    .await;
}

/// 原样转发到回落站点：上行出错或超上限两端都断；下行结束即结束。
async fn relay<S>(s: S, prefix: Vec<u8>, mut t: TcpStream, src: &crate::defense::Source)
where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let _ = t.set_nodelay(true);
    if t.write_all(&prefix).await.is_err() {
        return;
    }
    let up_cap = MAX_UPLOAD.saturating_sub(prefix.len() as u64);
    let (mut cr, mut cw) = tokio::io::split(s);
    let (mut tr, mut tw) = t.split();
    let up = async {
        capped_copy(&mut cr, &mut tw, up_cap, src).await?;
        // 客户端正常收尾：半关传给回落站点，让它把响应写完
        tw.shutdown().await
    };
    let down = async {
        capped_copy(&mut tr, &mut cw, MAX_DOWNLOAD, src).await?;
        cw.shutdown().await
    };
    tokio::pin!(up, down);
    tokio::select! {
        _ = &mut down => {}
        r = &mut up => {
            if r.is_ok() {
                let _ = down.await;
            }
        }
    }
}

async fn capped_copy<R, W>(
    r: &mut R,
    w: &mut W,
    cap: u64,
    src: &crate::defense::Source,
) -> std::io::Result<()>
where
    R: AsyncRead + Unpin,
    W: AsyncWrite + Unpin,
{
    let mut buf = vec![0u8; BUF];
    let mut total = 0u64;
    loop {
        let n = r.read(&mut buf).await?;
        if n == 0 {
            return Ok(());
        }
        total += n as u64;
        if total > cap {
            src.abuse();
            return Err(std::io::Error::other("回落字节超上限"));
        }
        w.write_all(&buf[..n]).await?;
    }
}

struct Head {
    http11: bool,
    head: bool,
    keep_alive: bool,
    /// None：带 Transfer-Encoding，不去解分块，回完就关。
    body: Option<u64>,
}

enum ReadHead {
    Ok(Head),
    Bad,
    TooLarge,
}

/// 中性页面：每个请求都回 Go 标准库样式的 404，支持 keep-alive。
async fn neutral<S>(mut s: S, prefix: Vec<u8>)
where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let mut buf = prefix;
    let mut wait = HEADER_TIMEOUT;
    loop {
        let h = match tokio::time::timeout(wait, read_head(&mut s, &mut buf)).await {
            Ok(Ok(ReadHead::Ok(h))) => h,
            Ok(Ok(ReadHead::Bad)) => return finish(&mut s, BAD_REQUEST).await,
            Ok(Ok(ReadHead::TooLarge)) => return finish(&mut s, TOO_LARGE).await,
            _ => return,
        };
        wait = IDLE_TIMEOUT;
        let mut keep = h.keep_alive && h.body.is_some_and(|n| n <= MAX_DISCARD);
        if keep && let Some(n) = h.body {
            keep = discard(&mut s, &mut buf, n).await;
        }
        let resp = not_found(&h, keep);
        if s.write_all(&resp).await.is_err() || s.flush().await.is_err() {
            return;
        }
        if !keep {
            let _ = s.shutdown().await;
            return;
        }
    }
}

async fn finish<S: AsyncWrite + Unpin>(s: &mut S, resp: &[u8]) {
    if s.write_all(resp).await.is_ok() {
        let _ = s.shutdown().await;
    }
}

async fn read_head<S: AsyncRead + Unpin>(
    s: &mut S,
    buf: &mut Vec<u8>,
) -> std::io::Result<ReadHead> {
    let mut chunk = vec![0u8; 4096];
    loop {
        if !buf.is_empty() {
            let mut headers = [httparse::EMPTY_HEADER; 100];
            let mut req = httparse::Request::new(&mut headers);
            match req.parse(buf) {
                Ok(httparse::Status::Complete(n)) => {
                    let h = head_of(&req);
                    buf.drain(..n);
                    return Ok(h);
                }
                Ok(httparse::Status::Partial) => {}
                Err(_) => return Ok(ReadHead::Bad),
            }
            if buf.len() > MAX_HEADER_BYTES {
                return Ok(ReadHead::TooLarge);
            }
        }
        let n = s.read(&mut chunk).await?;
        if n == 0 {
            return Err(std::io::ErrorKind::UnexpectedEof.into());
        }
        buf.extend_from_slice(&chunk[..n]);
    }
}

fn head_of(req: &httparse::Request<'_, '_>) -> ReadHead {
    let http11 = req.version == Some(1);
    let mut conn_close = false;
    let mut conn_keep = false;
    let mut length: Option<u64> = None;
    let mut chunked = false;
    for h in req.headers.iter() {
        let v = String::from_utf8_lossy(h.value);
        if h.name.eq_ignore_ascii_case("connection") {
            for t in v.split(',') {
                conn_close |= t.trim().eq_ignore_ascii_case("close");
                conn_keep |= t.trim().eq_ignore_ascii_case("keep-alive");
            }
        } else if h.name.eq_ignore_ascii_case("content-length") {
            match (v.trim().parse::<u64>(), length) {
                (Ok(n), None) => length = Some(n),
                (Ok(n), Some(m)) if n == m => {}
                _ => return ReadHead::Bad,
            }
        } else if h.name.eq_ignore_ascii_case("transfer-encoding") {
            chunked = true;
        }
    }
    ReadHead::Ok(Head {
        http11,
        head: req.method == Some("HEAD"),
        keep_alive: if http11 {
            !conn_close
        } else {
            conn_keep && !conn_close
        },
        body: if chunked {
            None
        } else {
            Some(length.unwrap_or(0))
        },
    })
}

/// 读掉请求体（先用缓冲里已有的）；读不全返回 false。
async fn discard<S: AsyncRead + Unpin>(s: &mut S, buf: &mut Vec<u8>, n: u64) -> bool {
    let have = (buf.len() as u64).min(n);
    buf.drain(..have as usize);
    let mut left = n - have;
    let mut chunk = vec![0u8; 4096];
    while left > 0 {
        let want = (chunk.len() as u64).min(left) as usize;
        match tokio::time::timeout(HEADER_TIMEOUT, s.read(&mut chunk[..want])).await {
            Ok(Ok(m)) if m > 0 => left -= m as u64,
            _ => return false,
        }
    }
    true
}

/// 头的次序同 Go：handler 设的头按名排序在前，Connection、Date、Content-Length 在后。
fn not_found(h: &Head, keep: bool) -> Vec<u8> {
    let mut r = Vec::with_capacity(256);
    r.extend_from_slice(if h.http11 { b"HTTP/1.1" } else { b"HTTP/1.0" });
    r.extend_from_slice(
        b" 404 Not Found\r\nContent-Type: text/plain; charset=utf-8\r\nX-Content-Type-Options: nosniff\r\n",
    );
    if h.http11 && !keep {
        r.extend_from_slice(b"Connection: close\r\n");
    } else if !h.http11 && keep {
        r.extend_from_slice(b"Connection: keep-alive\r\n");
    }
    r.extend_from_slice(format!("Date: {}\r\n", http_date(SystemTime::now())).as_bytes());
    r.extend_from_slice(format!("Content-Length: {}\r\n\r\n", NOT_FOUND_BODY.len()).as_bytes());
    if !h.head {
        r.extend_from_slice(NOT_FOUND_BODY);
    }
    r
}

/// IMF-fixdate，如 `Sun, 06 Nov 1994 08:49:37 GMT`。
pub(crate) fn http_date(t: SystemTime) -> String {
    let secs = t.duration_since(UNIX_EPOCH).map_or(0, |d| d.as_secs());
    let days = (secs / 86_400) as i64;
    let rem = secs % 86_400;
    // 1970-01-01 是周四
    let wd = ["Thu", "Fri", "Sat", "Sun", "Mon", "Tue", "Wed"][(days % 7) as usize];
    // 公历换算（Howard Hinnant civil_from_days）
    let z = days + 719_468;
    let era = z.div_euclid(146_097);
    let doe = z.rem_euclid(146_097);
    let yoe = (doe - doe / 1460 + doe / 36_524 - doe / 146_096) / 365;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let d = doy - (153 * mp + 2) / 5 + 1;
    let m = if mp < 10 { mp + 3 } else { mp - 9 };
    let y = yoe + era * 400 + i64::from(m <= 2);
    let mon = [
        "Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec",
    ][(m - 1) as usize];
    format!(
        "{wd}, {d:02} {mon} {y} {:02}:{:02}:{:02} GMT",
        rem / 3600,
        rem / 60 % 60,
        rem % 60
    )
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;
    use tokio::net::TcpListener;

    const T: Duration = Duration::from_secs(5);

    #[test]
    fn parse_fallback_addr() {
        let p = |v: serde_json::Value| parse_addr(Some(&v));
        assert_eq!(parse_addr(None), Ok(None));
        assert_eq!(p(json!(null)), Ok(None));
        assert_eq!(p(json!("  ")), Ok(None));
        assert_eq!(p(json!(" 127.0.0.1:80 ")), Ok(Some("127.0.0.1:80".into())));
        assert_eq!(p(json!("[::1]:8080")), Ok(Some("[::1]:8080".into())));
        assert_eq!(p(json!("site.local:80")), Ok(Some("site.local:80".into())));
        for bad in [
            json!("http://a:80"),
            json!("a:80/x"),
            json!("a"),
            json!(":80"),
            json!("a:0"),
            json!("a:99999"),
            json!("::1:80"),
            json!("u@a:80"),
            json!(80),
        ] {
            assert!(p(bad.clone()).is_err(), "{bad} 应被拒");
        }
    }

    #[test]
    fn date_format() {
        let t = UNIX_EPOCH + Duration::from_secs(784_111_777);
        assert_eq!(http_date(t), "Sun, 06 Nov 1994 08:49:37 GMT");
        let t = UNIX_EPOCH + Duration::from_secs(951_782_400); // 2000-02-29
        assert_eq!(http_date(t), "Tue, 29 Feb 2000 00:00:00 GMT");
    }

    /// 起一对本机 TCP 连接：服务端那头交给回落，返回客户端那头。
    async fn served(prefix: &[u8], addr: Option<String>) -> TcpStream {
        let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let a = l.local_addr().unwrap();
        let prefix = prefix.to_vec();
        tokio::spawn(async move {
            let (s, _) = l.accept().await.unwrap();
            serve(s, prefix, false, addr.as_deref(), &Default::default()).await;
        });
        TcpStream::connect(a).await.unwrap()
    }

    async fn read_until_close(c: &mut TcpStream) -> String {
        let mut out = Vec::new();
        tokio::time::timeout(T, c.read_to_end(&mut out))
            .await
            .unwrap()
            .unwrap();
        String::from_utf8_lossy(&out).into_owned()
    }

    #[tokio::test]
    async fn neutral_404_keep_alive_and_close() {
        // 前缀里是请求头的开头，剩下的从连接上来
        let mut c = served(b"GET / HT", None).await;
        c.write_all(
            b"TP/1.1\r\nHost: x\r\n\r\nHEAD /a HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n",
        )
        .await
        .unwrap();
        let out = read_until_close(&mut c).await;
        let parts: Vec<&str> = out.split("HTTP/1.1 404 Not Found\r\n").collect();
        assert_eq!(parts.len(), 3, "{out}");
        assert!(parts[1].starts_with(
            "Content-Type: text/plain; charset=utf-8\r\nX-Content-Type-Options: nosniff\r\nDate: "
        ));
        assert!(parts[1].ends_with("Content-Length: 19\r\n\r\n404 page not found\n"));
        // HEAD 不带正文，Connection: close 后关连接
        assert!(parts[2].contains("Connection: close\r\nDate: "));
        assert!(parts[2].ends_with("Content-Length: 19\r\n\r\n"));
    }

    #[tokio::test]
    async fn neutral_body_and_bad_request() {
        let mut c = served(b"", None).await;
        c.write_all(b"POST / HTTP/1.0\r\nContent-Length: 3\r\n\r\nabc")
            .await
            .unwrap();
        let out = read_until_close(&mut c).await;
        assert!(out.starts_with("HTTP/1.0 404 Not Found\r\n"), "{out}");
        assert!(!out.contains("Connection:"), "{out}");

        // 随机字节（vless 版本不对的探测）：回 400 后关
        let mut c = served(&[0x16, 0x03, 0x01, 0xff], None).await;
        let out = read_until_close(&mut c).await;
        assert!(out.starts_with("HTTP/1.1 400 Bad Request\r\n"), "{out}");
    }

    #[tokio::test]
    async fn relay_to_fallback_site() {
        let site = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let sa = site.local_addr().unwrap();
        tokio::spawn(async move {
            let (mut s, _) = site.accept().await.unwrap();
            let mut got = Vec::new();
            s.read_to_end(&mut got).await.unwrap();
            s.write_all(b"site:").await.unwrap();
            s.write_all(&got).await.unwrap();
        });
        let mut c = served(b"pre-", Some(sa.to_string())).await;
        c.write_all(b"rest").await.unwrap();
        c.shutdown().await.unwrap();
        assert_eq!(read_until_close(&mut c).await, "site:pre-rest");
    }

    #[tokio::test]
    async fn unreachable_fallback_uses_neutral_page() {
        let port = std::net::TcpListener::bind("127.0.0.1:0")
            .unwrap()
            .local_addr()
            .unwrap()
            .port();
        let mut c = served(
            b"GET / HTTP/1.1\r\nConnection: close\r\n\r\n",
            Some(format!("127.0.0.1:{port}")),
        )
        .await;
        assert!(
            read_until_close(&mut c)
                .await
                .starts_with("HTTP/1.1 404 Not Found\r\n")
        );
    }

    #[test]
    fn concurrency_cap() {
        let slots: Vec<_> = std::iter::from_fn(acquire)
            .take(MAX_CONCURRENT + 1)
            .collect();
        assert!(slots.len() <= MAX_CONCURRENT);
        drop(slots);
        assert!(acquire().is_some());
    }
}
