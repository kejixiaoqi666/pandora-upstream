//! 控制会话（gRPC 双向流，mTLS）。与 Go 版 `pdnd/panel/session.go` 同口径：
//! - 每条流新建连接、带新的 `x-request-id`；第一条发 Hello，第一条收必须是 Welcome（之前收到 Tombstone 也认）。
//! - Welcome 之前 `SessionHandle::send` 一律返回 false；发送队列有界，满了就断流重连，不阻塞调用方。
//! - 断线全抖动退避 1s–30s，拿到过 Welcome 的流结束后复位；`Command.reconnect` 按 in_ms + [0, jitter_ms) 重连；
//!   Tombstone、或建流被拒并带重新接入 trailer（PermissionDenied + `x-pandora-reenroll: required`）后 `run` 返回、不再重连。
//! - 全量名单分块在这里收齐，不全回 `UsersAck{ok:false, reason:incomplete_chunks}`。
//! - 证书剩余不到 10 天在会话里续期：新私钥只在内存，面板签回证书后与证书一起原子落盘，下一条流起用新证书。
//!
//! 还没做：WebSocket / HTTPS 备用通道。

use std::path::PathBuf;
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use anyhow::{Result, anyhow};
use rand::Rng;
use tokio::sync::{Notify, mpsc};
use tokio_stream::wrappers::ReceiverStream;
use tonic::metadata::MetadataValue;

use crate::backoff::Backoff;
use crate::connector::connect;
use crate::enroll::panel_host;
use crate::host::host_info;
use crate::identity::{Identity, load_identity, new_key_and_csr, replace_identity};
use crate::nodev1::control_service_client::ControlServiceClient;
use crate::nodev1::{
    AppliedConfig, AppliedUsers, Certificate, DefenseRules, DefenseSettings, Hello, RenewRequest,
    RuleSets, ServerConfig, SessionRequest, SessionResponse, Transport, Upgrade, UpgradeReport,
    UsersAck, UsersDelta, Welcome, command, session_request, session_response,
};
use crate::tls::session_config;
use crate::users_chunks::{FullUsers, UsersAssembler};

const DIAL_TIMEOUT: Duration = Duration::from_secs(30);
const SEND_QUEUE: usize = 256;
/// 证书剩余不到这么久就在会话里续期；面板只在剩余不到 11 天时受理，两边阈值一起改。
const RENEW_BEFORE: Duration = Duration::from_secs(10 * 24 * 3600);
const RENEW_CHECK: Duration = Duration::from_secs(3600);
/// 发了续期申请后这么多个检查周期还没收到证书，就丢掉待配对私钥重新申请。
const RENEW_TIMEOUT_CHECKS: u32 = 2;
const TRAILER_REENROLL: &str = "x-pandora-reenroll";

/// 名单回执原因码（与 Go 版 `panel.UsersReason*` 同值）。
pub const USERS_REASON_VERSION_MISMATCH: &str = "version_mismatch";
pub const USERS_REASON_APPLY_FAILED: &str = "apply_failed";
pub const USERS_REASON_RESYNC: &str = "resync";
pub const USERS_REASON_INCOMPLETE: &str = "incomplete_chunks";

/// 已应用版本的快照（给 Hello 用）。
pub type AppliedFn = Arc<dyn Fn() -> (Vec<AppliedConfig>, Vec<AppliedUsers>) + Send + Sync>;

/// 本机已有的分流规则集摘要（给 Hello 用）。
pub type RuleSetsFn = Arc<dyn Fn() -> Vec<String> + Send + Sync>;

/// 上一次升级的结局（给 Hello 用）；会话在自己的任务里调，实现必须并发安全。
pub type LastUpgradeFn = Arc<dyn Fn() -> Option<UpgradeReport> + Send + Sync>;

