//! hy3 出站（Go 版 `outbound/hy3.go`、`hy3_config.go`、`hy3_errors.go`）：经 HY3 节点转发 TCP 与 UDP。
//!
//! 配置键同 Go，严格校验（多余的键、类型不对整表拒绝，错误文案照抄 Go）：`server`、`server_port`、`password`、
//! `server_name`（缺省为 server）、`insecure`、`certificate_sha256`（叶证书 SHA-256，配了就只认它）、
//! `mode`（空或 turbo）、`obfs`（空或 obfs2）与 `obfs_password`、`caps`（只收 fec、obfs2、tcp-fallback）、
//! `fec_group`（要 fec，2–32）、`tcp_fallback`。TLS 只用 1.3。
//!
//! 一个出站共用一条已认证的连接：第一个请求触发建连，后来的等同一次握手（握手归出站，不随某个请求取消）；
//! 建不起来 1 秒内直接回上次的错，之后再试。节点声明了 tcp-fallback 而没显式要求时先试 UDP 4 秒，
//! 不成改走 TCP（不叠 UDP 混淆）；口令错不换承载。报错只给类别，不带节点地址与凭据。
//!
//! 与 Go 的差异：出站换代（分流配置更新）时 Go 关掉旧连接，上面正在跑的流一起断；这里旧连接由流各自持有，
//! 跑完才关（与其他出站换代时的行为一致）。

use std::io;
use std::net::{IpAddr, SocketAddr};
use std::pin::pin;
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use serde_json::Value;
use sha2::{Digest, Sha256};
use tokio::sync::Notify;
use tokio_rustls::rustls::client::danger::{
    HandshakeSignatureValid, ServerCertVerified, ServerCertVerifier,
};
use tokio_rustls::rustls::crypto::CryptoProvider;
use tokio_rustls::rustls::pki_types::{CertificateDer, ServerName, UnixTime};
use tokio_rustls::rustls::{self, ClientConfig, DigitallySignedStruct};

use super::tlsout::{AnyCert, provider, system_roots};
use super::{Raw, Upstream};
use crate::hysteria2::client::{self, Client, ERR_AUTH, ERR_CONNECT, ERR_TARGET, ERR_TLS};
use crate::hysteria2::hy3::Caps;
use crate::lock;
use crate::outbound::Direct;
use crate::target::Target;

/// 一次建连（含自动回落）的总时限。
const CONNECT_TIMEOUT: Duration = Duration::from_secs(15);
/// 建连失败后这段时间内直接回上次的错。
const RETRY_AFTER: Duration = Duration::from_secs(1);
/// 自动回落时先试 UDP 的时限：封 UDP 的网络里 QUIC 收不到回包，只能等超时（同 Go `hy3UDPAttempt`）。
const UDP_ATTEMPT: Duration = Duration::from_secs(4);

const KEYS: &[&str] = &[
    "server",
    "server_port",
    "password",
    "server_name",
    "insecure",
    "certificate_sha256",
    "mode",
    "obfs",
    "obfs_password",
    "caps",
    "fec_group",
    "tcp_fallback",
];

fn bad() -> String {
    "hy3 配置字段或类型不合法".into()
}

// 下面三个按 Go encoding/json 的口径：null 等于没写，类型不对报错，数字必须是整数。
fn string(m: &Raw, k: &str) -> Result<String, String> {
    match m.get(k) {
        None | Some(Value::Null) => Ok(String::new()),
        Some(Value::String(s)) => Ok(s.clone()),
        Some(_) => Err(bad()),
    }
}

fn boolean(m: &Raw, k: &str) -> Result<bool, String> {
    match m.get(k) {
        None | Some(Value::Null) => Ok(false),
        Some(Value::Bool(b)) => Ok(*b),
        Some(_) => Err(bad()),
    }
}

fn integer(m: &Raw, k: &str) -> Result<i64, String> {
    match m.get(k) {
        None | Some(Value::Null) => Ok(0),
        Some(Value::Number(n)) => n.as_i64().ok_or_else(bad),
        Some(_) => Err(bad()),
    }
}

/// 64 位十六进制 → 32 字节。
fn pin_bytes(s: &str) -> Option<[u8; 32]> {
    if s.len() != 64 {
        return None;
    }
    let mut out = [0u8; 32];
    for (i, b) in out.iter_mut().enumerate() {
        *b = u8::from_str_radix(s.get(i * 2..i * 2 + 2)?, 16).ok()?;
    }
    Some(out)
}

