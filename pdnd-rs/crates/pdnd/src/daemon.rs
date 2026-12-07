//! 守护进程（Go 版 `main.go` 的 `run` 与 `tenants.go`）：读各面板身份、起内核、按落盘缓存冷启动、连面板，
//! 收到 SIGTERM 后按序收尾。
//!
//! 接入多个面板时每个面板各有身份、`Server`、会话，共用同一个内核（[`pdnd_node::ScopedKernel`] 隔开 tag）；
//! 只接一个面板时 Server 直接用整个内核，没有 tag 前缀，与多面板支持加入之前一致。

use std::collections::BTreeMap;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use anyhow::{Result, anyhow, bail};
use pdnd_kernel::NativeKernel;
use pdnd_node::{Options, ScopedKernel, Server, access, tag_scope_prefix};
use pdnd_panel::{Identity, Session, SessionOptions, load_identity};
use tokio::sync::{mpsc, watch};

use crate::config::PanelSpec;

/// 最后一次上报等面板确认的上限（Go `shutdownTenants` 的 10 秒）。
const FINAL_REPORT_TIMEOUT: Duration = Duration::from_secs(10);
/// 等各面板主循环停下的上限（Go 的 5 秒）。
const LOOP_STOP_TIMEOUT: Duration = Duration::from_secs(5);

/// 起守护进程要的全部输入。
pub struct Plan {
    pub specs: Vec<PanelSpec>,
    /// 访问留证配置；空路径不读。
    pub access_config: PathBuf,
    /// 来源防御配置；空路径不读。
    pub defense_config: PathBuf,
    /// 内核层防火墙桥接目录；空路径不起。
    pub defense_fw_dir: PathBuf,
    /// 停机时等在途连接自然结束的上限。
    pub drain: Duration,
    pub agent_version: String,
    pub binary_sha256: String,
    /// 自动申请入站证书的设置（`acme` 段；生产上不写）。
    pub acme: crate::config::AcmeConfig,
    /// 在线升级允许明文 http 下载（`upgrade.allow_http`，只给开发与验收）。
    pub upgrade_allow_http: bool,
    /// 本机关闭的协议（`disabled_protocols`）：不报能力、不装这类节点。
    pub disabled_protocols: Vec<String>,
}

/// 读到身份的一个面板。
pub struct Tenant {
    pub spec: PanelSpec,
    pub identity: Identity,
}

/// 读各面板的身份（Go `loadTenantIdentities`）。只有一个面板时读不到就是启动失败；有多个时某个面板的身份不可用
/// 只跳过它，全都不可用才失败。两个面板身份相同或 tag 前缀碰撞是配置错误，直接失败。
pub fn load_tenants(
    specs: &[PanelSpec],
    load: &dyn Fn(&Path) -> Result<Identity>,
) -> Result<Vec<Tenant>> {
    let mut tenants = Vec::new();
    let mut first_err = None;
    for spec in specs {
        match load(&spec.identity_dir) {
            Ok(identity) => tenants.push(Tenant {
                spec: spec.clone(),
                identity,
            }),
            Err(e) => {
                let missing = e.chain().any(|c| {
                    c.downcast_ref::<std::io::Error>()
                        .is_some_and(|io| io.kind() == std::io::ErrorKind::NotFound)
                });
                let err = if missing {
                    anyhow!(
                        "还没接入面板：先运行 pandora-native enroll --panel <host:port> --ca-sha256 <指纹> --token-file <文件>（身份目录 {}）",
                        spec.identity_dir.display()
                    )
                } else {
                    anyhow!("身份目录不可用: {e:#}")
                };
                if specs.len() == 1 {
                    return Err(err);
                }
                tracing::error!(panel_name = %spec.name, err = %err, "面板身份加载失败，跳过这个面板");
                first_err.get_or_insert(err);
            }
        }
    }
    if tenants.is_empty() {
        return Err(first_err.unwrap_or_else(|| anyhow!("没有要接入的面板")));
    }
    let mut servers: BTreeMap<String, String> = BTreeMap::new();
    let mut prefixes: BTreeMap<String, String> = BTreeMap::new();
    for t in &tenants {
        let sid = &t.identity.server_id;
        if let Some(other) = servers.insert(sid.clone(), t.spec.name.clone()) {
            bail!(
                "面板 {} 与 {other} 用的是同一个身份（server id {sid}）：同一台服务器会被报两遍，每个面板要各自 enroll",
                t.spec.name
            );
        }
        let p = tag_scope_prefix(sid);
        if let Some(other) = prefixes.insert(p.clone(), t.spec.name.clone()) {
            bail!(
                "面板 {} 与 {other} 的内核标签前缀碰撞（{p}），请重新 enroll 其中一个",
                t.spec.name
            );
        }
    }
    Ok(tenants)
}