pub struct SessionOptions {
    /// 面板地址 host[:port]。
    pub panel: String,
    /// 身份目录。
    pub dir: PathBuf,
    pub agent_version: String,
    pub binary_sha256: String,
    /// 节点支持的可选能力，面板只用双方都有的。
    pub features: Vec<String>,
    pub applied: AppliedFn,
    /// 本机已有哪些规则集：面板只补发这里没有的。
    pub rule_sets: RuleSetsFn,
    /// 发布构建注入的序号（dev 构建 0），面板按它判断升级目标是否更新。
    pub build_serial: u64,
    /// 每次 Hello 取一次上一次升级的结局；None 或返回 None 就不带。
    pub last_upgrade: Option<LastUpgradeFn>,
}

/// 会话交给编排层的事件。
#[derive(Debug)]
pub enum Event {
    /// 拿到 Welcome，之后可以发上报；第二项是这条流的 Hello 带过的上一次升级结局。
    Connected(Welcome, Option<UpgradeReport>),
    Config(ServerConfig),
    /// 收齐的一版全量名单。
    UsersFull(FullUsers),
    UsersDelta(UsersDelta),
    /// 面板下发的分流规则集内容（只有 Hello 声明了 rule_sets_v1 才会收到）。
    RuleSets(RuleSets),
    /// 面板已落库这一份流量（report_id）。
    TrafficAck(String),
    /// 面板已入库这一份审计命中上报（report_id，批 1e）。
    AuditAck(String),
    /// 面板已入库这一份访问留证（report_id；只有 Hello 声明了 access_v1 才会收到）。
    AccessAck(String),
    /// 面板下发的防御开关（只有 Hello 声明了 defense_v1 才会收到）。
    DefenseSettings(DefenseSettings),
    /// 面板下发的签名规则包（同上）。
    DefenseRules(DefenseRules),
    /// 面板下发的在线升级指令（只有 Hello 声明了 upgrade_v1 才会收到）。
    Upgrade(Upgrade),
    /// 这条流结束了（之后会重连）。
    Disconnected(String),
    /// 面板注销了这台服务器或要求重新接入，会话不再重连。
    Tombstone(String),
}

/// 面板注销了这台服务器（Tombstone）或要求重新接入，不再重连。
#[derive(Debug)]
pub struct Tombstoned(pub String);

struct StreamTx {
    tx: mpsc::Sender<SessionRequest>,
    seq: u64,
    kill: Arc<Notify>,
}

/// 编排层发消息用。只在当前流拿到 Welcome 之后才发得出去。
#[derive(Clone, Default)]
pub struct SessionHandle {
    current: Arc<Mutex<Option<StreamTx>>>,
}

impl SessionHandle {
    /// 发一条；没连上或队列满返回 false（队列满时会断开这条流重连）。
    pub fn send(&self, body: session_request::Body) -> bool {
        let mut guard = self.current.lock().unwrap_or_else(|e| e.into_inner());
        let Some(st) = guard.as_mut() else {
            return false;
        };
        st.seq += 1;
        let req = SessionRequest {
            seq: st.seq,
            body: Some(body),
        };
        match st.tx.try_send(req) {
            Ok(()) => true,
            Err(_) => {
                st.kill.notify_one();
                *guard = None;
                false
            }
        }
    }

    fn install(&self, st: Option<StreamTx>) {
        *self.current.lock().unwrap_or_else(|e| e.into_inner()) = st;
    }
}

pub struct Session {
    opts: SessionOptions,
    handle: SessionHandle,
    events: mpsc::Sender<Event>,
}

enum StreamEnd {
    /// 流断了；welcomed 表示这条流拿到过 Welcome。
    Ended {
        welcomed: bool,
        reason: String,
    },
    Reconnect(Duration),
    Tombstone(String),
}

/// 一条流上待配对的续期私钥。
struct PendingRenew {
    key_pem: String,
    sent_at: Instant,
}

impl Session {
    pub fn new(opts: SessionOptions) -> (Session, SessionHandle, mpsc::Receiver<Event>) {
        let (events, rx) = mpsc::channel(1024);
        let handle = SessionHandle::default();
        (
            Session {
                opts,
                handle: handle.clone(),
                events,
            },
            handle,
            rx,
        )
    }

