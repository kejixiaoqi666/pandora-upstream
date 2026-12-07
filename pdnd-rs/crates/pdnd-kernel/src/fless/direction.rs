//! Fless 非对称模式的线格式与下行回放窗口，同 Go 版 `flesswire/direction_{ticket,frame,window}.go`。
//!
//! - 方向票据：每条物理路径（上行或下行）开头发 114 字节票据 + 8 字节续传位置，服务端回 `[1, 状态]`；
//! - 方向帧：`[kind][offset u64][len u16][payload]`，数据带逻辑流里的绝对位置，换下行后按位置续传；
//! - 回放窗口：服务端下行发出去但还没被确认的数据留着，新下行接上时从客户端报的位置重发。

use std::collections::VecDeque;
use std::io;
use std::sync::{Arc, Mutex};

use hkdf::Hkdf;
use hmac::{Hmac, Mac};
use sha2::Sha256;
use tokio::io::{AsyncRead, AsyncReadExt};
use tokio::sync::Notify;

pub(crate) const UP: u8 = 1;
pub(crate) const DOWN: u8 = 2;
/// 票据长度：82 字节正文 + 32 字节 HMAC-SHA256。
pub(crate) const TICKET: usize = 114;
const BODY: usize = TICKET - 32;

pub(crate) const DATA: u8 = 1;
pub(crate) const ACK: u8 = 2;
pub(crate) const FIN: u8 = 3;
pub(crate) const FINACK: u8 = 4;
/// 一帧数据的上限。
pub(crate) const MAX_PAYLOAD: usize = 16384;

/// 一条逻辑流的回放窗口：字节数与记录数上限。
const WINDOW_BYTES: usize = 1 << 20;
const WINDOW_RECORDS: usize = 256;
/// 一个入站所有逻辑流合计的回放额度。
const OWNER_BYTES: usize = 32 << 20;

/// 票据里的声明。验过 MAC 之后还要由 owner 消费 nonce、核对方向与代次。
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) struct Claims {
    pub(crate) direction: u8,
    pub(crate) scope: [u8; 16],
    pub(crate) user: i64,
    pub(crate) session: [u8; 16],
    pub(crate) generation: u64,
    pub(crate) issued: i64,
    pub(crate) expires: i64,
    pub(crate) nonce: [u8; 16],
}

fn be64(b: &[u8]) -> u64 {
    u64::from_be_bytes(b.try_into().expect("8 字节"))
}

fn id16(b: &[u8]) -> [u8; 16] {
    b.try_into().expect("16 字节")
}

/// 只拆字段，不验 MAC（先拿用户号查口令）。
pub(crate) fn decode(wire: &[u8]) -> Option<Claims> {
    if wire.len() != TICKET || wire[0] != 1 {
        return None;
    }
    Some(Claims {
        direction: wire[1],
        scope: id16(&wire[2..18]),
        user: i64::try_from(be64(&wire[18..26])).ok()?,
        session: id16(&wire[26..42]),
        generation: u64::try_from(i64::try_from(be64(&wire[42..50])).ok()?).ok()?,
        issued: i64::try_from(be64(&wire[50..58])).ok()?,
        expires: i64::try_from(be64(&wire[58..66])).ok()?,
        nonce: id16(&wire[66..82]),
    })
}

fn valid(c: &Claims, now: i64) -> bool {
    (c.direction == UP || c.direction == DOWN)
        && c.scope != [0; 16]
        && c.session != [0; 16]
        && c.nonce != [0; 16]
        && c.user > 0
        && c.generation > 0
        && (c.direction != UP || c.generation == 1)
        && c.issued > 0
        && c.expires > c.issued
        && c.expires - c.issued <= 30
        && c.issued <= now.saturating_add(5)
        && c.expires > now
}

