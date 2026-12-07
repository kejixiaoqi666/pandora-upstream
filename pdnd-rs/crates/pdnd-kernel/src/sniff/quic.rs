//! QUIC Initial 嗅探（Go 版 `sniff/quic.go`）。
//!
//! 客户端第一批 Initial 包用公开盐和目标连接 ID 派生的密钥加密（RFC 9001 §5.2，v2 见 RFC 9369），
//! 任何中间人都能解开；这里只解开取 ClientHello 的 SNI，不回包、不改包。ClientHello 可能跨多个
//! Initial（后量子密钥交换时一个包装不下），CRYPTO 帧还可能乱序（Chrome 会打散），所以按偏移拼接，
//! 拼出完整的握手消息再解析。

use aes::Aes128;
use aes::cipher::{BlockEncrypt, KeyInit, generic_array::GenericArray};
use aes_gcm::aead::{Aead, Payload};
use aes_gcm::{Aes128Gcm, Nonce};
use hkdf::Hkdf;
use sha2::Sha256;

use super::{Reader, Sniffed, parse_client_hello};

/// QUIC 连接的应用层协议名（与 tls、http 同在 `app_protocol` 取值里）。
pub(crate) const QUIC: &str = "quic";

const V1: u32 = 0x0000_0001;
const V2: u32 = 0x6b33_43cf;
/// 拼 ClientHello 最多收的 CRYPTO 数据量；超过就放弃。
const MAX_CRYPTO: usize = 16 << 10;

const SALT_V1: [u8; 20] = [
    0x38, 0x76, 0x2c, 0xf7, 0xf5, 0x59, 0x34, 0xb3, 0x4d, 0x17, 0x9a, 0xe6, 0xa4, 0xc8, 0x0c, 0xad,
    0xcc, 0xbb, 0x7f, 0x0a,
];
const SALT_V2: [u8; 20] = [
    0x0d, 0xed, 0xe3, 0xde, 0xf7, 0x00, 0xa6, 0xdb, 0x81, 0x93, 0x81, 0xbe, 0x6e, 0x26, 0x9d, 0xcb,
    0xf9, 0xbd, 0x2e, 0xd9,
];

/// 逐个吃客户端发来的 UDP 包，认出 QUIC 并取 SNI。
#[derive(Default)]
pub(crate) struct QuicSniffer {
    /// 第一个 Initial 的目标连接 ID 与版本：同一批 Initial 都用它派生密钥
    first: Option<(Vec<u8>, u32)>,
    keys: Option<Box<Keys>>,
    /// 按偏移拼好的 CRYPTO 数据，`have` 记每个字节收到没有
    crypto: Vec<u8>,
    have: Vec<bool>,
    /// 至少解开过一个 Initial
    quic: bool,
    done: bool,
    result: Sniffed,
}

impl QuicSniffer {
    /// 吃一个 UDP 包。第二个返回值为真后结论不再变；第一个包就不是 QUIC Initial 时立即下结论、协议为空。
    pub(crate) fn add(&mut self, mut p: &[u8]) -> (Sniffed, bool) {
        if self.done {
            return (self.result.clone(), true);
        }
        let mut ok = false;
        while !p.is_empty() {
            let Some((n, decoded)) = self.packet(p) else {
                break;
            };
            ok |= decoded;
            p = &p[n..];
        }
        if !ok && !self.quic {
            // 第一个包就解不开：不是 QUIC（或不是客户端的首批 Initial），不再等
            return self.finish(Sniffed::default());
        }
        if self.quic {
            self.result.protocol = QUIC;
        }
        if let Some(domain) = parse_client_hello(self.contiguous()) {
            self.result.domain = domain;
            return self.finish(self.result.clone());
        }
        (self.result.clone(), false)
    }

    fn finish(&mut self, r: Sniffed) -> (Sniffed, bool) {
        self.done = true;
        self.result = r.clone();
        self.crypto = Vec::new();
        self.have = Vec::new();
        self.keys = None;
        (r, true)
    }

