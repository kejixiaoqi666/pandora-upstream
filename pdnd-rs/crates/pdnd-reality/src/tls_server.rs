//! 普通 TLS 服务端握手（pdnd 新增，不来自 shoes）：rustls 握手后同样交出 `CryptoTlsStream`，
//! 按记录读（`TlsReadMode::PreserveRecords`），所以 Vision 在普通 TLS 上也能用。

use std::io;
use std::sync::Arc;

use rustls::ServerConfig;
use rustls::server::{Acceptor, ClientHello};
use tokio::io::{AsyncReadExt, AsyncWriteExt};

use crate::async_stream::AsyncStream;
use crate::crypto::{CryptoConnection, CryptoTlsStream, TlsReadMode};

/// 先读完 ClientHello，由 `pick` 按它选配置（如客户端 ALPN 与服务端不重叠时换不带 ALPN 的配置），
/// 再完成握手。失败时尽量把 rustls 给的告警发给对端。调用方负责限时。
pub async fn setup_tls_server_stream<IO, F>(io: IO, pick: F) -> io::Result<CryptoTlsStream<IO>>
where
    IO: AsyncStream,
    F: FnOnce(&ClientHello<'_>) -> Arc<ServerConfig>,
{
    setup_tls_server_stream_observed(io, |_| {}, pick).await
}

/// 留给观测的 ClientHello 原文上限（握手消息最大 64 KiB，另加几条记录头）。
const OBSERVE_MAX: usize = (1 << 16) + 64;

/// 同 [`setup_tls_server_stream`]，rustls 认出完整 ClientHello 后、选配置之前，把收到的原始字节（从第一条记录头起，
/// 可能跨多条记录、末尾可能多出后续数据）交给 `observe`（防御层算扫描器指纹用）。
pub async fn setup_tls_server_stream_observed<IO, O, F>(
    mut io: IO,
    observe: O,
    pick: F,
) -> io::Result<CryptoTlsStream<IO>>
where
    IO: AsyncStream,
    O: FnOnce(&[u8]),
    F: FnOnce(&ClientHello<'_>) -> Arc<ServerConfig>,
{
    let mut acceptor = Acceptor::default();
    let mut raw: Vec<u8> = Vec::new();
    let mut buf = vec![0u8; 4096];
    let mut got = false;
    let accepted = loop {
        let n = io.read(&mut buf).await?;
        if n == 0 {
            // 一个字节都没收到就关了是正常关闭（同 Go 的 io.EOF），收了半截才算截断
            return Err(if got {
                io::ErrorKind::UnexpectedEof.into()
            } else {
                crate::clean_eof("EOF before ClientHello")
            });
        }
        got = true;
        let room = OBSERVE_MAX.saturating_sub(raw.len()).min(n);
        raw.extend_from_slice(&buf[..room]);
        let mut rest = &buf[..n];
        while !rest.is_empty() {
            if acceptor.read_tls(&mut rest)? == 0 {
                return Err(io::Error::new(
                    io::ErrorKind::InvalidData,
                    "ClientHello 过长",
                ));
            }
        }
        match acceptor.accept() {
            Ok(Some(a)) => break a,
            Ok(None) => {}
            Err((e, mut alert)) => {
                send_alert(&mut io, &mut alert).await;
                return Err(io::Error::new(io::ErrorKind::InvalidData, e));
            }
        }
    };
    observe(&raw);
    drop(raw);
    let config = pick(&accepted.client_hello());
    let conn = match accepted.into_connection(config) {
        Ok(c) => c,
        Err((e, mut alert)) => {
            send_alert(&mut io, &mut alert).await;
            return Err(io::Error::new(io::ErrorKind::InvalidData, e));
        }
    };
    CryptoTlsStream::handshake(
        io,
        CryptoConnection::new_rustls_server(conn),
        TlsReadMode::PreserveRecords,
        &[],
    )
    .await
}

async fn send_alert<IO: AsyncStream>(io: &mut IO, alert: &mut rustls::server::AcceptedAlert) {
    let mut out = Vec::new();
    while alert.write(&mut out).unwrap_or(0) > 0 {}
    if !out.is_empty() {
        let _ = io.write_all(&out).await;
    }
}
