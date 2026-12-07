//! Fless 的承载外壳（服务端一侧），同 Go 版 `flesswire/carrier.go`：在已认证的 REALITY 连接里先走一段
//! 固定的文本握手，再进入内层会话。外壳不做用户认证。
//!
//! - direct：不加任何字节；
//! - ftps：`220 Service ready` → USER / PASS / PBSZ / PROT 四问四答（匿名，固定应答）；
//! - webdav：`OPTIONS /webdav/` 回 204 + `DAV: 1`，再 `CONNECT /webdav/` 回 200。
//!
//! 每行以 CRLF 结尾、不超过 4096 字节；HTTP 头总计不超过 16384 字节；整段握手 10 秒内完成。

use std::io;
use std::time::Duration;

use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};

/// 单行上限（含 CRLF）。
const LINE_LIMIT: usize = 4096;
/// HTTP 头总上限。
const HEADER_LIMIT: usize = 4 * LINE_LIMIT;
/// 握手总时限。
pub(crate) const TIMEOUT: Duration = Duration::from_secs(10);

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum Carrier {
    Direct,
    Ftps,
    Webdav,
}

impl Carrier {
    /// 配置里的写法；缺省是 ftps（同 Go 版 `flessCarrier`）。
    pub(crate) fn parse(v: &str) -> Option<Self> {
        match v {
            "direct" => Some(Self::Direct),
            "" | "ftps" => Some(Self::Ftps),
            "webdav" => Some(Self::Webdav),
            _ => None,
        }
    }
}

const FTP_STEPS: [(&str, &str); 4] = [
    ("USER anonymous", "331 Password required"),
    ("PASS anonymous", "230 User logged in"),
    ("PBSZ 0", "200 PBSZ=0"),
    ("PROT P", "200 Protection set to Private"),
];

fn bad() -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, "fless 承载握手失败")
}

/// 带缓冲的按行读取；握手结束后缓冲里剩下的是内层会话的开头。
struct Lines<'a, S> {
    s: &'a mut S,
    buf: Vec<u8>,
}

impl<S: AsyncRead + Unpin> Lines<'_, S> {
    /// 读一行，去掉结尾的 CRLF。
    async fn line(&mut self) -> io::Result<String> {
        loop {
            if let Some(i) = self.buf.iter().position(|&b| b == b'\n') {
                if i + 1 > LINE_LIMIT || i == 0 || self.buf[i - 1] != b'\r' {
                    return Err(bad());
                }
                let line = String::from_utf8(self.buf[..i - 1].to_vec()).map_err(|_| bad())?;
                self.buf.drain(..=i);
                return Ok(line);
            }
            if self.buf.len() >= LINE_LIMIT {
                return Err(bad());
            }
            let mut chunk = [0u8; LINE_LIMIT];
            let n = self.s.read(&mut chunk).await?;
            if n == 0 {
                return Err(io::ErrorKind::UnexpectedEof.into());
            }
            self.buf.extend_from_slice(&chunk[..n]);
        }
    }

    /// 读到空行为止的一段 HTTP 头（不含结尾空行），每行与总长都有上限。
    async fn header(&mut self) -> io::Result<Vec<String>> {
        let mut lines = Vec::new();
        let mut total = 0;
        loop {
            let l = self.line().await?;
            total += l.len() + 2;
            if total > HEADER_LIMIT {
                return Err(bad());
            }
            if l.is_empty() {
                return Ok(lines);
            }
            lines.push(l);
        }
    }
}

/// 检查一个 WebDAV 外壳请求：方法与路径固定、HTTP/1.1、没有正文、没有 Transfer-Encoding。
fn check_request(lines: &[String], method: &str) -> bool {
    let Some(first) = lines.first() else {
        return false;
    };
    let mut parts = first.split(' ');
    let (Some(m), Some(target), Some(version), None) =
        (parts.next(), parts.next(), parts.next(), parts.next())
    else {
        return false;
    };
    // OPTIONS 看路径（查询串不算），CONNECT 看原样的请求目标
    let path = if method == "OPTIONS" {
        target.split('?').next().unwrap_or_default()
    } else {
        target
    };
    if m != method || path != "/webdav/" || version != "HTTP/1.1" {
        return false;
    }
    for l in &lines[1..] {
        let Some((name, value)) = l.split_once(':') else {
            return false;
        };
        if name.is_empty() || name.contains(' ') {
            return false;
        }
        let value = value.trim();
        if name.eq_ignore_ascii_case("transfer-encoding") {
            return false;
        }
        if name.eq_ignore_ascii_case("content-length") && value != "0" {
            return false;
        }
    }
    true
}

