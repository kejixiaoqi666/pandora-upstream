//! mKCP 传输：同 Go 版 `kernel/transport/mkcp` 与 `internal/nativewire/{mkcp,udpmask}`。
//! 在 UDP 上重建可靠有序的字节流；服务端一个 UDP 端口承载所有会话，按（来源地址, 会话号）区分。
//! 对上层就是一条流，TLS / VLESS 照常往上套。

mod conn;
mod segment;
#[cfg(test)]
pub(crate) mod tests;
mod window;

use std::collections::HashMap;
use std::net::SocketAddr;
use std::sync::{Arc, Mutex};
use std::time::Duration;

use aes_gcm::aead::{Aead, KeyInit};
use aes_gcm::{Aes128Gcm, Nonce};
use sha2::{Digest, Sha256};
use tokio::net::UdpSocket;
use tokio::sync::mpsc;

pub(crate) use conn::Conn;
use conn::Shared;

use super::Raw;

const MIN_MTU: i64 = 576;
const MAX_MTU: i64 = 1460;
const MIN_TTI: i64 = 10;
const MAX_TTI: i64 = 100;
const MAX_CAPACITY: i64 = 1000;
/// 单个监听器的会话上限，防内存耗尽的兜底。
const MAX_SESSIONS: usize = 65536;
/// 掩码层单包上限（同上游 finalmask.UDPSize）。
const MAX_PACKET: usize = 4096;

/// 一条 mKCP 入站的参数。
#[derive(Debug, PartialEq, Eq)]
pub(crate) struct Config {
    pub(super) mtu: u32,
    tti: u32,
    pub(super) snd_wnd: u32,
    pub(super) rcv_wnd: u32,
    pub(super) in_flight: u32,
    pub(super) congestion: bool,
    pub(crate) socket_buffer: usize,
    mask: Option<Mask>,
}

impl Config {
    pub(super) fn mss(&self) -> usize {
        (self.mtu as usize)
            .saturating_sub(segment::DATA_OVERHEAD)
            .max(1)
    }

    pub(super) fn tick(&self) -> Duration {
        Duration::from_millis(u64::from(self.tti))
    }
}

/// network 是不是 mKCP（面板存 mkcp，客户端导出常写 kcp）。
pub(crate) fn is_network(n: &str) -> bool {
    matches!(
        n.trim().to_ascii_lowercase().as_str(),
        "mkcp" | "kcp" | "m-kcp"
    )
}

/// 键名同 Go 版 `base.RawValue`：先精确匹配，再忽略大小写与下划线（xray 的驼峰写法也认）。
fn value<'a>(raw: &'a Raw, key: &str) -> Option<&'a serde_json::Value> {
    if let Some(v) = raw.get(key) {
        return Some(v);
    }
    let want = key.replace('_', "");
    raw.iter()
        .find(|(k, _)| k.replace('_', "").eq_ignore_ascii_case(&want))
        .map(|(_, v)| v)
}

fn string(raw: &Raw, key: &str) -> String {
    value(raw, key)
        .and_then(serde_json::Value::as_str)
        .unwrap_or_default()
        .trim()
        .to_owned()
}

fn int(raw: &Raw, key: &str, what: &str) -> Result<Option<i64>, String> {
    match value(raw, key) {
        None | Some(serde_json::Value::Null) => Ok(None),
        Some(v) => super::raw_int(v)
            .map(Some)
            .ok_or_else(|| format!("mkcp: {what} 必须是整数")),
    }
}