    /// 一直跑到面板 Tombstone（或要求重新接入）为止（调用方要停就 abort 这个任务）。
    pub async fn run(self) -> Tombstoned {
        let mut backoff = Backoff::default();
        loop {
            let end = self.run_stream().await;
            self.handle.install(None);
            let wait = match end {
                StreamEnd::Tombstone(reason) => {
                    let _ = self.events.send(Event::Tombstone(reason.clone())).await;
                    return Tombstoned(reason);
                }
                StreamEnd::Reconnect(d) => {
                    backoff.reset();
                    let _ = self
                        .events
                        .send(Event::Disconnected("面板要求重连".into()))
                        .await;
                    d
                }
                StreamEnd::Ended { welcomed, reason } => {
                    if welcomed {
                        backoff.reset();
                    }
                    tracing::warn!(reason = %reason, "会话流结束，稍后重连");
                    let _ = self.events.send(Event::Disconnected(reason)).await;
                    backoff.next_delay()
                }
            };
            tokio::time::sleep(wait).await;
        }
    }

    fn hello(&self) -> Hello {
        let (applied_configs, applied_users) = (self.opts.applied)();
        Hello {
            agent_version: self.opts.agent_version.clone(),
            binary_sha256: self.opts.binary_sha256.clone(),
            features: self.opts.features.clone(),
            host: Some(host_info()),
            applied_configs,
            applied_users,
            build_serial: self.opts.build_serial,
            last_upgrade: self.opts.last_upgrade.as_ref().and_then(|f| f()),
            transport: Transport::Grpc as i32,
            configured_transports: vec![Transport::Grpc as i32],
            rule_set_sha256: (self.opts.rule_sets)(),
        }
    }

    async fn run_stream(&self) -> StreamEnd {
        match self.run_stream_inner().await {
            Ok(end) => end,
            Err(e) => StreamEnd::Ended {
                welcomed: false,
                reason: format!("{e:#}"),
            },
        }
    }

    async fn run_stream_inner(&self) -> Result<StreamEnd> {
        let mut id = load_identity(&self.opts.dir)?;
        let (hostport, host) = panel_host(&self.opts.panel)?;
        let channel = connect(&hostport, &host, session_config(&id)?, DIAL_TIMEOUT).await?;
        let mut client = ControlServiceClient::new(channel);

        let (tx, rx) = mpsc::channel(SEND_QUEUE);
        let hello = self.hello();
        let hello_upgrade = hello.last_upgrade.clone();
        // Hello 先进队列：面板在收到 Hello、发出 Welcome 时才回响应头，建流要等它。
        tx.try_send(SessionRequest {
            seq: 1,
            body: Some(session_request::Body::Hello(hello)),
        })
        .map_err(|_| anyhow!("Hello 入队失败"))?;
        let mut req = tonic::Request::new(ReceiverStream::new(rx));
        let request_id = uuid::Uuid::new_v4().to_string();
        req.metadata_mut().insert(
            "x-request-id",
            MetadataValue::try_from(request_id.as_str())?,
        );

        let mut inbound = match tokio::time::timeout(DIAL_TIMEOUT, client.session(req))
            .await
            .map_err(|_| anyhow!("建流超时"))?
        {
            Ok(r) => r.into_inner(),
            Err(s) => return Ok(status_end(&s, false, "建流被拒")),
        };
        let first = match tokio::time::timeout(DIAL_TIMEOUT, inbound.message())
            .await
            .map_err(|_| anyhow!("等 Welcome 超时"))?
        {
            Ok(Some(m)) => m,
            Ok(None) => return Err(anyhow!("面板没发 Welcome 就关了流")),
            Err(s) => return Ok(status_end(&s, false, "等 Welcome 时流出错")),
        };
        let welcome = match first.body {
            Some(session_response::Body::Welcome(w)) => w,
            Some(session_response::Body::Command(c)) => {
                if let Some(command::Kind::Tombstone(t)) = c.kind {
                    return Ok(StreamEnd::Tombstone(t.reason));
                }
                return Err(anyhow!("第一条消息不是 Welcome"));
            }
            _ => return Err(anyhow!("第一条消息不是 Welcome")),
        };
        tracing::info!(session_id = %welcome.session_id, request_id = %request_id, server_id = %id.server_id, "会话已建立");

        let kill = Arc::new(Notify::new());
        self.handle.install(Some(StreamTx {
            tx,
            seq: 1,
            kill: kill.clone(),
        }));
        let _ = self
            .events
            .send(Event::Connected(welcome, hello_upgrade))
            .await;

        let mut users = UsersAssembler::default();
        let mut pending: Option<PendingRenew> = None;
        // 第一拍立即检查一次续期。
        let mut renew = tokio::time::interval(RENEW_CHECK);
        loop {
            tokio::select! {
                m = inbound.message() => match m {
                    Ok(Some(resp)) => {
                        if let Some(end) = self.dispatch(resp, &mut users, &mut id, &mut pending).await {
                            return Ok(end);
                        }
                    }
                    Ok(None) => return Ok(StreamEnd::Ended { welcomed: true, reason: "面板关闭了流".into() }),
                    Err(s) => return Ok(status_end(&s, true, "流出错")),
                },
                _ = renew.tick() => self.maybe_renew(&id, &mut pending),
                () = kill.notified() => {
                    return Ok(StreamEnd::Ended { welcomed: true, reason: "发送队列满，断流重连".into() });
                }
            }
        }
    }

