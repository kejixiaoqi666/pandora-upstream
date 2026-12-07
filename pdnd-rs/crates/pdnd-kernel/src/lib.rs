//! Rust 版 pdnd 的数据面内核：实现 `pdnd_node::Kernel`，按协议装入站。
//!
//! 第一阶段：shadowsocks（2022 多用户方法）与 vless（裸 TCP / REALITY，可带 Vision），直连出站。
//! 端口冲突原因串与 Go 版 `kernel/port_claims.go` 同格式：`port_in_use:<端口>/<tcp|udp|tcp+udp>:<节点 id 或 other>`。

mod access;
pub mod acme;
mod api;
mod audit;
mod chain;
mod connerr;
mod defense;
mod fallback;
mod fallback_h2;
mod fless;
mod fraw;
mod hysteria2;
mod idle;
mod juicity;
mod limit;
mod mieru;
mod outbound;
mod plane;
mod proxyproto;
mod quicuser;
mod quota;
mod replay;
mod route;
mod shadowtls;
mod singmux;
mod sniff;
mod ss2022;
mod ssaead;
mod stats;
mod streamframe;
mod target;
mod tls;
mod tls_ech;
mod transport;
mod tuic;
mod uot;
mod vless;

#[cfg(test)]
mod tests;
#[cfg(test)]
mod tests_anytls;
#[cfg(test)]
mod tests_fallback;
#[cfg(test)]
mod tests_h3;
#[cfg(test)]
mod tests_limits;
#[cfg(test)]
mod tests_naive;
#[cfg(test)]
mod tests_proxy;
#[cfg(test)]
mod tests_shadowtls;
#[cfg(test)]
mod tests_ssaead;
#[cfg(test)]
mod tests_tls;
#[cfg(test)]
mod tests_transport;
#[cfg(test)]
mod tests_trojan;
#[cfg(test)]
mod tests_vless;

use std::collections::HashMap;
use std::io;
use std::net::{IpAddr, Ipv6Addr, SocketAddr};
use std::sync::{Arc, Mutex, MutexGuard, RwLock};

#[cfg(test)]
use pdnd_node::Kernel;
use pdnd_node::{InboundConfig, KResult, KernelError, User};
use tokio::runtime::Handle;
use tokio::sync::watch;
use tokio::task::JoinHandle;

pub use outbound::set_block_private_destinations;
/// 主程序拼证书来源要用的 rustls（与内核同一份 vendored 版本）。
pub use pdnd_reality::rustls;
pub use plane::put_rule_set;
pub use sniff::set_sniff_timeout_ms;
use stats::Stats;

/// 内核能装的入站协议（相当于 Go 的默认适配器注册表）。`install` 按这张表分派，
/// `pdnd-rs --self-check` 拿它与能力矩阵对照；加协议两处一起改。shadowsocks 按方法再分经典 / 2022，shadowtls 内层是 ss。
pub const PROTOCOLS: &[&str] = &[
    "vless",
    "trojan",
    "vmess",
    "shadowsocks",
    "hysteria2",
    "hy3",
    "tuic",
    "anytls",
    "socks",
    "http",
    "naive",
    "shadowtls",
    "mieru",
    "juicity",
    "fless",
    "fraw",
];

/// 入站当前这一代状态；换配置（端口不变）时原地换掉。
pub(crate) type Current<T> = Arc<RwLock<Arc<T>>>;

/// 等到 watch 值变成 true（发送端没了也算）。
pub(crate) async fn wait_true(mut rx: watch::Receiver<bool>) {
    let _ = rx.wait_for(|v| *v).await;
}

fn load<T>(c: &Current<T>) -> Arc<T> {
    c.read().unwrap_or_else(|e| e.into_inner()).clone()
}

/// 原地换一代，旧一代断开。
fn swap<T>(c: &Current<T>, next: Arc<T>) -> Arc<T> {
    std::mem::replace(&mut *c.write().unwrap_or_else(|e| e.into_inner()), next)
}

/// 按协议分的当前一代。
enum Gen {
    Ss(Current<ss2022::Shared>),
    SsAead(Current<ssaead::Shared>),
    Vless(Current<vless::Shared>),
    Mieru(Current<mieru::Shared>),
    Hy2(Current<hysteria2::Shared>),
    Tuic(Current<tuic::Shared>),
    Juicity(Current<juicity::Shared>),
}