/// 解析配置。扁平（面板）与嵌套在 `kcp_settings` 里（xray 写法）都认，嵌套优先。
pub(crate) fn parse(raw: &Raw) -> Result<Config, String> {
    let settings = match value(raw, "kcp_settings") {
        Some(serde_json::Value::Object(m)) => m,
        _ => raw,
    };
    let mut mtu: u32 = 1350;
    if let Some(n) = int(settings, "mtu", "mtu")? {
        if !(MIN_MTU..=MAX_MTU).contains(&n) {
            return Err(format!(
                "mkcp: mtu 应在 {MIN_MTU} 到 {MAX_MTU} 之间，得到 {n}"
            ));
        }
        mtu = n as u32;
    }
    let mut tti: u32 = 50;
    if let Some(n) = int(settings, "tti", "tti")? {
        if !(MIN_TTI..=MAX_TTI).contains(&n) {
            return Err(format!(
                "mkcp: tti 应在 {MIN_TTI} 到 {MAX_TTI} 毫秒之间，得到 {n}"
            ));
        }
        tti = n as u32;
    }
    let capacity = |key: &str, fallback: i64| -> Result<i64, String> {
        let Some(n) = int(settings, key, key)? else {
            return Ok(fallback);
        };
        if n <= 0 || n > MAX_CAPACITY {
            return Err(format!(
                "mkcp: {key} 应在 1 到 {MAX_CAPACITY} 之间（单位 MB/s），得到 {n}"
            ));
        }
        Ok(n)
    };
    let in_flight = in_flight_size(capacity("uplink_capacity", 5)?, mtu, tti);
    let rcv_wnd = in_flight_size(capacity("downlink_capacity", 20)?, mtu, tti);
    let congestion = match value(settings, "congestion") {
        None | Some(serde_json::Value::Null) => false,
        Some(serde_json::Value::Bool(b)) => *b,
        Some(_) => return Err("mkcp: congestion 必须是布尔值".into()),
    };
    let mut snd_wnd = 1024;
    if value(settings, "write_buffer_size").is_some() {
        match int(settings, "write_buffer_size", "writeBufferSize") {
            Ok(Some(mb)) if mb > 0 => {
                snd_wnd = u32::try_from((mb as u64).saturating_mul(1024 * 1024) / u64::from(mtu))
                    .unwrap_or(u32::MAX);
            }
            _ => return Err("mkcp: writeBufferSize 必须是正整数（单位 MB）".into()),
        }
    }
    let mut socket_buffer = 2 * 1024 * 1024;
    if value(settings, "read_buffer_size").is_some() {
        match int(settings, "read_buffer_size", "readBufferSize") {
            Ok(Some(mb)) if mb > 0 => socket_buffer = (mb as usize).saturating_mul(1024 * 1024),
            _ => return Err("mkcp: readBufferSize 必须是正整数（单位 MB）".into()),
        }
    }
    // seed 与伪装头上游已移到 finalmask；配了明确报错，不静默忽略（同 Go 版）
    if !string(settings, "seed").is_empty() {
        return Err("mkcp: seed 已被上游移除，请改用 finalmask 的 mkcp-aes128gcm（本节点配置里写 mask + mask_password）".into());
    }
    if let Some(serde_json::Value::Object(h)) = value(settings, "header") {
        let t = string(h, "type");
        if !t.is_empty() && !t.eq_ignore_ascii_case("none") {
            return Err(format!(
                "mkcp: 暂不支持伪装头 {t:?}（上游已迁移为 finalmask 的 header-{t}），请改用 none"
            ));
        }
    }
    let mask = parse_mask(raw, settings)?;
    if mask.is_some() {
        let limit = MAX_MTU as u32 - Mask::OVERHEAD as u32;
        if mtu > limit {
            return Err(format!(
                "mkcp: 配了掩码之后 mtu 不能超过 {limit}（掩码每包多占 {} 字节，{mtu} 会让加密后的包被 IP 分片），当前 {mtu}",
                Mask::OVERHEAD
            ));
        }
    }
    Ok(Config {
        mtu,
        tti,
        snd_wnd,
        rcv_wnd,
        in_flight,
        congestion,
        socket_buffer,
        mask,
    })
}

/// 带宽（MB/s）换成在途段数，同 xray 的换算，下限 8。
fn in_flight_size(capacity: i64, mtu: u32, tti: u32) -> u32 {
    let per_sec = 1000 / u64::from(tti.max(1));
    let size = capacity as u64 * 1024 * 1024 / u64::from(mtu) / per_sec.max(1);
    (size as u32).max(8)
}

