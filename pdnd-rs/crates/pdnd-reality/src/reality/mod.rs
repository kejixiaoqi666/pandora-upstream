// 改自 shoes 0.3.2 `reality/mod.rs`（MIT，见 LICENSE）：服务端，加客户端（fless 出站用）。
// REALITY：X25519 + HKDF-SHA256 + AES-256-GCM 认证，HMAC-SHA512 临时证书。

mod common;
mod reality_aead;
mod reality_auth;
mod reality_certificate;
mod reality_cipher_suite;
mod reality_client_connection;
mod reality_client_verify;
mod reality_io_state;
mod reality_reader_writer;
mod reality_records;
mod reality_server_connection;
mod reality_server_handler;
mod reality_tls13_keys;
mod reality_tls13_messages;
mod reality_util;

pub use reality_cipher_suite::CipherSuite;
pub use reality_client_connection::{
    RealityClientConfig, RealityClientConnection, feed_reality_client_connection,
};
pub use reality_reader_writer::{RealityReader, RealityWriter};
pub use reality_server_connection::{
    RealityServerConfig, RealityServerConnection, feed_reality_server_connection,
};
pub use reality_server_handler::{
    Fallback, RealityAccept, RealityServerTarget, setup_reality_server_stream,
    setup_reality_server_stream_observed,
};
pub use reality_util::{decode_private_key, decode_short_id};

#[cfg(test)]
mod reject_tests;
