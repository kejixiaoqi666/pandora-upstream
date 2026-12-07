//! 防重放：SS2022 TCP salt 精确表、经典 Shadowsocks salt Bloom 表与 UDP 包号滑动窗口。

use std::collections::{HashSet, VecDeque};
use std::sync::{Mutex, OnceLock};
use std::time::{Duration, Instant};

const GEN_PERIOD: Duration = Duration::from_secs(30);
const GENS_KEPT: usize = 3;
const MAX_PER_GEN: usize = 1 << 17;

/// 精确表：30 秒一代、保留 3 代（至少 60 秒），每代满了提前换代。
pub(crate) struct SaltFilter {
    inner: Mutex<Gens>,
    period: Duration,
    keep: usize,
}

struct Gens {
    gens: VecDeque<HashSet<Vec<u8>>>,
    started: Instant,
}

impl SaltFilter {
    pub(crate) fn new() -> Self {
        Self::with_period(GEN_PERIOD, GENS_KEPT)
    }

    /// 指定一代时长与保留代数（VMess authID：2 分钟一代、保 3 代）。
    pub(crate) fn with_period(period: Duration, keep: usize) -> Self {
        let mut gens = VecDeque::new();
        gens.push_back(HashSet::new());
        Self {
            inner: Mutex::new(Gens {
                gens,
                started: Instant::now(),
            }),
            period,
            keep,
        }
    }

    /// 没见过就记下并返回 true；见过返回 false。
    pub(crate) fn check_and_add(&self, salt: &[u8]) -> bool {
        let mut g = self.inner.lock().unwrap_or_else(|e| e.into_inner());
        let now = Instant::now();
        let full = g.gens.back().is_some_and(|s| s.len() >= MAX_PER_GEN);
        if now.duration_since(g.started) >= self.period || full {
            g.gens.push_back(HashSet::new());
            while g.gens.len() > self.keep {
                g.gens.pop_front();
            }
            g.started = now;
        }
        if g.gens.iter().any(|s| s.contains(salt)) {
            return false;
        }
        g.gens.back_mut().expect("至少一代").insert(salt.to_vec());
        true
    }
}

/// 全进程共用的 SS2022 TCP salt 表。
pub(crate) fn shared_ss2022_salts() -> &'static SaltFilter {
    static F: OnceLock<SaltFilter> = OnceLock::new();
    F.get_or_init(SaltFilter::new)
}

/// 经典 Shadowsocks salt 每代时长（同 Go `ssSaltGenPeriod`）。
const BLOOM_PERIOD: Duration = Duration::from_secs(15 * 60);
/// 误报 1e-6：每条约 28.76 位、20 个哈希。
const BLOOM_HASHES: u64 = 20;
const BLOOM_BITS_PER_ITEM: f64 = 28.76;

/// 一块 Bloom：容量 cap 条。
struct BloomBlock {
    bits: Vec<u64>,
    cap: usize,
    n: usize,
}

impl BloomBlock {
    fn new(cap: usize) -> Self {
        #[allow(
            clippy::cast_possible_truncation,
            clippy::cast_sign_loss,
            clippy::cast_precision_loss
        )]
        let words = ((cap as f64 * BLOOM_BITS_PER_ITEM / 64.0).ceil() as usize).max(1);
        Self {
            bits: vec![0; words],
            cap,
            n: 0,
        }
    }

    fn m(&self) -> u64 {
        self.bits.len() as u64 * 64
    }

    fn contains(&self, h: (u64, u64)) -> bool {
        let m = self.m();
        (0..BLOOM_HASHES).all(|i| {
            let b = h.0.wrapping_add(i.wrapping_mul(h.1)) % m;
            self.bits[(b / 64) as usize] & (1 << (b % 64)) != 0
        })
    }

    fn insert(&mut self, h: (u64, u64)) {
        let m = self.m();
        for i in 0..BLOOM_HASHES {
            let b = h.0.wrapping_add(i.wrapping_mul(h.1)) % m;
            self.bits[(b / 64) as usize] |= 1 << (b % 64);
        }
        self.n += 1;
    }
}

struct BloomGens {
    /// 当前代与上一代，各是一串块（老的在前）。
    cur: Vec<BloomBlock>,
    prev: Vec<BloomBlock>,
    started: Instant,
}

/// 经典 Shadowsocks salt 的 Bloom 表，与 Go `replay_filter_bloom.go` 同口径：每代 15 分钟、整代过期，
/// 一个 salt 至少记一代、至多两代；代内当前块写满就串一块翻倍的新块（不提前换代），
/// 总容量超过两块最大块才从最老的块起丢；整整两代没有写入全部丢掉。只记认证通过的 salt。
pub(crate) struct SaltBloom {
    inner: Mutex<BloomGens>,
    hashers: (std::hash::RandomState, std::hash::RandomState),
    period: Duration,
    first_cap: usize,
    max_cap: usize,
}

impl SaltBloom {
    pub(crate) fn new(period: Duration, first_cap: usize, max_cap: usize) -> Self {
        Self {
            inner: Mutex::new(BloomGens {
                cur: Vec::new(),
                prev: Vec::new(),
                started: Instant::now(),
            }),
            hashers: Default::default(),
            period,
            first_cap,
            max_cap,
        }
    }

    fn hash(&self, salt: &[u8]) -> (u64, u64) {
        use std::hash::BuildHasher;
        // 第二个哈希取奇数，双重哈希的步长与 m 不会全公约
        (
            self.hashers.0.hash_one(salt),
            self.hashers.1.hash_one(salt) | 1,
        )
    }