/// Hello 里声明的可选能力（顺序同 Go `sessionFeatures`）。面板按这些能力名决定投不投放，所以**只报已实现的**（逐项依据见集成结果文件能力表）：
/// cert_acme_v1 自动申请入站证书，defense_v1 防御上报与下发，hy2_hop 跳跃端口，proto_hy3_v1 / proto_fless_v1 / proto_fraw_v1 是 hy3 / fless / fraw 入站，fraw_media_v1 是 fraw 媒体模式，
/// rule_sets_v1 规则集按摘要下发，sniff_v1 按需嗅探，audit_v1 审计命中上报，outbound_group_v1 出站组（含心跳健康），
/// send_through_v1 出站绑源地址（TCP 与 UDP），listen_ip_v1 顶层监听 IP，bandwidth_limit_v1 入站总带宽；
/// upgrade_v1 只有本机能在线升级且是主面板才报，access_v1 只有本机 access.json 开着才报；最后是 DNS-01 托管商（`dns:<名>`）。
/// users_delta 名单增量、conn_limit_v1 每用户连接数上限、ss_uot_v1 Shadowsocks（经典与 2022）认 UoT 魔术地址：
/// 三项都有本机端到端测试（users_e2e_tests、ss2022/uot_tests、tests_limits），线上未验证。
/// 至此 Go 报的固定能力名 Rust 全报，顺序同 Go（测试逐项对照 Go 源码）。
pub(crate) fn session_features(access_on: bool, upgrade: bool) -> Vec<String> {
    let mut f: Vec<String> = [
        "users_delta",
        "cert_acme_v1",
        "defense_v1",
        "hy2_hop",
        "proto_hy3_v1",
        "proto_fless_v1",
        "proto_fraw_v1",
        "fraw_media_v1",
        "rule_sets_v1",
        "sniff_v1",
        "audit_v1",
        "outbound_group_v1",
        "send_through_v1",
        "listen_ip_v1",
        "conn_limit_v1",
        "bandwidth_limit_v1",
        "ss_uot_v1",
    ]
    .map(String::from)
    .to_vec();
    if upgrade {
        f.push(pdnd_node::upgrade::FEATURE_UPGRADE.into());
    }
    if access_on {
        f.push("access_v1".into());
    }
    f.extend(dns_provider_features(&pdnd_kernel::acme::provider_names()));
    f
}

/// DNS-01 托管商能力（Go `panel.DNSProviderFeatures`）：dns_providers_v1，再按名字排序去重各一条 `dns:<名>`。
/// 关掉的协议不报它的能力名（面板按能力名决定投不投放）：fraw 是 proto_fraw_v1 与 fraw_media_v1。
pub(crate) fn without_disabled(mut f: Vec<String>, disabled: &[String]) -> Vec<String> {
    if disabled.iter().any(|p| p == "fraw") {
        f.retain(|x| x != "proto_fraw_v1" && x != "fraw_media_v1");
    }
    f
}

pub(crate) fn dns_provider_features(names: &[&str]) -> Vec<String> {
    let mut sorted = names.to_vec();
    sorted.sort_unstable();
    sorted.dedup();
    std::iter::once("dns_providers_v1".to_owned())
        .chain(sorted.into_iter().map(|n| format!("dns:{n}")))
        .collect()
}

enum TenantEnd {
    Tombstoned(String),
    Stopped,
}