/// 掩码：扁平 `mask` / `mask_password`，或 `finalmask.udp[0]`（只支持一层），后者优先。
fn parse_mask(raw: &Raw, settings: &Raw) -> Result<Option<Mask>, String> {
    let mut name = string(settings, "mask");
    let mut password = string(settings, "mask_password");
    if let Some(serde_json::Value::Object(fm)) = value(raw, "finalmask") {
        let udp = match value(fm, "udp") {
            Some(serde_json::Value::Array(a)) => a.as_slice(),
            _ => &[],
        };
        if udp.len() > 1 {
            return Err(format!(
                "mkcp: finalmask.udp 目前只支持一层，收到 {} 层",
                udp.len()
            ));
        }
        if let Some(e) = udp.first() {
            let serde_json::Value::Object(e) = e else {
                return Err("mkcp: finalmask.udp[0] 不是对象".into());
            };
            name = string(e, "type");
            if let Some(serde_json::Value::Object(inner)) = value(e, "settings") {
                password = string(inner, "password");
            }
        }
    }
    match name.to_ascii_lowercase().as_str() {
        "" | "none" | "mkcp-original" => Ok(None),
        "mkcp-aes128gcm" | "aes128gcm" | "aes-128-gcm" => {
            if password.is_empty() {
                return Err(String::from("mkcp: udpmask: aes128gcm 需要非空密码"));
            }
            Ok(Some(Mask::new(&password)))
        }
        _ => Err("mkcp: udpmask: 未知的掩码类型".into()),
    }
}

/// AES-128-GCM 掩码（同上游 finalmask/mkcp/aes128gcm）：`[nonce 12][密文][tag 16]`，
/// 密钥取 SHA-256(password) 前 16 字节；解不开的包静默丢弃。
struct Mask(Aes128Gcm, [u8; 16]);

// 同一密钥即同一掩码（配置比对用）
impl PartialEq for Mask {
    fn eq(&self, o: &Self) -> bool {
        self.1 == o.1
    }
}

impl Eq for Mask {}

impl std::fmt::Debug for Mask {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("Mask(aes128gcm)")
    }
}

impl Mask {
    const OVERHEAD: usize = 28;

    fn new(password: &str) -> Self {
        let digest = Sha256::digest(password.as_bytes());
        let key: [u8; 16] = digest[..16].try_into().expect("16 字节密钥");
        Self(Aes128Gcm::new_from_slice(&key).expect("16 字节密钥"), key)
    }

    fn seal(&self, p: &[u8]) -> Option<Vec<u8>> {
        if 12 + p.len() + 16 > MAX_PACKET {
            return None;
        }
        // 每包全新随机 nonce：GCM 重用 nonce 等于彻底失效
        let nonce: [u8; 12] = rand::random();
        let ct = self.0.encrypt(Nonce::from_slice(&nonce), p).ok()?;
        let mut out = Vec::with_capacity(12 + ct.len());
        out.extend_from_slice(&nonce);
        out.extend_from_slice(&ct);
        Some(out)
    }

    fn open(&self, b: &[u8]) -> Option<Vec<u8>> {
        if b.len() < Self::OVERHEAD {
            return None;
        }
        self.0.decrypt(Nonce::from_slice(&b[..12]), &b[12..]).ok()
    }
}

type Sessions = Arc<Mutex<HashMap<(SocketAddr, u16), Arc<Shared>>>>;

/// mKCP 监听器：后台收包分发到各会话，新会话经 `accept` 交出。丢弃时关掉所有会话。
pub(crate) struct Listener {
    rx: mpsc::Receiver<(Conn, SocketAddr)>,
    sessions: Sessions,
    reader: tokio::task::JoinHandle<()>,
}