/// 密钥 = HKDF-SHA256(口令, salt = scope, info = 固定前缀 ‖ 方向)。
fn mac(password: &str, direction: u8, scope: &[u8; 16]) -> Option<Hmac<Sha256>> {
    if password.is_empty() {
        return None;
    }
    let mut info = b"pandora/fless/direction-key/v1\0".to_vec();
    info.push(direction);
    let mut key = [0u8; 32];
    Hkdf::<Sha256>::new(Some(scope), password.as_bytes())
        .expand(&info, &mut key)
        .ok()?;
    Hmac::<Sha256>::new_from_slice(&key).ok()
}

/// 验票：scope 相符、时效与字段合法、MAC 对得上。`now` 是 Unix 秒。
pub(crate) fn verify(wire: &[u8], password: &str, scope: &[u8; 16], now: i64) -> Option<Claims> {
    let c = decode(wire)?;
    if c.scope != *scope || !valid(&c, now) {
        return None;
    }
    let mut m = mac(password, c.direction, &c.scope)?;
    m.update(&wire[..BODY]);
    m.verify_slice(&wire[BODY..]).ok()?;
    Some(c)
}

/// 测试里的客户端一侧：签一张票。
#[cfg(test)]
pub(crate) fn encode(password: &str, c: &Claims) -> Vec<u8> {
    let mut wire = vec![0u8; TICKET];
    wire[0] = 1;
    wire[1] = c.direction;
    wire[2..18].copy_from_slice(&c.scope);
    wire[18..26].copy_from_slice(&(c.user as u64).to_be_bytes());
    wire[26..42].copy_from_slice(&c.session);
    wire[42..50].copy_from_slice(&c.generation.to_be_bytes());
    wire[50..58].copy_from_slice(&(c.issued as u64).to_be_bytes());
    wire[58..66].copy_from_slice(&(c.expires as u64).to_be_bytes());
    wire[66..82].copy_from_slice(&c.nonce);
    let mut m = mac(password, c.direction, &c.scope).expect("口令非空");
    m.update(&wire[..BODY]);
    let tag = m.finalize().into_bytes();
    wire[BODY..].copy_from_slice(&tag);
    wire
}

/// 一个方向帧。
#[derive(Debug, PartialEq, Eq)]
pub(crate) struct Frame {
    pub(crate) kind: u8,
    pub(crate) offset: u64,
    pub(crate) payload: Vec<u8>,
}

/// 把一帧接到 `out` 后面。
pub(crate) fn encode_frame(kind: u8, offset: u64, payload: &[u8], out: &mut Vec<u8>) {
    debug_assert!(payload.len() <= MAX_PAYLOAD);
    out.push(kind);
    out.extend_from_slice(&offset.to_be_bytes());
    out.extend_from_slice(&(payload.len() as u16).to_be_bytes());
    out.extend_from_slice(payload);
}

/// 方向路径上的失败：链路断了可以换路续接；帧或确认不合法必须结束整条逻辑流。
#[derive(Debug)]
pub(crate) enum Fault {
    Io,
    Bad,
    /// 逻辑流已经结束。
    Closed,
}

impl From<io::Error> for Fault {
    fn from(_: io::Error) -> Self {
        Fault::Io
    }
}

/// 带预读缓冲的读端（外壳握手可能多读了几个字节）。
pub(crate) struct Reader<R> {
    r: R,
    buf: Vec<u8>,
}

impl<R: AsyncRead + Unpin> Reader<R> {
    pub(crate) fn new(r: R, buf: Vec<u8>) -> Self {
        Self { r, buf }
    }

    pub(crate) fn get_mut(&mut self) -> &mut R {
        &mut self.r
    }

    /// 拆回底层流与还没消费的预读字节。
    pub(crate) fn into_parts(self) -> (R, Vec<u8>) {
        (self.r, self.buf)
    }

    /// 读满 n 字节。
    pub(crate) async fn exact(&mut self, n: usize) -> io::Result<Vec<u8>> {
        while self.buf.len() < n {
            let mut b = [0u8; 4096];
            let got = self.r.read(&mut b).await?;
            if got == 0 {
                return Err(io::ErrorKind::UnexpectedEof.into());
            }
            self.buf.extend_from_slice(&b[..got]);
        }
        Ok(self.buf.drain(..n).collect())
    }