    /// 处理一条面板消息；返回 Some 表示这条流要结束。
    async fn dispatch(
        &self,
        resp: SessionResponse,
        users: &mut UsersAssembler,
        id: &mut Identity,
        pending: &mut Option<PendingRenew>,
    ) -> Option<StreamEnd> {
        let ev = match resp.body? {
            session_response::Body::Command(c) => match c.kind {
                Some(command::Kind::Tombstone(t)) => return Some(StreamEnd::Tombstone(t.reason)),
                Some(command::Kind::Reconnect(r)) => {
                    let jitter = if r.jitter_ms > 0 {
                        rand::rng().random_range(0..r.jitter_ms)
                    } else {
                        0
                    };
                    return Some(StreamEnd::Reconnect(Duration::from_millis(
                        u64::from(r.in_ms) + u64::from(jitter),
                    )));
                }
                Some(command::Kind::Upgrade(u)) => Event::Upgrade(u),
                None => {
                    tracing::debug!("收到空的面板指令，忽略");
                    return None;
                }
            },
            session_response::Body::Config(c) => Event::Config(c),
            session_response::Body::UsersFull(u) => {
                let (node_id, version) = (u.node_id.clone(), u.version.clone());
                match users.add(u) {
                    Ok(Some(full)) => Event::UsersFull(full),
                    Ok(None) => return None,
                    Err(e) => {
                        // 分块对不上：丢掉这一版，回 ok=false 让面板重发全量。
                        tracing::warn!(node = %node_id, %version, err = %e, "名单分块不完整，已丢弃");
                        self.handle.send(session_request::Body::UsersAck(UsersAck {
                            node_id,
                            version,
                            ok: false,
                            reason_code: USERS_REASON_INCOMPLETE.into(),
                        }));
                        return None;
                    }
                }
            }
            session_response::Body::UsersDelta(d) => Event::UsersDelta(d),
            session_response::Body::RuleSets(r) => Event::RuleSets(r),
            session_response::Body::TrafficAck(a) => Event::TrafficAck(a.report_id),
            session_response::Body::AuditAck(a) => Event::AuditAck(a.report_id),
            session_response::Body::AccessAck(a) => Event::AccessAck(a.report_id),
            session_response::Body::DefenseSettings(d) => Event::DefenseSettings(d),
            session_response::Body::DefenseRules(r) => Event::DefenseRules(r),
            session_response::Body::Certificate(c) => {
                self.finish_renew(c, id, pending);
                return None;
            }
            session_response::Body::Welcome(_) => {
                tracing::warn!("同一条流上收到第二个 Welcome，忽略");
                return None;
            }
        };
        let _ = self.events.send(ev).await;
        None
    }

