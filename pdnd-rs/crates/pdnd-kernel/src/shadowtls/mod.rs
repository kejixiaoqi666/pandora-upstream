//! ShadowTLS v3 入站，与 Go 版 `kernel/shadowtls.go` + `nativewire/shadowtls`（sing-shadowtls）同口径：
//! 外层借真站点（诱饵）的 TLS 握手，ClientHello 的 SessionID 带 HMAC 认证；认证过的连接中继诱饵握手
//! （服务端应用数据异或并加签），客户端第一条带对 HMAC 的应用数据起切到内层，内层是经典 Shadowsocks AEAD。
//! 认证失败整条转给诱饵（对外就是诱饵站点）。只读 ClientHello 与交换 ServerHello 限时，
//! 之后的中继对外是诱饵会话，不限时（同 Go 认证前限时的口径）。

mod conn;
pub(crate) mod hello;

use std::io;
use std::net::{IpAddr, SocketAddr};
use std::sync::Arc;
use std::time::Duration;

use hmac::Mac;
use tokio::io::{AsyncWriteExt, copy_bidirectional};
use tokio::net::{TcpListener, TcpStream};
use tokio::sync::watch;
use tokio::time::Instant;

use crate::connerr::{self, Category, Stage};
use crate::outbound;
use crate::ssaead::{self, Method};
use crate::stats::Stats;
use crate::target::Target;
use crate::{Current, wait_true};
use conn::Verified;
use hello::{APP_DATA, HEADER, HMAC_HEADER, HmacSha1, mac, read_frame, sum4};

/// 认证判定前的限时（同 Go `inboundHandshakeTimeout`）。
const HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(10);
/// 切到内层后等诱饵方向的中继停下的上限。
const RELAY_STOP: Duration = Duration::from_secs(5);

/// wildcard_sni：打开后握手目标取客户端 SNI 的 443（SSRF 面，默认关，同 sing-box）。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum Wildcard {
    Off,
    Authed,
    All,
}

#[derive(Debug)]
pub(crate) struct Spec {
    password: String,
    server: Target,
    strict: bool,
    wildcard: Wildcard,
}

fn raw_str<'a>(raw: &'a serde_json::Map<String, serde_json::Value>, k: &str) -> &'a str {
    raw.get(k)
        .and_then(|v| v.as_str())
        .unwrap_or_default()
        .trim()
}

/// 握手目标：`server`（空则 `handshake_server`），没写端口补 443（不读 server_port：那是本节点监听端口）。
fn parse_server(s: &str) -> Option<Target> {
    let s = if s.contains(':') {
        s.to_owned()
    } else {
        format!("{s}:443")
    };
    let (host, port) = s.rsplit_once(':')?;
    let host = host.trim_start_matches('[').trim_end_matches(']');
    let port: u16 = port.parse().ok()?;
    if host.is_empty() {
        return None;
    }
    Some(match host.parse::<IpAddr>() {
        Ok(ip) => Target::Ip(SocketAddr::new(ip, port)),
        Err(_) => Target::Domain(host.to_owned(), port),
    })
}

/// 按 Go 版 `shadowTLSAdapter.Validate` 校验，返回带 shadowtls 外层的经典 AEAD 配置。
pub(crate) fn parse_spec(
    raw: &serde_json::Map<String, serde_json::Value>,
) -> Result<ssaead::Spec, String> {
    let network = raw_str(raw, "network");
    if !network.is_empty() && !network.eq_ignore_ascii_case("tcp") {
        return Err("native shadowtls currently accepts tcp only".into());
    }
    let version = raw.get("version").and_then(|v| {
        v.as_i64()
            .or_else(|| v.as_f64().filter(|f| f.fract() == 0.0).map(|f| f as i64))
            .or_else(|| v.as_str().and_then(|s| s.trim().parse().ok()))
    });
    if version.unwrap_or(3) != 3 {
        return Err("native shadowtls supports version 3 only".into());
    }
    let password = raw_str(raw, "password");
    if password.is_empty() {
        return Err("shadowtls outer password is required".into());
    }
    let server = match raw_str(raw, "server") {
        "" => raw_str(raw, "handshake_server"),
        s => s,
    };
    let server = parse_server(server).ok_or("shadowtls handshake server is required")?;
    let wildcard = match raw_str(raw, "wildcard_sni").to_ascii_lowercase().as_str() {
        "authed" => Wildcard::Authed,
        "all" => Wildcard::All,
        _ => Wildcard::Off,
    };
    let method = match raw_str(raw, "method").to_ascii_lowercase() {
        m if m.is_empty() => "aes-256-gcm".to_owned(),
        m => m,
    };
    let method = Method::parse(&method)
        .ok_or_else(|| format!("不支持的加密方式 {method:?}（shadowtls 内层只支持经典 AEAD）"))?;
    Ok(ssaead::Spec {
        method,
        shadowtls: Some(Arc::new(Spec {
            password: password.to_owned(),
            server,
            strict: raw.get("strict").and_then(serde_json::Value::as_bool) == Some(true),
            wildcard,
        })),
    })
}

