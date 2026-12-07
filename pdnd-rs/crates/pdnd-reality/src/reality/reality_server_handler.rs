// 改自 shoes 0.3.2 `reality/reality_server_handler.rs`（MIT，见 LICENSE）。
// 原文经 shoes 的代理链拨 dest、握手后交给它的协议处理器；这里改成：
// 直接拨 dest，加上 SNI 白名单校验，认证通过返回 TLS 流，失败就把连接原样接到 dest。

use std::collections::HashSet;
use std::future::Future;
use std::net::SocketAddr;
use std::pin::Pin;
use std::time::Duration;

use bytes::Bytes;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::TcpStream;
use tokio::time::{Instant, timeout, timeout_at};

use crate::async_stream::AsyncStream;
use crate::crypto::tls_deframer::TlsDeframer;
use crate::crypto::{CryptoConnection, CryptoTlsStream, TlsReadMode};
use crate::reject::{RejectDetail, reject_detail, rejected};
use crate::tls_hello::{parse_server_hello, read_client_hello};
use crate::util::{allocate_vec, write_all};

use super::{CipherSuite, RealityServerConfig, RealityServerConnection};

/// 拨 dest 的超时。
const DEST_CONNECT_TIMEOUT: Duration = Duration::from_secs(10);
/// 读 dest 握手回包的超时。
const DEST_HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(5);

/// 一个 REALITY 入站的服务端参数。
#[derive(Debug, Clone)]
pub struct RealityServerTarget {
    pub private_key: [u8; 32],
    pub short_ids: Vec<[u8; 8]>,
    /// 允许的 SNI（小写）；客户端 SNI 不在其中直接转给 dest。
    pub server_names: HashSet<String>,
    /// 伪装目标 `host:port`。
    pub dest: String,
    /// 允许的客户端时间差（毫秒），None 不校验。
    pub max_time_diff: Option<u64>,
    pub cipher_suites: Vec<CipherSuite>,
    /// 拨 dest 后先发 PROXY 协议头：0 不发，1 / 2 为 v1 / v2（同 Xray `xver`）。
    pub xver: u8,
}

/// 回落任务：把连接原样接到 dest，跑到任一端关闭。
pub type Fallback = Pin<Box<dyn Future<Output = ()> + Send>>;

/// 握手结果。
pub enum RealityAccept<IO> {
    /// 认证通过：已完成 TLS 1.3 握手（按记录读，Vision 需要），上层读 VLESS 头。
    Authenticated(Box<CryptoTlsStream<IO>>),
    /// 认证失败或不是 REALITY 客户端：返回接到 dest 的透传任务，由调用方去跑（不受握手超时限制）；
    /// 第二项是没认证上的原因（同 Go 版 REALITY 的 RejectedError，供上报连接失败）。
    Forwarded(Fallback, std::io::Error),
}

/// 读 ClientHello、拨 dest 并转发 ClientHello、校验认证，再按结果分支。
///
/// 时序上与真反代一致：不论认证结果，先等 dest 回完握手再决定，主动探测看不出差别。
pub async fn setup_reality_server_stream<IO>(
    server_stream: IO,
    target: &RealityServerTarget,
    client_addr: SocketAddr,
    local_addr: SocketAddr,
) -> std::io::Result<RealityAccept<IO>>
where
    IO: AsyncStream + 'static,
{
    setup_reality_server_stream_observed(server_stream, target, client_addr, local_addr, |_| {})
        .await
}