/// 解析配置，得到一次连接的参数（Go `parseHY3Config`）。
fn options(m: &Raw, via: Direct) -> Result<client::Options, String> {
    if m.keys().any(|k| !KEYS.contains(&k.as_str())) {
        return Err(bad());
    }
    let server = string(m, "server")?;
    let port = u16::try_from(integer(m, "server_port")?).map_err(|_| bad())?;
    let password = string(m, "password")?;
    let server_name = string(m, "server_name")?;
    let insecure = boolean(m, "insecure")?;
    let cert = string(m, "certificate_sha256")?;
    let mode = string(m, "mode")?;
    let obfs = string(m, "obfs")?;
    let obfs_password = string(m, "obfs_password")?;
    let caps = string(m, "caps")?;
    let fec_group = integer(m, "fec_group")?;
    let tcp_fallback = boolean(m, "tcp_fallback")?;

    if server.is_empty()
        || server.contains([' ', '/', '\\', '\t', '\n', '\r'])
        || port == 0
        || password.is_empty()
    {
        return Err("hy3 需要有效 server、server_port 和 password".into());
    }
    if !mode.is_empty() && mode != "turbo" {
        return Err("hy3 客户端当前仅支持 turbo".into());
    }
    // 还没有执行语义的能力明确拒绝，不能只在请求头里声称支持
    let caps = Caps::parse_strict(&caps).map_err(|_| "hy3 能力名称不合法".to_owned())?;
    let allowed = Caps::FEC.with(Caps::OBFS2).with(Caps::TCP_FALLBACK);
    if caps.and(allowed) != caps {
        return Err("hy3 客户端暂未支持指定扩展".into());
    }
    if fec_group != 0 && (!caps.has(Caps::FEC) || !(2..=32).contains(&fec_group)) {
        return Err("hy3 fec_group 需要 fec 能力且在 2–32 内".into());
    }
    if !obfs.is_empty() && obfs != "obfs2" {
        return Err("hy3 客户端暂只支持 obfs2 混淆".into());
    }
    if (obfs == "obfs2") != !obfs_password.is_empty() {
        return Err("hy3 obfs2 类型与密码必须同时设置".into());
    }
    if caps.has(Caps::OBFS2) && obfs != "obfs2" {
        return Err("hy3 obfs2 能力需要相应混淆配置".into());
    }
    if tcp_fallback && !obfs.is_empty() {
        return Err("hy3 TCP 回落不接受额外 UDP 混淆".into());
    }
    let pin = if cert.is_empty() {
        None
    } else {
        Some(pin_bytes(&cert).ok_or("hy3 certificate_sha256 必须为 64 位十六进制")?)
    };
    let host = server.trim_start_matches('[').trim_end_matches(']');
    let target = match host.parse::<IpAddr>() {
        Ok(ip) => Target::Ip(SocketAddr::new(ip, port)),
        Err(_) => Target::Domain(host.to_owned(), port),
    };
    let server_name = if server_name.is_empty() {
        host.to_owned()
    } else {
        server_name
    };
    ServerName::try_from(server_name.clone()).map_err(|_| bad())?;
    Ok(client::Options {
        server: target,
        // 运行时给的上游拨号器（配了 send_through 时绑源 IP，同 Go `upstreamDialer`）
        via,
        password,
        obfs2: (!obfs_password.is_empty()).then_some(obfs_password),
        tls: tls_config(insecure, pin),
        server_name,
        caps,
        fec_group: usize::try_from(fec_group).unwrap_or(0),
        tcp_fallback,
    })
}

/// TLS 1.3：配了钉扎只认那张叶证书；否则 insecure 不校验证书；都没有按系统根证书校验。握手签名一律照常验。
fn tls_config(insecure: bool, pin: Option<[u8; 32]>) -> Arc<ClientConfig> {
    let p = provider();
    let b = ClientConfig::builder_with_provider(p.clone())
        .with_protocol_versions(&[&rustls::version::TLS13])
        .expect("ring 支持 TLS 1.3");
    let cfg = match pin {
        Some(sha) => b
            .dangerous()
            .with_custom_certificate_verifier(Arc::new(Pinned { sha, p }))
            .with_no_client_auth(),
        None if insecure => b
            .dangerous()
            .with_custom_certificate_verifier(Arc::new(AnyCert(p)))
            .with_no_client_auth(),
        None => b
            .with_root_certificates(system_roots())
            .with_no_client_auth(),
    };
    Arc::new(cfg)
}

/// 证书钉扎：叶证书的 SHA-256 等长常量时间比较。
#[derive(Debug)]
struct Pinned {
    sha: [u8; 32],
    p: Arc<CryptoProvider>,
}