    /// 没见过就记下并返回 true；见过（或误报）返回 false。
    pub(crate) fn check(&self, salt: &[u8]) -> bool {
        let h = self.hash(salt);
        let mut g = self.inner.lock().unwrap_or_else(|e| e.into_inner());
        let now = Instant::now();
        let elapsed = now.duration_since(g.started);
        if elapsed >= self.period {
            g.prev = if elapsed >= 2 * self.period {
                Vec::new()
            } else {
                std::mem::take(&mut g.cur)
            };
            g.cur.clear();
            g.started = now;
        }
        if g.cur.iter().chain(g.prev.iter()).any(|b| b.contains(h)) {
            return false;
        }
        let next_cap = match g.cur.last() {
            None => Some(self.first_cap),
            Some(b) if b.n >= b.cap => Some((b.cap * 2).min(self.max_cap)),
            Some(_) => None,
        };
        if let Some(cap) = next_cap {
            g.cur.push(BloomBlock::new(cap));
            // 总容量超过两块最大块：从最老的块起丢
            let total = |g: &BloomGens| {
                g.cur
                    .iter()
                    .chain(g.prev.iter())
                    .map(|b| b.cap)
                    .sum::<usize>()
            };
            while total(&g) > 2 * self.max_cap {
                if g.prev.is_empty() {
                    g.cur.remove(0);
                } else {
                    g.prev.remove(0);
                }
            }
        }
        g.cur.last_mut().expect("刚放进一块").insert(h);
        true
    }
}

/// 全进程共用的经典 Shadowsocks TCP salt 表（块 1<<12 起、上限 1<<20，总量约 7.2MB）。
pub(crate) fn shared_ss_tcp_salts() -> &'static SaltBloom {
    static F: OnceLock<SaltBloom> = OnceLock::new();
    F.get_or_init(|| SaltBloom::new(BLOOM_PERIOD, 1 << 12, 1 << 20))
}

/// 全进程共用的经典 Shadowsocks UDP salt 表：每包一条，与 TCP 分开免得挤短 TCP 的保留期。
/// 块 1<<12 起、上限 1<<21（总量约 15MB）；1 万包/秒时约保留 7 分钟。
pub(crate) fn shared_ss_udp_salts() -> &'static SaltBloom {
    static F: OnceLock<SaltBloom> = OnceLock::new();
    F.get_or_init(|| SaltBloom::new(BLOOM_PERIOD, 1 << 12, 1 << 21))
}

const WINDOW_BITS: u64 = 1024;

/// UDP 包号滑动窗口（SIP022 建议的做法）：比最大号新的直接收，窗口内没见过的收，其余拒。
#[derive(Default)]
pub(crate) struct SlidingWindow {
    last: u64,
    seen_any: bool,
    bits: [u64; (WINDOW_BITS / 64) as usize],
}

impl SlidingWindow {
    fn bit(&mut self, pid: u64) -> (&mut u64, u64) {
        let idx = ((pid / 64) % (WINDOW_BITS / 64)) as usize;
        (&mut self.bits[idx], 1u64 << (pid % 64))
    }

    /// 检查并登记；能收返回 true。
    pub(crate) fn accept(&mut self, pid: u64) -> bool {
        if !self.seen_any || pid > self.last {
            if self.seen_any {
                // 清掉从上次最大号到新号之间滑出窗口的位
                let from = self.last + 1;
                let span = (pid - self.last).min(WINDOW_BITS);
                for p in from..from + span {
                    let (w, m) = self.bit(p);
                    *w &= !m;
                }
            } else {
                self.bits = Default::default();
            }
            self.seen_any = true;
            self.last = pid;
            let (w, m) = self.bit(pid);
            *w |= m;
            return true;
        }
        if self.last - pid >= WINDOW_BITS {
            return false;
        }
        let (w, m) = self.bit(pid);
        if *w & m != 0 {
            return false;
        }
        *w |= m;
        true
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn salt_filter() {
        let f = SaltFilter::new();
        assert!(f.check_and_add(b"a"));
        assert!(!f.check_and_add(b"a"));
        assert!(f.check_and_add(b"b"));
    }

    #[test]
    fn salt_bloom_grows_and_expires() {
        let f = SaltBloom::new(Duration::from_millis(200), 4, 16);
        // 哈希种子随机、块很小：允许偶发误报（见过判定），但绝大多数应判为新
        let fresh = (0u32..40).filter(|i| f.check(&i.to_be_bytes())).count();
        assert!(fresh >= 36, "{fresh}");
        // 块 4+8+16+16 > 2×16：最老的块已丢，最近的仍在
        assert!(!f.check(&39u32.to_be_bytes()));
        {
            let g = f.inner.lock().unwrap();
            assert!(g.cur.iter().map(|b| b.cap).sum::<usize>() <= 32);
        }
        std::thread::sleep(Duration::from_millis(250));
        // 换一代后上一代仍在
        assert!(!f.check(&39u32.to_be_bytes()));
        std::thread::sleep(Duration::from_millis(450));
        // 整整两代没写：全丢
        assert!(f.check(&39u32.to_be_bytes()));
    }

    #[test]
    fn window() {
        let mut w = SlidingWindow::default();
        assert!(w.accept(0));
        assert!(!w.accept(0));
        assert!(w.accept(5));
        assert!(w.accept(3));
        assert!(!w.accept(3));
        assert!(w.accept(5000));
        assert!(!w.accept(5));
        assert!(w.accept(4999));
        assert!(!w.accept(4999));
        assert!(w.accept(5000 + 2 * WINDOW_BITS));
        assert!(!w.accept(5000));
    }
}