async fn ftps<S: AsyncRead + AsyncWrite + Unpin>(s: &mut S) -> io::Result<Vec<u8>> {
    s.write_all(b"220 Service ready\r\n").await?;
    s.flush().await?;
    let mut buf = Vec::new();
    for (command, response) in FTP_STEPS {
        let mut lines = Lines { s: &mut *s, buf };
        if lines.line().await? != command {
            return Err(bad());
        }
        buf = lines.buf;
        s.write_all(format!("{response}\r\n").as_bytes()).await?;
        s.flush().await?;
    }
    Ok(buf)
}

async fn webdav<S: AsyncRead + AsyncWrite + Unpin>(s: &mut S) -> io::Result<Vec<u8>> {
    let mut buf = Vec::new();
    for (method, response) in [
        (
            "OPTIONS",
            "HTTP/1.1 204 No Content\r\nDAV: 1\r\nContent-Length: 0\r\n\r\n",
        ),
        ("CONNECT", "HTTP/1.1 200 Connection Established\r\n\r\n"),
    ] {
        let mut lines = Lines { s: &mut *s, buf };
        if !check_request(&lines.header().await?, method) {
            return Err(bad());
        }
        buf = lines.buf;
        s.write_all(response.as_bytes()).await?;
        s.flush().await?;
    }
    Ok(buf)
}

/// 服务端握手；成功返回握手后已读到的内层会话字节。任何失败（读写出错、对端关闭、超时）
/// 同 Go 都是一条「fless 承载握手失败」。
pub(crate) async fn accept<S: AsyncRead + AsyncWrite + Unpin>(
    s: &mut S,
    carrier: Carrier,
) -> io::Result<Vec<u8>> {
    let run = async {
        match carrier {
            Carrier::Direct => Ok(Vec::new()),
            Carrier::Ftps => ftps(s).await,
            Carrier::Webdav => webdav(s).await,
        }
    };
    match tokio::time::timeout(TIMEOUT, run).await {
        Ok(Ok(rest)) => Ok(rest),
        _ => Err(bad()),
    }
}