    /// 读一帧；帧头不合法在分配载荷之前就拒绝。
    pub(crate) async fn frame(&mut self) -> Result<Frame, Fault> {
        let h = self.exact(11).await?;
        let (kind, offset) = (h[0], be64(&h[1..9]));
        let size = usize::from(u16::from_be_bytes([h[9], h[10]]));
        let ok = match kind {
            DATA => size > 0 && size <= MAX_PAYLOAD && offset.checked_add(size as u64).is_some(),
            ACK | FIN | FINACK => size == 0,
            _ => false,
        };
        if !ok {
            return Err(Fault::Bad);
        }
        let payload = self.exact(size).await?;
        Ok(Frame {
            kind,
            offset,
            payload,
        })
    }
}

/// 入站级的回放额度，所有逻辑流共用。
#[derive(Default)]
pub(crate) struct Budget {
    used: Mutex<usize>,
    notify: Notify,
}

impl Budget {
    fn reserve(&self, size: usize) -> bool {
        let mut used = self.used.lock().unwrap_or_else(|e| e.into_inner());
        if size > OWNER_BYTES - *used {
            return false;
        }
        *used += size;
        true
    }

    fn release(&self, size: usize) {
        if size == 0 {
            return;
        }
        *self.used.lock().unwrap_or_else(|e| e.into_inner()) -= size;
        self.notify.notify_waiters();
    }

    #[cfg(test)]
    pub(crate) fn used(&self) -> usize {
        *self.used.lock().unwrap_or_else(|e| e.into_inner())
    }
}

#[derive(Default)]
struct WindowState {
    /// 还没被确认的数据：（逻辑流里的起始位置，载荷）。
    records: VecDeque<(u64, Vec<u8>)>,
    bytes: usize,
    acked: u64,
    tail: u64,
    /// 发出去过的最远位置：确认不能越过它。
    exposed: u64,
    fin: bool,
    fin_exposed: bool,
    closed: bool,
}

/// 服务端下行的回放窗口。
pub(crate) struct Window {
    state: Mutex<WindowState>,
    notify: Notify,
    budget: Arc<Budget>,
}

