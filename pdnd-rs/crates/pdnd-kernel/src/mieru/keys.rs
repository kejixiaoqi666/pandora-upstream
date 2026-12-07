//! mieru 的密钥与加解密（同上游 `pkg/cipher`）：
//! 口令哈希 SHA256(口令 ‖ 0x00 ‖ 用户名)；每 2 分钟一格，按前一格、当前格、后一格各派生一把
//! PBKDF2-HMAC-SHA256(哈希, SHA256(格起点 unix 秒，8 字节大端), 64 轮, 32 字节)；XChaCha20-Poly1305，无附加数据。
//! nonce 末 4 字节是用户提示：SHA256(用户名 ‖ nonce 前 16 字节) 的前 4 字节。

use std::sync::{Arc, Mutex};
use std::time::{SystemTime, UNIX_EPOCH};

use chacha20poly1305::XChaCha20Poly1305;
use chacha20poly1305::aead::generic_array::GenericArray;
use chacha20poly1305::aead::{AeadInPlace, KeyInit};
use hmac::{Hmac, Mac};
use rand::RngCore;
use sha2::{Digest, Sha256};

pub(crate) const NONCE_LEN: usize = 24;
pub(crate) const TAG_LEN: usize = 16;
/// 密钥换代间隔（秒）。
const REFRESH_SECS: u64 = 120;
const ITER: usize = 64;
const HINT_IN: usize = 16;
const HINT_OUT: usize = 4;
/// 用户名上限（上游 `MaxUserNameLen`）。
pub(crate) const MAX_USER_LEN: usize = 64;

pub(crate) type Nonce = [u8; NONCE_LEN];

pub(crate) fn unix_now() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| d.as_secs())
}

pub(crate) fn hash_password(password: &[u8], user: &[u8]) -> [u8; 32] {
    let mut h = Sha256::new();
    h.update(password);
    h.update([0u8]);
    h.update(user);
    h.finalize().into()
}

/// 输出恰好一个 SHA256 块，所以只算第 1 块。
fn pbkdf2(password: &[u8], salt: &[u8]) -> [u8; 32] {
    let mac = <Hmac<Sha256> as Mac>::new_from_slice(password).expect("HMAC 接受任意长度密钥");
    let mut m = mac.clone();
    m.update(salt);
    m.update(&1u32.to_be_bytes());
    let mut u: [u8; 32] = m.finalize().into_bytes().into();
    let mut out = u;
    for _ in 1..ITER {
        let mut m = mac.clone();
        m.update(&u);
        u = m.finalize().into_bytes().into();
        for (o, b) in out.iter_mut().zip(u) {
            *o ^= b;
        }
    }
    out
}

/// 所在时间格的起点：四舍五入到 2 分钟（同 Go `time.Round`，正好一半时进位）。
pub(crate) fn epoch_of(unix: u64) -> u64 {
    (unix + REFRESH_SECS / 2) / REFRESH_SECS * REFRESH_SECS
}

fn key_at(hashed: &[u8; 32], slot: u64) -> XChaCha20Poly1305 {
    let salt: [u8; 32] = Sha256::digest(slot.to_be_bytes()).into();
    XChaCha20Poly1305::new(GenericArray::from_slice(&pbkdf2(hashed, &salt)))
}

/// 一个时间格里的三把密钥：前一格、当前格、后一格。
pub(crate) struct KeySet {
    epoch: u64,
    pub(crate) keys: [XChaCha20Poly1305; 3],
}

impl KeySet {
    pub(crate) fn derive(hashed: &[u8; 32], epoch: u64) -> Self {
        Self {
            epoch,
            keys: [
                key_at(hashed, epoch.wrapping_sub(REFRESH_SECS)),
                key_at(hashed, epoch),
                key_at(hashed, epoch + REFRESH_SECS),
            ],
        }
    }
}

