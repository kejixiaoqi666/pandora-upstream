//! hysteria2 的 UDP 套接字层，夹在 quinn 与系统 socket 之间：
//! - 端口跳跃：主端口加若干跳跃端口聚合成一个入口，回包走该来源最近到达的那个 socket（同 Go 版 `hysteria2_hop.go`）；
//! - salamander 混淆：每个包 `8 字节盐 | 密文`，密钥 `BLAKE2b-256(口令 ‖ 盐)`，逐字节异或；
//! - HY3 的 obfs2 混淆：每个包带认证加密、短包补长，握手包查时间戳与重放（格式见 `hy3.rs`）；
//! - 开混淆时不回版本协商包和无状态重置包（对乱发的探测保持沉默）。
//!
//! 内层 socket 仍是 quinn 自己包的那种，保留分段发送与合并接收。

use std::cell::RefCell;
use std::collections::HashMap;
use std::fmt;
use std::hash::{BuildHasher, RandomState};
use std::io::{self, IoSliceMut};
use std::net::SocketAddr;
use std::pin::Pin;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::task::{Context, Poll};
use std::time::{Instant, SystemTime, UNIX_EPOCH};

use blake2::digest::consts::U32;
use blake2::{Blake2b, Digest};
use hmac::{Hmac, Mac};
use quinn::crypto::{CryptoError, HmacKey};
use quinn::udp::{RecvMeta, Transmit};
use quinn::{AsyncUdpSocket, Runtime, UdpPoller};
use rand::Rng;
use sha2::Sha256;

use super::hy3::{self, Obfs2, ReplayGuard};
use crate::lock;

/// 盐的长度。
const SALT: usize = 8;
/// 密钥长度。
const KEY: usize = 32;
/// 来源 → socket 路由表的容量；满了删掉一半（同 Go 版）。
const MAX_ROUTES: usize = 8192;
/// 无状态重置令牌长度。
const RESET_TOKEN: usize = 16;

/// salamander 混淆。
pub(crate) struct Salamander {
    psk: Vec<u8>,
}

impl Salamander {
    pub(crate) fn new(password: &str) -> Self {
        Self {
            psk: password.as_bytes().to_vec(),
        }
    }

    fn key(&self, salt: &[u8]) -> [u8; KEY] {
        let mut h = Blake2b::<U32>::new();
        h.update(&self.psk);
        h.update(salt);
        h.finalize().into()
    }

    /// 把一个包加盐混淆后接到 `out` 末尾。
    pub(crate) fn seal(&self, plain: &[u8], out: &mut Vec<u8>) {
        let mut salt = [0u8; SALT];
        rand::rng().fill(&mut salt);
        let key = self.key(&salt);
        out.extend_from_slice(&salt);
        out.extend(plain.iter().enumerate().map(|(i, b)| b ^ key[i % KEY]));
    }

    /// 原地解 `buf[..len]` 里按 `stride` 分段的若干个包，解出的明文向前压紧；返回压紧后的总长。
    /// 不够长的段丢掉。
    pub(crate) fn open_segments(&self, buf: &mut [u8], len: usize, stride: usize) -> usize {
        let (mut read, mut write) = (0, 0);
        while read < len {
            let end = len.min(read + stride.max(1));
            if end - read > SALT {
                let key = self.key(&buf[read..read + SALT]);
                for (i, at) in (read + SALT..end).enumerate() {
                    buf[write + i] = buf[at] ^ key[i % KEY];
                }
                write += end - read - SALT;
            }
            read = end;
        }
        write
    }
}

/// 无状态重置令牌的密钥：令牌前半是对连接号的 HMAC，后半是对前半的带密钥散列，
/// 所以发包时不查表就能认出「这是一个重置包」并丢掉。
pub(crate) struct ResetKey {
    mac: [u8; 32],
    tag: RandomState,
}

impl ResetKey {
    pub(crate) fn new() -> Self {
        Self {
            mac: rand::rng().random(),
            tag: RandomState::new(),
        }
    }

