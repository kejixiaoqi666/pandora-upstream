//! mieru 段的填充（同上游 `pkg/protocol/padding.go`）。对端只按长度跳过，内容不校验；这里照上游的分布生成。
//! 会话段的尾填充按用户名固定二选一：一段可打印字符，或把整段的 0/1 比例往 0.325 调；
//! 数据段的前后填充是 0–255 字节随机数。

use std::sync::OnceLock;

use rand::{Rng, RngCore};
use sha2::{Digest, Sha256};

/// 流承载下填充的上限；包承载另按 MTU 余量再收紧。
pub(crate) const MAX_LEN: usize = 255;
/// 上游版本号（用户名对应哪种填充策略与它一起哈希）。
const UPSTREAM_VERSION: &str = "3.38.2";
const TARGET_PROBABILITY: f64 = 0.325;

/// 偏向小值的 [0, n) 随机数（上游 `rng.Intn`）。
pub(crate) fn intn(n: usize) -> usize {
    let mut r = rand::rng();
    let base: f64 = r.random();
    let v = r.random_range(0..=n) as f64 * (base * base * base).sqrt();
    (v as usize).min(n.saturating_sub(1))
}

/// 连续可打印字符的最短长度：24 加一个本进程固定的 0–16（上游按主机名固定）。
fn min_ascii_len() -> usize {
    static N: OnceLock<usize> = OnceLock::new();
    *N.get_or_init(|| 24 + rand::rng().random_range(0..17))
}

/// 会话段尾填充的策略。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum Strategy {
    Ascii,
    Entropy,
}

impl Strategy {
    /// 同一用户名固定用同一种（上游 `rng.FixedIntV(2, 用户名)`）。
    pub(crate) fn of(user: &str) -> Self {
        let mut d: [u8; 32] = Sha256::digest(format!("{user} {UPSTREAM_VERSION}")).into();
        d[0] &= 0x7f;
        if u32::from_be_bytes([d[0], d[1], d[2], d[3]]) % 2 == 0 {
            Self::Ascii
        } else {
            Self::Entropy
        }
    }
}

fn printable(b: &mut [u8]) {
    let mut r = rand::rng();
    for x in b {
        if !(0x20..=0x7e).contains(x) {
            let low = *x & 0x7f;
            *x = if (0x20..=0x7e).contains(&low) {
                low
            } else {
                r.random_range(0x20..=0x7e)
            };
        }
    }
}

/// 会话段的尾填充；`existing` 是这一段已有的字节数（nonce、元数据、标签与负载）。
pub(crate) fn session(strategy: Strategy, existing: usize) -> Vec<u8> {
    session_within(strategy, existing, MAX_LEN)
}

/// 同 [`session`]，长度不超过 `max`。
pub(crate) fn session_within(strategy: Strategy, existing: usize, max: usize) -> Vec<u8> {
    let max = max.min(MAX_LEN);
    if max == 0 {
        return Vec::new();
    }
    let mut r = rand::rng();
    match strategy {
        Strategy::Ascii => {
            let min = min_ascii_len().min(max);
            let len = intn(max - min + 1) + min;
            let mut p = vec![0u8; len];
            r.fill_bytes(&mut p);
            let begin = if len > min {
                r.random_range(0..len - min)
            } else {
                0
            };
            printable(&mut p[begin..begin + min]);
            p
        }
        Strategy::Entropy => {
            // 已有部分是密文，按均匀随机估：取一份同样长的随机数来数位
            let mut sample = vec![0u8; existing];
            r.fill_bytes(&mut sample);
            let ones: usize = sample.iter().map(|b| b.count_ones() as usize).sum();
            let bits = existing * 8;
            let (lower_is_one, lower) = if ones < bits - ones {
                (true, ones)
            } else {
                (false, bits - ones)
            };
            let min_bits = (lower as f64 / TARGET_PROBABILITY - bits as f64).max(0.0) as usize;
            let min_bytes = min_bits.div_ceil(8);
            let len = if min_bytes >= max {
                max
            } else {
                intn(max - min_bytes + 1) + min_bytes
            };
            if len == 0 {
                return Vec::new();
            }
            let want = ((existing + len) as f64 * 8.0 * TARGET_PROBABILITY) as usize;
            let flip = want.saturating_sub(lower).min(len * 8);
            let mut p = vec![if lower_is_one { 0 } else { 0xff }; len];
            for _ in 0..flip {
                let j = r.random_range(0..len * 8);
                if lower_is_one {
                    p[j / 8] |= 1 << (j % 8);
                } else {
                    p[j / 8] &= !(1 << (j % 8));
                }
            }
            p
        }
    }
}

/// 数据段的前 / 后填充：0–255 字节随机数。
pub(crate) fn data() -> Vec<u8> {
    data_within(MAX_LEN)
}

/// 同 [`data`]，长度不超过 `max`。
pub(crate) fn data_within(max: usize) -> Vec<u8> {
    let mut p = vec![0u8; intn(max.min(MAX_LEN) + 1)];
    rand::rng().fill_bytes(&mut p);
    p
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn lengths_in_range() {
        for _ in 0..200 {
            assert!(intn(1) == 0);
            assert!(intn(256) < 256);
            assert!(data().len() <= MAX_LEN);
            let a = session(Strategy::Ascii, 72);
            assert!((24..=MAX_LEN).contains(&a.len()));
            // 至少有一段连续 24 个可打印字符
            let run = a
                .split(|b| !(0x20..=0x7e).contains(b))
                .map(<[u8]>::len)
                .max()
                .unwrap_or(0);
            assert!(run >= 24, "{run}");
            let e = session(Strategy::Entropy, 72);
            assert!(e.len() <= MAX_LEN);
        }
        for max in [0, 1, 7, 40] {
            for _ in 0..50 {
                assert!(session_within(Strategy::Ascii, 72, max).len() <= max);
                assert!(session_within(Strategy::Entropy, 72, max).len() <= max);
                assert!(data_within(max).len() <= max);
            }
        }
        assert_eq!(Strategy::of("u1"), Strategy::of("u1"));
    }
}
