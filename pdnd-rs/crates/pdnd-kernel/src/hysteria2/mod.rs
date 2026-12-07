//! hysteria2 入站，与 Go 版 `kernel/hysteria2.go`、`internal/nativewire/hysteria2` 同口径：
//! QUIC 上先用 HTTP/3 `POST /auth` 认证（口令是用户 UUID，成功回 233），之后双向流跑 TCP 代理、DATAGRAM 跑 UDP。
//! 可选 salamander 混淆、端口跳跃、Brutal（按声明速率发）/ BBR、每用户带宽上限与自适应降速。
//!
//! 与 Go 版的差别：
//! - HTTP/3 只用于认证：认证成功后这条连接上不再处理 HTTP/3 请求（真实客户端不会再发）；认证前的请求顺序处理。
//! - QUIC 栈是 quinn：对端握手不发 max_datagram_frame_size 时不能假定它支持 DATAGRAM（Go 版假定 1200）。
//! - HY3（协议名 `hy3`，同一实现）已支持能力协商、obfs2、portpool（见 `hy3.rs`）、fec（`fec.rs`）与 mp（`link.rs`）；
//!   tcp-fallback（`tcpmux.rs`）与 hy3_mode=masque|auto（`masque.rs`，标准 CONNECT-UDP）。
//! - masque 连接只做 CONNECT-UDP：Go 版里这种连接还能开 hy2 的 TCP 流，这里不接；会话只回目标地址发来的包。
//! - 按目标复查出站、嗅探留到 D 阶段。

pub(crate) mod cc;
pub(crate) mod client;
pub(crate) mod conn;
#[cfg(test)]
mod e2e;
#[cfg(test)]
mod e2e_masque;
mod fec;
mod h3peer;
pub(crate) mod hy3;
mod link;
pub(crate) mod masque;
pub(crate) mod socket;
pub(crate) mod tcpmux;
mod wire;

use std::io;
use std::sync::Arc;
use std::time::Duration;

use pdnd_node::User;
use tokio::sync::watch;

use crate::limit::{Bucket, Limiters};
use crate::quicuser::Table;
pub(crate) use crate::quicuser::UserEntry;
use crate::stats::Stats;
use crate::transport::raw_int;

type Raw = serde_json::Map<String, serde_json::Value>;

/// Mbps → 字节每秒。
const MBPS: u64 = 125_000;
/// 跳跃端口上限（同 Go `maxNativeHopPorts`）。
const MAX_HOP_PORTS: usize = 64;
/// UDP 会话空闲回收的缺省值。
const DEFAULT_UDP_TIMEOUT: Duration = Duration::from_secs(300);
/// 每个 UDP 会话的下行队列缺省长度。
const DEFAULT_UDP_QUEUE: usize = 512;
/// 监听 socket 的收发缓冲（同 quic-go 想要的大小；受系统上限约束，拿不到不报错）。
pub(crate) const SOCKET_BUFFER: usize = 8 * 1024 * 1024;

/// 解析好的入站配置。
pub(crate) struct Spec {
    /// QUIC 服务端配置（证书、令牌密钥）；每条连接克隆一份换上自己的传输参数。
    base: quinn::ServerConfig,
    pub(crate) obfs: Option<Obfs>,
    /// 节点声明的 HY3 能力位（开了 obfs2 自动带上 obfs2）；空表示不协商，认证响应与 HY2 完全一致。
    pub(crate) caps: hy3::Caps,
    /// portpool 的候选端口（主端口加跳跃端口）；没开为空。
    pub(crate) port_pool: Vec<u16>,
    pub(crate) port_pool_interval: Duration,
    /// portpool 的密钥：每代配置随机，同一用户在这一代里每次拿到同一组端口。
    pub(crate) port_pool_secret: [u8; 32],
    /// 节点上行（发给客户端）上限，字节每秒；0 不限。
    pub(crate) send_bps: u64,
    /// 节点下行（客户端发来）上限，字节每秒；0 不限。
    pub(crate) receive_bps: u64,
    /// 不理会客户端声明的带宽，一律 BBR。
    pub(crate) ignore_client_bandwidth: bool,
    /// 每用户 Brutal 总上限，字节每秒；0 不限。
    pub(crate) cap_bps: u64,
    pub(crate) adaptive: bool,
    pub(crate) udp_timeout: Duration,
    pub(crate) udp_queue: usize,
    /// 主端口之外另听的端口。
    pub(crate) hop_ports: Vec<u16>,
    /// HY3 tcp-fallback 的 TCP 入口用的 TLS 配置（TLS 1.3，证书同 QUIC，ALPN 按普通 Web 站点）；没开为 None。
    pub(crate) tcp_tls: Option<Arc<crate::tls::TlsSpec>>,
    /// `hy3_mode`：是否在同一监听上接标准 CONNECT-UDP。
    pub(crate) masque: masque::Mode,
}