    fn token(&self, data: &[u8]) -> [u8; RESET_TOKEN] {
        let mut m = Hmac::<Sha256>::new_from_slice(&self.mac).expect("HMAC 接受任意长度密钥");
        m.update(data);
        let mut out = [0u8; RESET_TOKEN];
        out[..8].copy_from_slice(&m.finalize().into_bytes()[..8]);
        let tag = self.tag.hash_one(&out[..8]).to_be_bytes();
        out[8..].copy_from_slice(&tag);
        out
    }

    /// 这个要发出去的包是不是无状态重置（短包头，末 16 字节是自洽的令牌）。
    pub(super) fn is_reset(&self, packet: &[u8]) -> bool {
        if packet.len() <= RESET_TOKEN || packet[0] & 0x80 != 0 {
            return false;
        }
        let t = &packet[packet.len() - RESET_TOKEN..];
        self.tag.hash_one(&t[..8]).to_be_bytes() == t[8..]
    }
}

impl HmacKey for ResetKey {
    fn sign(&self, data: &[u8], signature_out: &mut [u8]) {
        signature_out.copy_from_slice(&self.token(data));
    }

    fn signature_len(&self) -> usize {
        RESET_TOKEN
    }

    fn verify(&self, data: &[u8], signature: &[u8]) -> Result<(), CryptoError> {
        if self.token(data)[..] == *signature {
            Ok(())
        } else {
            Err(CryptoError)
        }
    }
}

/// 版本协商包：长包头且版本号为 0。
pub(super) fn is_version_negotiation(packet: &[u8]) -> bool {
    packet.len() >= 5 && packet[0] & 0x80 != 0 && packet[1..5] == [0, 0, 0, 0]
}

/// 入口用哪种混淆。
pub(crate) enum Obfs {
    Salamander(Salamander),
    Obfs2(Obfs2, ReplayGuard),
}

impl Obfs {
    pub(crate) fn obfs2(password: &str) -> Result<Self, String> {
        Ok(Self::Obfs2(
            Obfs2::new(password)?,
            ReplayGuard::new(hy3::OBFS2_REPLAY_WINDOW),
        ))
    }
}

fn unix_now() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| d.as_secs())
}

/// 原地解 `m` 那个缓冲里按 stride 分段的 obfs2 包：校验不过、握手包时间戳不对或重放的静默丢掉。
/// 解出的包长短不一（补长是随机的）：能排成「等长、最后一个可以短」的留在原缓冲，其余挪到 `spare` 里各占一格，
/// 没有空格就丢（QUIC 会重传）。返回用掉的空格数。
fn open_obfs2(
    o: &Obfs2,
    guard: &ReplayGuard,
    b: &mut [u8],
    m: &mut RecvMeta,
    spare: &mut [IoSliceMut<'_>],
    spare_meta: &mut [RecvMeta],
) -> usize {
    let (len, stride) = (m.len.min(b.len()), m.stride.max(1));
    let (unix, now) = (unix_now(), Instant::now());
    // unit：留在原缓冲的包长；closed：已经放进一个更短的，不能再接
    let (mut read, mut write, mut unit, mut closed, mut used) = (0, 0, 0, false, 0);
    while read < len {
        let end = len.min(read + stride);
        let opened = o.open(&mut b[read..end]);
        let at = read;
        read = end;
        let Some((n, ts, nonce)) = opened else {
            continue;
        };
        if n == 0 || (hy3::is_long_header(&b[at..at + n]) && !guard.accept(nonce, ts, unix, now)) {
            continue;
        }
        if !closed && (unit == 0 || n <= unit) {
            b.copy_within(at..at + n, write);
            write += n;
            closed = unit != 0 && n < unit;
            if unit == 0 {
                unit = n;
            }
        } else if used < spare.len().min(spare_meta.len()) && spare[used].len() >= n {
            spare[used][..n].copy_from_slice(&b[at..at + n]);
            let mut sm = *m;
            (sm.len, sm.stride) = (n, n);
            spare_meta[used] = sm;
            used += 1;
        }
    }
    (m.len, m.stride) = (write, unit.max(1));
    used
}

/// 聚合若干 UDP socket 并按需混淆的入口。
pub(crate) struct Socket {
    inner: Vec<Arc<dyn AsyncUdpSocket>>,
    /// 下次从哪个 socket 开始收（轮着来，免得一个忙的饿死别的）。
    turn: AtomicUsize,
    /// 来源 → 最近到达的 socket 下标；只有一个 socket 时不用。
    routes: Mutex<HashMap<SocketAddr, usize>>,
    obfs: Option<(Obfs, Arc<ResetKey>)>,
}

impl fmt::Debug for Socket {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("hysteria2::Socket")
            .field("sockets", &self.inner.len())
            .field("obfs", &self.obfs.is_some())
            .finish()
    }
}