pub async fn run(plan: Plan) -> Result<()> {
    let tenants = load_tenants(&plan.specs, &|d| load_identity(d))?;
    let multi = tenants.len() > 1;
    let mut kernel = NativeKernel::new();
    if !plan.disabled_protocols.is_empty() {
        tracing::warn!(protocols = ?plan.disabled_protocols, "本机配置关闭了这些协议：不报能力、面板下发的这类节点跳过不装");
    }
    // 防御配置先于入站读：第一条连接就按本机配置处置（任务随进程退出）
    let _defense = (!plan.defense_config.as_os_str().is_empty())
        .then(|| kernel.watch_defense_config(plan.defense_config.clone()));
    let _defense_fw = (!plan.defense_fw_dir.as_os_str().is_empty())
        .then(|| kernel.run_kernel_firewall(&plan.defense_fw_dir));
    // 留证要在装第一个入站之前挂上（冷启动从缓存装入站也在 server.start 里）
    let (access_on, access_runner) =
        start_access(&mut kernel, &plan.access_config, &tenants[0].spec.state_dir);
    let shared = Arc::new(Mutex::new(kernel));
    // 证书管理要在冷启动装第一个入站之前就位：读盘的证书冷启动即可用，acme 入站不必等联网。
    let certs: Vec<_> = tenants
        .iter()
        .map(|t| crate::certmgr::start(&plan.acme, &t.spec.state_dir, &t.spec.name))
        .collect();
    crate::certmgr::set_source(&certs.iter().flatten().cloned().collect::<Vec<_>>());
    if multi {
        tracing::info!(version = %plan.agent_version, panels = tenants.len(), "内核已启动");
    } else {
        tracing::info!(version = %plan.agent_version, server = %tenants[0].identity.server_id, "内核已启动");
    }

    let upgrader = crate::upgrader::new_upgrader(
        crate::upgrader::UpgradeEnv::current(),
        &plan.binary_sha256,
        plan.upgrade_allow_http,
    );

    let (stop_tx, stop_rx) = watch::channel(false);
    let (drained_tx, drained_rx) = watch::channel(false);
    let (tomb_tx, mut tomb_rx) = mpsc::channel::<(String, String)>(tenants.len());
    let mut sessions = Vec::new();
    let mut loops = Vec::new();
    for (t, cert) in tenants.iter().zip(certs) {
        let view = if multi {
            tracing::info!(panel_name = %t.spec.name, address = %t.spec.address, server = %t.identity.server_id, "接入面板");
            ScopedKernel::scoped(shared.clone(), tag_scope_prefix(&t.identity.server_id))
        } else {
            ScopedKernel::whole(shared.clone())
        };
        if !t.spec.channels.is_empty() {
            tracing::warn!(panel_name = %t.spec.name, "Rust 版暂不支持备用通道（channels），只走 gRPC");
        }
        // 在线升级会替换二进制并重启整个进程，影响所有面板：只许主面板触发，别的面板不声明 upgrade_v1。
        let up = upgrader.clone().filter(|_| t.spec.primary);
        let mut server = Server::new(Options {
            server_id: t.identity.server_id.clone(),
            kernel: Box::new(view),
            cache_dir: Some(t.spec.state_dir.clone()),
            clock: None,
            metrics: None,
            cert_updates: cert.as_ref().and_then(|m| m.take_updates()),
            certs: cert.map(|m| m as pdnd_node::certs::SharedCertManager),
            upgrader: up.clone(),
            disabled_protocols: plan.disabled_protocols.clone(),
        });
        // 先用落盘缓存把上次的节点装起来；各面板依次装，同机端口冲突时赢家固定（主面板在前）。
        server.start();
        let (session, handle, mut events) = Session::new(SessionOptions {
            panel: t.spec.address.clone(),
            dir: t.spec.identity_dir.clone(),
            agent_version: plan.agent_version.clone(),
            binary_sha256: plan.binary_sha256.clone(),
            features: without_disabled(
                session_features(access_on, up.is_some()),
                &plan.disabled_protocols,
            ),
            applied: server.applied_fn(),
            rule_sets: server.rule_sets_fn(),
            build_serial: crate::upgrader::build_serial(),
            last_upgrade: server.last_upgrade_fn(),
        });
        sessions.push(tokio::spawn(session.run()));
        let (mut stop, mut drained, tomb) = (stop_rx.clone(), drained_rx.clone(), tomb_tx.clone());
        let name = t.spec.name.clone();
        loops.push(tokio::spawn(async move {
            let tombstoned = tokio::select! {
                r = server.run(Box::new(handle), &mut events) => r,
                _ = stop.wait_for(|v| *v) => None,
            };
            if let Some(reason) = tombstoned {
                let _ = tomb.send((name.clone(), reason.clone())).await;
                return TenantEnd::Tombstoned(name);
            }
            let _ = drained.wait_for(|v| *v).await;
            server.shutdown(&mut events, FINAL_REPORT_TIMEOUT).await;
            TenantEnd::Stopped
        }));
    }
    drop(tomb_tx);

    let mut tombstoned = 0;
    let result = loop {
        tokio::select! {
            () = shutdown_signal() => break Ok(()),
            Some((name, reason)) = tomb_rx.recv() => {
                tombstoned += 1;
                if !multi {
                    break Err(anyhow!("面板已注销本服务器（tombstone）：{reason}"));
                }
                tracing::error!(panel_name = %name, reason = %reason, "面板已注销本服务器（tombstone），这个面板不再上线");
                if tombstoned == loops.len() {
                    break Err(anyhow!("全部面板都已注销本服务器（tombstone）"));
                }
            }
        }
    };
    if result.is_ok() {
        tracing::info!("收到退出信号，正在收尾");
    }
    // 先停各面板主循环，再排空内核，最后各面板交出最后一轮流量
    let _ = stop_tx.send(true);
    crate::shutdown::drain_kernel(&shared, plan.drain).await;
    let _ = drained_tx.send(true);
    let deadline = tokio::time::Instant::now() + LOOP_STOP_TIMEOUT + FINAL_REPORT_TIMEOUT;
    for l in loops {
        if let Ok(Ok(TenantEnd::Tombstoned(name))) = tokio::time::timeout_at(deadline, l).await {
            tracing::debug!(panel_name = %name, "该面板此前已注销");
        }
    }
    for s in sessions {
        s.abort();
    }
    // 等访问留证把最后一个窗口写完（在内核释放之前）
    if let Some(r) = access_runner {
        let _ = tokio::task::spawn_blocking(move || r.stop()).await;
    }
    result
}