/// 客户端一侧（同 Go 版 `ClientCarrier`），fless 出站与测试用。返回握手时多读到的字节。
pub(crate) async fn connect<S: AsyncRead + AsyncWrite + Unpin>(
    s: &mut S,
    carrier: Carrier,
) -> io::Result<Vec<u8>> {
    match carrier {
        Carrier::Direct => Ok(Vec::new()),
        Carrier::Ftps => {
            let mut buf = Vec::new();
            let mut lines = Lines { s: &mut *s, buf };
            if lines.line().await? != "220 Service ready" {
                return Err(bad());
            }
            buf = lines.buf;
            for (command, response) in FTP_STEPS {
                s.write_all(format!("{command}\r\n").as_bytes()).await?;
                s.flush().await?;
                let mut lines = Lines { s: &mut *s, buf };
                if lines.line().await? != response {
                    return Err(bad());
                }
                buf = lines.buf;
            }
            Ok(buf)
        }
        Carrier::Webdav => {
            let mut buf = Vec::new();
            for (method, status) in [("OPTIONS", "HTTP/1.1 204 "), ("CONNECT", "HTTP/1.1 200 ")] {
                let req = format!(
                    "{method} /webdav/ HTTP/1.1\r\nHost: localhost\r\nContent-Length: 0\r\n\r\n"
                );
                s.write_all(req.as_bytes()).await?;
                s.flush().await?;
                let mut lines = Lines { s: &mut *s, buf };
                let h = lines.header().await?;
                if !h.first().is_some_and(|l| l.starts_with(status)) {
                    return Err(bad());
                }
                if method == "OPTIONS" && !h.iter().any(|l| l == "DAV: 1") {
                    return Err(bad());
                }
                buf = lines.buf;
            }
            Ok(buf)
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    /// 服务端握手，客户端发 `input`；返回握手结果与服务端写出的字节。
    async fn serve(carrier: Carrier, input: &[u8]) -> (io::Result<Vec<u8>>, Vec<u8>) {
        let (mut a, mut b) = tokio::io::duplex(64 * 1024);
        b.write_all(input).await.unwrap();
        b.shutdown().await.unwrap();
        let r = accept(&mut a, carrier).await;
        drop(a);
        let mut out = Vec::new();
        b.read_to_end(&mut out).await.unwrap();
        (r, out)
    }

    #[tokio::test]
    async fn both_sides_agree() {
        for c in [Carrier::Direct, Carrier::Ftps, Carrier::Webdav] {
            let (mut a, mut b) = tokio::io::duplex(64 * 1024);
            let client = async {
                let rest = connect(&mut b, c).await.unwrap();
                assert!(rest.is_empty());
                b.write_all(b"inner").await.unwrap();
            };
            let server = async { accept(&mut a, c).await.unwrap() };
            let (rest, ()) = tokio::join!(server, client);
            let mut got = rest;
            while got.len() < 5 {
                let mut chunk = [0u8; 16];
                let n = a.read(&mut chunk).await.unwrap();
                got.extend_from_slice(&chunk[..n]);
            }
            assert_eq!(got, b"inner", "{c:?}");
        }
    }

    #[tokio::test]
    async fn ftps_wire() {
        // 握手和内层会话的开头一起到：多出来的字节原样交回
        let (r, out) = serve(
            Carrier::Ftps,
            b"USER anonymous\r\nPASS anonymous\r\nPBSZ 0\r\nPROT P\r\n\x01\x02",
        )
        .await;
        assert_eq!(r.unwrap(), [1, 2]);
        assert_eq!(
            out,
            b"220 Service ready\r\n331 Password required\r\n230 User logged in\r\n200 PBSZ=0\r\n200 Protection set to Private\r\n"
        );
        for bad in [
            &b"USER root\r\n"[..],
            b"USER anonymous\n",
            b"USER anonymous\r\nPASS x\r\n",
            b"USER anonymous\r\nPASS anonymous\r\nPROT P\r\n",
            b"USER anonymous",
        ] {
            assert!(serve(Carrier::Ftps, bad).await.0.is_err(), "{bad:?}");
        }
        // 超长的一行
        let long = vec![b'A'; LINE_LIMIT + 10];
        assert!(serve(Carrier::Ftps, &long).await.0.is_err());
    }

    #[tokio::test]
    async fn webdav_wire() {
        let ok = b"OPTIONS /webdav/ HTTP/1.1\r\nHost: localhost\r\nContent-Length: 0\r\n\r\nCONNECT /webdav/ HTTP/1.1\r\nHost: localhost\r\n\r\nXY";
        let (r, out) = serve(Carrier::Webdav, ok).await;
        assert_eq!(r.unwrap(), b"XY");
        assert_eq!(
            out,
            b"HTTP/1.1 204 No Content\r\nDAV: 1\r\nContent-Length: 0\r\n\r\nHTTP/1.1 200 Connection Established\r\n\r\n"
        );
        for bad in [
            "GET /webdav/ HTTP/1.1\r\n\r\n",
            "OPTIONS /other HTTP/1.1\r\n\r\n",
            "OPTIONS /webdav/ HTTP/1.0\r\n\r\n",
            "OPTIONS /webdav/ HTTP/1.1\r\nContent-Length: 3\r\n\r\nabc",
            "OPTIONS /webdav/ HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n",
            "OPTIONS /webdav/ HTTP/1.1\r\nbroken\r\n\r\n",
            "OPTIONS /webdav/ HTTP/1.1\r\n\r\nOPTIONS /webdav/ HTTP/1.1\r\n\r\n",
            "OPTIONS /webdav/ HTTP/1.1\r\n\r\nCONNECT /webdav/?x HTTP/1.1\r\n\r\n",
        ] {
            assert!(
                serve(Carrier::Webdav, bad.as_bytes()).await.0.is_err(),
                "{bad:?}"
            );
        }
        // 头部总长超限
        let mut big = String::from("OPTIONS /webdav/ HTTP/1.1\r\n");
        for i in 0..20 {
            big.push_str(&format!("X-{i}: {}\r\n", "v".repeat(1000)));
        }
        big.push_str("\r\n");
        assert!(serve(Carrier::Webdav, big.as_bytes()).await.0.is_err());
    }

    #[test]
    fn names() {
        assert_eq!(Carrier::parse(""), Some(Carrier::Ftps));
        assert_eq!(Carrier::parse("direct"), Some(Carrier::Direct));
        assert_eq!(Carrier::parse("webdav"), Some(Carrier::Webdav));
        assert_eq!(Carrier::parse("FTPS"), None);
    }
}
