//! HY3 的 fec：代理 UDP 的 DATAGRAM 分组异或校验（线格式同 Go 版 `hy3wire/fec.go`）。
//!
//! 协商之后，这个方向上的每个 DATAGRAM 前面加 4 字节头：`组号 u16 ‖ 序号 u8 ‖ 组内数据包数 u8`。
//! - 数据包：序号 0..k-1，数据包数写 0（发的时候还不知道这组最后有几个）。
//! - 校验包：序号 0xFF，数据包数写实际个数 n，内容是本组每个数据包「长度 u16 ‖ 数据」按最长者补零后逐字节异或。
//!
//! 组内丢 1 个数据包时，收到的 n−1 个与校验包异或就是丢的那个。数据包到了就交，不等组满；
//! 组满（k 个）立即发校验包，组没满但 [`FLUSH_AFTER`] 内没有新包也发（突发结束时的尾包也有保护）。

use std::sync::{Arc, Mutex, Weak};
use std::time::Duration;

use bytes::Bytes;

pub(crate) const HEADER: &str = "hysteria-fec";
const HEADER_LEN: usize = 4;
/// 开 fec 后单个 DATAGRAM 可用负载的减少量：数据包头 4 字节，校验包还多 2 字节长度。
pub(crate) const OVERHEAD: usize = HEADER_LEN + 2;
const PARITY_IDX: u8 = 0xFF;
const MIN_GROUP: usize = 2;
const MAX_GROUP: usize = 32;
const DEFAULT_GROUP: usize = 8;
const FLUSH_AFTER: Duration = Duration::from_millis(20);
/// 单个 DATAGRAM 的上限（够装下任何路径 MTU 的包）。
const MAX_DATAGRAM: usize = 1500;
const ACC: usize = MAX_DATAGRAM + 2;
/// 收端同时跟踪的组数。
const RING: usize = 16;

/// 读认证头里的组大小 `k=N`：缺省 8，超界夹到 2–32。
pub(crate) fn parse_param(v: &str) -> usize {
    v.trim()
        .strip_prefix("k=")
        .and_then(|n| n.parse::<i64>().ok())
        .map_or(DEFAULT_GROUP, |n| {
            n.clamp(MIN_GROUP as i64, MAX_GROUP as i64) as usize
        })
}

pub(crate) fn format_param(k: usize) -> String {
    format!("k={k}")
}

fn xor_into(dst: &mut [u8], src: &[u8]) {
    for (d, s) in dst.iter_mut().zip(src) {
        *d ^= s;
    }
}

/// 发送出口的结果：连接没了、或这个包超过当前能发的大小。
#[derive(Debug, PartialEq, Eq, Clone, Copy)]
pub(crate) enum SendError {
    TooLarge,
    Lost,
    /// 其余（对端不收 DATAGRAM 等）：丢这个包，连接照旧。
    Other,
}

type Sink = Box<dyn Fn(Bytes) -> Result<(), SendError> + Send + Sync>;

struct EncState {
    group: u16,
    n: usize,
    max_len: usize,
    parity: Box<[u8; ACC]>,
    closed: bool,
}

/// 一个方向的发端，可并发调用：发送在锁内，保证数据包与校验包的顺序和组号一致。
pub(crate) struct Encoder {
    k: usize,
    sink: Sink,
    st: Mutex<EncState>,
}

impl Encoder {
    pub(crate) fn new(k: usize, sink: Sink) -> Arc<Self> {
        Arc::new(Self {
            k: k.clamp(MIN_GROUP, MAX_GROUP),
            sink,
            st: Mutex::new(EncState {
                group: 0,
                n: 0,
                max_len: 0,
                parity: Box::new([0; ACC]),
                closed: false,
            }),
        })
    }

    /// 发一个数据包；组满时紧接着发校验包。
    pub(crate) fn send(self: &Arc<Self>, payload: &[u8]) -> Result<(), SendError> {
        if payload.len() > MAX_DATAGRAM - OVERHEAD {
            return Err(SendError::TooLarge);
        }
        let mut st = crate::lock(&self.st);
        if st.closed {
            return Err(SendError::Lost);
        }
        if st.n == 0 {
            self.arm_flush(st.group);
        }
        let mut framed = Vec::with_capacity(HEADER_LEN + payload.len());
        framed.extend_from_slice(&st.group.to_be_bytes());
        framed.extend_from_slice(&[st.n as u8, 0]);
        framed.extend_from_slice(payload);
        // 校验累加的是「长度 ‖ 数据」，长度在前，恢复时才知道补了多少零
        xor_into(&mut st.parity[..2], &(payload.len() as u16).to_be_bytes());
        xor_into(&mut st.parity[2..], payload);
        st.max_len = st.max_len.max(payload.len());
        st.n += 1;
        (self.sink)(framed.into())?;
        if st.n >= self.k {
            return self.emit_parity(&mut st);
        }
        Ok(())
    }

