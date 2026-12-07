//! shadowsocks 出站的 UDP 包编解码（Go 版经 sing-shadowsocks2 的 `DialPacketConn`）。
//!
//! - AEAD 方法：每包 `salt | AEAD(地址 | 负载)`，子密钥由 salt 派生、随机数为 0；回包同格式，地址是源地址。
//! - 2022 方法（SIP022 / SIP023）：每包 `分离头(会话 id | 包号，用首个 PSK 做 AES 单块加密) | 各级身份头 |
//!   AEAD(类型 0 | 时间戳 | 填充长度 | 填充 | 地址 | 负载)`，包体密钥由本会话 id 派生、随机数取分离头后 12 字节。
//!   回包的分离头用本用户 PSK 加密，包体是 `类型 1 | 时间戳 | 客户端会话 id | 填充长度 | 填充 | 源地址 | 负载`。
//!   回包查时间戳（±30 秒）、客户端会话 id 与服务端会话的包号窗口（防重放）。
//!
//! 发往 53 端口的包按 sing 的做法带随机填充，其余不填。

use std::net::SocketAddr;
use std::ops::Range;
use std::sync::Mutex;
use std::sync::atomic::{AtomicU64, Ordering};

use rand::{Rng, RngCore};

use crate::replay::SlidingWindow;
use crate::target::Target;
use crate::{lock, ss2022, ssaead};

const TAG: usize = 16;
const MAX_PADDING: u16 = 900;
const MAX_SKEW: u64 = 30;

pub(super) enum Codec {
    Aead { m: ssaead::Method, master: Vec<u8> },
    B2022(Box<B2022>),
}

pub(super) struct B2022 {
    /// 分离头加密用（首个 PSK）
    hdr_block: ss2022::Block,
    /// 回包分离头解密用（本用户 PSK，也就是最后一个）
    user_block: ss2022::Block,
    upsk: Vec<u8>,
    /// 各级身份头：（上一级 PSK 的 AES 单块, 下一级 PSK 的 blake3 前 16 字节）
    eih: Vec<(ss2022::Block, [u8; 16])>,
    sid: [u8; 8],
    body: ss2022::Aead,
    pid: AtomicU64,
    /// 最近一个服务端会话：（会话 id, 包体密钥, 包号窗口）
    server: Mutex<Option<(u64, ss2022::Aead, SlidingWindow)>>,
}

fn now_unix() -> u64 {
    u64::try_from(ss2022::now_unix()).unwrap_or(0)
}

impl Codec {
    pub(super) fn aead(m: ssaead::Method, master: Vec<u8>) -> Self {
        Self::Aead { m, master }
    }

    /// psks：逐级 PSK，最后一个是本用户的。
    pub(super) fn b2022(psks: &[Vec<u8>]) -> Self {
        let upsk = psks.last().expect("至少一个 PSK").clone();
        let eih = psks
            .windows(2)
            .map(|p| {
                let mut h = [0u8; 16];
                h.copy_from_slice(&blake3::hash(&p[1]).as_bytes()[..16]);
                (ss2022::Block::new(&p[0]), h)
            })
            .collect();
        let mut sid = [0u8; 8];
        rand::rng().fill_bytes(&mut sid);
        Self::B2022(Box::new(B2022 {
            hdr_block: ss2022::Block::new(&psks[0]),
            user_block: ss2022::Block::new(&upsk),
            body: ss2022::Aead::new(&ss2022::session_key(&upsk, &sid)),
            upsk,
            eih,
            sid,
            pid: AtomicU64::new(0),
            server: Mutex::new(None),
        }))
    }

    /// 加密一个发往 `to` 的包。
    pub(super) fn seal(&self, to: SocketAddr, payload: &[u8]) -> Vec<u8> {
        match self {
            Self::Aead { m, master } => {
                let sl = m.salt_len();
                let mut out = Vec::with_capacity(sl + 19 + payload.len() + TAG);
                out.resize(sl, 0);
                rand::rng().fill_bytes(&mut out);
                let aead = m.aead(&m.subkey(master, &out));
                Target::write_addr(to, &mut out);
                out.extend_from_slice(payload);
                aead.seal_at(0, &mut out, sl);
                out
            }
            Self::B2022(b) => b.seal(to, payload),
        }
    }

