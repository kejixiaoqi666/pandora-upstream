//! shadowsocks 出站（Go 版 `outbound/shadowsocks.go`）：原生协议，AEAD 方法与 2022 方法。
//!
//! 拨号：连上游 → 立刻发请求头（不等首包数据，2022 方法没有首包时按规范带随机填充）→ 起一个桥接任务，
//! 在本进程内的管道与上游连接之间加解密。调用方拿到的是管道的一端，照普通流读写、半关。
//!
//! UDP 见 [`super::ssudp`] 与 [`super::udpout`]。
//!
//! 与 Go 的差异：请求头不与首包数据合并发送（多一个小包）；2022 方法只做 AES 两种
//! （`2022-blake3-chacha20-poly1305` / `chacha8` 配了会整表拒绝）。

use std::io;
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use base64::Engine;
use rand::{Rng, RngCore};
use tokio::io::{AsyncReadExt, AsyncWriteExt, DuplexStream};
use tokio::net::tcp::{OwnedReadHalf, OwnedWriteHalf};

use super::{Proxy, Raw, Upstream, proto_err, text, truthy};
use crate::target::Target;
use crate::{ss2022, ssaead};

/// 数据块明文上限（两套方法相同）。
const CHUNK: usize = 0x3FFF;
const TAG: usize = 16;
/// 本进程内管道的缓冲。
const PIPE: usize = 64 * 1024;
/// 2022 方法：响应时间戳与本机相差超过这么多秒就拒绝。
const MAX_SKEW: u64 = 30;
/// 2022 方法：没有首包数据时填充的最大长度。
const MAX_PADDING: u16 = 900;
/// 上行已结束（调用方半关或已丢弃连接）后，下行最多再空等这么久。
const LINGER: Duration = Duration::from_secs(120);
const LINGER_TICK: Duration = Duration::from_secs(15);

enum Kind {
    Aead {
        m: ssaead::Method,
        master: Vec<u8>,
    },
    /// 逐级 PSK：最后一个是本用户的，前面的是各级身份 PSK。
    B2022 {
        psks: Vec<Vec<u8>>,
    },
}

pub(super) struct SsOut {
    server: Proxy,
    kind: Kind,
}

/// 一个方向的流加密器。
enum Cipher {
    Aead(ssaead::StreamCipher),
    B2022(ss2022::StreamCipher),
}

impl Cipher {
    fn seal_into(&mut self, plain: &[u8], out: &mut Vec<u8>) {
        match self {
            Self::Aead(c) => c.seal_into(plain, out),
            Self::B2022(c) => c.seal_into(plain, out),
        }
    }

    /// buf 末尾 16 字节是标签。
    fn open(&mut self, buf: &mut [u8]) -> bool {
        match self {
            Self::Aead(c) => c.open(buf),
            Self::B2022(c) => c.open(buf),
        }
    }
}

fn now_unix() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| d.as_secs())
}

/// 目标写成 SOCKS 地址。
fn write_target(t: &Target, out: &mut Vec<u8>) -> io::Result<()> {
    match t {
        Target::Ip(a) => Target::write_addr(*a, out),
        Target::Domain(h, p) => {
            let len = u8::try_from(h.len()).map_err(|_| proto_err("目标域名太长"))?;
            out.push(3);
            out.push(len);
            out.extend_from_slice(h.as_bytes());
            out.extend_from_slice(&p.to_be_bytes());
        }
    }
    Ok(())
}

fn parse_2022(method: &str, password: &str) -> Result<Kind, String> {
    let key_len = match method {
        "2022-blake3-aes-128-gcm" => 16,
        "2022-blake3-aes-256-gcm" => 32,
        _ => {
            return Err(format!(
                "Rust 版 pdnd 的 Shadowsocks 出站暂不支持方法 {method:?}（2022 方法只做了 2022-blake3-aes-128-gcm / aes-256-gcm）"
            ));
        }
    };
    let mut psks = Vec::new();
    for part in password.split(':') {
        let psk = base64::engine::general_purpose::STANDARD
            .decode(part.trim())
            .ok()
            .filter(|k| k.len() == key_len)
            .ok_or_else(|| {
                format!(
                    "Shadowsocks 方法 {method:?} 无效: password 的每一段都要是 {key_len} 字节密钥的标准 base64"
                )
            })?;
        psks.push(psk);
    }
    Ok(Kind::B2022 { psks })
}

impl SsOut {
    pub(super) fn parse(m: &Raw) -> Result<Self, String> {
        let server = Proxy::parse(m)?;
        let plugin = text(m, "plugin");
        if !plugin.is_empty() {
            return Err(format!("Shadowsocks plugin {plugin:?} 尚未支持"));
        }
        let tls = match m.get("tls") {
            Some(serde_json::Value::Object(o)) => o.get("enabled").is_none_or(truthy),
            Some(v) => truthy(v),
            None => false,
        };
        if tls {
            return Err("原生 Shadowsocks 不接受 tls；请使用独立 ShadowTLS 出站".into());
        }
        let method = text(m, "method").to_ascii_lowercase();
        let kind = if let Some(am) = ssaead::Method::parse(&method) {
            Kind::Aead {
                m: am,
                master: am.master_key(&server.password),
            }
        } else if method.starts_with("2022-blake3-") {
            parse_2022(&method, &server.password)?
        } else {
            return Err(format!(
                "Shadowsocks 方法 {method:?} 不安全或不受支持；仅允许 AEAD/2022 方法"
            ));
        };
        Ok(Self { server, kind })
    }