pub(crate) async fn serve(listener: TcpListener, current: Current<ssaead::Shared>) {
    loop {
        match listener.accept().await {
            Ok((c, peer)) => {
                let sh = current.read().unwrap_or_else(|e| e.into_inner()).clone();
                if crate::defense::deny_by_rules(&sh.stats, peer) {
                    continue;
                }
                let _ = c.set_nodelay(true);
                tokio::spawn(async move {
                    // 可信前置先读 PROXY 头换成真实来源（D6），换了来源再按封禁规则判一次（同 Go acceptProxyProtocol）
                    if let Some((c, real)) = crate::proxyproto::resolve(c, peer, &sh.stats).await {
                        if real.ip() != peer.ip() && crate::defense::deny_by_rules(&sh.stats, real)
                        {
                            return;
                        }
                        handle(c, real, sh).await;
                    }
                });
            }
            Err(e) => {
                tracing::debug!(err = %e, "shadowtls accept 失败");
                tokio::time::sleep(Duration::from_millis(50)).await;
            }
        }
    }
}

async fn handle(c: TcpStream, peer: SocketAddr, sh: Arc<ssaead::Shared>) {
    let closed = sh.closed.subscribe();
    if *closed.borrow() {
        return;
    }
    let Some(spec) = sh.spec.shadowtls.clone() else {
        return;
    };
    // 外层伪装握手的失败都记在 tls-handshake（同 Go）；内层会话的失败由 ssaead 自己报
    let inner = tokio::select! {
        v = outer(c, peer, &spec, &sh.stats) => v.unwrap_or_else(|e| {
            sh.stats.report(Stage::Tls, peer, &e);
            None
        }),
        () = wait_true(closed) => None,
    };
    if let Some(v) = inner {
        ssaead::tcp::handle(v, peer, sh).await;
    }
}

/// 把客户端整条交给诱饵（认证失败、或诱饵不像 TLS1.3 时）。
async fn pipe(c: &mut TcpStream, d: &mut TcpStream) {
    let _ = copy_bidirectional(c, d).await;
}

fn bad(msg: &'static str) -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, msg)
}

/// 限时做一步外层握手：失败带上这一步的名字（Go `E.Cause`），到点按 i/o timeout（同 Go 的读写截止时间）。
async fn step<T>(
    deadline: Instant,
    what: &'static str,
    f: impl Future<Output = io::Result<T>>,
) -> io::Result<T> {
    let r = tokio::time::timeout_at(deadline, f)
        .await
        .unwrap_or_else(|_| Err(connerr::timed_out("i/o timeout")));
    r.map_err(|e| connerr::cause(what, e))
}

/// 连握手站点（诱饵）：连不上归 upstream（同 Go 经 DataPlane 拨号时打的标记）。
async fn dial(t: &Target) -> io::Result<TcpStream> {
    outbound::dial_tcp(t)
        .await
        .map_err(|e| connerr::mark(Category::Upstream, connerr::cause("server handshake", e)))
}