/// 新装的一代（还没挂到入站上）。
enum NewGen {
    Ss(Arc<ss2022::Shared>),
    SsAead(Arc<ssaead::Shared>),
    Vless(Arc<vless::Shared>),
    Mieru(Arc<mieru::Shared>),
    Hy2(Arc<hysteria2::Shared>),
    Tuic(Arc<tuic::Shared>),
    Juicity(Arc<juicity::Shared>),
}

impl Gen {
    fn close(&self) {
        match self {
            Self::Ss(c) => load(c).close(),
            Self::SsAead(c) => load(c).close(),
            Self::Vless(c) => load(c).close(),
            Self::Mieru(c) => load(c).close(),
            Self::Hy2(c) => load(c).close(),
            Self::Tuic(c) => load(c).close(),
            Self::Juicity(c) => load(c).close(),
        }
    }

    fn add_users(&self, users: &[User]) {
        match self {
            Self::Ss(c) => load(c).add_users(users),
            Self::SsAead(c) => load(c).add_users(users),
            Self::Vless(c) => load(c).add_users(users),
            Self::Mieru(c) => load(c).add_users(users),
            Self::Hy2(c) => load(c).add_users(users),
            Self::Tuic(c) => load(c).add_users(users),
            Self::Juicity(c) => load(c).add_users(users),
        }
    }

    fn del_users(&self, creds: &[String]) {
        match self {
            Self::Ss(c) => load(c).del_users(creds),
            Self::SsAead(c) => load(c).del_users(creds),
            Self::Vless(c) => load(c).del_users(creds),
            Self::Mieru(c) => load(c).del_users(creds),
            Self::Hy2(c) => load(c).del_users(creds),
            Self::Tuic(c) => load(c).del_users(creds),
            Self::Juicity(c) => load(c).del_users(creds),
        }
    }

    /// 同协议才能原地换；换成功返回 None，协议变了把新一代原样还回去。
    fn replace(&self, next: NewGen) -> Option<NewGen> {
        match (self, next) {
            (Self::Ss(c), NewGen::Ss(n)) => swap(c, n).close(),
            // 经典 ss 与 shadowtls 的监听不同（后者只开 TCP），互换要重绑
            (Self::SsAead(c), NewGen::SsAead(n))
                if load(c).spec.shadowtls.is_some() == n.spec.shadowtls.is_some() =>
            {
                swap(c, n).close();
            }
            // fless 附加入口的地址变了也要重绑
            (Self::Vless(c), NewGen::Vless(n))
                if load(c).spec.listen() == n.spec.listen()
                    && fless::binds(&load(c).spec, 0) == fless::binds(&n.spec, 0) =>
            {
                swap(c, n).close();
            }
            // tcp 与 udp 承载的监听不同，互换要重绑
            (Self::Mieru(c), NewGen::Mieru(n)) if load(c).spec.transport == n.spec.transport => {
                swap(c, n).close();
            }
            // 混淆与跳跃端口烤在 socket 里，变了要重绑
            (Self::Hy2(c), NewGen::Hy2(n)) if load(c).spec.listen() == n.spec.listen() => {
                swap(c, n).close();
            }
            // 配置都在每条连接握手时取，监听不用动
            (Self::Tuic(c), NewGen::Tuic(n)) => swap(c, n).close(),
            (Self::Juicity(c), NewGen::Juicity(n)) => swap(c, n).close(),
            (_, n) => return Some(n),
        }
        None
    }
}

pub(crate) fn lock<T>(m: &Mutex<T>) -> MutexGuard<'_, T> {
    m.lock().unwrap_or_else(|e| e.into_inner())
}

struct Inbound {
    port: u16,
    /// 实际绑的四层："tcp" / "udp" / "tcp+udp"。
    l4: &'static str,
    listen: String,
    /// 归一后的协议名与整份配置文档：只有分流键变了时不用重建入站。
    proto: String,
    raw: serde_json::Map<String, serde_json::Value>,
    /// 当前的入口链式组：名单进出都按它展开别名
    chain: chain::Chain,
    current: Gen,
    stats: Arc<Stats>,
    tasks: Vec<JoinHandle<()>>,
}

