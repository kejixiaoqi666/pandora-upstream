//! mieru 段的 32 字节元数据（同上游 `pkg/protocol/metadata.go`）与低熵负载解码。
//!
//! 会话类（开 / 关会话）：`类型 | 0 | 时间戳(4) | 会话号(4) | 序号(4) | 状态 | 负载长(2) | 尾填充长 | 0…`
//! 数据 / 确认类：`类型 | 低熵模式 | 时间戳(4) | 会话号(4) | 序号(4) | 待确认序号(4) | 窗口(2) | 分片 | 前填充长 |
//! 负载长(2) | 尾填充长 | 低熵掩码(4) | 原负载长(2) | 掩码旋转`
//! 时间戳是 unix 分钟，接收方要求与本机相差不超过 1。

pub(crate) const META_LEN: usize = 32;

pub(crate) const OPEN_REQ: u8 = 2;
pub(crate) const OPEN_RESP: u8 = 3;
pub(crate) const CLOSE_REQ: u8 = 4;
pub(crate) const CLOSE_RESP: u8 = 5;
pub(crate) const DATA_C2S: u8 = 6;
pub(crate) const DATA_S2C: u8 = 7;
pub(crate) const ACK_C2S: u8 = 8;
pub(crate) const ACK_S2C: u8 = 9;
pub(crate) const DATA_C2S_LE: u8 = 10;

/// 开会话段可带的负载上限。
pub(crate) const MAX_OPEN_PAYLOAD: usize = 1024;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub(crate) struct SessionMeta {
    pub(crate) proto: u8,
    pub(crate) sid: u32,
    pub(crate) seq: u32,
    pub(crate) status: u8,
    pub(crate) payload_len: u16,
    pub(crate) suffix_len: u8,
}

