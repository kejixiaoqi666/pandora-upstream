//! HY3 的线上约定，与 Go 版 `hy3wire` 同口径：能力协商、端口池、obfs2 包级混淆。
//!
//! HY3 不换线格式：认证端点、帧类型、TCP 请求与 UDP 数据报都与 HY2 一致，
//! 只在 /auth 的请求与响应里各加一个 `Hysteria-Caps` 头；两侧都声明同一能力时才启用。

use std::collections::HashSet;
use std::sync::Mutex;
use std::time::{Duration, Instant};

use chacha20poly1305::aead::AeadInPlace;
use chacha20poly1305::{KeyInit, XChaCha20Poly1305, XNonce};
use hmac::{Hmac, Mac};
use sha2::Sha256;

/// 客户端能力位与服务端生效能力位，逗号分隔。
pub(crate) const HEADER_CAPS: &str = "hysteria-caps";
/// 服务端认可的带宽（bps）。
pub(crate) const HEADER_BW: &str = "hysteria-bw";
/// 下发给这个用户的跳跃端口与换端口间隔。
pub(crate) const HEADER_PORT_POOL: &str = "hysteria-portpool";

/// 能力位集合。未知位在协商时自然被忽略。
#[derive(Clone, Copy, PartialEq, Eq, Debug, Default)]
pub(crate) struct Caps(u32);

impl Caps {
    pub(crate) const ADAPTIVE_CC: Self = Self(1);
    pub(crate) const OBFS2: Self = Self(1 << 1);
    pub(crate) const FEC: Self = Self(1 << 2);
    pub(crate) const MULTIPATH: Self = Self(1 << 3);
    pub(crate) const PORT_POOL: Self = Self(1 << 4);
    pub(crate) const TCP_FALLBACK: Self = Self(1 << 5);

    /// 固定顺序：两侧的协商结果可以直接比较。
    const NAMES: [(Self, &'static str); 6] = [
        (Self::ADAPTIVE_CC, "adaptive-cc"),
        (Self::OBFS2, "obfs2"),
        (Self::FEC, "fec"),
        (Self::MULTIPATH, "mp"),
        (Self::PORT_POOL, "portpool"),
        (Self::TCP_FALLBACK, "tcp-fallback"),
    ];

    fn by_name(name: &str) -> Option<Self> {
        Self::NAMES
            .iter()
            .find(|(_, n)| *n == name)
            .map(|(c, _)| *c)
    }

    fn split(value: &str) -> impl Iterator<Item = &str> {
        value.split(',').map(str::trim).filter(|p| !p.is_empty())
    }

    /// 读客户端声明：不认识的名字忽略。
    pub(crate) fn parse(value: &str) -> Self {
        Self::split(value)
            .filter_map(Self::by_name)
            .fold(Self(0), |a, c| a.with(c))
    }

    /// 读节点配置：不认识的名字报错，免得拼错后以为开了其实没开。
    pub(crate) fn parse_strict(value: &str) -> Result<Self, String> {
        Self::split(value).try_fold(Self(0), |a, p| {
            Self::by_name(p)
                .map(|c| a.with(c))
                .ok_or_else(|| format!("unknown hy3 capability {p:?}"))
        })
    }

    pub(crate) fn has(self, bit: Self) -> bool {
        self.0 & bit.0 != 0
    }

    pub(crate) fn is_empty(self) -> bool {
        self.0 == 0
    }

    #[must_use]
    pub(crate) fn with(self, other: Self) -> Self {
        Self(self.0 | other.0)
    }

    #[must_use]
    pub(crate) fn and(self, other: Self) -> Self {
        Self(self.0 & other.0)
    }
}

impl std::fmt::Display for Caps {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        let names: Vec<&str> = Self::NAMES
            .iter()
            .filter(|(c, _)| self.has(*c))
            .map(|(_, n)| *n)
            .collect();
        f.write_str(&names.join(","))
    }
}

/// 每个用户分到的端口数上限。
pub(crate) const PORT_POOL_SIZE: usize = 8;

