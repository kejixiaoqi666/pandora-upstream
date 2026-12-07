//! fraw 入站接进内核（同 Go `kernel/fraw.go`、`fraw_session.go`、`fraw_preshared.go`）：
//! 配置校验、TLS 之后的信令服务、每条信令连接一个 [`Host`]（带 socket 来源与本地地址）。
//!
//! - 动态信令（HTTPS / WebSocket）：名额 → 设备数 → 建对端 → 复核用户仍是当前 → 计入对端池；
//! - 预共享：prepare 计入同一对端池（角色 controlled、时效 1 分钟），start 在握手前登记设备数；
//! - 用户删除 / 换口令（`kick`）、入站换代或关闭：关掉名下对端（通道随之全关），准备表记录随对端结束退休。
//!
//! 与 Go 的差别：本端只在信令连接的本地地址上宣告一个 host 候选（Go 枚举全部网卡），地址须过同一公网策略。

use std::net::{IpAddr, SocketAddr};
use std::sync::Arc;

use sha2::{Digest, Sha256};
use tokio::io::{AsyncRead, AsyncWrite};
use tokio::sync::watch;

use super::http::{self, Auths, Host};
use super::peer::{self, Allow, Handle, OnStream, Opts};
use super::pool::{Pool, SERVER_IDLE};
use super::registry::Registry;
use super::sdp::public_ip;
use super::signal::{Credential, credential, credential_matches};
use crate::connerr::Stage;
use crate::vless::{Proto, Shared, Spec, UserEntry};
use crate::wait_true;

type Raw = serde_json::Map<String, serde_json::Value>;

/// 协议参数白名单（同 Go `frawAdapter.Validate`，含 DNS-01 三键）。
const KEYS: [&str; 13] = [
    "wire_version",
    "mode",
    "tls",
    "cert_mode",
    "network",
    "cert_identifier",
    "cert_path",
    "key_path",
    "cert_pem",
    "key_pem",
    "cert_challenge",
    "dns_provider",
    "dns_env",
];
/// 预共享描述时效（同 Go `prepareFrawDescription` 的 1 分钟）。
const PREPARE_LIFETIME: i64 = 60;

/// 一个 fraw 入站（一代）的运行状态。
pub(crate) struct State {
    auths: Arc<Auths>,
    pool: Arc<Pool>,
    registry: Arc<Registry>,
    /// 本端与远端候选地址策略（生产为公网地址，同 Go `frawPublicCandidate`）。
    allow: Allow,
    /// 媒体模式（`fraw_media_v1`）：只收动态信令的 VP8 offer，不做预共享（同 Go）。
    media: bool,
}

impl State {
    /// 换代 / 关闭：不再收新对端，关掉现有对端与预共享记录。
    pub(crate) fn close(&self) {
        self.pool.close();
        self.registry.close();
    }
}

/// 同 Go `frawPresharedScope`：hex(sha256("pandora/fraw/scope/v1\0" + tag)[:16])。
fn scope(tag: &str) -> String {
    let mut h = Sha256::new();
    h.update(b"pandora/fraw/scope/v1\0");
    h.update(tag.as_bytes());
    h.finalize()[..16]
        .iter()
        .map(|b| format!("{b:02x}"))
        .collect()
}

/// 按 Go `frawAdapter.Validate` 的口径校验。
pub(crate) fn parse_spec(raw: &Raw, tag: &str) -> Result<Spec, String> {
    // 测试里放行回环候选（本机互通）
    #[cfg(test)]
    let loopback = raw.get("test_loopback") == Some(&serde_json::Value::Bool(true));
    #[cfg(not(test))]
    let loopback = false;
    let envelope = crate::fless::ENVELOPE;
    if raw.keys().any(|k| {
        !KEYS.contains(&k.as_str())
            && !envelope.contains(&k.as_str())
            && !(loopback && k == "test_loopback")
    }) {
        return Err("fraw 配置含未支持字段".into());
    }
    if raw
        .get("network")
        .is_some_and(|n| n.as_str() != Some("tcp"))
    {
        return Err("fraw 的信令端口只走 TCP".into());
    }
    let version = raw.get("wire_version").and_then(crate::vless::int_value);
    let mode = raw.get("mode").and_then(serde_json::Value::as_str);
    let tls = raw.get("tls").and_then(serde_json::Value::as_bool);
    if version != Some(1) || !matches!(mode, Some("datachannel" | "media")) || tls != Some(true) {
        return Err("fraw 当前需要 wire_version=1、mode=datachannel 或 media 与 TLS".into());
    }
    let registry = Registry::new(scope(tag)).ok_or("fraw 预共享 scope 无效")?;
    let tls = crate::tls::build(raw, true).map_err(|e| format!("fraw {e}"))?;
    let allow: Allow = if loopback {
        Arc::new(|ip: IpAddr| ip.is_loopback() || public_ip(ip))
    } else {
        Arc::new(public_ip)
    };
    Ok(Spec {
        proto: Proto::Fraw,
        reality: None,
        tls: Some(tls),
        fallback: None,
        network: Arc::new(crate::transport::Network::Tcp),
        h3: None,
        anytls: None,
        fless: None,
        fraw: Some(Arc::new(State {
            auths: Arc::default(),
            pool: Arc::default(),
            registry,
            allow,
            media: mode == Some("media"),
        })),
    })
}