/// 包级混淆的种类与口令。
#[derive(Clone, PartialEq, Eq, Debug)]
pub(crate) enum Obfs {
    /// HY2 标准。
    Salamander(String),
    /// HY3，只有专属客户端能连。
    Obfs2(String),
}

fn raw_str(raw: &Raw, k: &str) -> String {
    raw.get(k)
        .and_then(serde_json::Value::as_str)
        .unwrap_or_default()
        .trim()
        .to_owned()
}

fn non_negative(raw: &Raw, k: &str) -> Result<u64, ()> {
    match raw.get(k) {
        None | Some(serde_json::Value::Null) => Ok(0),
        Some(v) => raw_int(v).and_then(|n| u64::try_from(n).ok()).ok_or(()),
    }
}

fn flag(raw: &Raw, k: &str) -> Result<bool, String> {
    match raw.get(k) {
        None | Some(serde_json::Value::Null) => Ok(false),
        Some(serde_json::Value::Bool(b)) => Ok(*b),
        Some(_) => Err(format!("hysteria2 {k} must be a boolean")),
    }
}

/// 可选的 obfs：salamander 或 obfs2。
fn parse_obfs(raw: &Raw) -> Result<Option<Obfs>, String> {
    let obj = match raw.get("obfs") {
        None | Some(serde_json::Value::Null) => return Ok(None),
        Some(serde_json::Value::Object(o)) => o,
        Some(_) => return Err("hysteria2 obfs must be an object".into()),
    };
    let typ = raw_str(obj, "type").to_ascii_lowercase();
    if typ != "salamander" && typ != "obfs2" {
        return Err(format!(
            "hysteria2 obfs type must be salamander or obfs2, got {typ:?}"
        ));
    }
    let password = raw_str(obj, "password");
    if password.is_empty() {
        return Err(format!("hysteria2 {typ} password is required"));
    }
    Ok(Some(if typ == "obfs2" {
        Obfs::Obfs2(password)
    } else {
        Obfs::Salamander(password)
    }))
}

/// 解析 `hop_ports`（如 `20000-20010,20020`）：去掉主端口与重复的（同 Go `parseHysteria2HopPorts`）。
pub(crate) fn parse_hop_ports(s: &str, main: u16) -> Result<Vec<u16>, String> {
    let port = |t: &str| t.parse::<u16>().ok().filter(|p| *p >= 1);
    let mut out: Vec<u16> = Vec::new();
    let push = |p: u16, out: &mut Vec<u16>| -> Result<(), String> {
        if p != main && !out.contains(&p) {
            out.push(p);
            if out.len() > MAX_HOP_PORTS {
                return Err("hop_ports exceeds maximum of 64 ports".into());
            }
        }
        Ok(())
    };
    for part in s.split(',').map(str::trim).filter(|p| !p.is_empty()) {
        if let Some((a, b)) = part.split_once('-') {
            let (Some(a), Some(b)) = (port(a.trim()), port(b.trim())) else {
                return Err("invalid port range in hop_ports".into());
            };
            if a > b {
                return Err("invalid port range in hop_ports".into());
            }
            if b - a > 50000 {
                return Err("hop_ports range too large".into());
            }
            for p in a..=b {
                push(p, &mut out)?;
            }
        } else {
            let p = port(part).ok_or("invalid port in hop_ports")?;
            push(p, &mut out)?;
        }
    }
    Ok(out)
}