/// 从 `ports` 里为 `key` 挑至多 `k` 个端口：HMAC-SHA256(secret, key ‖ 块号) 当随机源做 Fisher-Yates，升序输出。
pub(crate) fn pick_ports(secret: &[u8], key: &str, ports: &[u16], k: usize) -> Vec<u16> {
    let mut pool = ports.to_vec();
    let k = k.min(pool.len());
    let mut stream: Vec<u8> = Vec::new();
    let mut block = 0u32;
    let mut next = || {
        if stream.len() < 4 {
            let mut mac =
                <Hmac<Sha256> as Mac>::new_from_slice(secret).expect("HMAC 接受任意长度的密钥");
            mac.update(key.as_bytes());
            mac.update(&block.to_be_bytes());
            block += 1;
            stream = mac.finalize().into_bytes().to_vec();
        }
        let v = u32::from_be_bytes(stream[..4].try_into().expect("4 字节"));
        stream.drain(..4);
        v
    };
    for i in 0..k {
        let j = i + (next() % (pool.len() - i) as u32) as usize;
        pool.swap(i, j);
    }
    pool.truncate(k);
    pool.sort_unstable();
    pool
}

/// 写成 `ports=20001,20007;interval=30`（间隔按秒）。
pub(crate) fn format_port_pool(ports: &[u16], interval: Duration) -> String {
    let list: Vec<String> = ports.iter().map(u16::to_string).collect();
    format!("ports={};interval={}", list.join(","), interval.as_secs())
}

pub(crate) const OBFS2_NONCE: usize = 24;
const OBFS2_HEADER: usize = 6;
const OBFS2_TAG: usize = 16;
/// 不补长时每包多出的字节数。
pub(crate) const OBFS2_OVERHEAD: usize = OBFS2_NONCE + OBFS2_TAG + OBFS2_HEADER;
/// 这个长度以下的包才补长：大包本来就接近 MTU，补了可能超长，也会破坏 GSO 的等长分段。
const OBFS2_PAD_BELOW: usize = 1200;
/// 握手包时间戳允许的偏差，也是 nonce 记多久。
pub(crate) const OBFS2_REPLAY_WINDOW: Duration = Duration::from_secs(120);
const OBFS2_INFO: &[u8] = b"hy3 obfs2 v1";

/// 给长度 `n` 的包挑补长字节数：只有短包补，`r` 是调用方给的随机字节。
pub(crate) fn pad_for(n: usize, r: u8) -> usize {
    if n >= OBFS2_PAD_BELOW {
        0
    } else {
        usize::from(r).min(OBFS2_PAD_BELOW - n)
    }
}

/// QUIC 长包头（握手阶段的 Initial / Handshake / 0-RTT）。
pub(crate) fn is_long_header(packet: &[u8]) -> bool {
    packet.first().is_some_and(|b| b & 0x80 != 0)
}

/// obfs2 的钥匙。线格式（每个 UDP 包一份）：
/// `nonce[24] ‖ XChaCha20-Poly1305( ts[4] ‖ padLen[2] ‖ QUIC 包 ‖ 零填充[padLen] )`。
pub(crate) struct Obfs2 {
    aead: XChaCha20Poly1305,
}

impl Obfs2 {
    /// 由口令经 HKDF-SHA256（无盐）派生钥匙。口令不能为空。
    pub(crate) fn new(password: &str) -> Result<Self, String> {
        if password.is_empty() {
            return Err("hy3 obfs2: empty password".into());
        }
        let mut key = [0u8; 32];
        hkdf::Hkdf::<Sha256>::new(None, password.as_bytes())
            .expand(OBFS2_INFO, &mut key)
            .expect("32 字节在 HKDF 输出上限内");
        Ok(Self {
            aead: XChaCha20Poly1305::new(&key.into()),
        })
    }