impl Window {
    pub(crate) fn new(budget: Arc<Budget>) -> Self {
        Self {
            state: Mutex::default(),
            notify: Notify::new(),
            budget,
        }
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, WindowState> {
        self.state.lock().unwrap_or_else(|e| e.into_inner())
    }

    /// 追加一段下行数据；窗口或总额度满了就等确认腾地方，不丢数据。
    pub(crate) async fn append(&self, payload: &[u8]) -> Result<(), Fault> {
        if payload.is_empty() || payload.len() > MAX_PAYLOAD {
            return Err(Fault::Bad);
        }
        loop {
            let (changed, freed) = (self.notify.notified(), self.budget.notify.notified());
            tokio::pin!(changed, freed);
            changed.as_mut().enable();
            freed.as_mut().enable();
            {
                let mut w = self.lock();
                if w.closed || w.fin {
                    return Err(Fault::Closed);
                }
                if w.tail.checked_add(payload.len() as u64).is_none() {
                    return Err(Fault::Bad);
                }
                if w.bytes + payload.len() <= WINDOW_BYTES
                    && w.records.len() < WINDOW_RECORDS
                    && self.budget.reserve(payload.len())
                {
                    let offset = w.tail;
                    w.records.push_back((offset, payload.to_vec()));
                    w.tail += payload.len() as u64;
                    w.bytes += payload.len();
                    drop(w);
                    self.notify.notify_waiters();
                    return Ok(());
                }
            }
            tokio::select! {
                () = &mut changed => {}
                () = &mut freed => {}
            }
        }
    }

    /// 从 `offset` 起的下一帧（数据或 FIN）；没有就等。
    pub(crate) async fn next(&self, offset: u64) -> Result<Frame, Fault> {
        loop {
            let changed = self.notify.notified();
            tokio::pin!(changed);
            changed.as_mut().enable();
            {
                let mut w = self.lock();
                if w.closed {
                    return Err(Fault::Closed);
                }
                if offset < w.acked || offset > w.tail {
                    return Err(Fault::Bad);
                }
                let hit = w.records.iter().find_map(|(start, data)| {
                    let end = start + data.len() as u64;
                    (offset >= *start && offset < end)
                        .then(|| (end, data[(offset - start) as usize..].to_vec()))
                });
                if let Some((end, payload)) = hit {
                    w.exposed = w.exposed.max(end);
                    return Ok(Frame {
                        kind: DATA,
                        offset,
                        payload,
                    });
                }
                if offset == w.tail && w.fin {
                    w.fin_exposed = true;
                    return Ok(Frame {
                        kind: FIN,
                        offset,
                        payload: Vec::new(),
                    });
                }
            }
            changed.await;
        }
    }

    /// 客户端确认收到 `offset` 之前的全部数据：整条记录都确认了才释放。
    pub(crate) fn acknowledge(&self, offset: u64) -> Result<(), Fault> {
        self.ack(&mut self.lock(), offset)
    }

    /// 新下行接上时客户端报的续传位置：不能退到已确认之前，也不能越过发出去过的。
    pub(crate) fn resume(&self, offset: u64) -> Result<(), Fault> {
        let mut w = self.lock();
        if offset < w.acked {
            return Err(Fault::Bad);
        }
        self.ack(&mut w, offset)
    }

    pub(crate) fn acknowledge_fin(&self, offset: u64) -> Result<(), Fault> {
        let mut w = self.lock();
        if !w.fin || !w.fin_exposed || offset != w.tail {
            return Err(Fault::Bad);
        }
        self.ack(&mut w, offset)
    }

    fn ack(&self, w: &mut WindowState, offset: u64) -> Result<(), Fault> {
        if w.closed {
            return Err(Fault::Closed);
        }
        if offset > w.exposed {
            return Err(Fault::Bad);
        }
        if offset <= w.acked {
            return Ok(());
        }
        w.acked = offset;
        let mut freed = 0;
        while let Some((start, data)) = w.records.front() {
            if start + data.len() as u64 > offset {
                break;
            }
            freed += data.len();
            w.records.pop_front();
        }
        w.bytes -= freed;
        self.budget.release(freed);
        self.notify.notify_waiters();
        Ok(())
    }

    /// 下行写完：发完剩余数据后发 FIN。
    pub(crate) fn finish(&self) {
        self.lock().fin = true;
        self.notify.notify_waiters();
    }

    /// 逻辑流结束：归还额度，叫醒等待者。
    pub(crate) fn close(&self) {
        let mut w = self.lock();
        if w.closed {
            return;
        }
        w.closed = true;
        let bytes = std::mem::take(&mut w.bytes);
        w.records.clear();
        drop(w);
        self.budget.release(bytes);
        self.notify.notify_waiters();
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn claims(direction: u8, now: i64) -> Claims {
        Claims {
            direction,
            scope: [7; 16],
            user: 9,
            session: [1; 16],
            generation: 1,
            issued: now,
            expires: now + 30,
            nonce: [2; 16],
        }
    }

    #[test]
    fn ticket_rules() {
        let now = 1_800_000_000;
        let c = claims(UP, now);
        let wire = encode("pw", &c);
        assert_eq!(wire.len(), TICKET);
        assert_eq!(verify(&wire, "pw", &[7; 16], now), Some(c));
        // 口令、scope、时效、篡改
        assert_eq!(verify(&wire, "other", &[7; 16], now), None);
        assert_eq!(verify(&wire, "pw", &[8; 16], now), None);
        assert_eq!(verify(&wire, "pw", &[7; 16], now + 30), None);
        assert_eq!(verify(&wire, "pw", &[7; 16], now - 6), None);
        let mut bad = wire.clone();
        bad[20] ^= 1;
        assert_eq!(verify(&bad, "pw", &[7; 16], now), None);
        // 同一张票换个方向签出来的 MAC 不同
        let d = encode("pw", &claims(DOWN, now));
        assert_ne!(wire[BODY..], d[BODY..]);
        // 字段不合法的即使 MAC 对也不认
        for edit in [
            |c: &mut Claims| c.generation = 2,
            |c: &mut Claims| c.expires = c.issued + 31,
            |c: &mut Claims| c.nonce = [0; 16],
            |c: &mut Claims| c.session = [0; 16],
            |c: &mut Claims| c.user = 0,
            |c: &mut Claims| c.direction = 3,
        ] {
            let mut c = claims(UP, now);
            edit(&mut c);
            assert_eq!(verify(&encode("pw", &c), "pw", &[7; 16], now), None);
        }
        assert_eq!(decode(&wire[..TICKET - 1]), None);
    }

    #[tokio::test]
    async fn frame_rules() {
        let mut wire = Vec::new();
        encode_frame(DATA, 5, b"abc", &mut wire);
        encode_frame(FIN, 8, &[], &mut wire);
        let mut r = Reader::new(&wire[4..], wire[..4].to_vec());
        let f = r.frame().await.unwrap();
        assert_eq!((f.kind, f.offset, &f.payload[..]), (DATA, 5, &b"abc"[..]));
        assert_eq!(r.frame().await.unwrap().kind, FIN);
        assert!(matches!(r.frame().await, Err(Fault::Io)));
        for bad in [
            vec![DATA, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0],
            vec![ACK, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 9],
            vec![9, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0],
            vec![DATA, 255, 255, 255, 255, 255, 255, 255, 255, 0, 1, 9],
            vec![DATA, 0, 0, 0, 0, 0, 0, 0, 0, 0x40, 1],
        ] {
            assert!(matches!(
                Reader::new(&bad[..], Vec::new()).frame().await,
                Err(Fault::Bad)
            ));
        }
    }

    #[tokio::test]
    async fn window_replay_and_budget() {
        let budget = Arc::new(Budget::default());
        let w = Window::new(budget.clone());
        w.append(b"hello").await.unwrap();
        w.append(b"world").await.unwrap();
        assert_eq!(budget.used(), 10);
        // 没发出去过的位置不能确认
        assert!(matches!(w.acknowledge(1), Err(Fault::Bad)));
        let f = w.next(0).await.unwrap();
        assert_eq!((f.offset, &f.payload[..]), (0, &b"hello"[..]));
        // 从记录中间续传
        let f = w.next(7).await.unwrap();
        assert_eq!((f.offset, &f.payload[..]), (7, &b"rld"[..]));
        // 确认到一半：只释放整条确认完的记录
        w.acknowledge(7).unwrap();
        assert_eq!(budget.used(), 5);
        assert!(matches!(w.resume(6), Err(Fault::Bad)));
        assert!(matches!(w.next(6).await, Err(Fault::Bad)));
        assert!(matches!(w.next(11).await, Err(Fault::Bad)));
        w.resume(10).unwrap();
        assert_eq!(budget.used(), 0);
        // FIN 要先发出去才能确认
        w.finish();
        assert!(matches!(w.acknowledge_fin(10), Err(Fault::Bad)));
        assert_eq!(w.next(10).await.unwrap().kind, FIN);
        w.acknowledge_fin(10).unwrap();
        assert!(matches!(w.append(b"x").await, Err(Fault::Closed)));
        // 窗口满了要等确认
        let w = Arc::new(Window::new(budget.clone()));
        let chunk = vec![0u8; MAX_PAYLOAD];
        for _ in 0..WINDOW_BYTES / MAX_PAYLOAD {
            w.append(&chunk).await.unwrap();
        }
        let blocked = tokio::spawn({
            let w = w.clone();
            async move { w.append(b"tail").await }
        });
        tokio::time::sleep(std::time::Duration::from_millis(50)).await;
        assert!(!blocked.is_finished());
        w.next(0).await.unwrap();
        w.acknowledge(MAX_PAYLOAD as u64).unwrap();
        blocked.await.unwrap().unwrap();
        w.close();
        assert_eq!(budget.used(), 0);
        assert!(matches!(
            w.next(MAX_PAYLOAD as u64).await,
            Err(Fault::Closed)
        ));
    }
}