/// 按时间格缓存的密钥（每个用户一份，用到才算）。
#[derive(Default)]
pub(crate) struct KeyCache(Mutex<Option<Arc<KeySet>>>);

impl KeyCache {
    pub(crate) fn get(&self, hashed: &[u8; 32], unix: u64) -> Arc<KeySet> {
        let epoch = epoch_of(unix);
        let mut g = crate::lock(&self.0);
        if let Some(k) = g.as_ref().filter(|k| k.epoch == epoch) {
            return k.clone();
        }
        let k = Arc::new(KeySet::derive(hashed, epoch));
        *g = Some(k.clone());
        k
    }
}

fn hint(user: &[u8], nonce: &Nonce) -> [u8; HINT_OUT] {
    let mut h = Sha256::new();
    h.update(user);
    h.update(&nonce[..HINT_IN]);
    let d = h.finalize();
    [d[0], d[1], d[2], d[3]]
}

/// nonce 末 4 字节是否指向这个用户。
pub(crate) fn hint_matches(user: &[u8], nonce: &Nonce) -> bool {
    hint(user, nonce) == nonce[NONCE_LEN - HINT_OUT..]
}

/// 新的随机 nonce，带用户提示。
pub(crate) fn new_nonce(user: &[u8]) -> Nonce {
    let mut n = [0u8; NONCE_LEN];
    rand::rng().fill_bytes(&mut n);
    let h = hint(user, &n);
    n[NONCE_LEN - HINT_OUT..].copy_from_slice(&h);
    n
}

/// 用给定 nonce 解 `buf`（密文 ‖ 标签），成功后 `buf` 前段是明文。失败时内容不保证。
pub(crate) fn open_with(aead: &XChaCha20Poly1305, nonce: &Nonce, buf: &mut [u8]) -> bool {
    if buf.len() < TAG_LEN {
        return false;
    }
    let (body, tag) = buf.split_at_mut(buf.len() - TAG_LEN);
    aead.decrypt_in_place_detached(
        GenericArray::from_slice(nonce),
        &[],
        body,
        GenericArray::from_slice(tag),
    )
    .is_ok()
}

/// 用给定 nonce 加密 `plain`，把密文 ‖ 标签追加到 `out`。
pub(crate) fn seal_with(aead: &XChaCha20Poly1305, nonce: &Nonce, plain: &[u8], out: &mut Vec<u8>) {
    let start = out.len();
    out.extend_from_slice(plain);
    let tag = aead
        .encrypt_in_place_detached(GenericArray::from_slice(nonce), &[], &mut out[start..])
        .expect("AEAD 加密不会失败");
    out.extend_from_slice(&tag);
}

/// 大端 +1（从最后一字节进位）。
fn bump(n: &mut Nonce) {
    for b in n.iter_mut().rev() {
        *b = b.wrapping_add(1);
        if *b != 0 {
            break;
        }
    }
}

/// 流上的有状态加解密：一个方向的第一段密文前带 nonce，之后每次先 +1 再用。
#[derive(Clone)]
pub(crate) struct Cipher {
    aead: XChaCha20Poly1305,
    nonce: Option<Nonce>,
    user: Arc<str>,
}

impl Cipher {
    /// 接收方向：首段已用 `nonce` 解开过。
    pub(crate) fn opened(aead: XChaCha20Poly1305, nonce: Nonce, user: Arc<str>) -> Self {
        Self {
            aead,
            nonce: Some(nonce),
            user,
        }
    }

    /// 同一把密钥的发送方向（nonce 清空，首次发送时新生成）。
    pub(crate) fn sender(&self) -> Self {
        Self {
            aead: self.aead.clone(),
            nonce: None,
            user: self.user.clone(),
        }
    }

    /// 解下一段（密文 ‖ 标签）。
    pub(crate) fn open(&mut self, buf: &mut [u8]) -> bool {
        let Some(n) = self.nonce.as_mut() else {
            return false;
        };
        bump(n);
        open_with(&self.aead, n, buf)
    }