    /// 把 `payload` 封成一个线上包接到 `out` 末尾。`nonce` 由调用方给（24 字节随机）。
    pub(crate) fn seal(
        &self,
        out: &mut Vec<u8>,
        nonce: &[u8; OBFS2_NONCE],
        payload: &[u8],
        pad: usize,
        unix: u32,
    ) {
        out.extend_from_slice(nonce);
        let start = out.len();
        out.extend_from_slice(&unix.to_be_bytes());
        out.extend_from_slice(&(pad as u16).to_be_bytes());
        out.extend_from_slice(payload);
        out.resize(out.len() + pad, 0);
        let tag = self
            .aead
            .encrypt_in_place_detached(XNonce::from_slice(nonce), b"", &mut out[start..])
            .expect("包长远小于 AEAD 上限");
        out.extend_from_slice(&tag);
    }

    /// 原地解开一个线上包：成功时 QUIC 包被挪到 `p` 的开头，返回它的长度、包里的时间戳与 nonce。
    /// 校验不过返回 None，`p` 的内容不再可用。
    pub(crate) fn open(&self, p: &mut [u8]) -> Option<(usize, u32, [u8; OBFS2_NONCE])> {
        if p.len() < OBFS2_OVERHEAD {
            return None;
        }
        let nonce: [u8; OBFS2_NONCE] = p[..OBFS2_NONCE].try_into().expect("24 字节");
        let body_end = p.len() - OBFS2_TAG;
        let (body, tag) = p[OBFS2_NONCE..].split_at_mut(body_end - OBFS2_NONCE);
        self.aead
            .decrypt_in_place_detached(XNonce::from_slice(&nonce), b"", body, (&*tag).into())
            .ok()?;
        let ts = u32::from_be_bytes(body[..4].try_into().expect("4 字节"));
        let pad = usize::from(u16::from_be_bytes([body[4], body[5]]));
        let n = (body.len() - OBFS2_HEADER).checked_sub(pad)?;
        p.copy_within(
            OBFS2_NONCE + OBFS2_HEADER..OBFS2_NONCE + OBFS2_HEADER + n,
            0,
        );
        Some((n, ts, nonce))
    }
}

/// 一代最多记的 nonce 数，满了提前换代（握手量异常大时宁可窗口变短，也不让内存无界）。
const REPLAY_GEN_MAX: usize = 1 << 16;

/// 记最近见过的握手包 nonce。只有通过 AEAD 校验的长包头包才进来，伪造不了；按时间分代整代丢弃。
///
/// 时间戳允许偏差 W，一个在 t 收下的包最晚 t+2W 还能过时间窗。每 W 换一代、留三代，一个 nonce 至少记 2W。
pub(crate) struct ReplayGuard {
    window: Duration,
    state: Mutex<(Option<Instant>, Generations)>,
}

/// 三代 nonce，下标 0 是当前这一代。
type Generations = [HashSet<[u8; OBFS2_NONCE]>; 3];

impl ReplayGuard {
    pub(crate) fn new(window: Duration) -> Self {
        Self {
            window,
            state: Mutex::default(),
        }
    }