    pub(super) fn proxy(&self) -> &Proxy {
        &self.server
    }

    /// UDP 包编解码（每个会话一份：2022 方法的会话 id 各自随机）。
    pub(super) fn udp_codec(&self) -> super::ssudp::Codec {
        match &self.kind {
            Kind::Aead { m, master } => super::ssudp::Codec::aead(*m, master.clone()),
            Kind::B2022 { psks } => super::ssudp::Codec::b2022(psks),
        }
    }

    /// 生成请求头，返回（要先发出的字节, 上行加密器, 下行解密状态）。
    fn request(&self, dest: &Target) -> io::Result<(Vec<u8>, Cipher, Down)> {
        let mut rng = rand::rng();
        match &self.kind {
            Kind::Aead { m, master } => {
                let mut out = vec![0u8; m.salt_len()];
                rng.fill_bytes(&mut out);
                let mut enc = Cipher::Aead(ssaead::StreamCipher::new(
                    m.aead(&m.subkey(master, &out)),
                    0,
                ));
                let mut addr = Vec::new();
                write_target(dest, &mut addr)?;
                let len = u16::try_from(addr.len()).map_err(|_| proto_err("目标地址太长"))?;
                enc.seal_into(&len.to_be_bytes(), &mut out);
                enc.seal_into(&addr, &mut out);
                let down = Down::Aead {
                    m: *m,
                    master: master.clone(),
                };
                Ok((out, enc, down))
            }
            Kind::B2022 { psks } => {
                let psk = psks.last().expect("至少一个 PSK");
                let mut salt = vec![0u8; psk.len()];
                rng.fill_bytes(&mut salt);
                let mut out = salt.clone();
                // 身份头：每一级用上一级 PSK 的身份子密钥加密下一级 PSK 的哈希。
                for pair in psks.windows(2) {
                    let mut block = [0u8; 16];
                    block.copy_from_slice(&blake3::hash(&pair[1]).as_bytes()[..16]);
                    ss2022::Block::new(&ss2022::identity_key(&pair[0], &salt)).encrypt(&mut block);
                    out.extend_from_slice(&block);
                }
                let mut enc =
                    Cipher::B2022(ss2022::StreamCipher::new(&ss2022::session_key(psk, &salt)));
                let mut var = Vec::new();
                write_target(dest, &mut var)?;
                let pad = rng.random_range(1..=MAX_PADDING);
                var.extend_from_slice(&pad.to_be_bytes());
                var.resize(var.len() + usize::from(pad), 0);
                let len = u16::try_from(var.len()).map_err(|_| proto_err("目标地址太长"))?;
                let mut fixed = Vec::with_capacity(11);
                fixed.push(0);
                fixed.extend_from_slice(&now_unix().to_be_bytes());
                fixed.extend_from_slice(&len.to_be_bytes());
                enc.seal_into(&fixed, &mut out);
                enc.seal_into(&var, &mut out);
                let down = Down::B2022 {
                    psk: psk.clone(),
                    req_salt: salt,
                };
                Ok((out, enc, down))
            }
        }
    }

    pub(super) async fn dial(&self, dest: &Target) -> io::Result<Upstream> {
        let s = self.server.connect("Shadowsocks").await?;
        let local = s.local_addr()?;
        let (rd, mut wr) = s.into_split();
        let (head, enc, down) = self.request(dest)?;
        wr.write_all(&head).await?;
        // 上行、下行各一条管道：调用方丢掉哪一半，桥接任务就看到那个方向结束
        let (up_w, up_r) = tokio::io::duplex(PIPE);
        let (down_w, down_r) = tokio::io::duplex(PIPE);
        tokio::spawn(bridge(up_r, down_w, (rd, wr), enc, down));
        Ok(Upstream::Pipe {
            rd: down_r,
            wr: up_w,
            local,
        })
    }
}

/// 下行还没读到响应头时的状态。
enum Down {
    Aead { m: ssaead::Method, master: Vec<u8> },
    B2022 { psk: Vec<u8>, req_salt: Vec<u8> },
}

/// 上游读缓冲：按需补齐字节。上行结束后空等超过 LINGER 就放弃。
struct Reader {
    rd: OwnedReadHalf,
    buf: Vec<u8>,
    up_done: tokio::sync::watch::Receiver<Option<Instant>>,
}