impl Drop for Inbound {
    fn drop(&mut self) {
        for t in &self.tasks {
            t.abort();
        }
        self.current.close();
    }
}

/// 数据面内核。要在 tokio 运行时里创建（入站任务挂在创建时的运行时上）。
pub struct NativeKernel {
    rt: Handle,
    inbounds: HashMap<String, Inbound>,
    /// tag → (scope, 节点 id)，只用于端口冲突文案。
    owners: HashMap<String, (String, String)>,
    /// 面板作用域 → 共用的按用户限速桶与连接数名额（同一用户连同面板的几个入站也只有一份）。
    limiters: HashMap<String, Arc<limit::Limiters>>,
    /// 审计规则命中计数，按入站 tag 分开（批 1e）。
    audits: Arc<audit::AuditStore>,
    /// 访问留证记录器；None 表示没开（Go `SetAccessRecorder`）。
    access: Option<Arc<pdnd_node::access::Recorder>>,
    /// 入站连接失败的限流日志，整个内核一份（D4c，Go `connErrors`）。
    errs: Arc<connerr::Sink>,
    /// 在服务的 TCP 端口快照，内核层防火墙桥接读（D5）。
    served: Arc<std::sync::Mutex<Vec<u16>>>,
}

impl NativeKernel {
    /// # Panics
    /// 不在 tokio 运行时里调用时。
    #[must_use]
    pub fn new() -> Self {
        let rt = Handle::current();
        Self {
            errs: Arc::new(connerr::Sink::new(rt.clone())),
            rt,
            inbounds: HashMap::new(),
            owners: HashMap::new(),
            limiters: HashMap::new(),
            audits: Arc::default(),
            access: None,
            served: Arc::default(),
        }
    }

    /// 挂上访问留证记录器（Go `SetAccessRecorder`）。要在装第一个入站之前调：已装的入站换下一代分流时才开始记。
    pub fn set_access_recorder(&mut self, rec: Arc<pdnd_node::access::Recorder>) {
        self.access = Some(rec);
    }

    fn inbound(&self, tag: &str) -> KResult<&Inbound> {
        self.inbounds
            .get(tag)
            .ok_or_else(|| KernelError::msg(format!("没有入站 {tag}")))
    }

    /// 别的入站占着同一端口的同一种四层时的错误（同一 scope 才写出对方节点 id）。
    /// 同 Go 版按 (端口, 四层) 登记：一个只听 TCP、一个只听 UDP 可以同端口并存；原因串里写撞上的那几种。
    fn port_conflict(&self, tag: &str, port: u16, l4: &str) -> Option<KernelError> {
        let (other, l4) = self.inbounds.iter().find_map(|(t, ib)| {
            if t.as_str() == tag || ib.port != port {
                return None;
            }
            l4_overlap(l4, ib.l4).map(|both| (t, both))
        })?;
        let mine = self.owners.get(tag);
        let theirs = self.owners.get(other);
        let owner_node = match (mine, theirs) {
            (Some((a, _)), Some((b, id))) if !a.is_empty() && a == b => Some(id.clone()),
            _ => None,
        };
        Some(port_in_use(port, l4, owner_node.as_deref()))
    }