    /// 组没满也要在 [`FLUSH_AFTER`] 后补发校验包；到点时组已经换了就什么都不做。
    fn arm_flush(self: &Arc<Self>, group: u16) {
        let weak: Weak<Self> = Arc::downgrade(self);
        tokio::spawn(async move {
            tokio::time::sleep(FLUSH_AFTER).await;
            let Some(e) = weak.upgrade() else { return };
            let mut st = crate::lock(&e.st);
            if !st.closed && st.n > 0 && st.group == group {
                let _ = e.emit_parity(&mut st);
            }
        });
    }

    fn emit_parity(&self, st: &mut EncState) -> Result<(), SendError> {
        let size = 2 + st.max_len;
        let mut out = Vec::with_capacity(HEADER_LEN + size);
        out.extend_from_slice(&st.group.to_be_bytes());
        out.extend_from_slice(&[PARITY_IDX, st.n as u8]);
        out.extend_from_slice(&st.parity[..size]);
        st.parity[..size].fill(0);
        st.group = st.group.wrapping_add(1);
        (st.n, st.max_len) = (0, 0);
        (self.sink)(out.into())
    }

    /// 连接结束时调：之后的发送报连接已断，补发计时到点也不再发。
    pub(crate) fn close(&self) {
        crate::lock(&self.st).closed = true;
    }
}

struct Group {
    used: bool,
    id: u16,
    seen: u64,
    got: usize,
    count: usize,
    parity: bool,
    done: bool,
    acc: [u8; ACC],
    acc_len: usize,
}

/// 一个方向的收端，只在连接的收包任务里用。
pub(crate) struct Decoder {
    groups: Box<[Group]>,
    /// 靠校验包恢复出来的包数（诊断与测试用）。
    pub(crate) recovered: u64,
}

/// 头不对：按 Go 版口径关连接。
#[derive(Debug, PartialEq, Eq)]
pub(crate) struct Malformed;

impl Decoder {
    pub(crate) fn new() -> Self {
        let groups = (0..RING)
            .map(|_| Group {
                used: false,
                id: 0,
                seen: 0,
                got: 0,
                count: 0,
                parity: false,
                done: false,
                acc: [0; ACC],
                acc_len: 0,
            })
            .collect();
        Self {
            groups,
            recovered: 0,
        }
    }

