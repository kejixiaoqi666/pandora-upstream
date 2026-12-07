//! 代理类出站连上游与握手：上游地址、SOCKS5（CONNECT / UDP ASSOCIATE）、HTTP CONNECT
//! （Go 版 `outbound/relay_socks.go`）。

use std::io;
use std::net::{IpAddr, SocketAddr};

use serde_json::Value;

use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::net::TcpStream;

use super::{Raw, send_through, text};
use crate::outbound::{Direct, Strategy};
use crate::target::Target;

/// 读代理类出站的上游地址 `server` / `server_port`。
pub(super) fn server(m: &Raw) -> Result<Target, String> {
    let host = text(m, "server");
    if host.is_empty() {
        return Err("缺少 server".into());
    }
    let port = match m.get("server_port") {
        Some(Value::Number(n)) => n.as_i64(),
        Some(Value::String(s)) => s.trim().parse().ok(),
        _ => None,
    }
    .unwrap_or(0);
    let Ok(port @ 1..) = u16::try_from(port) else {
        return Err(format!("server_port {port} 不合法"));
    };
    let host = host.trim_start_matches('[').trim_end_matches(']');
    Ok(match host.parse::<IpAddr>() {
        Ok(ip) => Target::Ip(SocketAddr::new(ip, port)),
        Err(_) => Target::Domain(host.to_owned(), port),
    })
}

/// 连上游代理的参数。上游是管理员配的，可以在内网，不过私网闸。
pub(super) struct Proxy {
    pub(super) server: Target,
    pub(super) username: String,
    pub(super) password: String,
    pub(super) via: Direct,
}

impl Proxy {
    pub(super) fn parse(m: &Raw) -> Result<Self, String> {
        Ok(Self {
            server: server(m)?,
            username: text(m, "username"),
            password: text(m, "password"),
            via: Direct {
                strategy: Strategy::default(),
                source: send_through(m)?,
            },
        })
    }

    pub(super) async fn connect(&self, what: &str) -> io::Result<TcpStream> {
        self.via
            .dial(&self.server, false)
            .await
            .map_err(|e| io::Error::new(e.kind(), format!("连接 {what} 上游: {e}")))
    }
}

fn host_port(t: &Target) -> String {
    match t {
        Target::Ip(a) => a.to_string(),
        Target::Domain(h, p) => format!("{h}:{p}"),
    }
}

pub(super) fn proto_err(what: impl Into<String>) -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, what.into())
}

/// SOCKS5 握手（RFC 1928 / 1929）：`cmd` 1 是 CONNECT、3 是 UDP ASSOCIATE；返回上游回的绑定地址。
pub(super) async fn socks5_handshake(
    s: &mut TcpStream,
    p: &Proxy,
    cmd: u8,
    dest: &Target,
) -> io::Result<Target> {
    let auth = !p.username.is_empty();
    s.write_all(if auth { &[5, 2, 0, 2] } else { &[5, 1, 0] })
        .await?;
    let mut two = [0u8; 2];
    s.read_exact(&mut two).await?;
    match two {
        [5, 0] => {}
        [5, 2] if auth => {
            let (u, w) = (p.username.as_bytes(), p.password.as_bytes());
            if u.len() > 255 || w.len() > 255 {
                return Err(proto_err("socks5 用户名或密码超过 255 字节"));
            }
            let mut req = vec![1, u.len() as u8];
            req.extend_from_slice(u);
            req.push(w.len() as u8);
            req.extend_from_slice(w);
            s.write_all(&req).await?;
            s.read_exact(&mut two).await?;
            if two[1] != 0 {
                return Err(proto_err("socks5 上游拒绝用户名密码"));
            }
        }
        _ => return Err(proto_err("socks5 上游不接受可用的认证方式")),
    }
    let mut req = vec![5, cmd, 0];
    match dest {
        Target::Ip(a) => Target::write_addr(*a, &mut req),
        Target::Domain(h, port) => {
            let Ok(len) = u8::try_from(h.len()) else {
                return Err(proto_err("域名超过 255 字节"));
            };
            req.extend_from_slice(&[3, len]);
            req.extend_from_slice(h.as_bytes());
            req.extend_from_slice(&port.to_be_bytes());
        }
    }
    s.write_all(&req).await?;
    let mut head = [0u8; 4];
    s.read_exact(&mut head).await?;
    if head[0] != 5 || head[1] != 0 {
        return Err(proto_err(format!(
            "socks5 上游拒绝连接（代码 {}）",
            head[1]
        )));
    }
    // 绑定地址：按 SOCKS 地址格式读全再解
    let mut addr = vec![head[3]];
    let rest = match head[3] {
        1 => 4 + 2,
        4 => 16 + 2,
        3 => {
            let n = s.read_u8().await?;
            addr.push(n);
            usize::from(n) + 2
        }
        _ => return Err(proto_err("socks5 上游回的地址类型不认识")),
    };
    let at = addr.len();
    addr.resize(at + rest, 0);
    s.read_exact(&mut addr[at..]).await?;
    Target::parse(&addr)
        .map(|(t, _)| t)
        .ok_or_else(|| proto_err("socks5 上游回的绑定地址不合法"))
}

/// HTTP CONNECT。响应逐字节读到空行为止，不多读隧道里的数据。
/// `s` 可以是明文 TCP，也可以是已握好手的 TLS（HTTPS 代理）。
pub(super) async fn http_connect<S: AsyncRead + AsyncWrite + Unpin>(
    s: &mut S,
    p: &Proxy,
    dest: &Target,
) -> io::Result<()> {
    use base64::Engine as _;
    let target = host_port(dest);
    let mut req = format!("CONNECT {target} HTTP/1.1\r\nHost: {target}\r\n");
    if !p.username.is_empty() {
        let cred = base64::engine::general_purpose::STANDARD
            .encode(format!("{}:{}", p.username, p.password));
        req.push_str(&format!("Proxy-Authorization: Basic {cred}\r\n"));
    }
    req.push_str("\r\n");
    s.write_all(req.as_bytes())
        .await
        .map_err(|e| io::Error::new(e.kind(), format!("发送 CONNECT: {e}")))?;
    let mut head = Vec::with_capacity(256);
    while !head.ends_with(b"\r\n\r\n") {
        if head.len() >= 8192 {
            return Err(proto_err("读取 CONNECT 响应: 响应头过长"));
        }
        let b = s
            .read_u8()
            .await
            .map_err(|e| io::Error::new(e.kind(), format!("读取 CONNECT 响应: {e}")))?;
        head.push(b);
    }
    let line = head.split(|&b| b == b'\r').next().unwrap_or_default();
    let line = String::from_utf8_lossy(line);
    let mut parts = line.splitn(3, ' ');
    let ok = parts.next().is_some_and(|v| v.starts_with("HTTP/1.")) && parts.next() == Some("200");
    if !ok {
        let status = line.split_once(' ').map_or("", |x| x.1);
        return Err(proto_err(format!("上游拒绝 CONNECT: {status}")));
    }
    Ok(())
}