/// 按 Go 版 `hysteria2Adapter.Validate` 的顺序与文案校验。
pub(crate) fn parse_spec(raw: &Raw, port: u16) -> Result<Spec, String> {
    let network = raw_str(raw, "network").to_ascii_lowercase();
    if !network.is_empty() && network != "udp" {
        return Err(format!("hysteria2 requires UDP transport, got {network:?}"));
    }
    let tls = crate::tls::h3_server_config(raw).map_err(|e| format!("hysteria2 {e}"))?;
    let obfs = parse_obfs(raw)?;
    let mbps = |k: &str| {
        non_negative(raw, k).map_err(|()| format!("hysteria2 {k} must be a non-negative integer"))
    };
    let (up, down) = (mbps("up_mbps")?, mbps("down_mbps")?);
    let ignore = flag(raw, "ignore_client_bandwidth")?;
    if ignore {
        for (k, v) in [("up_mbps", up), ("down_mbps", down)] {
            if v > 0 {
                return Err(format!(
                    "hysteria2 ignore_client_bandwidth conflicts with {k}"
                ));
            }
        }
    }
    let cap = non_negative(raw, "bandwidth_cap_mbps")
        .ok()
        .filter(|v| *v <= 1_000_000)
        .ok_or("hysteria2 bandwidth_cap_mbps must be a non-negative integer (Mbps)")?;
    if cap > 0 && ignore {
        return Err("hysteria2 bandwidth_cap_mbps conflicts with ignore_client_bandwidth".into());
    }
    let adaptive = flag(raw, "adaptive_brutal")?;
    if adaptive && ignore {
        return Err("hysteria2 adaptive_brutal conflicts with ignore_client_bandwidth".into());
    }
    let mut caps = hy3::Caps::parse_strict(&raw_str(raw, "hy3_caps"))?;
    let hop_ports = parse_hop_ports(&raw_str(raw, "hop_ports"), port)?;
    let (mut port_pool, mut port_pool_interval) = (Vec::new(), Duration::from_secs(30));
    if caps.has(hy3::Caps::PORT_POOL) {
        if hop_ports.is_empty() {
            return Err("hysteria2 hy3_caps portpool requires hop_ports".into());
        }
        port_pool = std::iter::once(port)
            .chain(hop_ports.iter().copied())
            .collect();
        let s = raw_str(raw, "hop_interval");
        if !s.is_empty() {
            port_pool_interval = crate::vless::duration_ms(&serde_json::Value::String(s.clone()))
                .filter(|ms| *ms > 0)
                .map(Duration::from_millis)
                .ok_or_else(|| format!("hysteria2 hop_interval: invalid duration {s:?}"))?;
        }
    }
    let masque = masque::parse_mode(
        &raw_str(raw, "hy3_mode"),
        obfs.as_ref().map(|o| match o {
            Obfs::Salamander(_) => "salamander",
            Obfs::Obfs2(_) => "obfs2",
        }),
    )?;
    // obfs2 在混淆类型里开，能力位由服务端自动带上；只写在 hy3_caps 里等于谎报
    let obfs2 = matches!(obfs, Some(Obfs::Obfs2(_)));
    if caps.has(hy3::Caps::OBFS2) && !obfs2 {
        return Err("hysteria2 hy3_caps obfs2 requires obfs.type obfs2".into());
    }
    let tcp_tls = if caps.has(hy3::Caps::TCP_FALLBACK) {
        Some(crate::tls::build(raw, true).map_err(|e| format!("hysteria2 {e}"))?)
    } else {
        None
    };
    if obfs2 {
        caps = caps.with(hy3::Caps::OBFS2);
    }
    let udp_timeout = match raw.get("udp_timeout") {
        None | Some(serde_json::Value::Null) => DEFAULT_UDP_TIMEOUT,
        Some(v) => match crate::vless::duration_ms(v) {
            Some(0) => DEFAULT_UDP_TIMEOUT,
            Some(ms) => Duration::from_millis(ms),
            None => return Err("hysteria2 udp_timeout: must be a duration or seconds".into()),
        },
    };
    let udp_queue = match raw.get("udp_queue_size") {
        None | Some(serde_json::Value::Null) => DEFAULT_UDP_QUEUE,
        Some(v) => raw_int(v)
            .and_then(|n| usize::try_from(n).ok())
            .filter(|n| (16..=65536).contains(n))
            .ok_or("hysteria2 udp_queue_size must be an integer between 16 and 65536")?,
    };
    let crypto = quinn::crypto::rustls::QuicServerConfig::try_from(tls)
        .map_err(|e| format!("hysteria2 QUIC TLS 配置: {e}"))?;
    Ok(Spec {
        base: quinn::ServerConfig::with_crypto(Arc::new(crypto)),
        obfs,
        caps,
        port_pool,
        port_pool_interval,
        port_pool_secret: rand::random(),
        send_bps: up * MBPS,
        receive_bps: down * MBPS,
        ignore_client_bandwidth: ignore,
        cap_bps: cap * MBPS,
        adaptive,
        udp_timeout,
        udp_queue,
        hop_ports,
        tcp_tls,
        masque,
    })
}