    /// 收一个带 fec 头的 DATAGRAM，把可交付的数据包逐个交给 `deliver`：通常是它自己，恢复时多交一个。
    pub(crate) fn feed(
        &mut self,
        datagram: &[u8],
        mut deliver: impl FnMut(&[u8]),
    ) -> Result<(), Malformed> {
        if datagram.len() < HEADER_LEN {
            return Err(Malformed);
        }
        let id = u16::from_be_bytes([datagram[0], datagram[1]]);
        let (idx, count) = (datagram[2], datagram[3] as usize);
        let body = &datagram[HEADER_LEN..];
        let g = &mut self.groups[id as usize % RING];
        if !g.used || g.id != id {
            (g.used, g.id, g.seen, g.got, g.count) = (true, id, 0, 0, 0);
            (g.parity, g.done, g.acc_len) = (false, false, 0);
            g.acc.fill(0);
        }
        if idx == PARITY_IDX {
            if g.parity || count == 0 || count > MAX_GROUP || body.len() > ACC {
                return Err(Malformed);
            }
            (g.parity, g.count) = (true, count);
            xor_into(&mut g.acc, body);
            g.acc_len = g.acc_len.max(body.len());
        } else {
            if idx as usize >= MAX_GROUP || body.len() + 2 > ACC {
                return Err(Malformed);
            }
            if g.seen & (1 << idx) != 0 {
                return Ok(());
            }
            g.seen |= 1 << idx;
            g.got += 1;
            deliver(body);
            if g.done {
                return Ok(());
            }
            xor_into(&mut g.acc[..2], &(body.len() as u16).to_be_bytes());
            xor_into(&mut g.acc[2..], body);
            g.acc_len = g.acc_len.max(2 + body.len());
        }
        // 校验包到了、组内正好缺一个数据包时，累加值就是缺的那个；
        // 恢复后把它的序号记为已见，原包晚到也不会再交一次
        if g.done || !g.parity {
            return Ok(());
        }
        if g.got >= g.count {
            g.done = true;
            return Ok(());
        }
        if g.got != g.count - 1 {
            return Ok(());
        }
        g.done = true;
        let size = u16::from_be_bytes([g.acc[0], g.acc[1]]) as usize;
        let Some(missing) = (0..g.count).find(|i| g.seen & (1 << i) == 0) else {
            return Ok(());
        };
        if size + 2 > g.acc_len {
            return Ok(());
        }
        g.seen |= 1 << missing;
        self.recovered += 1;
        deliver(&g.acc[2..2 + size]);
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    /// 发端接到一个收集器上，返回发出去的全部 DATAGRAM。
    fn collect(k: usize) -> (Arc<Encoder>, Arc<Mutex<Vec<Bytes>>>) {
        let out = Arc::new(Mutex::new(Vec::new()));
        let o = out.clone();
        let e = Encoder::new(
            k,
            Box::new(move |b| {
                o.lock().unwrap().push(b);
                Ok(())
            }),
        );
        (e, out)
    }

    fn feed_all(d: &mut Decoder, frames: &[Bytes]) -> Vec<Vec<u8>> {
        let mut got = Vec::new();
        for f in frames {
            d.feed(f, |p| got.push(p.to_vec())).unwrap();
        }
        got
    }

    #[test]
    fn param() {
        assert_eq!(parse_param(""), 8);
        assert_eq!(parse_param(" k=4 "), 4);
        assert_eq!(parse_param("k=1"), 2);
        assert_eq!(parse_param("k=999"), 32);
        assert_eq!(parse_param("k=x"), 8);
        assert_eq!(format_param(8), "k=8");
    }

    #[tokio::test]
    async fn recovers_one_loss_per_group() {
        let (e, out) = collect(4);
        let pkts: Vec<Vec<u8>> = (0..8u8)
            .map(|i| vec![i + 1; 10 + i as usize * 37])
            .collect();
        for p in &pkts {
            e.send(p).unwrap();
        }
        let frames = out.lock().unwrap().clone();
        // 每 4 个数据包跟一个校验包
        assert_eq!(frames.len(), 10);
        assert_eq!(&frames[4][..4], [0, 0, 0xFF, 4]);
        assert_eq!(&frames[5][..4], [0, 1, 0, 0]);
        // 每组各丢一个不同位置的数据包（含最长的那个）
        for (a, b) in [(0usize, 8usize), (3, 5), (2, 6)] {
            let kept: Vec<Bytes> = frames
                .iter()
                .enumerate()
                .filter(|(i, _)| *i != a && *i != b)
                .map(|(_, f)| f.clone())
                .collect();
            let mut d = Decoder::new();
            let mut got = feed_all(&mut d, &kept);
            assert_eq!(d.recovered, 2);
            got.sort();
            let mut want = pkts.clone();
            want.sort();
            assert_eq!(got, want);
        }
        // 不丢包：不恢复、不重复交
        let mut d = Decoder::new();
        assert_eq!(feed_all(&mut d, &frames), pkts);
        assert_eq!(d.recovered, 0);
        // 丢两个救不回来；重复的包与晚到的原包不再交
        let mut d = Decoder::new();
        let got = feed_all(
            &mut d,
            &[
                frames[0].clone(),
                frames[0].clone(),
                frames[1].clone(),
                frames[4].clone(),
            ],
        );
        assert_eq!((got.len(), d.recovered), (2, 0));
        let mut d = Decoder::new();
        let mut kept = frames[1..5].to_vec();
        kept.push(frames[0].clone());
        assert_eq!((feed_all(&mut d, &kept).len(), d.recovered), (4, 1));
    }

    #[tokio::test(start_paused = true)]
    async fn flushes_partial_group_and_rejects_bad_input() {
        let (e, out) = collect(8);
        e.send(b"tail-1").unwrap();
        e.send(b"tail-22").unwrap();
        assert_eq!(out.lock().unwrap().len(), 2);
        tokio::time::sleep(FLUSH_AFTER * 2).await;
        let frames = out.lock().unwrap().clone();
        assert_eq!(frames.len(), 3);
        assert_eq!(&frames[2][..4], [0, 0, 0xFF, 2]);
        let mut d = Decoder::new();
        let got = feed_all(&mut d, &[frames[1].clone(), frames[2].clone()]);
        assert_eq!(got, [b"tail-22".to_vec(), b"tail-1".to_vec()]);
        // 下一组用新组号
        e.send(b"next").unwrap();
        assert_eq!(&out.lock().unwrap()[3][..4], [0, 1, 0, 0]);
        // 过大、关闭后
        assert_eq!(
            e.send(&[0; MAX_DATAGRAM - OVERHEAD + 1]),
            Err(SendError::TooLarge)
        );
        e.close();
        assert_eq!(e.send(b"x"), Err(SendError::Lost));
        // 收端：头不全、序号越界、校验包个数为 0、同组第二个校验包
        let mut d = Decoder::new();
        assert_eq!(d.feed(&[0, 0, 0], |_| ()), Err(Malformed));
        assert_eq!(d.feed(&[0, 0, 32, 0, 1], |_| ()), Err(Malformed));
        assert_eq!(d.feed(&[0, 0, 0xFF, 0, 1], |_| ()), Err(Malformed));
        d.feed(&[0, 1, 0xFF, 2, 0, 0], |_| ()).unwrap();
        assert_eq!(d.feed(&[0, 1, 0xFF, 2, 0, 0], |_| ()), Err(Malformed));
    }
}