/// 低熵数据段的编码参数。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) struct LowEntropy {
    mode: u8,
    mask: u32,
    extracted_len: u16,
    rotation: u8,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub(crate) struct DataMeta {
    pub(crate) proto: u8,
    pub(crate) sid: u32,
    pub(crate) seq: u32,
    pub(crate) unack: u32,
    pub(crate) window: u16,
    pub(crate) fragment: u8,
    pub(crate) prefix_len: u8,
    /// 线上负载长度（不含标签；低熵时是编码后的长度）。
    pub(crate) payload_len: u16,
    pub(crate) suffix_len: u8,
    pub(crate) low_entropy: Option<LowEntropy>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum Meta {
    Session(SessionMeta),
    Data(DataMeta),
}

fn be16(b: &[u8], at: usize) -> u16 {
    u16::from_be_bytes([b[at], b[at + 1]])
}

fn be32(b: &[u8], at: usize) -> u32 {
    u32::from_be_bytes([b[at], b[at + 1], b[at + 2], b[at + 3]])
}

pub(crate) fn minutes(unix: u64) -> u32 {
    (unix / 60) as u32
}

impl Meta {
    /// 解析并校验；`unix` 是本机当前秒。
    pub(crate) fn parse(b: &[u8; META_LEN], unix: u64) -> Option<Self> {
        if minutes(unix).abs_diff(be32(b, 2)) > 1 {
            return None;
        }
        match b[0] {
            OPEN_REQ..=CLOSE_RESP => {
                let payload_len = be16(b, 15);
                if usize::from(payload_len) > MAX_OPEN_PAYLOAD {
                    return None;
                }
                Some(Self::Session(SessionMeta {
                    proto: b[0],
                    sid: be32(b, 6),
                    seq: be32(b, 10),
                    status: b[14],
                    payload_len,
                    suffix_len: b[17],
                }))
            }
            DATA_C2S..=11 => {
                let payload_len = be16(b, 22);
                let low_entropy = if b[0] >= DATA_C2S_LE {
                    let le = LowEntropy {
                        mode: b[1],
                        mask: be32(b, 25),
                        extracted_len: be16(b, 29),
                        rotation: b[31],
                    };
                    if le.encoded_len()? != payload_len {
                        return None;
                    }
                    Some(le)
                } else {
                    None
                };
                Some(Self::Data(DataMeta {
                    proto: b[0],
                    sid: be32(b, 6),
                    seq: be32(b, 10),
                    unack: be32(b, 14),
                    window: be16(b, 18),
                    fragment: b[20],
                    prefix_len: b[21],
                    payload_len,
                    suffix_len: b[24],
                    low_entropy,
                }))
            }
            _ => None,
        }
    }
}

impl SessionMeta {
    pub(crate) fn encode(&self, unix: u64) -> [u8; META_LEN] {
        let mut b = [0u8; META_LEN];
        b[0] = self.proto;
        b[2..6].copy_from_slice(&minutes(unix).to_be_bytes());
        b[6..10].copy_from_slice(&self.sid.to_be_bytes());
        b[10..14].copy_from_slice(&self.seq.to_be_bytes());
        b[14] = self.status;
        b[15..17].copy_from_slice(&self.payload_len.to_be_bytes());
        b[17] = self.suffix_len;
        b
    }
}

impl DataMeta {
    /// 只编码普通数据 / 确认段（服务端不发低熵段）。
    pub(crate) fn encode(&self, unix: u64) -> [u8; META_LEN] {
        let mut b = [0u8; META_LEN];
        b[0] = self.proto;
        b[2..6].copy_from_slice(&minutes(unix).to_be_bytes());
        b[6..10].copy_from_slice(&self.sid.to_be_bytes());
        b[10..14].copy_from_slice(&self.seq.to_be_bytes());
        b[14..18].copy_from_slice(&self.unack.to_be_bytes());
        b[18..20].copy_from_slice(&self.window.to_be_bytes());
        b[20] = self.fragment;
        b[21] = self.prefix_len;
        b[22..24].copy_from_slice(&self.payload_len.to_be_bytes());
        b[24] = self.suffix_len;
        b
    }
}

const CHUNK: usize = 8;

/// 把 `x` 的低位依次放到 `mask` 为 1 的位上。
fn pdep(mut x: u64, mut mask: u64) -> u64 {
    let mut out = 0;
    while mask != 0 {
        let bit = mask & mask.wrapping_neg();
        if x & 1 == 1 {
            out |= bit;
        }
        x >>= 1;
        mask ^= bit;
    }
    out
}

/// 把 `x` 在 `mask` 为 1 的位上的值依次收到低位。
fn pext(x: u64, mut mask: u64) -> u64 {
    let mut out = 0;
    let mut k = 0;
    while mask != 0 {
        let bit = mask & mask.wrapping_neg();
        if x & bit != 0 {
            out |= 1 << k;
        }
        k += 1;
        mask ^= bit;
    }
    out
}

fn low_bits(n: usize) -> u64 {
    if n >= 64 { u64::MAX } else { (1u64 << n) - 1 }
}

impl LowEntropy {
    /// 每块 8 字节里的原始字节数（模式 1–4 对应 4 / 5 / 6 / 7）。
    fn source_per_chunk(&self) -> Option<usize> {
        (1..=4)
            .contains(&self.mode)
            .then(|| 3 + usize::from(self.mode))
    }

    fn rotation_ok(&self) -> bool {
        self.rotation <= 15 || self.rotation % 16 == 0
    }

    /// 校验参数并算出编码后的长度。
    fn encoded_len(&self) -> Option<u16> {
        let per = self.source_per_chunk()?;
        if self.mask.count_ones() as usize != per * 4 || !self.rotation_ok() {
            return None;
        }
        let n = usize::from(self.extracted_len);
        if n == 0 {
            return None;
        }
        u16::try_from(n.div_ceil(per) * CHUNK).ok()
    }

    pub(crate) fn extracted_len(&self) -> usize {
        usize::from(self.extracted_len)
    }

    fn chunk_mask(&self, index: usize) -> u64 {
        let initial = u64::from(self.mask) << 32 | u64::from(self.mask);
        if self.rotation == 0 || index == 0 {
            return initial;
        }
        let i = (index % 64) as u32;
        if self.rotation <= 15 {
            initial.rotate_right(i * u32::from(self.rotation))
        } else {
            initial.rotate_left(i * u32::from(self.rotation / 16))
        }
    }

    /// 把线上的编码密文还原成原密文（长度 `extracted_len`）；填充位不一致时拒绝。
    pub(crate) fn decode(&self, encoded: &[u8]) -> Option<Vec<u8>> {
        let per = self.source_per_chunk()?;
        if encoded.len() != usize::from(self.encoded_len()?) {
            return None;
        }
        let total = self.extracted_len();
        let mut out = vec![0u8; total];
        let mut pad_one = false;
        for (index, at) in (0..total).step_by(per).enumerate() {
            let n = per.min(total - at);
            let chunk = u64::from_be_bytes(encoded[index * CHUNK..][..CHUNK].try_into().ok()?);
            let mask = self.chunk_mask(index);
            let pad_mask = !pdep(low_bits(n * 8), mask);
            let pad = chunk & pad_mask;
            if index == 0 {
                pad_one = match pad {
                    0 => false,
                    p if p == pad_mask => true,
                    _ => return None,
                };
            } else if pad != if pad_one { pad_mask } else { 0 } {
                return None;
            }
            let src = pext(chunk, mask).to_be_bytes();
            out[at..at + n].copy_from_slice(&src[CHUNK - n..]);
        }
        Some(out)
    }

    #[cfg(test)]
    pub(crate) fn new(mode: u8, mask: u32, extracted_len: u16, rotation: u8) -> Self {
        Self {
            mode,
            mask,
            extracted_len,
            rotation,
        }
    }

    /// 测试用：按同一规则编码。
    #[cfg(test)]
    pub(crate) fn encode(&self, src: &[u8], pad_one: bool) -> Vec<u8> {
        let per = self.source_per_chunk().unwrap();
        let mut out = Vec::new();
        for (index, part) in src.chunks(per).enumerate() {
            let mut scratch = [0u8; CHUNK];
            scratch[CHUNK - part.len()..].copy_from_slice(part);
            let mask = self.chunk_mask(index);
            let mut chunk = pdep(u64::from_be_bytes(scratch), mask);
            if pad_one {
                chunk |= !pdep(low_bits(part.len() * 8), mask);
            }
            out.extend_from_slice(&chunk.to_be_bytes());
        }
        out
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn session_roundtrip_and_timestamp() {
        let m = SessionMeta {
            proto: OPEN_REQ,
            sid: 0x0102_0304,
            seq: 7,
            status: 0,
            payload_len: 1024,
            suffix_len: 200,
        };
        let now = 1_700_000_000;
        let b = m.encode(now);
        assert_eq!(Meta::parse(&b, now), Some(Meta::Session(m)));
        assert!(Meta::parse(&b, now + 60).is_some());
        assert!(Meta::parse(&b, now + 180).is_none());
        assert!(Meta::parse(&b, now - 180).is_none());
        let mut big = m;
        big.payload_len = 1025;
        assert!(Meta::parse(&big.encode(now), now).is_none());
        let mut bad = b;
        bad[0] = 0;
        assert!(Meta::parse(&bad, now).is_none());
    }

    #[test]
    fn data_roundtrip() {
        let m = DataMeta {
            proto: DATA_C2S,
            sid: 9,
            seq: 3,
            unack: 2,
            window: 4096,
            fragment: 1,
            prefix_len: 5,
            payload_len: 32768,
            suffix_len: 6,
            low_entropy: None,
        };
        let now = 1_700_000_000;
        assert_eq!(Meta::parse(&m.encode(now), now), Some(Meta::Data(m)));
    }

    #[test]
    fn pdep_pext_inverse() {
        let mask = 0xf0f0_1234_8765_0f0f_u64;
        let x = 0x1234_5678_u64 & low_bits(mask.count_ones() as usize);
        assert_eq!(pext(pdep(x, mask), mask), x);
        assert_eq!(pdep(0b101, 0b1_1010), 0b1_0010);
        assert_eq!(pext(0b1_0010, 0b1_1010), 0b101);
    }

    #[test]
    fn low_entropy_roundtrip() {
        let src: Vec<u8> = (0..37u8)
            .map(|i| i.wrapping_mul(37).wrapping_add(11))
            .collect();
        for (mode, mask) in [
            (1u8, 0x0f0f_0f0fu32),
            (2, 0x0f0f_0fff),
            (3, 0x0fff_0fff),
            (4, 0x0fff_ffff),
        ] {
            for rotation in [0u8, 1, 15, 16, 240] {
                for pad_one in [false, true] {
                    let le = LowEntropy::new(mode, mask, src.len() as u16, rotation);
                    let enc = le.encode(&src, pad_one);
                    assert_eq!(enc.len(), usize::from(le.encoded_len().unwrap()));
                    assert_eq!(
                        le.decode(&enc).as_deref(),
                        Some(&src[..]),
                        "{mode} {rotation}"
                    );
                }
            }
        }
        // 掩码 1 的个数不对、旋转值不合法、长度不符都拒绝
        assert!(LowEntropy::new(1, 0xff, 8, 0).encoded_len().is_none());
        assert!(
            LowEntropy::new(1, 0x0f0f_0f0f, 8, 17)
                .encoded_len()
                .is_none()
        );
        assert!(
            LowEntropy::new(5, 0x0f0f_0f0f, 8, 0)
                .encoded_len()
                .is_none()
        );
        let le = LowEntropy::new(1, 0x0f0f_0f0f, 8, 0);
        assert!(le.decode(&[0u8; 8]).is_none());
        // 填充位混杂
        let mut enc = LowEntropy::new(1, 0x0f0f_0f0f, 3, 0).encode(&[1, 2, 3], false);
        enc[0] |= 0x80;
        assert!(LowEntropy::new(1, 0x0f0f_0f0f, 3, 0).decode(&enc).is_none());
    }
}
