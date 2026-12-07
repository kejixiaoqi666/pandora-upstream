//! 从客户端最先发来的字节里认出应用层协议和目标域名（Go 版 `sniff/sniff.go`）。
//!
//! 只看连接开头：TLS ClientHello 的 SNI、HTTP/1 请求的 Host、BitTorrent 握手。
//! 结果只用于选出站和访问留证，调用方不能拿它改写目标地址：SNI、Host 都由客户端自己填，
//! 改写目标等于让客户端指定节点去连哪里。

use std::net::IpAddr;
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::Duration;

mod quic;

pub(crate) use quic::QuicSniffer;

/// 应用层协议名，与分流 `app_protocol` 条件的取值一致。
pub(crate) const TLS: &str = "tls";
pub(crate) const HTTP: &str = "http";
pub(crate) const BITTORRENT: &str = "bittorrent";

/// 嗅探最多看的字节数：一条最大的 TLS 记录（16 KiB 正文加 5 字节头）再留些余量。
pub(crate) const MAX_BYTES: usize = 18 << 10;

/// 进程级嗅探等待（毫秒），TCP 懒拨号与 UDP 闸门共用；缺省 300。
static TIMEOUT_MS: AtomicU64 = AtomicU64::new(300);

/// 设置按需嗅探等客户端首批数据的上限（Go 版 `runtime.sniff_timeout_ms`，取值 1–5000 毫秒）。
///
/// # Errors
/// 超出 1–5000 时返回与 Go 同口径的报错，原值不变。
pub fn set_sniff_timeout_ms(ms: i64) -> Result<(), String> {
    let v = u64::try_from(ms)
        .ok()
        .filter(|v| (1..=5000).contains(v))
        .ok_or_else(|| format!("runtime.sniff_timeout_ms 取值 {ms} 超出 1–5000"))?;
    TIMEOUT_MS.store(v, Ordering::Relaxed);
    Ok(())
}

/// 当前生效的嗅探等待。
pub(crate) fn timeout() -> Duration {
    Duration::from_millis(TIMEOUT_MS.load(Ordering::Relaxed))
}

/// 一次嗅探的结论。`protocol` 为空表示没认出；`domain` 为空表示没拿到域名
/// （没有 SNI、Host 是 IP 字面量或不合法）。
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub(crate) struct Sniffed {
    pub(crate) protocol: &'static str,
    pub(crate) domain: String,
}

impl Sniffed {
    fn of(protocol: &'static str) -> Self {
        Self {
            protocol,
            domain: String::new(),
        }
    }
}

/// 看客户端最先发来的字节。第二个返回值为假表示还要更多数据才能下结论
/// （调用方继续攒，攒到 `MAX_BYTES` 或超时就按当前结果办）。
pub(crate) fn sniff(b: &[u8]) -> (Sniffed, bool) {
    match b.first() {
        None => (Sniffed::default(), false),
        Some(0x16) => sniff_tls(b),
        Some(19) => sniff_bittorrent(b),
        Some(_) => sniff_http(b),
    }
}

const BT_HEADER: &[u8] = b"\x13BitTorrent protocol";

fn sniff_bittorrent(b: &[u8]) -> (Sniffed, bool) {
    let n = b.len().min(BT_HEADER.len());
    if b[..n] != BT_HEADER[..n] {
        return (Sniffed::default(), true);
    }
    if n < BT_HEADER.len() {
        return (Sniffed::default(), false);
    }
    (Sniffed::of(BITTORRENT), true)
}

/// 认 TLS 记录层里的 ClientHello。握手消息可能跨多条记录，按记录把正文拼起来再解析。
fn sniff_tls(mut b: &[u8]) -> (Sniffed, bool) {
    if b.len() < 3 {
        return (Sniffed::default(), false);
    }
    // 记录版本的高字节总是 3（SSL 3.0 / TLS 1.x）
    if b[1] != 3 {
        return (Sniffed::default(), true);
    }
    let mut tls = Sniffed::of(TLS);
    let mut hs = Vec::new();
    while !b.is_empty() {
        if b.len() < 5 {
            return (tls, false);
        }
        if b[0] != 0x16 || b[1] != 3 {
            // 握手还没拼完就来了别的记录，不是正常的 ClientHello
            return (tls, true);
        }
        let n = usize::from(u16::from_be_bytes([b[3], b[4]]));
        if n == 0 || n > (1 << 14) + 256 {
            return (tls, true);
        }
        if b.len() < 5 + n {
            hs.extend_from_slice(&b[5..]);
            break;
        }
        hs.extend_from_slice(&b[5..5 + n]);
        b = &b[5 + n..];
    }
    match parse_client_hello(&hs) {
        None => (tls, false),
        Some(domain) => {
            tls.domain = domain;
            (tls, true)
        }
    }
}

/// 只进不退的读取器，越界返回 None。
struct Reader<'a>(&'a [u8]);