/// 同 [`setup_reality_server_stream`]，读到 ClientHello 后先把整帧（含 5 字节记录头）交给 `observe`
/// （防御层算扫描器指纹用），再继续握手。
pub async fn setup_reality_server_stream_observed<IO, F>(
    mut server_stream: IO,
    target: &RealityServerTarget,
    client_addr: SocketAddr,
    local_addr: SocketAddr,
    observe: F,
) -> std::io::Result<RealityAccept<IO>>
where
    IO: AsyncStream + 'static,
    F: FnOnce(&[u8]),
{
    let parsed_client_hello = read_client_hello(&mut server_stream)
        .await
        .map_err(|e| rejected(RejectDetail::NotTls, e))?;
    let client_hello_frame = &parsed_client_hello.client_hello_frame;
    observe(client_hello_frame);
    let client_pending = Bytes::copy_from_slice(parsed_client_hello.client_reader.unparsed_data());

    let mut dest_stream = timeout(DEST_CONNECT_TIMEOUT, TcpStream::connect(&target.dest))
        .await
        .map_err(|_| std::io::Error::new(std::io::ErrorKind::TimedOut, "REALITY: dest 连接超时"))?
        .map_err(|e| {
            std::io::Error::new(
                std::io::ErrorKind::ConnectionRefused,
                format!("REALITY: 连不上 dest {}: {e}", target.dest),
            )
        })?;
    let _ = dest_stream.set_nodelay(true);
    if target.xver > 0 {
        let header = proxy_header(target.xver, client_addr, local_addr);
        write_all(&mut dest_stream, &header).await?;
    }

    write_all(&mut dest_stream, client_hello_frame).await?;
    dest_stream.flush().await?;

    let sni_ok = parsed_client_hello
        .requested_server_name
        .as_deref()
        .is_some_and(|n| target.server_names.contains(&n.to_ascii_lowercase()));
    // 先查版本再查 SNI（同 Go 版判定顺序），子原因分开记
    let early_reject = if !parsed_client_hello.supports_tls13 {
        Some(RejectDetail::Version)
    } else if !sni_ok {
        Some(RejectDetail::Sni)
    } else {
        None
    };
    if let Some(detail) = early_reject {
        return Ok(forwarded(
            server_stream,
            dest_stream,
            vec![],
            Bytes::new(),
            client_pending,
            rejected(
                detail,
                std::io::Error::other("REALITY: client hello rejected"),
            ),
        ));
    }

    let reality_config = RealityServerConfig {
        private_key: target.private_key,
        short_ids: target.short_ids.clone(),
        cert_name: parsed_client_hello
            .requested_server_name
            .clone()
            .unwrap_or_default(),
        max_time_diff: target.max_time_diff,
        min_client_version: None,
        max_client_version: None,
        cipher_suites: target.cipher_suites.clone(),
    };

    let mut reality_conn = RealityServerConnection::new(reality_config)?;
    let auth_result = reality_conn.validate_client_hello(client_hello_frame);

    // 读 dest 回包直到够用：首个加密记录 > 512 字节为合并模式，否则凑够 6 条（同 XTLS/REALITY）
    let deadline = Instant::now() + DEST_HANDSHAKE_TIMEOUT;
    let mut deframer = TlsDeframer::new();
    let mut dest_records: Vec<Bytes> = Vec::new();
    let mut buf = allocate_vec(8192).into_boxed_slice();
    let mut dest_handshake_success = false;

    loop {
        let new_records = match timeout_at(deadline, dest_stream.read(&mut buf)).await {
            Ok(Ok(0)) => {
                return Err(std::io::Error::other("REALITY: dest 在握手中关闭"));
            }
            Ok(Ok(n)) => {
                deframer.feed(&buf[..n]);
                match deframer.next_records() {
                    Ok(records) => records,
                    Err(e) => {
                        log::debug!("REALITY: dest 记录解析失败: {e}");
                        break;
                    }
                }
            }
            Ok(Err(e)) => {
                return Err(std::io::Error::other(format!("REALITY: 读 dest 失败: {e}")));
            }
            Err(_) => break,
        };

        if dest_records.is_empty() && !new_records.is_empty() {
            let tls13 = parse_server_hello(&new_records[0]).is_ok_and(|p| p.is_tls13);
            if !tls13 {
                log::debug!("REALITY: dest {} 不是 TLS 1.3，原样转发", target.dest);
                let rest = deframer.into_remaining_data();
                return Ok(forwarded(
                    server_stream,
                    dest_stream,
                    new_records,
                    rest,
                    client_pending,
                    std::io::Error::other("REALITY: dest 不是 TLS 1.3"),
                ));
            }
        }

        dest_records.extend(new_records);

        if dest_records.len() >= 6 || (dest_records.len() >= 3 && dest_records[2].len() > 512) {
            dest_handshake_success = true;
            break;
        }
    }

    let remaining_data = deframer.into_remaining_data();

    if !dest_handshake_success {
        return Ok(forwarded(
            server_stream,
            dest_stream,
            dest_records,
            remaining_data,
            client_pending,
            std::io::Error::other("REALITY: dest 握手回包不完整"),
        ));
    }

    match auth_result {
        Err(e) if e.kind() == std::io::ErrorKind::PermissionDenied => {
            log::debug!("REALITY: 认证失败（{e}），原样转发");
            let e = if reject_detail(&e).is_some() {
                e
            } else {
                rejected(RejectDetail::Auth, e)
            };
            return Ok(forwarded(
                server_stream,
                dest_stream,
                dest_records,
                remaining_data,
                client_pending,
                e,
            ));
        }
        Err(e) => return Err(e),
        Ok(()) => {}
    }

    drop(dest_stream);
    reality_conn.build_server_response(dest_records)?;

    let connection = CryptoConnection::new_reality_server(reality_conn);
    let tls_stream = CryptoTlsStream::handshake(
        server_stream,
        connection,
        TlsReadMode::PreserveRecords,
        &client_pending,
    )
    .await?;
    Ok(RealityAccept::Authenticated(Box::new(tls_stream)))
}

