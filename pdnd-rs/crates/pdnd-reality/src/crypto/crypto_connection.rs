// 改自 shoes 0.3.2 `crypto/crypto_connection.rs`（MIT，见 LICENSE）：
// 原文是 rustls / REALITY 客户端 / 服务端四合一的枚举，这里留两种服务端（REALITY 与普通 TLS）和 REALITY 客户端（fless 出站用）。

use std::io::{self, Read, Write};

use crate::reality::{
    RealityClientConnection, RealityServerConnection, feed_reality_client_connection,
    feed_reality_server_connection,
};

use super::crypto_reader_writer::{CryptoReader, CryptoWriter};

/// TLS 连接：REALITY / 普通 TLS 服务端，或 REALITY 客户端（保留枚举形态，下游代码按 shoes 原样调用）。
pub enum CryptoConnection {
    RealityServer(Box<RealityServerConnection>),
    RustlsServer(Box<rustls::ServerConnection>),
    RealityClient(Box<RealityClientConnection>),
}

/// 两种连接的同名方法转发。
macro_rules! both {
    ($self:expr, $c:ident => $e:expr) => {
        match $self {
            CryptoConnection::RealityServer($c) => $e,
            CryptoConnection::RustlsServer($c) => $e,
            CryptoConnection::RealityClient($c) => $e,
        }
    };
}

impl CryptoConnection {
    pub fn new_reality_server(conn: RealityServerConnection) -> Self {
        CryptoConnection::RealityServer(Box::new(conn))
    }

    pub fn new_rustls_server(conn: rustls::ServerConnection) -> Self {
        CryptoConnection::RustlsServer(Box::new(conn))
    }

    pub fn new_reality_client(conn: RealityClientConnection) -> Self {
        CryptoConnection::RealityClient(Box::new(conn))
    }

    pub fn read_tls(&mut self, rd: &mut dyn Read) -> io::Result<usize> {
        both!(self, c => c.read_tls(rd))
    }

    pub fn process_new_packets(&mut self) -> io::Result<usize> {
        let bad = |e: &dyn std::fmt::Debug| {
            io::Error::new(
                io::ErrorKind::InvalidData,
                format!("TLS server error processing new packets: {e:?}"),
            )
        };
        match self {
            CryptoConnection::RealityServer(c) => c
                .process_new_packets()
                .map(|s| s.plaintext_bytes_to_read())
                .map_err(|e| bad(&e)),
            CryptoConnection::RustlsServer(c) => c
                .process_new_packets()
                .map(|s| s.plaintext_bytes_to_read())
                .map_err(|e| bad(&e)),
            // 客户端的错误原样交出（握手失败的原因要能看出来）
            CryptoConnection::RealityClient(c) => {
                c.process_new_packets().map(|s| s.plaintext_bytes_to_read())
            }
        }
    }

    pub fn reader(&mut self) -> CryptoReader<'_> {
        match self {
            CryptoConnection::RealityServer(c) => CryptoReader::Reality(c.reader()),
            CryptoConnection::RustlsServer(c) => CryptoReader::Rustls(c.reader()),
            CryptoConnection::RealityClient(c) => CryptoReader::Reality(c.reader()),
        }
    }

    pub fn writer(&mut self) -> CryptoWriter<'_> {
        match self {
            CryptoConnection::RealityServer(c) => CryptoWriter::Reality(c.writer()),
            CryptoConnection::RustlsServer(c) => CryptoWriter::Rustls(c.writer()),
            CryptoConnection::RealityClient(c) => CryptoWriter::Reality(c.writer()),
        }
    }

    pub fn write_tls(&mut self, wr: &mut dyn Write) -> io::Result<usize> {
        both!(self, c => c.write_tls(wr))
    }

    pub fn wants_write(&self) -> bool {
        both!(self, c => c.wants_write())
    }

    pub fn wants_read(&self) -> bool {
        both!(self, c => c.wants_read())
    }

    pub fn is_handshaking(&self) -> bool {
        both!(self, c => c.is_handshaking())
    }

    pub fn send_close_notify(&mut self) {
        both!(self, c => c.send_close_notify())
    }

    /// 协商出的 ALPN（REALITY 一律没有）。
    pub fn alpn_protocol(&self) -> Option<&[u8]> {
        match self {
            CryptoConnection::RealityServer(_) | CryptoConnection::RealityClient(_) => None,
            CryptoConnection::RustlsServer(c) => c.alpn_protocol(),
        }
    }
}

#[inline]
pub fn feed_crypto_connection(connection: &mut CryptoConnection, data: &[u8]) -> io::Result<()> {
    match connection {
        CryptoConnection::RealityServer(conn) => feed_reality_server_connection(conn, data),
        CryptoConnection::RealityClient(conn) => feed_reality_client_connection(conn, data),
        CryptoConnection::RustlsServer(conn) => {
            let mut cursor = io::Cursor::new(data);
            while (cursor.position() as usize) < data.len() {
                let n = conn.read_tls(&mut cursor).map_err(|e| {
                    io::Error::new(
                        io::ErrorKind::InvalidData,
                        format!("failed to feed TLS connection: {e}"),
                    )
                })?;
                if n == 0 {
                    break;
                }
            }
            Ok(())
        }
    }
}