impl Socket {
    /// `socks[0]` 是主端口，其余是跳跃端口。须在 tokio 运行时内调用。
    pub(crate) fn new(
        socks: Vec<std::net::UdpSocket>,
        obfs: Option<(Obfs, Arc<ResetKey>)>,
    ) -> io::Result<Self> {
        let inner = socks
            .into_iter()
            .map(|s| quinn::TokioRuntime.wrap_udp_socket(s))
            .collect::<io::Result<Vec<_>>>()?;
        if inner.is_empty() {
            return Err(io::Error::other("hysteria2 没有可用的 socket"));
        }
        Ok(Self {
            inner,
            turn: AtomicUsize::new(0),
            routes: Mutex::default(),
            obfs,
        })
    }

    fn remember(&self, from: SocketAddr, idx: usize) {
        let mut r = lock(&self.routes);
        if r.get(&from) == Some(&idx) {
            return;
        }
        if r.len() >= MAX_ROUTES && !r.contains_key(&from) {
            let drop: Vec<SocketAddr> = r.keys().take(MAX_ROUTES / 2).copied().collect();
            for k in drop {
                r.remove(&k);
            }
        }
        r.insert(from, idx);
    }

    fn route(&self, to: &SocketAddr) -> &Arc<dyn AsyncUdpSocket> {
        if self.inner.len() == 1 {
            return &self.inner[0];
        }
        let idx = lock(&self.routes).get(to).copied().unwrap_or(0);
        &self.inner[idx]
    }
}

thread_local! {
    /// 混淆发送用的暂存区。
    static SCRATCH: RefCell<Vec<u8>> = const { RefCell::new(Vec::new()) };
}

impl AsyncUdpSocket for Socket {
    fn create_io_poller(self: Arc<Self>) -> Pin<Box<dyn UdpPoller>> {
        if self.inner.len() == 1 {
            return self.inner[0].clone().create_io_poller();
        }
        Box::pin(AllWritable(
            self.inner
                .iter()
                .map(|s| s.clone().create_io_poller())
                .collect(),
        ))
    }

    fn try_send(&self, t: &Transmit<'_>) -> io::Result<()> {
        let sock = self.route(&t.destination);
        let Some((obfs, reset)) = &self.obfs else {
            return sock.try_send(t);
        };
        if is_version_negotiation(t.contents)
            || (t.segment_size.is_none() && reset.is_reset(t.contents))
        {
            return Ok(());
        }
        SCRATCH.with_borrow_mut(|buf| {
            buf.clear();
            let seg = t.segment_size.unwrap_or(t.contents.len()).max(1);
            let extra = match obfs {
                Obfs::Salamander(s) => {
                    for chunk in t.contents.chunks(seg) {
                        s.seal(chunk, buf);
                    }
                    SALT
                }
                Obfs::Obfs2(o, _) => {
                    let unix = unix_now() as u32;
                    let mut rng = rand::rng();
                    for chunk in t.contents.chunks(seg) {
                        // 分段发送要求各段等长，这时不补长
                        let pad = match t.segment_size {
                            Some(_) => 0,
                            None => hy3::pad_for(chunk.len(), rng.random()),
                        };
                        o.seal(buf, &rng.random(), chunk, pad, unix);
                    }
                    hy3::OBFS2_OVERHEAD
                }
            };
            sock.try_send(&Transmit {
                destination: t.destination,
                ecn: t.ecn,
                contents: buf,
                segment_size: t.segment_size.map(|s| s + extra),
                src_ip: t.src_ip,
            })
        })
    }