impl Spec {
    /// 一条新连接用的 QUIC 配置：传输参数同 Go 版（流窗口 8MB、连接窗口 20MB、空闲 30 秒、保活 10 秒、
    /// 最多 1024 条并发双向流、开 DATAGRAM），拥塞控制握住这条连接自己的速率。发送窗口 20MB 见下。
    pub(crate) fn server_config(&self, rate: Arc<cc::Rate>) -> quinn::ServerConfig {
        let mut t = quinn::TransportConfig::default();
        t.max_idle_timeout(Some(
            quinn::IdleTimeout::try_from(Duration::from_secs(30)).expect("30 秒在 QUIC 空闲上限内"),
        ))
        .keep_alive_interval(Some(Duration::from_secs(10)))
        .max_concurrent_bidi_streams(1024u32.into())
        // 客户端开的单向流只用于 HTTP/3 控制流与 QPACK
        .max_concurrent_uni_streams(8u32.into())
        .stream_receive_window((8u32 << 20).into())
        .receive_window((20u32 << 20).into())
        // quinn 默认发送窗口 10MB，按「已写出未确认」计，丢包空洞后面堆着的数据也算在内：长距离有丢包的链路上
        // 它先于拥塞窗口封顶（230ms/0.3% 实测下行被压在 Go 的七成）。Go 版没有这一层，只受对端流控限制；
        // 这里放到与连接接收窗口对称的 20MB，单连接内存上限仍有界
        .send_window(20 << 20)
        .congestion_controller_factory(Arc::new(cc::Factory { rate }));
        if matches!(self.obfs, Some(Obfs::Obfs2(_))) {
            // obfs2 每包多 46 字节：探测路径 MTU 的上限相应让出来
            let mut mtu = quinn::MtuDiscoveryConfig::default();
            mtu.upper_bound(1452 - hy3::OBFS2_OVERHEAD as u16);
            t.mtu_discovery_config(Some(mtu));
        }
        let mut c = self.base.clone();
        c.transport_config(Arc::new(t));
        c
    }

    /// 监听种类（混淆与跳跃端口烤在 socket 里，变了要重绑）。
    pub(crate) fn listen(&self) -> (&Option<Obfs>, &[u16]) {
        (&self.obfs, &self.hop_ports)
    }
}

/// 在已绑好的 UDP socket 上起 QUIC 端点：`socks[0]` 是主端口，其余是跳跃端口。须在 tokio 运行时内调用。
pub(crate) fn endpoint(
    socks: Vec<std::net::UdpSocket>,
    spec: &Spec,
) -> io::Result<quinn::Endpoint> {
    let mut cfg = quinn::EndpointConfig::default();
    let obfs = match &spec.obfs {
        None => None,
        Some(o) => {
            let key = Arc::new(socket::ResetKey::new());
            cfg.reset_key(key.clone());
            let o = match o {
                Obfs::Salamander(pw) => socket::Obfs::Salamander(socket::Salamander::new(pw)),
                Obfs::Obfs2(pw) => socket::Obfs::obfs2(pw).map_err(io::Error::other)?,
            };
            Some((o, key))
        }
    };
    quinn::Endpoint::new_with_abstract_socket(
        cfg,
        Some(spec.server_config(Arc::default())),
        Arc::new(socket::Socket::new(socks, obfs)?),
        Arc::new(quinn::TokioRuntime),
    )
}