    fn install(&mut self, cfg: &InboundConfig, users: &[User]) -> KResult {
        let existed = self.inbounds.contains_key(&cfg.tag);
        let fail = |message: String| KernelError {
            // 证书没到（编排层预检之后才被删等兜底情况）报 cert_pending，同 Go CertPendingError.RuntimeReason
            runtime_reason: acme::is_cert_pending(&message)
                .then(|| pdnd_node::certs::REASON_CERT_PENDING.to_owned()),
            message,
            previous_preserved: existed,
            ..KernelError::default()
        };
        let proto = cfg.protocol.trim().to_ascii_lowercase();
        let audit = audit::AuditSink::new(&self.audits, &cfg.tag);
        let sink = self
            .access
            .as_ref()
            .map(|r| access::AccessSink::new(r, &cfg.tag));
        let routing =
            plane::Routing::build(&proto, &cfg.raw, &self.rt, audit, sink).map_err(fail)?;
        let chain = chain::Chain::parse(&cfg.raw).map_err(fail)?;
        if let Some(ib) = self.inbounds.get_mut(&cfg.tag)
            && (ib.port, &ib.listen, &ib.proto) == (cfg.port, &cfg.listen, &proto)
            && plane::only_routing_differs(&ib.raw, &cfg.raw)
        {
            // 链式组变了只增删别名的差集，没变的别名不断线（Go switchChain）
            let (_, gone) = ib.chain.diff(&chain, users);
            ib.stats.plane.set(routing);
            ib.current.del_users(&gone);
            ib.current.add_users(&chain.expand(users));
            ib.raw = cfg.raw.clone();
            ib.chain = chain;
            return Ok(());
        }
        let users = &chain.expand(users);
        // shadowsocks 按方法分：2022- 开头走 SS2022，其余走经典 AEAD
        let is_2022 = cfg
            .raw
            .get("method")
            .and_then(|v| v.as_str())
            .is_some_and(|m| m.trim().to_ascii_lowercase().starts_with("2022-"));
        let (ss, ssa) = match proto.as_str() {
            "shadowsocks" if is_2022 => (Some(ss2022::parse_spec(&cfg.raw).map_err(fail)?), None),
            "shadowsocks" => (None, Some(ssaead::parse_spec(&cfg.raw).map_err(fail)?)),
            "shadowtls" => (None, Some(shadowtls::parse_spec(&cfg.raw).map_err(fail)?)),
            p if PROTOCOLS.contains(&p) => (None, None),
            _ => return Err(fail(format!("Rust 版 pdnd 暂不支持协议 {}", cfg.protocol))),
        };
        let mi = if proto == "mieru" {
            Some(mieru::parse_spec(&cfg.raw).map_err(fail)?)
        } else {
            None
        };
        let hy = if proto == "hysteria2" || proto == "hy3" {
            Some(hysteria2::parse_spec(&cfg.raw, cfg.port).map_err(fail)?)
        } else {
            None
        };
        let tu = if proto == "tuic" {
            Some(tuic::parse_spec(&cfg.raw, cfg.port).map_err(fail)?)
        } else {
            None
        };
        let ju = if proto == "juicity" {
            Some(juicity::parse_spec(&cfg.raw, cfg.port).map_err(fail)?)
        } else {
            None
        };
        let quic = hy.is_some() || tu.is_some() || ju.is_some();
        let vl = if ss.is_none() && ssa.is_none() && mi.is_none() && !quic {
            let spec = match proto.as_str() {
                "trojan" => vless::parse_trojan_spec(&cfg.raw),
                "vmess" => vless::parse_vmess_spec(&cfg.raw),
                "anytls" => vless::parse_anytls_spec(&cfg.raw),
                "naive" => vless::parse_naive_spec(&cfg.raw),
                "socks" => vless::parse_socks_spec(&cfg.raw),
                "http" => vless::parse_http_spec(&cfg.raw),
                "fless" => fless::parse_spec(&cfg.raw, cfg.port, &cfg.listen),
                "fraw" => fraw::parse_spec(&cfg.raw, &cfg.tag),
                _ => vless::parse_spec(&cfg.raw),
            };
            Some(spec.map_err(fail)?)
        } else {
            None
        };
        let l4 = match &vl {
            // HY3 tcp-fallback 同端口另听 TCP
            None if hy.as_ref().is_some_and(|s| s.tcp_tls.is_some()) => "tcp+udp",
            None if quic => "udp",
            None if mi
                .as_ref()
                .is_some_and(|s| s.transport == mieru::Transport::Udp) =>
            {
                "udp"
            }
            None if mi.is_some() => "tcp",
            None if ssa.as_ref().is_some_and(|s| s.shadowtls.is_some()) => "tcp",
            None => "tcp+udp",
            Some(v) if v.listen() == vless::Listen::Tcp => "tcp",
            Some(_) => "udp",
        };
        if let Some(mut e) = self.port_conflict(&cfg.tag, cfg.port, l4) {
            e.previous_preserved = existed;
            return Err(e);
        }
        let stats = self
            .inbounds
            .get(&cfg.tag)
            .map_or_else(Arc::default, |ib| ib.stats.clone());
        let limiters = self
            .limiters
            .entry(limit::tag_scope(&cfg.tag).to_owned())
            .or_default()
            .clone();
        let cap = limit::node_cap_kbps(&cfg.raw);
        stats.set_errs(connerr::Errs::new(&self.errs, &cfg.tag, &proto));
        stats.plane.set(routing);
        stats
            .plane
            .set_bandwidth(limit::node_bandwidth_mbps(&cfg.raw));
        let mut next = if let Some(spec) = ju {
            let sh = juicity::Shared::new(spec, stats.clone(), limiters, cap);
            sh.add_users(users);
            NewGen::Juicity(Arc::new(sh))
        } else if let Some(spec) = tu {
            let sh = tuic::Shared::new(spec, stats.clone(), limiters, cap);
            sh.add_users(users);
            NewGen::Tuic(Arc::new(sh))
        } else if let Some(spec) = hy {
            let sh = hysteria2::Shared::new(spec, stats.clone(), limiters, cap);
            sh.add_users(users);
            NewGen::Hy2(Arc::new(sh))
        } else if let Some(spec) = mi {
            let sh = mieru::Shared::new(spec, stats.clone(), limiters, cap);
            sh.add_users(users);
            NewGen::Mieru(Arc::new(sh))
        } else {
            match (ss, ssa, vl) {
                (Some(spec), _, _) => {
                    let sh = ss2022::Shared::new(spec, stats.clone(), limiters, cap);
                    sh.add_users(users);
                    NewGen::Ss(Arc::new(sh))
                }
                (None, Some(spec), _) => {
                    let sh = ssaead::Shared::new(spec, stats.clone(), limiters, cap);
                    sh.add_users(users);
                    NewGen::SsAead(Arc::new(sh))
                }
                (None, None, Some(spec)) => {
                    let sh = vless::Shared::new(spec, stats.clone(), limiters, cap);
                    sh.add_users(users);
                    NewGen::Vless(Arc::new(sh))
                }
                (None, None, None) => unreachable!("上面已按协议分好"),
            }
        };

        // 端口、四层、监听地址与协议都没变：原地换这一代，旧连接断开，socket 不动。
        if let Some(ib) = self.inbounds.get_mut(&cfg.tag)
            && ib.port == cfg.port
            && ib.l4 == l4
            && ib.listen == cfg.listen
        {
            match ib.current.replace(next) {
                None => {
                    (ib.proto, ib.raw) = (proto, cfg.raw.clone());
                    return Ok(());
                }
                Some(n) => next = n,
            }
        }
        // 同端口换监听地址或协议：先放掉旧的才绑得上（失败时旧的就没了）。
        let mut preserved = existed;
        if self
            .inbounds
            .get(&cfg.tag)
            .is_some_and(|ib| ib.port == cfg.port)
        {
            self.inbounds.remove(&cfg.tag);
            preserved = false;
        }
        // 刚放掉同端口的旧入站
        let replaced = existed && !preserved;
        let _guard = self.rt.enter();
        let keep = |mut e: KernelError| {
            e.previous_preserved = preserved;
            e
        };
        let (current, tasks) = match next {
            NewGen::Ss(sh) => {
                let (tcp, udp) = bind(&cfg.listen, cfg.port).map_err(keep)?;
                let c: Current<ss2022::Shared> = Arc::new(RwLock::new(sh));
                let tasks = vec![
                    self.rt.spawn(ss2022::tcp::serve(tcp, c.clone())),
                    self.rt.spawn(ss2022::udp::serve(Arc::new(udp), c.clone())),
                ];
                (Gen::Ss(c), tasks)
            }
            NewGen::SsAead(sh) if sh.spec.shadowtls.is_some() => {
                let tcp = bind_tcp(&cfg.listen, cfg.port).map_err(keep)?;
                let c: Current<ssaead::Shared> = Arc::new(RwLock::new(sh));
                (
                    Gen::SsAead(c.clone()),
                    vec![self.rt.spawn(shadowtls::serve(tcp, c))],
                )
            }
            NewGen::SsAead(sh) => {
                let (tcp, udp) = bind(&cfg.listen, cfg.port).map_err(keep)?;
                let c: Current<ssaead::Shared> = Arc::new(RwLock::new(sh));
                let tasks = vec![
                    self.rt.spawn(ssaead::tcp::serve(tcp, c.clone())),
                    self.rt.spawn(ssaead::udp::serve(Arc::new(udp), c.clone())),
                ];
                (Gen::SsAead(c), tasks)
            }
            NewGen::Hy2(sh) => {
                // 主端口在前，跳跃端口在后；任何一个绑不上都整体失败
                let mut socks = Vec::new();
                for port in std::iter::once(cfg.port).chain(sh.spec.hop_ports.iter().copied()) {
                    let udp = bind_udp_retry(&cfg.listen, port, hysteria2::SOCKET_BUFFER, replaced)
                        .and_then(|u| u.into_std().map_err(|e| bind_err(&e, port, "udp")))
                        .map_err(keep)?;
                    socks.push(udp);
                }
                let ep = hysteria2::endpoint(socks, &sh.spec)
                    .map_err(|e| bind_err(&e, cfg.port, "udp"))
                    .map_err(keep)?;
                let fallback = match sh.spec.tcp_tls {
                    None => None,
                    Some(_) => {
                        let tcp = bind_tcp(&cfg.listen, cfg.port).map_err(keep)?;
                        let made = tcp
                            .local_addr()
                            .and_then(|a| hysteria2::tcpmux::endpoint(a, &sh.spec))
                            .map_err(|e| bind_err(&e, cfg.port, "tcp"))
                            .map_err(keep)?;
                        Some((tcp, made))
                    }
                };
                let c: Current<hysteria2::Shared> = Arc::new(RwLock::new(sh));
                let mut tasks = vec![self.rt.spawn(hysteria2::conn::serve(ep, c.clone()))];
                if let Some((tcp, (mux, ep))) = fallback {
                    tasks.push(self.rt.spawn(hysteria2::conn::serve(ep, c.clone())));
                    tasks.push(self.rt.spawn(hysteria2::tcpmux::serve(tcp, mux, c.clone())));
                }
                (Gen::Hy2(c), tasks)
            }
            NewGen::Tuic(sh) => {
                let ep = quic_endpoint(cfg, &sh.spec.server, replaced).map_err(keep)?;
                let c: Current<tuic::Shared> = Arc::new(RwLock::new(sh));
                let task = self.rt.spawn(tuic::conn::serve(ep, c.clone()));
                (Gen::Tuic(c), vec![task])
            }
            NewGen::Juicity(sh) => {
                let ep = quic_endpoint(cfg, &sh.spec.server, replaced).map_err(keep)?;
                let c: Current<juicity::Shared> = Arc::new(RwLock::new(sh));
                let task = self.rt.spawn(juicity::conn::serve(ep, c.clone()));
                (Gen::Juicity(c), vec![task])
            }
            NewGen::Mieru(sh) => {
                let transport = sh.spec.transport;
                let c: Current<mieru::Shared> = Arc::new(RwLock::new(sh));
                let task = match transport {
                    mieru::Transport::Tcp => {
                        let tcp = bind_tcp(&cfg.listen, cfg.port).map_err(keep)?;
                        self.rt.spawn(mieru::stream::serve(tcp, c.clone()))
                    }
                    mieru::Transport::Udp => {
                        let udp =
                            bind_udp(&cfg.listen, cfg.port, MIERU_UDP_BUFFER).map_err(keep)?;
                        self.rt
                            .spawn(mieru::packet::serve(Arc::new(udp), c.clone()))
                    }
                };
                (Gen::Mieru(c), vec![task])
            }
            NewGen::Vless(sh) => {
                let listen = sh.spec.listen();
                let h3 = sh.spec.h3.clone();
                let extra = fless::binds(&sh.spec, cfg.port);
                let c: Current<vless::Shared> = Arc::new(RwLock::new(sh));
                let task = match listen {
                    vless::Listen::Mkcp(m) => {
                        let udp = bind_udp(&cfg.listen, cfg.port, m.socket_buffer).map_err(keep)?;
                        let local = udp
                            .local_addr()
                            .map_err(|e| bind_err(&e, cfg.port, "udp"))
                            .map_err(keep)?;
                        let l = transport::mkcp::Listener::new(udp, m);
                        self.rt.spawn(vless::conn::serve_mkcp(l, local, c.clone()))
                    }
                    vless::Listen::H3 => {
                        let udp =
                            bind_udp_retry(&cfg.listen, cfg.port, 0, replaced).map_err(keep)?;
                        let ep = udp
                            .into_std()
                            .and_then(|u| {
                                transport::h3::endpoint(u, h3.expect("xhttp-h3 必有 QUIC 配置"))
                            })
                            .map_err(|e| bind_err(&e, cfg.port, "udp"))
                            .map_err(keep)?;
                        self.rt.spawn(vless::conn::serve_h3(ep, c.clone()))
                    }
                    vless::Listen::Tcp => {
                        let tcp = bind_tcp(&cfg.listen, cfg.port).map_err(keep)?;
                        self.rt.spawn(vless::conn::serve(tcp, c.clone()))
                    }
                };
                // fless 的附加入口与内部链监听全部绑上才起；任何一个绑不上就整个不起
                let mut more = Vec::new();
                for a in &extra {
                    match bind_tcp(&a.ip().to_string(), a.port()) {
                        Ok(l) => more.push(l),
                        Err(e) => {
                            task.abort();
                            return Err(keep(e));
                        }
                    }
                }
                let mut tasks = vec![task];
                for l in more {
                    tasks.push(self.rt.spawn(vless::conn::serve(l, c.clone())));
                }
                (Gen::Vless(c), tasks)
            }
        };
        tracing::info!(tag = %cfg.tag, port = cfg.port, protocol = %proto, "入站已起");
        self.inbounds.insert(
            cfg.tag.clone(),
            Inbound {
                port: cfg.port,
                l4,
                listen: cfg.listen.clone(),
                proto,
                raw: cfg.raw.clone(),
                chain,
                current,
                stats,
                tasks,
            },
        );
        Ok(())
    }
}