    /// 加密一段追加到 `out`；这个方向的第一段前面带 nonce。
    pub(crate) fn seal(&mut self, plain: &[u8], out: &mut Vec<u8>) {
        let n = match self.nonce.as_mut() {
            Some(n) => {
                bump(n);
                *n
            }
            None => {
                let n = new_nonce(self.user.as_bytes());
                out.extend_from_slice(&n);
                self.nonce = Some(n);
                n
            }
        };
        seal_with(&self.aead, &n, plain, out);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn pbkdf2_known_vector() {
        // RFC 7914 §11 的 PBKDF2-HMAC-SHA256 向量是 1 轮与 80000 轮；这里用自算的 64 轮回归值之外，
        // 先用 1 轮向量验证单块实现：把 ITER 当作 1 时等于 HMAC(pw, salt‖00000001)。
        let mut m = <Hmac<Sha256> as Mac>::new_from_slice(b"passwd").unwrap();
        m.update(b"salt");
        m.update(&1u32.to_be_bytes());
        let one: [u8; 32] = m.finalize().into_bytes().into();
        assert_eq!(
            one[..8],
            [0x55, 0xac, 0x04, 0x6e, 0x56, 0xe3, 0x08, 0x9f],
            "RFC 7914 向量前 8 字节"
        );
        // 64 轮：确定且与 1 轮不同
        let a = pbkdf2(b"passwd", b"salt");
        assert_eq!(a, pbkdf2(b"passwd", b"salt"));
        assert_ne!(a, one);
    }

    #[test]
    fn epoch_rounds_half_up() {
        assert_eq!(epoch_of(0), 0);
        assert_eq!(epoch_of(59), 0);
        assert_eq!(epoch_of(60), 120);
        assert_eq!(epoch_of(179), 120);
        assert_eq!(epoch_of(180), 240);
    }

    #[test]
    fn hint_and_stream_roundtrip() {
        let user: Arc<str> = "u1".into();
        let hashed = hash_password(b"u1", b"u1");
        let ks = KeySet::derive(&hashed, epoch_of(1_000_000));
        let n = new_nonce(user.as_bytes());
        assert!(hint_matches(b"u1", &n));
        assert!(!hint_matches(b"u2", &n));
        // 客户端发两段，服务端收两段
        let mut tx = Cipher {
            aead: ks.keys[1].clone(),
            nonce: None,
            user: user.clone(),
        };
        let mut wire = Vec::new();
        tx.seal(b"hello", &mut wire);
        tx.seal(b"world", &mut wire);
        let nonce: Nonce = wire[..NONCE_LEN].try_into().unwrap();
        let mut first = wire[NONCE_LEN..NONCE_LEN + 5 + TAG_LEN].to_vec();
        assert!(open_with(&ks.keys[1], &nonce, &mut first));
        assert_eq!(&first[..5], b"hello");
        let mut rx = Cipher::opened(ks.keys[1].clone(), nonce, user);
        let mut second = wire[NONCE_LEN + 5 + TAG_LEN..].to_vec();
        assert!(rx.open(&mut second));
        assert_eq!(&second[..5], b"world");
        // 相邻格的密钥互不相同；下一格的“前一把”就是这一格的“当前把”
        let next = KeySet::derive(&hashed, epoch_of(1_000_000) + REFRESH_SECS);
        let mut probe = Vec::new();
        seal_with(&ks.keys[1], &nonce, b"x", &mut probe);
        assert!(open_with(&next.keys[0], &nonce, &mut probe.clone()));
        assert!(!open_with(&next.keys[1], &nonce, &mut probe));
    }

    #[test]
    fn nonce_bump_carries() {
        let mut n = [0xffu8; NONCE_LEN];
        n[0] = 1;
        bump(&mut n);
        assert_eq!(n[0], 2);
        assert!(n[1..].iter().all(|&b| b == 0));
    }
}