/// 外层伪装握手。认证过的返回内层连接；整条转给诱饵的返回 None（原因在转之前就报掉：
/// 诱饵会话可能一直开着，观测不能等它，同 REALITY 回落）；其余失败返回错误，由调用方上报。
async fn outer(
    mut c: TcpStream,
    peer: SocketAddr,
    spec: &Spec,
    stats: &Stats,
) -> io::Result<Option<Verified<TcpStream>>> {
    let deadline = Instant::now() + HANDSHAKE_TIMEOUT;
    let hello = step(deadline, "read client handshake", read_frame(&mut c)).await?;
    let Some(sni) = hello::server_name(&hello) else {
        return Err(bad("extract server name: tls: invalid ClientHello"));
    };
    let target = if spec.wildcard == Wildcard::Off {
        spec.server.clone()
    } else {
        Target::Domain(sni, 443)
    };
    if let Err(why) = hello::verify_client_hello(&hello, &spec.password) {
        // Go 这里只打 warn（kernel 给的是 NOP logger），Rust 按 auth 报出来，口令配错的客户端才看得见
        let e = connerr::mark(Category::Auth, format!("client hello verify failed: {why}"));
        stats.report(Stage::Tls, peer, &e);
        let t = if spec.wildcard == Wildcard::All {
            &target
        } else {
            &spec.server
        };
        let mut d = dial(t).await?;
        if d.write_all(&hello).await.is_ok() {
            pipe(&mut c, &mut d).await;
        }
        return Ok(None);
    }
    let mut d = dial(&target).await?;
    let deadline = Instant::now() + HANDSHAKE_TIMEOUT;
    step(deadline, "write client handshake", d.write_all(&hello)).await?;
    let server_hello = step(deadline, "read server handshake", read_frame(&mut d)).await?;
    step(
        deadline,
        "write server handshake",
        c.write_all(&server_hello),
    )
    .await?;
    // 下面两种都是认证过的客户端被整条转给诱饵（它那头会失败）：Go 只打 warn，这里报出来
    let Some(sr) = hello::server_random(&server_hello) else {
        let e = bad("server random extract failed, will copy bidirectional");
        stats.report(Stage::Tls, peer, &e);
        pipe(&mut c, &mut d).await;
        return Ok(None);
    };
    if spec.strict && !hello::server_hello_tls13(&server_hello) {
        let e = bad("TLS 1.3 is not supported, will copy bidirectional");
        stats.report(Stage::Tls, peer, &e);
        pipe(&mut c, &mut d).await;
        return Ok(None);
    }
    let (first, verify) = relay(&mut c, d, &spec.password, &sr)
        .await
        .map_err(|e| connerr::cause("handshake relay", e))?;
    let mut add = mac(&spec.password);
    add.update(&sr);
    add.update(b"S");
    Ok(Some(Verified::new(c, verify, add, first)))
}

/// 握手中继：客户端记录原样转诱饵，直到一条应用数据的 HMAC（ServerRandom + "C" 链）对上；
/// 诱饵的应用数据异或 kdf 并加 HMAC（ServerRandom 链）再转客户端。返回首条内层数据与校验链。
async fn relay(
    c: &mut TcpStream,
    d: TcpStream,
    password: &str,
    sr: &[u8],
) -> io::Result<(Vec<u8>, HmacSha1)> {
    let mut base = mac(password);
    base.update(sr);
    base.update(b"C");
    let mut write_mac = mac(password);
    write_mac.update(sr);
    let key = hello::kdf(password, sr);
    let (mut cr, mut cw) = c.split();
    let (mut dr, mut dw) = d.into_split();
    let (stop_tx, stop_rx) = watch::channel(false);
    let client_side = async {
        loop {
            let f = read_frame(&mut cr).await?;
            if f.len() > HMAC_HEADER && f[0] == APP_DATA {
                let mut m = base.clone();
                m.update(&f[HMAC_HEADER..]);
                if sum4(&m) == f[HEADER..HMAC_HEADER] {
                    m.update(&f[HEADER..HMAC_HEADER]);
                    stop_tx.send_replace(true);
                    return io::Result::Ok((f[HMAC_HEADER..].to_vec(), m));
                }
            }
            dw.write_all(&f).await?;
        }
    };
    let server_side = async {
        loop {
            let mut f = tokio::select! {
                r = read_frame(&mut dr) => r?,
                () = wait_true(stop_rx.clone()) => return io::Result::Ok(()),
            };
            if f[0] == APP_DATA {
                for (i, b) in f[HEADER..].iter_mut().enumerate() {
                    *b ^= key[i % key.len()];
                }
                write_mac.update(&f[HEADER..]);
                let h = sum4(&write_mac);
                let len = u16::try_from(f.len() - HEADER + h.len())
                    .map_err(|_| io::Error::new(io::ErrorKind::InvalidData, "记录过长"))?;
                let mut out = Vec::with_capacity(f.len() + h.len());
                out.extend_from_slice(&f[..3]);
                out.extend_from_slice(&len.to_be_bytes());
                out.extend_from_slice(&h);
                out.extend_from_slice(&f[HEADER..]);
                cw.write_all(&out).await?;
            } else {
                cw.write_all(&f).await?;
            }
        }
    };
    tokio::pin!(client_side, server_side);
    tokio::select! {
        r = &mut client_side => {
            let r = r?;
            // 诱饵方向在途的一条写完再交出客户端连接
            let _ = tokio::time::timeout(RELAY_STOP, &mut server_side).await;
            Ok(r)
        }
        // 诱饵方向先停：出错（对端正常关闭的不报），或没等到客户端的 HMAC 帧就收了尾
        r = &mut server_side => Err(r.err().unwrap_or_else(|| io::Error::other("decoy relay stopped"))),
    }
}