/// TLS 之后：跑信令 HTTP 服务（`closed` 置位即断开）。
pub(crate) async fn serve<S>(
    s: S,
    peer: SocketAddr,
    local: SocketAddr,
    sh: Arc<Shared>,
    closed: watch::Receiver<bool>,
) where
    S: AsyncRead + AsyncWrite + Unpin + Send + 'static,
{
    let Some(state) = sh.spec.fraw.clone() else {
        return;
    };
    let host = Arc::new(Conn {
        sh,
        state: state.clone(),
        peer,
        local: local.ip().to_canonical(),
    });
    http::serve(s, state.auths.clone(), host, closed).await;
}

/// 一条信令连接的宿主。
struct Conn {
    sh: Arc<Shared>,
    state: Arc<State>,
    /// socket 观察到的来源（不信任 SDP 自报地址）。
    peer: SocketAddr,
    /// 信令连接的本地地址：对端在这里绑 UDP、宣告候选。
    local: IpAddr,
}

impl Conn {
    /// 当前用户（口令与认证时一致才算）。
    fn current(&self, user: &str, cred: &Credential) -> Option<Arc<UserEntry>> {
        let (e, pw) = self.sh.fraw_user(user)?;
        credential_matches(cred, &pw).then_some(e)
    }

    fn opts(&self) -> Option<Opts> {
        (self.state.allow)(self.local).then(|| Opts {
            local_ip: self.local,
            idle: SERVER_IDLE,
            allow_remote: self.state.allow.clone(),
            media: self.state.media,
        })
    }

    /// 新通道交给子流处理（每条一个任务）。
    fn on_stream(&self, user: Arc<UserEntry>) -> OnStream {
        let (sh, peer) = (self.sh.clone(), self.peer);
        Arc::new(move |s| {
            tokio::spawn(super::stream::handle(s, user.clone(), sh.clone(), peer));
        })
    }

    /// 在线设备登记（同 Go `online.enter`，每个对端一份，对端结束才撤）。
    fn enter(&self, user: &UserEntry) -> Option<crate::stats::OnlineGuard> {
        let g = self
            .sh
            .stats
            .enter(user.id, self.peer.ip(), user.caps.device_limit());
        if g.is_none() {
            let e = self.sh.stats.device_limit();
            self.sh.stats.report(Stage::Session, self.peer, &e);
        }
        g
    }

    /// 对端的看守：用户被删 / 换口令时关对端并撤销其预共享记录（同 Go `Revoke`），入站换代时关对端；
    /// 对端结束才放掉 `hold`（设备名额）。
    fn watch_peer<T: Send + 'static>(&self, user: &str, entry: &UserEntry, h: Handle, hold: T) {
        let kick = entry.kick.subscribe();
        let closed = self.sh.closed.subscribe();
        let (reg, user) = (self.state.registry.clone(), user.to_owned());
        tokio::spawn(async move {
            tokio::select! {
                () = h.done() => {}
                () = wait_true(kick) => {
                    h.close();
                    reg.revoke(&user);
                }
                () = wait_true(closed) => h.close(),
            }
            h.done().await;
            drop(hold);
        });
    }
}

impl Host for Conn {
    fn password(&self, user: &str) -> Option<String> {
        self.sh.fraw_user(user).map(|(_, pw)| pw)
    }

    async fn accept(&self, user: String, sdp: String, cred: Credential) -> Option<String> {
        let entry = self.current(&user, &cred)?;
        let slot = self.state.pool.reserve()?;
        let opts = self.opts()?;
        let online = self.enter(&entry)?;
        let (answer, h) = peer::answer(&sdp, opts, self.on_stream(entry.clone())).await?;
        // 建对端期间用户被撤销：不交出
        let live = self
            .current(&user, &cred)
            .is_some_and(|e| Arc::ptr_eq(&e, &entry));
        if !live || !slot.commit(&h) {
            h.close();
            return None;
        }
        self.watch_peer(&user, &entry, h, online);
        Some(answer)
    }

    async fn prepare(&self, user: String, session: String, cred: Credential) -> Option<String> {
        // 媒体模式不做预共享（同 Go：媒体入站拒绝 preshared）
        if self.state.media {
            return None;
        }
        let entry = self.current(&user, &cred)?;
        let slot = self.state.pool.reserve()?;
        let opts = self.opts()?;
        let sh = self.sh.clone();
        let (wire, h) = self
            .state
            .registry
            .prepare(
                &user,
                &session,
                "controlled",
                PREPARE_LIFETIME,
                cred,
                opts.local_ip,
                opts.allow_remote,
                move |u| sh.fraw_user(u).map(|(_, pw)| credential(&pw)),
            )
            .await?;
        if !slot.commit(&h) {
            return None;
        }
        self.watch_peer(&user, &entry, h, ());
        Some(wire)
    }

    async fn start(&self, user: String, session: String, desc: String, cred: Credential) -> bool {
        let Some(entry) = self.current(&user, &cred) else {
            return false;
        };
        if self.state.media || self.peer.port() == 0 || self.peer.ip().is_unspecified() {
            return false;
        }
        let setup = |h: &Handle| {
            // 握手之前登记：用户仍是当前、设备数
            let live = self
                .current(&user, &cred)
                .is_some_and(|e| Arc::ptr_eq(&e, &entry));
            let Some(online) = live.then(|| self.enter(&entry)).flatten() else {
                return false;
            };
            self.watch_peer(&user, &entry, h.clone(), online);
            true
        };
        self.state
            .registry
            .start(
                &user,
                &session,
                desc.as_bytes(),
                Some(cred),
                setup,
                SERVER_IDLE,
                self.on_stream(entry.clone()),
            )
            .await
            .is_some()
    }

    async fn watch(&self, user: String, session: String, _cred: Credential) -> Option<bool> {
        Some(self.state.registry.watch(&user, &session))
    }
}

#[cfg(test)]
#[path = "inbound_tests.rs"]
mod tests;