    /// 从偏移 0 起连续收到的 CRYPTO 数据。
    fn contiguous(&self) -> &[u8] {
        let n = self.have.iter().position(|h| !h).unwrap_or(self.have.len());
        &self.crypto[..n]
    }

    /// 解析 p 开头的一个长头包，返回（这个包占的字节数，是否解开了本批的 Initial）；
    /// 同一 UDP 包里可能合并了几个包。不是可识别的长头包返回 None，不再往后解析。
    fn packet(&mut self, p: &[u8]) -> Option<(usize, bool)> {
        if p.len() < 7 || p[0] & 0x80 == 0 || p[0] & 0x40 == 0 {
            return None;
        }
        let version = u32::from_be_bytes([p[1], p[2], p[3], p[4]]);
        let typ = (p[0] & 0x30) >> 4;
        let initial = (version == V1 && typ == 0) || (version == V2 && typ == 1);
        let mut r = Reader(&p[5..]);
        let n = r.u8()?;
        let dcid = r.take(n)?;
        let n = r.u8()?;
        r.take(n)?; // 源连接 ID
        if dcid.len() > 20 {
            return None;
        }
        if initial {
            let n = usize::try_from(varint(&mut r)?).ok()?;
            r.take(n)?; // 令牌
        }
        let length = usize::try_from(varint(&mut r)?).ok()?;
        if length > r.0.len() {
            return None;
        }
        let pn_offset = p.len() - r.0.len();
        let end = pn_offset + length;
        if !initial {
            return Some((end, false));
        }
        match &self.first {
            None => {
                self.first = Some((dcid.to_vec(), version));
                self.keys = Keys::new(dcid, version).map(Box::new);
            }
            Some((d, v)) if *v != version || d.as_slice() != dcid => return Some((end, false)),
            Some(_) => {}
        }
        let Some(plain) = self
            .keys
            .as_ref()
            .and_then(|k| k.open(&p[..end], pn_offset))
        else {
            return Some((end, false));
        };
        if !self.frames(&plain) {
            return Some((end, false));
        }
        self.quic = true;
        Some((end, true))
    }

    /// 收下明文里的 CRYPTO 帧；遇到 Initial 包里不该有的帧返回假。
    fn frames(&mut self, b: &[u8]) -> bool {
        let mut r = Reader(b);
        while !r.0.is_empty() {
            let Some(typ) = varint(&mut r) else {
                return false;
            };
            let ok = match typ {
                // PADDING（连着的一段一起跳过）、PING
                0x00 => {
                    let n = r.0.iter().take_while(|&&c| c == 0).count();
                    r.take(n).is_some()
                }
                0x01 => true,
                // ACK（客户端首批里一般没有，按格式跳过）；0x03 带 ECN 计数
                0x02 | 0x03 => skip_ack(&mut r, typ == 0x03).is_some(),
                0x06 => match crypto_frame(&mut r) {
                    Some((off, data)) => self.put_crypto(off, data),
                    None => false,
                },
                // CONNECTION_CLOSE
                0x1c => return true,
                _ => false,
            };
            if !ok {
                return false;
            }
        }
        true
    }

    /// 按偏移放下一段 CRYPTO 数据；超过上限返回假。
    fn put_crypto(&mut self, off: u64, data: &[u8]) -> bool {
        let Some(end) = usize::try_from(off)
            .ok()
            .and_then(|o| o.checked_add(data.len()))
            .filter(|&e| e <= MAX_CRYPTO)
        else {
            return false;
        };
        let start = end - data.len();
        if end > self.crypto.len() {
            self.crypto.resize(end, 0);
            self.have.resize(end, false);
        }
        self.crypto[start..end].copy_from_slice(data);
        self.have[start..end].fill(true);
        true
    }
}

fn skip_ack(r: &mut Reader, ecn: bool) -> Option<()> {
    varint(r)?; // 最大确认号
    varint(r)?; // 确认延迟
    let ranges = varint(r)?;
    varint(r)?; // 第一段
    for _ in 0..ranges {
        varint(r)?;
        varint(r)?;
    }
    if ecn {
        varint(r)?;
        varint(r)?;
        varint(r)?;
    }
    Some(())
}

