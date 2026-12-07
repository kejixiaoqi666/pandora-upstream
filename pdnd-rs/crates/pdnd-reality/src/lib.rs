//! REALITY 服务端与 XTLS Vision（服务端）。
//!
//! 代码改自 shoes 0.3.2（<https://github.com/cfal/shoes>，MIT，版权声明见本 crate 的 LICENSE），
//! 只保留服务端：去掉了客户端、rustls 客户端分支与 shoes 的代理链 / 解析器耦合，
//! 握手入口改成直接拨 dest、加 SNI 白名单。各文件开头注明了来源与改动。

mod async_stream;
mod buf_reader;
mod crypto;
mod eof;
mod reality;
mod reality_client;
mod reject;
mod slide_buffer;
mod stream_reader;
mod sync_adapter;
mod tls_hello;
mod tls_server;
mod util;
mod vless;

pub use async_stream::{AsyncPing, AsyncStream};
pub use crypto::CryptoTlsStream;
pub use eof::{clean_eof, is_clean_eof};
pub use reality::{
    CipherSuite, Fallback, RealityAccept, RealityServerTarget, decode_private_key, decode_short_id,
    setup_reality_server_stream, setup_reality_server_stream_observed,
};
pub use reality_client::reality_connect;
pub use reject::{RejectDetail, Rejected, reject_detail};
pub use rustls;
pub use tls_server::{setup_tls_server_stream, setup_tls_server_stream_observed};
pub use vless::VisionStream;