    fn poll_recv(
        &self,
        cx: &mut Context<'_>,
        bufs: &mut [IoSliceMut<'_>],
        meta: &mut [RecvMeta],
    ) -> Poll<io::Result<usize>> {
        let n = self.inner.len();
        let start = self.turn.fetch_add(1, Ordering::Relaxed);
        for k in 0..n {
            let idx = (start + k) % n;
            let got = match self.inner[idx].poll_recv(cx, bufs, meta) {
                Poll::Pending => continue,
                Poll::Ready(Err(e)) => return Poll::Ready(Err(e)),
                Poll::Ready(Ok(got)) => got,
            };
            let (bufs, spare) = bufs.split_at_mut(got);
            let (meta, spare_meta) = meta.split_at_mut(got);
            let mut used = 0;
            for (m, b) in meta.iter_mut().zip(bufs.iter_mut()) {
                if n > 1 {
                    self.remember(m.addr, idx);
                }
                match &self.obfs {
                    None => {}
                    Some((Obfs::Salamander(s), _)) => {
                        m.len = s.open_segments(b, m.len, m.stride);
                        m.stride = m.stride.saturating_sub(SALT).max(1);
                    }
                    Some((Obfs::Obfs2(o, guard), _)) => {
                        used +=
                            open_obfs2(o, guard, b, m, &mut spare[used..], &mut spare_meta[used..]);
                    }
                }
            }
            return Poll::Ready(Ok(got + used));
        }
        Poll::Pending
    }

    fn local_addr(&self) -> io::Result<SocketAddr> {
        self.inner[0].local_addr()
    }

    fn max_transmit_segments(&self) -> usize {
        self.inner
            .iter()
            .map(|s| s.max_transmit_segments())
            .min()
            .unwrap_or(1)
    }

    fn max_receive_segments(&self) -> usize {
        self.inner[0].max_receive_segments()
    }

    fn may_fragment(&self) -> bool {
        self.inner[0].may_fragment()
    }
}

/// 所有内层 socket 都可写才算可写。
struct AllWritable(Vec<Pin<Box<dyn UdpPoller>>>);

impl fmt::Debug for AllWritable {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("hysteria2::AllWritable")
    }
}