impl Listener {
    pub(crate) fn new(sock: UdpSocket, cfg: Arc<Config>) -> Self {
        let (tx, rx) = mpsc::channel(64);
        let sessions: Sessions = Arc::default();
        let reader = tokio::spawn(read_loop(Arc::new(sock), cfg, sessions.clone(), tx));
        Self {
            rx,
            sessions,
            reader,
        }
    }

    pub(crate) async fn accept(&mut self) -> Option<(Conn, SocketAddr)> {
        self.rx.recv().await
    }

    #[cfg(test)]
    pub(super) fn session_count(&self) -> usize {
        self.sessions
            .lock()
            .unwrap_or_else(|e| e.into_inner())
            .len()
    }
}

impl Drop for Listener {
    fn drop(&mut self) {
        self.reader.abort();
        let all: Vec<_> = self
            .sessions
            .lock()
            .unwrap_or_else(|e| e.into_inner())
            .values()
            .cloned()
            .collect();
        for s in all {
            s.close();
        }
    }
}

async fn read_loop(
    sock: Arc<UdpSocket>,
    cfg: Arc<Config>,
    sessions: Sessions,
    tx: mpsc::Sender<(Conn, SocketAddr)>,
) {
    // 留余量：对端 MTU 可能配得比我们大，加上掩码开销
    let mut buf = vec![0u8; cfg.mtu as usize + 512 + Mask::OVERHEAD];
    loop {
        let (n, peer) = match sock.recv_from(&mut buf).await {
            Ok(x) => x,
            Err(e) => {
                // Windows 上对端端口不可达会让 recv 报错，不是 socket 坏了
                tracing::debug!(err = %e, "mkcp 收包出错");
                continue;
            }
        };
        let opened;
        let plain = match &cfg.mask {
            Some(m) => match m.open(&buf[..n]) {
                Some(p) => {
                    opened = p;
                    &opened[..]
                }
                None => continue,
            },
            None => &buf[..n],
        };
        // 解不出段：扫描或打错端口，静默丢弃（回任何东西都等于暴露服务）
        let segs = segment::read_all(plain);
        let Some(first) = segs.first() else { continue };
        let id = (peer, first.conv());
        let found = sessions
            .lock()
            .unwrap_or_else(|e| e.into_inner())
            .get(&id)
            .cloned();
        let sh = match found {
            Some(s) => s,
            None => {
                // 会话不存在时的 Terminate 是上一条连接的收尾包，不建新会话
                if first.command() == segment::CMD_TERMINATE {
                    continue;
                }
                let mut map = sessions.lock().unwrap_or_else(|e| e.into_inner());
                if map.len() >= MAX_SESSIONS {
                    continue;
                }
                let sh = new_session(&sock, &cfg, &sessions, id);
                map.insert(id, sh.clone());
                drop(map);
                // 上层来不及 accept 就丢掉这条新连接，不无限排队
                if tx.try_send((Conn(sh.clone()), peer)).is_err() {
                    continue;
                }
                sh
            }
        };
        sh.input(segs);
    }
}

fn new_session(
    sock: &Arc<UdpSocket>,
    cfg: &Arc<Config>,
    sessions: &Sessions,
    id: (SocketAddr, u16),
) -> Arc<Shared> {
    let (sock, mask_cfg) = (sock.clone(), cfg.clone());
    let send: conn::Send = Box::new(move |pkts| {
        for p in pkts {
            let wire = match &mask_cfg.mask {
                Some(m) => match m.seal(&p) {
                    Some(w) => w,
                    None => continue,
                },
                None => p,
            };
            // 发不出去（缓冲满）就是丢包，交给重传
            let _ = sock.try_send_to(&wire, id.0);
        }
    });
    let weak = Arc::downgrade(sessions);
    let on_close: conn::OnClose = Box::new(move || {
        if let Some(s) = weak.upgrade() {
            s.lock().unwrap_or_else(|e| e.into_inner()).remove(&id);
        }
    });
    Shared::new(id.1, cfg.clone(), send, on_close)
}