impl ServerCertVerifier for Pinned {
    fn verify_server_cert(
        &self,
        end: &CertificateDer<'_>,
        _mid: &[CertificateDer<'_>],
        _name: &ServerName<'_>,
        _ocsp: &[u8],
        _now: UnixTime,
    ) -> Result<ServerCertVerified, rustls::Error> {
        let got = Sha256::digest(end.as_ref());
        let diff = got.iter().zip(self.sha).fold(0u8, |d, (a, b)| d | (a ^ b));
        if diff != 0 {
            return Err(rustls::Error::General("hy3 证书钉扎不匹配".into()));
        }
        Ok(ServerCertVerified::assertion())
    }

    fn verify_tls12_signature(
        &self,
        m: &[u8],
        c: &CertificateDer<'_>,
        d: &DigitallySignedStruct,
    ) -> Result<HandshakeSignatureValid, rustls::Error> {
        AnyCert(self.p.clone()).verify_tls12_signature(m, c, d)
    }

    fn verify_tls13_signature(
        &self,
        m: &[u8],
        c: &CertificateDer<'_>,
        d: &DigitallySignedStruct,
    ) -> Result<HandshakeSignatureValid, rustls::Error> {
        AnyCert(self.p.clone()).verify_tls13_signature(m, c, d)
    }

    fn supported_verify_schemes(&self) -> Vec<rustls::SignatureScheme> {
        self.p.signature_verification_algorithms.supported_schemes()
    }
}

/// 只留可靠的类别（Go `safeHY3Error`）。
fn safe(e: &io::Error) -> (io::ErrorKind, &'static str) {
    let msg = e.to_string();
    if client::is_auth_failed(e) && msg == ERR_AUTH {
        (e.kind(), ERR_AUTH)
    } else if msg == ERR_TLS {
        (e.kind(), ERR_TLS)
    } else {
        (io::ErrorKind::ConnectionRefused, ERR_CONNECT)
    }
}

#[derive(Default)]
struct State {
    client: Option<Arc<Client>>,
    connecting: bool,
    /// 上次建连失败：到这个时刻之前直接回这个错
    failed: Option<(Instant, io::ErrorKind, &'static str)>,
}

pub(super) struct Hy3Out {
    opts: client::Options,
    st: Mutex<State>,
    done: Notify,
}

impl Hy3Out {
    pub(super) fn parse(m: &Raw, via: Direct) -> Result<Arc<Self>, String> {
        Ok(Arc::new(Self {
            opts: options(m, via)?,
            st: Mutex::default(),
            done: Notify::new(),
        }))
    }

    /// 取共用连接；没有就触发建连并等它（建连在后台跑，调用方超时走了也照样建完）。
    pub(super) async fn session(self: &Arc<Self>) -> io::Result<Arc<Client>> {
        loop {
            let mut wake = pin!(self.done.notified());
            wake.as_mut().enable();
            {
                let mut st = lock(&self.st);
                match &st.client {
                    Some(c) if c.alive() => return Ok(c.clone()),
                    Some(_) => st.client = None,
                    None => {}
                }
                if !st.connecting {
                    if let Some((at, kind, msg)) = st.failed
                        && Instant::now() < at
                    {
                        return Err(io::Error::new(kind, msg));
                    }
                    st.connecting = true;
                    let me = self.clone();
                    tokio::spawn(async move { me.connect().await });
                }
            }
            wake.await;
        }
    }

    async fn connect(self: Arc<Self>) {
        let r = tokio::time::timeout(CONNECT_TIMEOUT, self.dial())
            .await
            .unwrap_or_else(|_| Err(io::Error::new(io::ErrorKind::TimedOut, ERR_CONNECT)));
        {
            let mut st = lock(&self.st);
            match r {
                Ok(c) => {
                    st.client = Some(Arc::new(c));
                    st.failed = None;
                }
                Err(e) => {
                    tracing::debug!(err = %e, "hy3 出站建连失败");
                    let (kind, msg) = safe(&e);
                    st.failed = Some((Instant::now() + RETRY_AFTER, kind, msg));
                }
            }
            st.connecting = false;
        }
        self.done.notify_waiters();
    }

    /// 选承载：显式 tcp_fallback 只走 TCP；声明了 tcp-fallback 能力就先试 UDP，不成再走 TCP；都没有只走 UDP。
    async fn dial(&self) -> io::Result<Client> {
        let o = &self.opts;
        if o.tcp_fallback || !o.caps.has(Caps::TCP_FALLBACK) {
            return client::dial(o).await;
        }
        match tokio::time::timeout(UDP_ATTEMPT, client::dial(o)).await {
            Ok(Ok(c)) => return Ok(c),
            Ok(Err(e)) if client::is_auth_failed(&e) => return Err(e),
            _ => {}
        }
        let mut tcp = o.clone();
        tcp.tcp_fallback = true;
        tcp.obfs2 = None;
        client::dial(&tcp).await
    }

    pub(super) async fn dial_tcp(self: &Arc<Self>, dest: &Target) -> io::Result<Upstream> {
        let c = self.session().await?;
        c.dial_tcp(&client::addr_string(dest))
            .await
            .map(|s| Upstream::Quic(Box::new(s)))
            .map_err(|e| io::Error::new(e.kind(), ERR_TARGET))
    }

    pub(super) async fn listen_udp(self: &Arc<Self>) -> io::Result<client::UdpSession> {
        self.session().await?.listen_udp()
    }
}