    /// 解开一个回包：返回（源地址, 负载在 buf 里的范围）；认证不过、格式不对返回 None。
    pub(super) fn open(&self, buf: &mut [u8]) -> Option<(SocketAddr, Range<usize>)> {
        match self {
            Self::Aead { m, master } => {
                let sl = m.salt_len();
                if buf.len() < sl + TAG {
                    return None;
                }
                let (salt, rest) = buf.split_at_mut(sl);
                if !m.aead(&m.subkey(master, salt)).open(0, rest) {
                    return None;
                }
                let end = buf.len() - TAG;
                let (t, n) = Target::parse(&buf[sl..end])?;
                let Target::Ip(src) = t else { return None };
                Some((src, sl + n..end))
            }
            Self::B2022(b) => b.open(buf),
        }
    }
}

impl B2022 {
    fn seal(&self, to: SocketAddr, payload: &[u8]) -> Vec<u8> {
        let pid = self.pid.fetch_add(1, Ordering::Relaxed);
        let mut hdr = [0u8; 16];
        hdr[..8].copy_from_slice(&self.sid);
        hdr[8..].copy_from_slice(&pid.to_be_bytes());
        let pad = if to.port() == 53 {
            rand::rng().random_range(1..=MAX_PADDING)
        } else {
            0
        };
        let mut out = Vec::with_capacity(16 * (1 + self.eih.len()) + 32 + payload.len() + TAG);
        let mut enc = hdr;
        self.hdr_block.encrypt(&mut enc);
        out.extend_from_slice(&enc);
        for (blk, hash) in &self.eih {
            let mut e = *hash;
            for (x, h) in e.iter_mut().zip(hdr) {
                *x ^= h;
            }
            blk.encrypt(&mut e);
            out.extend_from_slice(&e);
        }
        let start = out.len();
        out.push(0);
        out.extend_from_slice(&now_unix().to_be_bytes());
        out.extend_from_slice(&pad.to_be_bytes());
        out.resize(out.len() + usize::from(pad), 0);
        Target::write_addr(to, &mut out);
        out.extend_from_slice(payload);
        let nonce: [u8; 12] = hdr[4..16].try_into().expect("12 字节");
        let tag = self.body.seal(&nonce, &mut out[start..]);
        out.extend_from_slice(&tag);
        out
    }

    fn open(&self, buf: &mut [u8]) -> Option<(SocketAddr, Range<usize>)> {
        // 分离头 16 + 类型 1 + 时间戳 8 + 会话 id 8 + 填充长度 2 + 最短地址 7 + 标签
        if buf.len() < 16 + 1 + 8 + 8 + 2 + 7 + TAG {
            return None;
        }
        let mut hdr = [0u8; 16];
        hdr.copy_from_slice(&buf[..16]);
        self.user_block.decrypt(&mut hdr);
        let ssid = u64::from_be_bytes(hdr[..8].try_into().expect("8 字节"));
        let pid = u64::from_be_bytes(hdr[8..].try_into().expect("8 字节"));
        let nonce: [u8; 12] = hdr[4..16].try_into().expect("12 字节");
        let end = buf.len() - TAG;
        let mut srv = lock(&self.server);
        // 服务端换了会话（重启等）：新会话的密钥先试，认证过了才替换
        let fresh_key;
        let aead = match &*srv {
            Some((id, a, _)) if *id == ssid => a,
            _ => {
                fresh_key = ss2022::Aead::new(&ss2022::session_key(&self.upsk, &hdr[..8]));
                &fresh_key
            }
        };
        let (body, tag) = buf[16..].split_at_mut(end - 16);
        if !aead.open(&nonce, body, tag) {
            return None;
        }
        let body = &buf[16..end];
        let ts = u64::from_be_bytes(body[1..9].try_into().expect("8 字节"));
        if body[0] != 1 || ts.abs_diff(now_unix()) > MAX_SKEW || body[9..17] != self.sid {
            return None;
        }
        let pad = usize::from(u16::from_be_bytes([body[17], body[18]]));
        let addr_at = 19 + pad;
        let (t, n) = Target::parse(body.get(addr_at..)?)?;
        let Target::Ip(src) = t else { return None };
        if !srv.as_ref().is_some_and(|(id, _, _)| *id == ssid) {
            let a = ss2022::Aead::new(&ss2022::session_key(&self.upsk, &hdr[..8]));
            *srv = Some((ssid, a, SlidingWindow::default()));
        }
        let (_, _, window) = srv.as_mut().expect("刚放进去");
        if !window.accept(pid) {
            return None;
        }
        Some((src, 16 + addr_at + n..end))
    }
}