impl Drop for NativeKernel {
    /// 补写最后一轮被压下的失败条数（Go `Close` 里的 `connErrors.Close`）。
    fn drop(&mut self) {
        self.errs.close();
    }
}

impl Default for NativeKernel {
    fn default() -> Self {
        Self::new()
    }
}

/// 两组四层的交集；不相交返回 None。
fn l4_overlap(a: &str, b: &str) -> Option<&'static str> {
    let tcp = a.contains("tcp") && b.contains("tcp");
    let udp = a.contains("udp") && b.contains("udp");
    match (tcp, udp) {
        (true, true) => Some("tcp+udp"),
        (true, false) => Some("tcp"),
        (false, true) => Some("udp"),
        (false, false) => None,
    }
}

/// 测试用：TCP 与 UDP、v4 与 v6 都空着的端口。只探 TCP 会撞上系统给 UDP 划的保留段（Windows 上 Hyper-V/WSL 会动态保留一批），绑 UDP 时报 10013。
#[cfg(test)]
pub(crate) fn free_test_port() -> u16 {
    loop {
        let u = std::net::UdpSocket::bind("127.0.0.1:0").unwrap();
        let port = u.local_addr().unwrap().port();
        if std::net::TcpListener::bind(("127.0.0.1", port)).is_ok()
            && std::net::TcpListener::bind(("::", port)).is_ok()
            && std::net::UdpSocket::bind(("::", port)).is_ok()
        {
            return port;
        }
    }
}

