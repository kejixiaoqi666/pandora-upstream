//! fraw 入站（WebRTC 数据通道 / 媒体伪装），照 Go `frawwire/` 与 `kernel/fraw*.go`。
//!
//! - [`signal`] / [`preshared`] / [`http`]：信令（HTTPS 轮询、WebSocket、预共享）；
//! - [`peer`] / [`chan`]：会话层（每对端一个 str0m 驱动任务）与通道上的字节流；
//! - [`preshared_peer`] / [`registry`] / [`pool`]：预共享对端、准备表、入站对端池；
//! - [`inbound`] / [`stream`]：内核接线（配置、信令宿主、每条通道的 TCP / UoT 转发）。

mod chan;
mod gojson;
pub(crate) mod http;
mod inbound;
mod media;
pub(crate) mod peer;
pub(crate) mod pool;
pub(crate) mod preshared;
pub(crate) mod preshared_peer;
pub(crate) mod registry;
mod sdp;
mod sendq;
pub(crate) mod signal;
mod stream;

pub(crate) use inbound::{State, parse_spec, serve};
