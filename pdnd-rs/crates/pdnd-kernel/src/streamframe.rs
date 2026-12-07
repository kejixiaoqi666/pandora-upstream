//! Fless / Fraw 子流里的逐目标确认、数据分帧与方向 FIN，同 Go 版 `internal/streamframe`：
//!
//! - 目标确认：服务端在拨通目标后发 `[版本=1][状态]`（0 成功、1 拒绝）；
//! - 之后两个方向各自发 `[kind][长度 u16 大端][载荷]`：kind=1 是 1–16384 字节数据，
//!   kind=0 且长度 0 是本方向的 FIN；别的 kind、长度都不合法；
//! - 底层在 FIN 之前结束算截断，不算正常结束。

/// 单帧载荷上限。
pub(crate) const MAX_PAYLOAD: usize = 16384;
/// 目标已确认。
pub(crate) const ACCEPTED: [u8; 2] = [1, 0];
/// 目标被拒绝（不带原因）。
pub(crate) const REFUSED: [u8; 2] = [1, 1];
/// 本方向结束。
pub(crate) const FIN: [u8; 3] = [0, 0, 0];

/// 把数据切成数据帧接在 `out` 后面。
pub(crate) fn encode(data: &[u8], out: &mut Vec<u8>) {
    for part in data.chunks(MAX_PAYLOAD) {
        out.push(1);
        out.extend_from_slice(&u16::try_from(part.len()).unwrap_or(u16::MAX).to_be_bytes());
        out.extend_from_slice(part);
    }
}

/// 帧不合法（未知 kind、长度越界、FIN 之后还有数据）。
#[derive(Debug, PartialEq, Eq)]
pub(crate) struct Invalid;

/// 增量解帧：底层按任意大小的块到达。
#[derive(Default)]
pub(crate) struct Decoder {
    head: [u8; 3],
    have: usize,
    remaining: usize,
    fin: bool,
}

impl Decoder {
    /// 对方是否已发 FIN。
    pub(crate) fn finished(&self) -> bool {
        self.fin
    }

    /// 喂入一块，解出的载荷接在 `out` 后面；返回对方是否已发 FIN。
    pub(crate) fn feed(&mut self, mut input: &[u8], out: &mut Vec<u8>) -> Result<bool, Invalid> {
        while !input.is_empty() {
            if self.fin {
                return Err(Invalid);
            }
            if self.remaining > 0 {
                let n = self.remaining.min(input.len());
                out.extend_from_slice(&input[..n]);
                self.remaining -= n;
                input = &input[n..];
                continue;
            }
            let n = (3 - self.have).min(input.len());
            self.head[self.have..self.have + n].copy_from_slice(&input[..n]);
            self.have += n;
            input = &input[n..];
            if self.have < 3 {
                break;
            }
            self.have = 0;
            let len = usize::from(u16::from_be_bytes([self.head[1], self.head[2]]));
            match (self.head[0], len) {
                (0, 0) => self.fin = true,
                (1, 1..=MAX_PAYLOAD) => self.remaining = len,
                _ => return Err(Invalid),
            }
        }
        Ok(self.fin)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn roundtrip_in_pieces() {
        let data: Vec<u8> = (0..40000u32).map(|i| (i % 251) as u8).collect();
        let mut wire = Vec::new();
        encode(&data, &mut wire);
        // 40000 = 16384 + 16384 + 7232，三帧
        assert_eq!(wire.len(), data.len() + 9);
        assert_eq!(&wire[..3], [1, 0x40, 0]);
        wire.extend_from_slice(&FIN);
        for step in [1usize, 2, 3, 7, 4096, wire.len()] {
            let mut d = Decoder::default();
            let mut out = Vec::new();
            let mut fin = false;
            for part in wire.chunks(step) {
                fin = d.feed(part, &mut out).unwrap();
            }
            assert!(fin && d.finished(), "step {step}");
            assert_eq!(out, data, "step {step}");
        }
    }

    #[test]
    fn rejects_bad_frames() {
        let bad: [&[u8]; 6] = [
            &[2, 0, 1, 0],    // 未知 kind
            &[1, 0, 0],       // 数据帧长度 0
            &[0, 0, 1, 0],    // FIN 带长度
            &[1, 0x40, 1],    // 超过上限
            &[0, 0, 0, 1],    // FIN 之后还有字节
            &[0, 0, 0, 0, 0], // FIN 之后再来 FIN
        ];
        for b in bad {
            assert_eq!(
                Decoder::default().feed(b, &mut Vec::new()),
                Err(Invalid),
                "{b:?}"
            );
        }
        // 帧没读全不报错，等后续
        let mut d = Decoder::default();
        assert_eq!(d.feed(&[1, 0], &mut Vec::new()), Ok(false));
        assert!(!d.finished());
    }
}