impl<'a> Reader<'a> {
    fn take(&mut self, n: usize) -> Option<&'a [u8]> {
        let (v, rest) = self.0.split_at_checked(n)?;
        self.0 = rest;
        Some(v)
    }

    fn u8(&mut self) -> Option<usize> {
        self.take(1).map(|v| usize::from(v[0]))
    }

    fn u16(&mut self) -> Option<usize> {
        self.take(2)
            .map(|v| usize::from(u16::from_be_bytes([v[0], v[1]])))
    }
}

/// 解析握手消息，取 server_name 扩展里的 host_name。
/// None 表示消息还没收全；收全了但格式不对、没有 SNI 都返回空域名。
fn parse_client_hello(hs: &[u8]) -> Option<String> {
    if hs.len() < 4 {
        return None;
    }
    if hs[0] != 1 {
        return Some(String::new());
    }
    let n = usize::from(hs[1]) << 16 | usize::from(hs[2]) << 8 | usize::from(hs[3]);
    if n > MAX_BYTES {
        return Some(String::new());
    }
    if hs.len() < 4 + n {
        return None;
    }
    Some(server_name(&hs[4..4 + n]).unwrap_or_default())
}

fn server_name(body: &[u8]) -> Option<String> {
    let mut r = Reader(body);
    r.take(2 + 32)?; // 版本、随机数
    let n = r.u8()?;
    r.take(n)?; // 会话 ID
    let n = r.u16()?;
    r.take(n)?; // 密码套件
    let n = r.u8()?;
    r.take(n)?; // 压缩方法
    let n = r.u16()?;
    let mut ext = Reader(r.take(n)?);
    while !ext.0.is_empty() {
        let typ = ext.u16()?;
        let n = ext.u16()?;
        let data = ext.take(n)?;
        if typ != 0 {
            continue;
        }
        let mut list = Reader(data);
        let n = list.u16()?;
        let mut names = Reader(list.take(n)?);
        while !names.0.is_empty() {
            let kind = names.u8()?;
            let n = names.u16()?;
            let name = names.take(n)?;
            if kind == 0 {
                return Some(normalize_domain(&String::from_utf8_lossy(name)));
            }
        }
        return None;
    }
    None
}

const HTTP_METHODS: [&[u8]; 9] = [
    b"GET ",
    b"POST ",
    b"HEAD ",
    b"PUT ",
    b"DELETE ",
    b"OPTIONS ",
    b"CONNECT ",
    b"PATCH ",
    b"TRACE ",
];

/// 认 HTTP/1 请求：开头是已知方法，再在请求头里找 Host。
fn sniff_http(b: &[u8]) -> (Sniffed, bool) {
    let mut matched = false;
    for m in HTTP_METHODS {
        let k = b.len().min(m.len());
        if b[..k] != m[..k] {
            continue;
        }
        if k < m.len() {
            return (Sniffed::default(), false); // 方法名还没收全
        }
        matched = true;
        break;
    }
    if !matched {
        return (Sniffed::default(), true);
    }
    let mut r = Sniffed::of(HTTP);
    let mut rest = b;
    let mut first = true;
    loop {
        let Some(i) = rest.iter().position(|&c| c == b'\n') else {
            return (r, false); // 这一行还没收全
        };
        let line = String::from_utf8_lossy(&rest[..i]);
        let line = line.trim_end_matches('\r');
        rest = &rest[i + 1..];
        if first {
            first = false;
            continue;
        }
        if line.is_empty() {
            return (r, true); // 请求头结束，没有 Host
        }
        if let Some((name, value)) = line.split_once(':')
            && name.trim().eq_ignore_ascii_case("host")
        {
            r.domain = normalize_domain(host_only(value.trim()));
            return (r, true);
        }
    }
}

/// 去掉 Host 里的端口；`[v6]` 字面量原样返回（随后按 IP 字面量丢弃）。
fn host_only(h: &str) -> &str {
    if h.starts_with('[') {
        return h;
    }
    match h.rsplit_once(':') {
        Some((host, _)) if !host.contains(':') => host,
        _ => h,
    }
}

/// 把嗅到的名字规整成小写域名；IP 字面量、超长或含非法字符的返回空。
fn normalize_domain(s: &str) -> String {
    let s = s.strip_suffix('.').unwrap_or(s).to_lowercase();
    if s.is_empty() || s.len() > 253 {
        return String::new();
    }
    if s.trim_matches(['[', ']']).parse::<IpAddr>().is_ok() {
        return String::new();
    }
    let ok = s
        .bytes()
        .all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || matches!(c, b'-' | b'.' | b'_'));
    if ok { s } else { String::new() }
}

#[cfg(test)]
pub(crate) mod tests {
    pub(crate) use super::quic::tests::two_initials;
    use super::*;