fn crypto_frame<'a>(r: &mut Reader<'a>) -> Option<(u64, &'a [u8])> {
    let off = varint(r)?;
    let n = usize::try_from(varint(r)?).ok()?;
    Some((off, r.take(n)?))
}

/// 读 QUIC 变长整数（RFC 9000 §16）。
fn varint(r: &mut Reader) -> Option<u64> {
    let first = r.take(1)?[0];
    let mut v = u64::from(first & 0x3f);
    for &c in r.take((1usize << (first >> 6)) - 1)? {
        v = v << 8 | u64::from(c);
    }
    Some(v)
}

/// 客户端 Initial 的包保护密钥。
struct Keys {
    aead: Aes128Gcm,
    iv: [u8; 12],
    hp: Aes128,
}

impl Keys {
    fn new(dcid: &[u8], version: u32) -> Option<Self> {
        let (salt, prefix) = if version == V2 {
            (&SALT_V2, "quicv2 ")
        } else {
            (&SALT_V1, "quic ")
        };
        let (initial, _) = Hkdf::<Sha256>::extract(Some(salt), dcid);
        let client = expand_label(&initial, "client in", 32)?;
        let key = expand_label(&client, &format!("{prefix}key"), 16)?;
        let iv = expand_label(&client, &format!("{prefix}iv"), 12)?;
        let hp = expand_label(&client, &format!("{prefix}hp"), 16)?;
        Some(Self {
            aead: Aes128Gcm::new(GenericArray::from_slice(&key)),
            iv: iv.try_into().ok()?,
            hp: Aes128::new(GenericArray::from_slice(&hp)),
        })
    }

    /// 第 pn 个包的 nonce：iv 末 8 字节异或包号。
    fn nonce(&self, pn: u64) -> [u8; 12] {
        let mut n = self.iv;
        for (d, s) in n[4..].iter_mut().zip(pn.to_be_bytes()) {
            *d ^= s;
        }
        n
    }

    /// 包头保护的掩码，取样从包号字段后 4 字节起。
    fn mask(&self, sample: &[u8]) -> [u8; 16] {
        let mut m = GenericArray::clone_from_slice(sample);
        self.hp.encrypt_block(&mut m);
        m.into()
    }

    /// 去掉包头保护并解密，返回明文帧；解不开返回 None。pkt 是整个包（到 Length 为止），不改动它。
    fn open(&self, pkt: &[u8], pn_offset: usize) -> Option<Vec<u8>> {
        let mask = self.mask(pkt.get(pn_offset + 4..pn_offset + 20)?);
        let first = pkt[0] ^ (mask[0] & 0x0f);
        let pn_len = usize::from(first & 0x03) + 1;
        let mut header = pkt[..pn_offset + pn_len].to_vec();
        header[0] = first;
        let mut pn = 0u64;
        for i in 0..pn_len {
            header[pn_offset + i] ^= mask[1 + i];
            pn = pn << 8 | u64::from(header[pn_offset + i]);
        }
        let nonce = self.nonce(pn);
        self.aead
            .decrypt(
                Nonce::from_slice(&nonce),
                Payload {
                    msg: &pkt[pn_offset + pn_len..],
                    aad: &header,
                },
            )
            .ok()
    }
}

/// TLS 1.3 的 HKDF-Expand-Label（上下文为空）。
fn expand_label(secret: &[u8], label: &str, n: usize) -> Option<Vec<u8>> {
    let full = format!("tls13 {label}");
    let mut info = Vec::with_capacity(4 + full.len());
    info.extend_from_slice(&u16::try_from(n).ok()?.to_be_bytes());
    info.push(u8::try_from(full.len()).ok()?);
    info.extend_from_slice(full.as_bytes());
    info.push(0);
    let mut out = vec![0u8; n];
    Hkdf::<Sha256>::from_prk(secret)
        .ok()?
        .expand(&info, &mut out)
        .ok()?;
    Some(out)
}

#[cfg(test)]
#[path = "quic_tests.rs"]
pub(super) mod tests;