impl Reader {
    /// 补到至少 need 字节；在块边界上遇到 EOF 返回 Ok(false)。
    async fn fill(&mut self, need: usize) -> io::Result<bool> {
        while self.buf.len() < need {
            match tokio::time::timeout(LINGER_TICK, self.rd.read_buf(&mut self.buf)).await {
                Ok(Ok(0)) if self.buf.is_empty() => return Ok(false),
                Ok(Ok(0)) => return Err(io::ErrorKind::UnexpectedEof.into()),
                Ok(Ok(_)) => {}
                Ok(Err(e)) => return Err(e),
                Err(_) => {
                    if self.up_done.borrow().is_some_and(|t| t.elapsed() > LINGER) {
                        return Err(io::Error::new(
                            io::ErrorKind::TimedOut,
                            "上行结束后下行迟迟没有数据",
                        ));
                    }
                }
            }
        }
        Ok(true)
    }

    /// 取出并解开一块（密文 n 字节 + 标签）。
    async fn open(&mut self, c: &mut Cipher, n: usize, what: &str) -> io::Result<Option<Vec<u8>>> {
        if !self.fill(n + TAG).await? {
            return Ok(None);
        }
        let mut block: Vec<u8> = self.buf.drain(..n + TAG).collect();
        if !c.open(&mut block) {
            return Err(proto_err(format!("Shadowsocks 上游的{what}认证失败")));
        }
        block.truncate(n);
        Ok(Some(block))
    }
}

fn eof() -> io::Error {
    io::ErrorKind::UnexpectedEof.into()
}

/// 读响应头，返回下行解密器与头里带的首块长度（AEAD 方法没有，返回 None）。
async fn response(r: &mut Reader, down: Down) -> io::Result<Option<(Cipher, Option<usize>)>> {
    match down {
        Down::Aead { m, master } => {
            if !r.fill(m.salt_len()).await? {
                return Ok(None);
            }
            let salt: Vec<u8> = r.buf.drain(..m.salt_len()).collect();
            let c = ssaead::StreamCipher::new(m.aead(&m.subkey(&master, &salt)), 0);
            Ok(Some((Cipher::Aead(c), None)))
        }
        Down::B2022 { psk, req_salt } => {
            let n = psk.len();
            if !r.fill(n).await? {
                return Ok(None);
            }
            let salt: Vec<u8> = r.buf.drain(..n).collect();
            let mut c = Cipher::B2022(ss2022::StreamCipher::new(&ss2022::session_key(&psk, &salt)));
            let fixed = r
                .open(&mut c, 1 + 8 + n + 2, "响应头")
                .await?
                .ok_or_else(eof)?;
            let ts = u64::from_be_bytes(fixed[1..9].try_into().expect("8 字节"));
            if fixed[0] != 1
                || ts.abs_diff(now_unix()) > MAX_SKEW
                || fixed[9..9 + n] != req_salt[..]
            {
                return Err(proto_err(
                    "Shadowsocks 2022 上游的响应头不对（类型、时间或请求 salt）",
                ));
            }
            let len = usize::from(u16::from_be_bytes([fixed[9 + n], fixed[10 + n]]));
            Ok(Some((c, Some(len))))
        }
    }
}

async fn downlink(mut r: Reader, mut lw: DuplexStream, down: Down) -> io::Result<()> {
    let Some((mut c, mut first)) = response(&mut r, down).await? else {
        return lw.shutdown().await;
    };
    loop {
        let len = match first.take() {
            Some(n) => n,
            None => {
                let Some(lb) = r.open(&mut c, 2, "长度块").await? else {
                    break;
                };
                usize::from(u16::from_be_bytes([lb[0], lb[1]]))
            }
        };
        if len > CHUNK {
            return Err(proto_err("Shadowsocks 上游的数据块超长"));
        }
        let body = r.open(&mut c, len, "数据块").await?.ok_or_else(eof)?;
        lw.write_all(&body).await?;
    }
    lw.shutdown().await
}

async fn uplink(
    mut lr: DuplexStream,
    mut wr: OwnedWriteHalf,
    mut enc: Cipher,
    done: tokio::sync::watch::Sender<Option<Instant>>,
) -> io::Result<()> {
    let mut buf = vec![0u8; CHUNK];
    let mut out = Vec::with_capacity(CHUNK + 2 + 2 * TAG);
    let res = async {
        loop {
            let n = lr.read(&mut buf).await?;
            if n == 0 {
                return wr.shutdown().await;
            }
            out.clear();
            let len = u16::try_from(n).expect("≤0x3FFF").to_be_bytes();
            enc.seal_into(&len, &mut out);
            enc.seal_into(&buf[..n], &mut out);
            wr.write_all(&out).await?;
        }
    }
    .await;
    let _ = done.send(Some(Instant::now()));
    res
}

/// 管道与上游之间的加解密。任一方向出错即整条结束；两个方向都正常结束才算完。
async fn bridge(
    lr: DuplexStream,
    lw: DuplexStream,
    (rd, wr): (OwnedReadHalf, OwnedWriteHalf),
    enc: Cipher,
    down: Down,
) {
    let (tx, rx) = tokio::sync::watch::channel(None);
    let reader = Reader {
        rd,
        buf: Vec::with_capacity(CHUNK + 2 * TAG),
        up_done: rx,
    };
    if let Err(e) = tokio::try_join!(uplink(lr, wr, enc, tx), downlink(reader, lw, down)) {
        tracing::debug!(err = %e, "shadowsocks 出站连接结束");
    }
}