/// 按本机 access.json 起访问留证（Go 版 `startAccess` 与 `accessFeatureOn`）。文件不存在、没开或出错都保持关闭（只记日志），
/// 转发不受影响。返回（Hello 是否声明 access_v1，聚合线程）：access.json 开着就声明（同 Go，记录器起不来时只报 stats）。
fn start_access(
    kernel: &mut NativeKernel,
    path: &Path,
    state_dir: &Path,
) -> (bool, Option<access::Runner>) {
    if path.as_os_str().is_empty() {
        return (false, None);
    }
    let cfg = match access::Config::load(path) {
        Ok(c) => c,
        Err(e) => {
            tracing::warn!(err = %e, "访问留证配置无效，保持关闭");
            return (false, None);
        }
    };
    if !cfg.enabled {
        return (false, None);
    }
    let dir = if cfg.dir.is_empty() {
        state_dir.join("access")
    } else {
        PathBuf::from(&cfg.dir)
    };
    let (window_seconds, retention_days) = (cfg.window_seconds, cfg.retention_days);
    match access::start(cfg, dir.clone()) {
        Ok((rec, runner)) => {
            kernel.set_access_recorder(rec);
            tracing::info!(dir = %dir.display(), window_seconds, retention_days, "访问留证已开启");
            (true, Some(runner))
        }
        Err(e) => {
            tracing::warn!(err = %e, "访问留证起不来，保持关闭");
            (true, None)
        }
    }
}

async fn shutdown_signal() {
    #[cfg(unix)]
    {
        use tokio::signal::unix::{SignalKind, signal};
        match signal(SignalKind::terminate()) {
            Ok(mut term) => {
                tokio::select! {
                    _ = tokio::signal::ctrl_c() => {}
                    _ = term.recv() => {}
                }
            }
            Err(e) => {
                tracing::warn!(err = %e, "注册 SIGTERM 失败，只认 Ctrl-C");
                let _ = tokio::signal::ctrl_c().await;
            }
        }
    }
    #[cfg(not(unix))]
    {
        let _ = tokio::signal::ctrl_c().await;
    }
}

#[cfg(test)]
#[path = "daemon_tests.rs"]
mod tests;