fn port_in_use(port: u16, l4: &str, owner_node: Option<&str>) -> KernelError {
    let key = format!("{port}/{}", l4.to_uppercase());
    let message = match owner_node {
        Some(id) => format!("端口 {key} 已被节点 {id} 占用"),
        None => format!("端口 {key} 已被本机其他服务占用"),
    };
    KernelError {
        message,
        runtime_reason: Some(format!(
            "port_in_use:{port}/{l4}:{}",
            owner_node.unwrap_or("other")
        )),
        ..KernelError::default()
    }
}

fn listen_addr(listen: &str, port: u16) -> KResult<SocketAddr> {
    let l = listen.trim().trim_start_matches('[').trim_end_matches(']');
    let ip = if l.is_empty() {
        IpAddr::V6(Ipv6Addr::UNSPECIFIED)
    } else {
        l.parse()
            .map_err(|_| KernelError::msg(format!("监听地址 {listen:?} 不是 IP")))?
    };
    Ok(SocketAddr::new(ip, port))
}

fn bind_err(e: &io::Error, port: u16, l4: &str) -> KernelError {
    if e.kind() == io::ErrorKind::AddrInUse {
        port_in_use(port, l4, None)
    } else {
        KernelError::msg(format!("绑定 {port}/{} 失败：{e}", l4.to_uppercase()))
    }
}