    /// 拼一个带 SNI 的 ClientHello 记录（`split` 非 0 时拆成两条记录）。
    pub(crate) fn client_hello(sni: &str, split: usize) -> Vec<u8> {
        let mut ext = Vec::new();
        // 先放一个别的扩展
        ext.extend_from_slice(&[0, 10, 0, 2, 0, 0]);
        if !sni.is_empty() {
            let n = sni.len() as u16;
            ext.extend_from_slice(&[0, 0]);
            ext.extend_from_slice(&(n + 5).to_be_bytes());
            ext.extend_from_slice(&(n + 3).to_be_bytes());
            ext.push(0);
            ext.extend_from_slice(&n.to_be_bytes());
            ext.extend_from_slice(sni.as_bytes());
        }
        let mut body = vec![3, 3];
        body.extend_from_slice(&[7u8; 32]);
        body.push(0);
        body.extend_from_slice(&[0, 2, 0x13, 0x01]);
        body.extend_from_slice(&[1, 0]);
        body.extend_from_slice(&(ext.len() as u16).to_be_bytes());
        body.extend_from_slice(&ext);
        let mut hs = vec![1, 0];
        hs.extend_from_slice(&(body.len() as u16).to_be_bytes());
        hs.extend_from_slice(&body);
        let parts: Vec<&[u8]> = if split > 0 && split < hs.len() {
            vec![&hs[..split], &hs[split..]]
        } else {
            vec![&hs]
        };
        let mut out = Vec::new();
        for p in parts {
            out.extend_from_slice(&[0x16, 3, 1]);
            out.extend_from_slice(&(p.len() as u16).to_be_bytes());
            out.extend_from_slice(p);
        }
        out
    }

    fn got(b: &[u8]) -> (&'static str, String, bool) {
        let (r, done) = sniff(b);
        (r.protocol, r.domain, done)
    }

    #[test]
    fn tls_sni() {
        let ch = client_hello("WWW.Example.com.", 0);
        assert_eq!(got(&ch), (TLS, "www.example.com".into(), true));
        // 跨两条记录
        let ch2 = client_hello("a.example.org", 20);
        assert_eq!(got(&ch2), (TLS, "a.example.org".into(), true));
        // 每个前缀都是「还要更多」，且不会越界
        for n in 0..ch.len() {
            let (_, _, done) = got(&ch[..n]);
            assert!(!done, "前 {n} 字节不该下结论");
        }
        // 没有 SNI、SNI 是 IP 字面量
        assert_eq!(got(&client_hello("", 0)), (TLS, String::new(), true));
        assert_eq!(
            got(&client_hello("192.0.2.1", 0)),
            (TLS, String::new(), true)
        );
        // 不是 TLS 3.x 记录
        assert_eq!(got(&[0x16, 2, 0, 0, 5]), ("", String::new(), true));
        // 握手类型不是 ClientHello
        assert_eq!(
            got(&[0x16, 3, 3, 0, 4, 2, 0, 0, 0]),
            (TLS, String::new(), true)
        );
    }

    #[test]
    fn http_host() {
        let req = b"GET / HTTP/1.1\r\nUser-Agent: x\r\nhOsT: Example.COM:8080\r\n\r\n";
        assert_eq!(got(req), (HTTP, "example.com".into(), true));
        assert_eq!(got(b"GE"), ("", String::new(), false));
        assert_eq!(got(b"GET / HTTP/1.1\r\nUser"), (HTTP, String::new(), false));
        assert_eq!(
            got(b"POST /x HTTP/1.1\r\nAccept: */*\r\n\r\n"),
            (HTTP, String::new(), true)
        );
        assert_eq!(
            got(b"GET / HTTP/1.1\r\nHost: [2001:db8::1]:80\r\n\r\n"),
            (HTTP, String::new(), true)
        );
        assert_eq!(
            got(b"GET / HTTP/1.1\r\nHost: bad host\r\n\r\n"),
            (HTTP, String::new(), true)
        );
        assert_eq!(got(b"SSH-2.0-OpenSSH"), ("", String::new(), true));
    }

    #[test]
    fn bittorrent() {
        assert_eq!(
            got(b"\x13BitTorrent protocol\0\0"),
            (BITTORRENT, String::new(), true)
        );
        assert_eq!(got(b"\x13BitTor"), ("", String::new(), false));
        assert_eq!(got(b"\x13Bitcoin"), ("", String::new(), true));
    }

    #[test]
    fn sniff_timeout_range() {
        for v in [0, 5001, -1] {
            assert_eq!(
                set_sniff_timeout_ms(v).unwrap_err(),
                format!("runtime.sniff_timeout_ms 取值 {v} 超出 1–5000")
            );
        }
        // 设回缺省值：其他测试并行时依赖 300 毫秒
        set_sniff_timeout_ms(300).unwrap();
        assert_eq!(timeout(), Duration::from_millis(300));
    }
}