fn forwarded<IO: AsyncStream + 'static>(
    client_stream: IO,
    dest_stream: TcpStream,
    dest_records: Vec<Bytes>,
    remaining_data: Bytes,
    client_pending: Bytes,
    why: std::io::Error,
) -> RealityAccept<IO> {
    let run = Box::pin(forward_to_dest(
        client_stream,
        dest_stream,
        dest_records,
        remaining_data,
        client_pending,
    ));
    RealityAccept::Forwarded(run, why)
}

/// PROXY 协议头（v1 文本 / v2 二进制），地址族按客户端地址；v4 映射的 v6 按 v4 写。
fn proxy_header(xver: u8, src: SocketAddr, dst: SocketAddr) -> Vec<u8> {
    let norm = |a: SocketAddr| match a {
        SocketAddr::V6(v6) => v6
            .ip()
            .to_ipv4_mapped()
            .map_or(a, |v4| SocketAddr::new(v4.into(), v6.port())),
        v4 => v4,
    };
    let (src, mut dst) = (norm(src), norm(dst));
    // 两端地址族不同（双栈监听常见）：目的地址换成同族的未指定地址
    if src.is_ipv4() != dst.is_ipv4() {
        dst = if src.is_ipv4() {
            SocketAddr::new(std::net::Ipv4Addr::UNSPECIFIED.into(), dst.port())
        } else {
            SocketAddr::new(std::net::Ipv6Addr::UNSPECIFIED.into(), dst.port())
        };
    }
    if xver == 1 {
        let fam = if src.is_ipv4() { "TCP4" } else { "TCP6" };
        return format!(
            "PROXY {fam} {} {} {} {}\r\n",
            src.ip(),
            dst.ip(),
            src.port(),
            dst.port()
        )
        .into_bytes();
    }
    let mut out = b"\r\n\r\n\0\r\nQUIT\n".to_vec();
    out.push(0x21); // v2，PROXY 命令
    let mut addrs = Vec::with_capacity(36);
    match (src, dst) {
        (SocketAddr::V4(s), SocketAddr::V4(d)) => {
            out.push(0x11); // TCP over IPv4
            addrs.extend_from_slice(&s.ip().octets());
            addrs.extend_from_slice(&d.ip().octets());
        }
        (SocketAddr::V6(s), SocketAddr::V6(d)) => {
            out.push(0x21); // TCP over IPv6
            addrs.extend_from_slice(&s.ip().octets());
            addrs.extend_from_slice(&d.ip().octets());
        }
        _ => unreachable!("上面已统一地址族"),
    }
    addrs.extend_from_slice(&src.port().to_be_bytes());
    addrs.extend_from_slice(&dst.port().to_be_bytes());
    out.extend_from_slice(&u16::try_from(addrs.len()).unwrap_or(0).to_be_bytes());
    out.extend_from_slice(&addrs);
    out
}

/// 把 dest 已回的握手记录写回客户端，然后双向透传直到任一端关闭。
async fn forward_to_dest<IO: AsyncStream>(
    mut client_stream: IO,
    mut dest_stream: TcpStream,
    dest_records: Vec<Bytes>,
    remaining_data: Bytes,
    client_pending: Bytes,
) {
    if !client_pending.is_empty() && write_all(&mut dest_stream, &client_pending).await.is_err() {
        return;
    }
    for record in dest_records.iter().chain(std::iter::once(&remaining_data)) {
        if !record.is_empty() && write_all(&mut client_stream, record).await.is_err() {
            return;
        }
    }
    if client_stream.flush().await.is_err() {
        return;
    }
    let _ = tokio::io::copy_bidirectional(&mut client_stream, &mut dest_stream).await;
}

#[cfg(test)]
mod tests {
    use super::proxy_header;

    #[test]
    fn proxy_headers() {
        let src = "1.2.3.4:5000".parse().unwrap();
        let dst = "[::ffff:5.6.7.8]:443".parse().unwrap();
        assert_eq!(
            proxy_header(1, src, dst),
            b"PROXY TCP4 1.2.3.4 5.6.7.8 5000 443\r\n"
        );
        let v2 = proxy_header(2, src, dst);
        assert_eq!(&v2[..12], b"\r\n\r\n\0\r\nQUIT\n");
        assert_eq!(&v2[12..16], [0x21, 0x11, 0, 12]);
        assert_eq!(&v2[16..], [1, 2, 3, 4, 5, 6, 7, 8, 0x13, 0x88, 1, 0xbb]);
        let v6 = proxy_header(
            2,
            "[2001:db8::1]:1".parse().unwrap(),
            "1.1.1.1:2".parse().unwrap(),
        );
        assert_eq!(&v6[13..16], [0x21, 0, 36]);
    }
}