fn new_socket(
    addr: SocketAddr,
    ty: socket2::Type,
    proto: socket2::Protocol,
) -> io::Result<socket2::Socket> {
    let s = socket2::Socket::new(socket2::Domain::for_address(addr), ty, Some(proto))?;
    if addr.is_ipv6() && addr.ip().is_unspecified() {
        s.set_only_v6(false)?;
    }
    s.set_nonblocking(true)?;
    Ok(s)
}

/// 绑 TCP。空监听地址是双栈全部地址。
fn bind_tcp(listen: &str, port: u16) -> KResult<tokio::net::TcpListener> {
    use socket2::{Protocol, Type};
    let addr = listen_addr(listen, port)?;
    (|| {
        let s = new_socket(addr, Type::STREAM, Protocol::TCP)?;
        // Windows 的 SO_REUSEADDR 会抢占在用端口，只在 unix 上开
        #[cfg(unix)]
        s.set_reuse_address(true)?;
        s.bind(&addr.into())?;
        s.listen(1024)?;
        tokio::net::TcpListener::from_std(s.into())
    })()
    .map_err(|e| bind_err(&e, port, "tcp"))
}

/// mieru UDP 承载的收发缓冲：所有会话共用一个 socket，内核缺省值一冲就满。
const MIERU_UDP_BUFFER: usize = 4 * 1024 * 1024;