    /// 握手包该不该收：时间戳偏差超出窗口、或 nonce 见过，返回 false。
    /// `unix` 是现在的墙上时间（秒），`now` 用来换代。
    pub(crate) fn accept(
        &self,
        nonce: [u8; OBFS2_NONCE],
        ts: u32,
        unix: u64,
        now: Instant,
    ) -> bool {
        if unix.abs_diff(u64::from(ts)) > self.window.as_secs() {
            return false;
        }
        let mut g = crate::lock(&self.state);
        let (at, gens) = &mut *g;
        let due = at.is_none_or(|t| now.duration_since(t) >= self.window);
        if due || gens[0].len() >= REPLAY_GEN_MAX {
            gens.rotate_right(1);
            gens[0] = HashSet::new();
            *at = Some(now);
        }
        if gens.iter().any(|s| s.contains(&nonce)) {
            return false;
        }
        gens[0].insert(nonce);
        true
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn caps_parse_and_format() {
        let c = Caps::parse(" portpool , fec,unknown,adaptive-cc");
        assert_eq!(c.to_string(), "adaptive-cc,fec,portpool");
        assert!(c.has(Caps::FEC) && !c.has(Caps::OBFS2));
        assert_eq!(
            Caps::parse_strict("fec,nope").unwrap_err(),
            "unknown hy3 capability \"nope\""
        );
        let all = Caps::parse_strict("adaptive-cc,obfs2,fec,mp,portpool,tcp-fallback").unwrap();
        assert_eq!(
            all.to_string(),
            "adaptive-cc,obfs2,fec,mp,portpool,tcp-fallback"
        );
        assert_eq!(all.and(Caps::parse("mp,obfs2")).to_string(), "obfs2,mp");
        assert!(Caps::parse_strict("").unwrap().is_empty());
    }

    #[test]
    fn port_pool_is_stable_subset() {
        let ports: Vec<u16> = (20000..20040).collect();
        let a = pick_ports(b"secret", "user-a", &ports, PORT_POOL_SIZE);
        assert_eq!(a.len(), 8);
        assert!(a.windows(2).all(|w| w[0] < w[1]) && a.iter().all(|p| ports.contains(p)));
        assert_eq!(a, pick_ports(b"secret", "user-a", &ports, PORT_POOL_SIZE));
        assert_ne!(a, pick_ports(b"secret", "user-b", &ports, PORT_POOL_SIZE));
        assert_ne!(a, pick_ports(b"other", "user-a", &ports, PORT_POOL_SIZE));
        // 候选不够时全给
        assert_eq!(pick_ports(b"s", "u", &[3, 1, 2], 8), [1, 2, 3]);
        assert_eq!(
            format_port_pool(&[20001, 20007], Duration::from_secs(30)),
            "ports=20001,20007;interval=30"
        );
    }

    #[test]
    fn obfs2_roundtrip_and_tamper() {
        let o = Obfs2::new("secret").unwrap();
        assert!(Obfs2::new("").is_err());
        let nonce = [7u8; OBFS2_NONCE];
        for (payload, pad) in [
            (&b"quic packet"[..], 0usize),
            (&[0xC0u8; 1300][..], 0),
            (b"x", 200),
        ] {
            let mut wire = Vec::new();
            o.seal(&mut wire, &nonce, payload, pad, 1_700_000_000);
            assert_eq!(wire.len(), payload.len() + OBFS2_OVERHEAD + pad);
            let mut ok = wire.clone();
            let (n, ts, got) = o.open(&mut ok).unwrap();
            assert!(ok[..n] == *payload && ts == 1_700_000_000 && got == nonce);
            // 改一位、换口令、截短都解不开
            let mut bad = wire.clone();
            bad[30] ^= 1;
            assert!(o.open(&mut bad).is_none());
            assert!(
                Obfs2::new("other")
                    .unwrap()
                    .open(&mut wire.clone())
                    .is_none()
            );
            assert!(o.open(&mut wire[..OBFS2_OVERHEAD - 1]).is_none());
        }
        assert_eq!(
            (pad_for(1200, 255), pad_for(1190, 255), pad_for(10, 9)),
            (0, 10, 9)
        );
        assert!(is_long_header(&[0xC3]) && !is_long_header(&[0x40]) && !is_long_header(&[]));
    }

    #[test]
    fn replay_guard_window_and_generations() {
        let g = ReplayGuard::new(Duration::from_secs(120));
        let t0 = Instant::now();
        let n = |b: u8| [b; OBFS2_NONCE];
        assert!(g.accept(n(1), 1000, 1000, t0));
        assert!(!g.accept(n(1), 1000, 1000, t0), "同一个 nonce 再来不收");
        assert!(g.accept(n(2), 1000, 1120, t0) && g.accept(n(3), 1120, 1000, t0));
        assert!(!g.accept(n(4), 1000, 1121, t0) && !g.accept(n(5), 1121, 1000, t0));
        // 换两代之后还记得，换三代才忘
        let later = |s: u64| t0 + Duration::from_secs(s);
        assert!(g.accept(n(6), 1000, 1000, later(120)));
        assert!(g.accept(n(7), 1000, 1000, later(240)));
        assert!(!g.accept(n(1), 1000, 1000, later(240)));
        assert!(g.accept(n(8), 1000, 1000, later(360)));
        assert!(g.accept(n(1), 1000, 1000, later(360)));
    }
}