/// 一代入站状态。换配置时整个换掉（旧的随之关闭），流量与在线设备在 [`Stats`] 里跨代保留。
pub(crate) struct Shared {
    pub(crate) spec: Spec,
    table: Table,
    pub(crate) stats: Arc<Stats>,
    pub(crate) closed: watch::Sender<bool>,
    pub(crate) budgets: Arc<cc::Budgets>,
    /// HY3 mp 的会话组表。
    pub(crate) mp: link::Registry,
}

impl Shared {
    pub(crate) fn new(
        spec: Spec,
        stats: Arc<Stats>,
        limiters: Arc<Limiters>,
        node_cap: u32,
    ) -> Self {
        Self {
            spec,
            table: Table::new(stats.clone(), limiters, node_cap),
            stats,
            closed: watch::Sender::new(false),
            budgets: Arc::default(),
            mp: link::Registry::default(),
        }
    }

    pub(crate) fn limiter(&self, u: &UserEntry) -> Option<Arc<Bucket>> {
        self.table.limiter(u)
    }

    /// 按认证口令（用户 UUID）找人。
    pub(crate) fn find(&self, password: &str) -> Option<Arc<UserEntry>> {
        self.table.find(password)
    }

    /// 加入或替换用户。UUID 与用户号都没变的保留原记录（不断线），只更新上限。
    pub(crate) fn add_users(&self, users: &[User]) {
        self.table.add_users(users, |u| {
            let name = u.uuid.trim();
            if name.is_empty() {
                tracing::warn!(id = u.id, "hysteria2 用户口令为空，跳过");
                return None;
            }
            Some(name.to_owned())
        });
    }

    /// 按 UUID 删，并断开名下连接。
    pub(crate) fn del_users(&self, creds: &[String]) {
        self.table.del_users(creds, |c| Some(c.trim().to_owned()));
    }

