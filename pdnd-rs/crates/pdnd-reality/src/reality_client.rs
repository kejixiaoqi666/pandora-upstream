//! REALITY 客户端入口（pdnd 的 fless 出站用）：在给定的流上做 REALITY 握手，得到加密流。
//!
//! 握手实现改自 shoes 0.3.2 的 REALITY 客户端（MIT，见 LICENSE）：ClientHello 的会话号里带 AES-GCM 加密的
//! 版本、时间戳与 short_id（密钥由 X25519 与服务端公钥协商），服务端出示的临时证书用 HMAC-SHA512 核对，
//! 与 Xray / Go 版 REALITY 服务端互通。只用 TLS 1.3 与 X25519。

use std::io;

use crate::async_stream::AsyncStream;
use crate::crypto::{CryptoConnection, CryptoTlsStream, TlsReadMode};
use crate::reality::{RealityClientConfig, RealityClientConnection};

/// 在 `io` 上做 REALITY 客户端握手。`short_id` 不足 8 字节的在后面补零（同 Xray）。
///
/// # Errors
/// 握手失败、服务端认证不过（证书 HMAC 不符）或连接中断。
pub async fn reality_connect<IO: AsyncStream>(
    io: IO,
    public_key: [u8; 32],
    short_id: &[u8],
    server_name: &str,
) -> io::Result<CryptoTlsStream<IO>> {
    if short_id.len() > 8 {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "REALITY short_id 超过 8 字节",
        ));
    }
    let mut sid = [0u8; 8];
    sid[..short_id.len()].copy_from_slice(short_id);
    let conn = RealityClientConnection::new(RealityClientConfig {
        public_key,
        short_id: sid,
        server_name: server_name.to_owned(),
        cipher_suites: Vec::new(),
    })?;
    CryptoTlsStream::handshake(
        io,
        CryptoConnection::new_reality_client(conn),
        TlsReadMode::Stream,
        &[],
    )
    .await
}