    /// 证书剩余不到 RENEW_BEFORE 且没有在途申请时，生成新私钥并在会话里发 RenewRequest；
    /// 在途申请超过 RENEW_TIMEOUT_CHECKS 个检查周期没回证书，丢掉私钥重新申请。
    fn maybe_renew(&self, id: &Identity, pending: &mut Option<PendingRenew>) {
        if let Some(p) = pending {
            if p.sent_at.elapsed() < RENEW_CHECK * RENEW_TIMEOUT_CHECKS {
                return;
            }
            tracing::warn!("续期申请迟迟没有回证书，丢掉待配对私钥重新申请");
            *pending = None;
        }
        if !needs_renew(id.not_after_unix, unix_now()) {
            return;
        }
        let (key_pem, csr_der) = match new_key_and_csr(&id.server_id) {
            Ok(v) => v,
            Err(e) => {
                tracing::error!(err = %e, "生成续期私钥失败，下次检查再试");
                return;
            }
        };
        if self
            .handle
            .send(session_request::Body::Renew(RenewRequest { csr_der }))
        {
            *pending = Some(PendingRenew {
                key_pem,
                sent_at: Instant::now(),
            });
            tracing::info!(
                not_after = id.not_after_unix,
                "客户端证书即将到期，已在会话里申请续期"
            );
        }
    }

    /// 把面板签回的证书与待配对私钥原子换上；不管装没装上都清掉这把私钥。
    fn finish_renew(&self, c: Certificate, id: &mut Identity, pending: &mut Option<PendingRenew>) {
        let Some(p) = pending.take() else {
            tracing::warn!("收到没有申请过的证书，忽略");
            return;
        };
        match replace_identity(
            id,
            c.cert_chain_pem,
            c.ca_bundle_pem,
            p.key_pem.into_bytes(),
        ) {
            Ok(next) => {
                *id = next;
                tracing::info!(
                    not_after = id.not_after_unix,
                    "客户端证书已续期，下次建流使用新证书"
                );
            }
            Err(e) => tracing::error!(err = %e, "续期证书装不上，下次检查再申请"),
        }
    }
}

fn unix_now() -> i64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map_or(0, |d| d.as_secs() as i64)
}

fn needs_renew(not_after_unix: i64, now_unix: i64) -> bool {
    not_after_unix - now_unix < RENEW_BEFORE.as_secs() as i64
}

/// 把流上的 gRPC 错误翻成结束原因：PermissionDenied + 重新接入 trailer 是身份失效。
fn status_end(s: &tonic::Status, welcomed: bool, what: &str) -> StreamEnd {
    if reenroll_required(s) {
        return StreamEnd::Tombstone(format!("面板要求重新接入: {}", s.message()));
    }
    StreamEnd::Ended {
        welcomed,
        reason: format!("{what}: {} {}", s.code(), s.message()),
    }
}

fn reenroll_required(s: &tonic::Status) -> bool {
    s.code() == tonic::Code::PermissionDenied
        && s.metadata()
            .get_all(TRAILER_REENROLL)
            .iter()
            .any(|v| v.to_str().is_ok_and(|s| s == "required"))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn renew_threshold() {
        let day = 86_400;
        assert!(!needs_renew(30 * day, 0));
        assert!(!needs_renew(10 * day, 0));
        assert!(needs_renew(10 * day - 1, 0));
        assert!(needs_renew(-1, 0));
    }

    #[test]
    fn reenroll_trailer_is_recognised() {
        let mut md = tonic::metadata::MetadataMap::new();
        md.insert(TRAILER_REENROLL, "required".parse().unwrap());
        let s = tonic::Status::with_metadata(tonic::Code::PermissionDenied, "revoked", md.clone());
        assert!(reenroll_required(&s));
        let other = tonic::Status::with_metadata(tonic::Code::Unavailable, "x", md);
        assert!(!reenroll_required(&other));
        assert!(!reenroll_required(&tonic::Status::permission_denied("x")));
    }
}