    pub(crate) fn close(&self) {
        self.closed.send_replace(true);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::quicuser::UDP_SESSIONS_PER_USER;
    use serde_json::json;

    fn raw(extra: serde_json::Value) -> Raw {
        let c = rcgen::generate_simple_self_signed(vec!["example.test".into()]).unwrap();
        let (cert, key) = (c.cert.pem(), c.signing_key.serialize_pem());
        let mut r = json!({"cert_mode": "self", "cert_pem": cert, "key_pem": key});
        r.as_object_mut()
            .unwrap()
            .extend(extra.as_object().unwrap().clone());
        r.as_object().unwrap().clone()
    }

    fn err(extra: serde_json::Value) -> String {
        parse_spec(&raw(extra), 443).err().unwrap_or_default()
    }

    #[test]
    fn spec_defaults_and_values() {
        let s = parse_spec(&raw(json!({})), 443).unwrap();
        assert!(s.obfs.is_none() && !s.ignore_client_bandwidth && !s.adaptive);
        assert_eq!((s.send_bps, s.receive_bps, s.cap_bps), (0, 0, 0));
        assert_eq!((s.udp_timeout, s.udp_queue), (DEFAULT_UDP_TIMEOUT, 512));
        let s = parse_spec(
            &raw(json!({"network": " UDP ", "up_mbps": "100", "down_mbps": 50.0, "bandwidth_cap_mbps": 20,
                "adaptive_brutal": true, "udp_timeout": "90s", "udp_queue_size": 64,
                "obfs": {"type": " Salamander ", "password": " pw "}, "hop_ports": "443, 20000-20002,20001"})),
            443,
        )
        .unwrap();
        assert_eq!(
            (s.send_bps, s.receive_bps, s.cap_bps),
            (12_500_000, 6_250_000, 2_500_000)
        );
        assert!(s.adaptive);
        assert_eq!((s.udp_timeout, s.udp_queue), (Duration::from_secs(90), 64));
        assert_eq!(s.obfs, Some(Obfs::Salamander("pw".into())));
        assert!(s.caps.is_empty() && s.port_pool.is_empty());
        assert_eq!(s.hop_ports, [20000, 20001, 20002]);
        assert_eq!(
            parse_spec(&raw(json!({"udp_timeout": 30})), 1)
                .unwrap()
                .udp_timeout,
            Duration::from_secs(30)
        );
        assert!(
            parse_spec(&raw(json!({"ignore_client_bandwidth": true})), 1)
                .unwrap()
                .ignore_client_bandwidth
        );
    }

    /// 报错文案同 Go 版。
    #[test]
    fn spec_errors_match_go() {
        assert_eq!(
            err(json!({"network": "tcp"})),
            "hysteria2 requires UDP transport, got \"tcp\""
        );
        let no_cert = parse_spec(json!({}).as_object().unwrap(), 1).err().unwrap();
        assert!(
            no_cert.starts_with("hysteria2 ") && no_cert.contains("cert_path"),
            "{no_cert}"
        );
        assert_eq!(
            err(json!({"obfs": "x"})),
            "hysteria2 obfs must be an object"
        );
        assert_eq!(
            err(json!({"obfs": {"type": "xor", "password": "p"}})),
            "hysteria2 obfs type must be salamander or obfs2, got \"xor\""
        );
        assert_eq!(
            err(json!({"obfs": {"type": "salamander"}})),
            "hysteria2 salamander password is required"
        );
        assert_eq!(
            err(json!({"obfs": {"type": "obfs2"}})),
            "hysteria2 obfs2 password is required"
        );
        assert_eq!(
            err(json!({"up_mbps": -1})),
            "hysteria2 up_mbps must be a non-negative integer"
        );
        assert_eq!(
            err(json!({"down_mbps": "x"})),
            "hysteria2 down_mbps must be a non-negative integer"
        );
        assert_eq!(
            err(json!({"ignore_client_bandwidth": "true"})),
            "hysteria2 ignore_client_bandwidth must be a boolean"
        );
        assert_eq!(
            err(json!({"ignore_client_bandwidth": true, "down_mbps": 1})),
            "hysteria2 ignore_client_bandwidth conflicts with down_mbps"
        );
        assert_eq!(
            err(json!({"bandwidth_cap_mbps": 1_000_001})),
            "hysteria2 bandwidth_cap_mbps must be a non-negative integer (Mbps)"
        );
        assert_eq!(
            err(json!({"bandwidth_cap_mbps": 5, "ignore_client_bandwidth": true})),
            "hysteria2 bandwidth_cap_mbps conflicts with ignore_client_bandwidth"
        );
        assert_eq!(
            err(json!({"adaptive_brutal": 1})),
            "hysteria2 adaptive_brutal must be a boolean"
        );
        assert_eq!(
            err(json!({"adaptive_brutal": true, "ignore_client_bandwidth": true})),
            "hysteria2 adaptive_brutal conflicts with ignore_client_bandwidth"
        );
        assert_eq!(
            err(json!({"hy3_caps": "fec,warp"})),
            "unknown hy3 capability \"warp\""
        );
        assert_eq!(
            err(json!({"hy3_caps": "portpool"})),
            "hysteria2 hy3_caps portpool requires hop_ports"
        );
        assert_eq!(
            err(json!({"hy3_caps": "portpool", "hop_ports": "500", "hop_interval": "soon"})),
            "hysteria2 hop_interval: invalid duration \"soon\""
        );
        assert_eq!(
            err(json!({"hy3_caps": "obfs2"})),
            "hysteria2 hy3_caps obfs2 requires obfs.type obfs2"
        );
        assert_eq!(
            err(json!({"hy3_caps": "obfs2", "obfs": {"type": "salamander", "password": "p"}})),
            "hysteria2 hy3_caps obfs2 requires obfs.type obfs2"
        );
        assert_eq!(
            err(json!({"hy3_mode": "masque", "obfs": {"type": "salamander", "password": "x"}})),
            "hysteria2 hy3_mode masque conflicts with obfs salamander"
        );
        assert_eq!(
            err(json!({"hy3_mode": "x"})),
            "hysteria2 hy3_mode must be turbo, masque or auto, got \"x\""
        );
        assert_eq!(
            err(json!({"udp_timeout": "soon"})),
            "hysteria2 udp_timeout: must be a duration or seconds"
        );
        assert_eq!(
            err(json!({"udp_queue_size": 8})),
            "hysteria2 udp_queue_size must be an integer between 16 and 65536"
        );
    }

    #[test]
    fn hy3_caps_port_pool_and_obfs2() {
        let s = parse_spec(
            &raw(json!({"hy3_caps": " portpool, adaptive-cc ", "hop_ports": "500-502", "hop_interval": "45s"})),
            443,
        )
        .unwrap();
        assert_eq!(s.caps.to_string(), "adaptive-cc,portpool");
        assert_eq!(s.port_pool, [443, 500, 501, 502]);
        assert_eq!(s.port_pool_interval, Duration::from_secs(45));
        let s = parse_spec(
            &raw(json!({"hy3_caps": "portpool", "hop_ports": "500"})),
            443,
        )
        .unwrap();
        assert_eq!(s.port_pool_interval, Duration::from_secs(30));
        // 开了 obfs2 自动带上能力位
        let s = parse_spec(
            &raw(json!({"obfs": {"type": "OBFS2", "password": "p"}})),
            443,
        )
        .unwrap();
        assert_eq!(s.obfs, Some(Obfs::Obfs2("p".into())));
        assert_eq!(s.caps.to_string(), "obfs2");
    }

    #[test]
    fn hop_ports() {
        let p = |s| parse_hop_ports(s, 443);
        assert_eq!(p(""), Ok(vec![]));
        assert_eq!(p(" 443 , 444,,444 "), Ok(vec![444]));
        assert_eq!(p("1000 - 1002"), Ok(vec![1000, 1001, 1002]));
        for bad in ["5-1", "0-5", "a-5", "1-70000"] {
            assert_eq!(
                p(bad),
                Err("invalid port range in hop_ports".into()),
                "{bad}"
            );
        }
        assert_eq!(p("1-60000"), Err("hop_ports range too large".into()));
        for bad in ["0", "x", "65536"] {
            assert_eq!(p(bad), Err("invalid port in hop_ports".into()), "{bad}");
        }
        assert_eq!(p("1000-1063").map(|v| v.len()), Ok(64));
        assert_eq!(
            p("1000-1064"),
            Err("hop_ports exceeds maximum of 64 ports".into())
        );
    }

    #[test]
    fn users_and_udp_seats() {
        let sh = Shared::new(
            parse_spec(&raw(json!({})), 1).unwrap(),
            Arc::default(),
            Arc::default(),
            0,
        );
        let user = |id, uuid: &str| User {
            id,
            uuid: uuid.into(),
            ..User::default()
        };
        sh.add_users(&[user(1, "a"), user(2, "b"), user(3, " ")]);
        let a = sh.find("a").unwrap();
        assert!(sh.find(" ").is_none() && sh.find("c").is_none());
        // 同人再加：原记录保留；换了用户号：旧的踢掉
        sh.add_users(&[user(1, "a")]);
        assert!(Arc::ptr_eq(&a, &sh.find("a").unwrap()) && !a.retired());
        sh.add_users(&[user(9, "a")]);
        assert!(a.retired() && sh.find("a").unwrap().id == 9);
        let b = sh.find("b").unwrap();
        sh.del_users(&["b".into()]);
        assert!(b.retired() && sh.find("b").is_none());
        // UDP 会话名额：到上限拒新，归还后可再占
        let seats: Vec<_> = (0..UDP_SESSIONS_PER_USER)
            .map(|_| b.udp_seat().unwrap())
            .collect();
        assert!(b.udp_seat().is_none());
        drop(seats);
        assert!(b.udp_seat().is_some());
    }
}