impl UdpPoller for AllWritable {
    fn poll_writable(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        let mut pending = false;
        for p in &mut self.0 {
            match p.as_mut().poll_writable(cx) {
                Poll::Ready(Ok(())) => {}
                Poll::Ready(Err(e)) => return Poll::Ready(Err(e)),
                Poll::Pending => pending = true,
            }
        }
        if pending {
            Poll::Pending
        } else {
            Poll::Ready(Ok(()))
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn salamander_roundtrip() {
        let s = Salamander::new("secret");
        // 三个包拼成一批：前两个等长，最后一个短
        let packets: [&[u8]; 3] = [&[1u8; 40], &[2u8; 40], &[3u8; 9]];
        let mut wire = Vec::new();
        for p in packets {
            s.seal(p, &mut wire);
        }
        assert_eq!(wire.len(), 48 + 48 + 17);
        assert_ne!(&wire[8..48], &[1u8; 40][..]);
        let n = s.open_segments(&mut wire, 113, 48);
        assert_eq!(n, 89);
        assert_eq!(&wire[..40], &[1u8; 40][..]);
        assert_eq!(&wire[40..80], &[2u8; 40][..]);
        assert_eq!(&wire[80..89], &[3u8; 9][..]);
        // 只有盐或更短的段丢掉
        let mut short = vec![0u8; 8];
        assert_eq!(s.open_segments(&mut short, 8, 8), 0);
        // 口令不同解不出原文
        let mut wire = Vec::new();
        s.seal(b"hello world", &mut wire);
        let n = Salamander::new("other").open_segments(&mut wire, 19, 19);
        assert_ne!(&wire[..n], b"hello world");
    }

    /// 密钥口径：BLAKE2b-256(口令 ‖ 盐)，与 Go 版同一个已知答案。
    #[test]
    fn salamander_key_is_blake2b_256() {
        let s = Salamander::new("abc");
        let mut h = Blake2b::<U32>::new();
        h.update(b"abc12345678");
        let want: [u8; 32] = h.finalize().into();
        assert_eq!(s.key(b"12345678"), want);
    }

    /// obfs2 收包：一批里长短不一的包，排不进同一组的挪到空格；坏包、重放的握手包丢掉。
    #[test]
    fn obfs2_open_regroups_uneven_packets() {
        let o = Obfs2::new("pw").unwrap();
        let guard = ReplayGuard::new(hy3::OBFS2_REPLAY_WINDOW);
        let unix = unix_now() as u32;
        // 线上每段 100 字节：负载 + 补长 = 54
        let seal = |wire: &mut Vec<u8>, nonce: u8, payload: &[u8]| {
            o.seal(wire, &[nonce; 24], payload, 54 - payload.len(), unix);
        };
        let (p1, p2, p3, p4) = ([0x41u8; 30], [0x42u8; 30], [0x43u8; 50], [0x44u8; 10]);
        let long = [0xC1u8; 30];
        let mut wire = Vec::new();
        seal(&mut wire, 1, &p1);
        seal(&mut wire, 2, &p2);
        seal(&mut wire, 3, &p3); // 比前面长：挪走
        seal(&mut wire, 4, &p4); // 短的：收尾
        seal(&mut wire, 5, &p1); // 收尾之后再来的：挪走
        let bad = wire.len();
        seal(&mut wire, 6, &p1);
        wire[bad + 40] ^= 1; // 被改过：丢
        seal(&mut wire, 7, &long);
        seal(&mut wire, 7, &long); // 握手包重放：丢
        assert_eq!(wire.len(), 800);
        let mut m = RecvMeta::default();
        (m.len, m.stride) = (800, 100);
        let (mut s1, mut s2, mut s3) = ([0u8; 64], [0u8; 64], [0u8; 64]);
        let mut spare = [
            IoSliceMut::new(&mut s1),
            IoSliceMut::new(&mut s2),
            IoSliceMut::new(&mut s3),
        ];
        let mut spare_meta = [RecvMeta::default(); 3];
        let used = open_obfs2(&o, &guard, &mut wire, &mut m, &mut spare, &mut spare_meta);
        assert_eq!((m.len, m.stride, used), (70, 30, 3));
        assert_eq!(wire[..70], [&p1[..], &p2[..], &p4[..]].concat()[..]);
        let got: Vec<&[u8]> = (0..3).map(|i| &spare[i][..spare_meta[i].len]).collect();
        assert_eq!(got, [&p3[..], &p1[..], &long[..]]);
        assert!(spare_meta.iter().all(|s| s.stride == s.len));
        // 时间戳差太多的握手包不收，数据包不查
        for (payload, want) in [(&long[..], 0), (&p1[..], 30)] {
            let mut wire = Vec::new();
            o.seal(&mut wire, &[9; 24], payload, 0, unix - 500);
            (m.len, m.stride) = (wire.len(), wire.len());
            assert_eq!(
                open_obfs2(&o, &guard, &mut wire, &mut m, &mut [], &mut []),
                0
            );
            assert_eq!(m.len, want);
        }
    }

    #[test]
    fn reset_and_version_negotiation_are_recognized() {
        let k = ResetKey::new();
        let mut sig = [0u8; 16];
        k.sign(b"connection-id", &mut sig);
        assert!(k.verify(b"connection-id", &sig).is_ok());
        assert!(k.verify(b"other", &sig).is_err());
        // 重置包：随机头（短包头）+ 令牌
        let mut p = vec![0x45u8; 30];
        p.extend_from_slice(&sig);
        assert!(k.is_reset(&p));
        // 别的密钥签的、长包头的、普通数据都不算
        assert!(!ResetKey::new().is_reset(&p));
        p[0] = 0xc5;
        assert!(!k.is_reset(&p));
        assert!(!k.is_reset(&[0x45u8; 46]));
        assert!(is_version_negotiation(&[0x80, 0, 0, 0, 0, 8]));
        assert!(!is_version_negotiation(&[0xc0, 0, 0, 0, 1, 8]));
        assert!(!is_version_negotiation(&[0x40, 0, 0, 0, 0, 8]));
    }
}