/// 只听 UDP（mKCP、mieru）。收发缓冲按配置放大：内核缺省几百 KB 突发一冲就满，表现为莫名重传（同 Go 版）。
fn bind_udp(listen: &str, port: u16, buffer: usize) -> KResult<tokio::net::UdpSocket> {
    bind_udp_retry(listen, port, buffer, false)
}

/// 同 [`bind_udp`]；`retry` 为真时端口被占会重试几秒。
/// 绑 UDP 并建 QUIC 端点（tuic、juicity 共用）。每条连接握手时取当代配置，端点自带的这份只是占位。
/// 要在运行时上下文里调。
fn quic_endpoint(
    cfg: &InboundConfig,
    server: &quinn::ServerConfig,
    retry: bool,
) -> KResult<quinn::Endpoint> {
    let udp = bind_udp_retry(&cfg.listen, cfg.port, hysteria2::SOCKET_BUFFER, retry)?
        .into_std()
        .map_err(|e| bind_err(&e, cfg.port, "udp"))?;
    quinn::Endpoint::new(
        quinn::EndpointConfig::default(),
        Some(server.clone()),
        udp,
        Arc::new(quinn::TokioRuntime),
    )
    .map_err(|e| bind_err(&e, cfg.port, "udp"))
}

fn bind_udp_retry(
    listen: &str,
    port: u16,
    buffer: usize,
    retry: bool,
) -> KResult<tokio::net::UdpSocket> {
    use socket2::{Protocol, Type};
    let addr = listen_addr(listen, port)?;
    let once = || {
        let s = new_socket(addr, Type::DGRAM, Protocol::UDP)?;
        if buffer > 0 {
            let _ = s.set_recv_buffer_size(buffer);
            let _ = s.set_send_buffer_size(buffer);
        }
        s.bind(&addr.into())?;
        tokio::net::UdpSocket::from_std(s.into())
    };
    // QUIC 端点要等旧连接的关闭包发完才放掉 socket：刚关掉同端口的旧入站时端口还会占一小会儿，等一等再试
    let mut left = if retry { 80 } else { 0 };
    loop {
        match once() {
            Err(e) if left > 0 && e.kind() == io::ErrorKind::AddrInUse => {
                left -= 1;
                std::thread::sleep(std::time::Duration::from_millis(50));
            }
            r => return r.map_err(|e| bind_err(&e, port, "udp")),
        }
    }
}

fn bind(listen: &str, port: u16) -> KResult<(tokio::net::TcpListener, tokio::net::UdpSocket)> {
    use socket2::{Protocol, Type};
    let addr = listen_addr(listen, port)?;
    let tcp = bind_tcp(listen, port)?;
    let udp = (|| {
        let s = new_socket(addr, Type::DGRAM, Protocol::UDP)?;
        s.bind(&addr.into())?;
        tokio::net::UdpSocket::from_std(s.into())
    })()
    .map_err(|e| bind_err(&e, port, "udp"))?;
    Ok((tcp, udp))
}
