//! SS2022 的密钥与加解密小件（SIP022 / SIP023）。

use aes::cipher::{BlockDecrypt, BlockEncrypt, KeyInit, generic_array::GenericArray};
use ring::aead::{AES_128_GCM, AES_256_GCM, Aad, LessSafeKey, Nonce, Tag, UnboundKey};
use sha2::{Digest, Sha256};

pub(crate) const TAG_LEN: usize = 16;
const USER_PSK_DOMAIN: &[u8] = b"pandora/ss2022/user-psk/v1";

/// 用户的 uPSK：SHA-256(域 || 0x00 || 小写 UUID) 取前 key_len 字节，与面板同算法。
pub(crate) fn user_psk(uuid: &str, key_len: usize) -> Vec<u8> {
    let mut h = Sha256::new();
    h.update(USER_PSK_DOMAIN);
    h.update([0u8]);
    h.update(uuid.to_lowercase().as_bytes());
    h.finalize()[..key_len].to_vec()
}

/// 用户表键：blake3(uPSK) 前 16 字节。
pub(crate) fn user_hash(upsk: &[u8]) -> [u8; 16] {
    let mut out = [0u8; 16];
    out.copy_from_slice(&blake3::hash(upsk).as_bytes()[..16]);
    out
}

fn derive(context: &str, psk: &[u8], salt: &[u8], key_len: usize) -> Vec<u8> {
    let mut material = Vec::with_capacity(psk.len() + salt.len());
    material.extend_from_slice(psk);
    material.extend_from_slice(salt);
    blake3::derive_key(context, &material)[..key_len].to_vec()
}

/// 会话子密钥（TCP 用 salt，UDP 用 8 字节 session id）。
pub(crate) fn session_key(psk: &[u8], salt: &[u8]) -> Vec<u8> {
    derive("shadowsocks 2022 session subkey", psk, salt, psk.len())
}

/// 身份子密钥（TCP 的 EIH 用）。
pub(crate) fn identity_key(ipsk: &[u8], salt: &[u8]) -> Vec<u8> {
    derive("shadowsocks 2022 identity subkey", ipsk, salt, ipsk.len())
}

/// AES 单块（EIH 与 UDP 分离头）。
#[derive(Clone)]
pub(crate) enum Block {
    A128(Box<aes::Aes128>),
    A256(Box<aes::Aes256>),
}

impl Block {
    pub(crate) fn new(key: &[u8]) -> Self {
        if key.len() == 16 {
            Self::A128(Box::new(aes::Aes128::new(GenericArray::from_slice(key))))
        } else {
            Self::A256(Box::new(aes::Aes256::new(GenericArray::from_slice(key))))
        }
    }

    pub(crate) fn decrypt(&self, b: &mut [u8; 16]) {
        let g = GenericArray::from_mut_slice(b);
        match self {
            Self::A128(c) => c.decrypt_block(g),
            Self::A256(c) => c.decrypt_block(g),
        }
    }

    pub(crate) fn encrypt(&self, b: &mut [u8; 16]) {
        let g = GenericArray::from_mut_slice(b);
        match self {
            Self::A128(c) => c.encrypt_block(g),
            Self::A256(c) => c.encrypt_block(g),
        }
    }
}

/// AES-GCM，密钥长度 16 或 32。用 ring（汇编实现，rustls 已在用），比纯 Rust 的 aes-gcm 省一半 CPU。
pub(crate) struct Aead(Box<LessSafeKey>);

impl Aead {
    pub(crate) fn new(key: &[u8]) -> Self {
        let alg = if key.len() == 16 {
            &AES_128_GCM
        } else {
            &AES_256_GCM
        };
        Self(Box::new(LessSafeKey::new(
            UnboundKey::new(alg, key).expect("SS2022 密钥长度只有 16 / 32"),
        )))
    }

    /// 原地加密 buf，返回标签。
    pub(crate) fn seal(&self, nonce: &[u8; 12], buf: &mut [u8]) -> [u8; TAG_LEN] {
        let n = Nonce::assume_unique_for_key(*nonce);
        let tag = self
            .0
            .seal_in_place_separate_tag(n, Aad::empty(), buf)
            .expect("GCM 加密不会失败");
        let mut out = [0u8; TAG_LEN];
        out.copy_from_slice(tag.as_ref());
        out
    }

    /// 原地解密 buf（不含标签）。
    pub(crate) fn open(&self, nonce: &[u8; 12], buf: &mut [u8], tag: &[u8]) -> bool {
        let Ok(t) = Tag::try_from(tag) else {
            return false;
        };
        let n = Nonce::assume_unique_for_key(*nonce);
        self.0
            .open_in_place_separate_tag(n, Aad::empty(), t, buf, 0..)
            .is_ok()
    }
}

/// TCP 流的 AEAD：随机数是 12 字节小端计数器，每用一次加一。
pub(crate) struct StreamCipher {
    aead: Aead,
    counter: u64,
}

impl StreamCipher {
    pub(crate) fn new(key: &[u8]) -> Self {
        Self {
            aead: Aead::new(key),
            counter: 0,
        }
    }

    fn next_nonce(&mut self) -> [u8; 12] {
        let mut n = [0u8; 12];
        n[..8].copy_from_slice(&self.counter.to_le_bytes());
        self.counter += 1;
        n
    }

    /// buf 的最后 16 字节是标签；成功后前面是明文。
    pub(crate) fn open(&mut self, buf: &mut [u8]) -> bool {
        let nonce = self.next_nonce();
        let (body, tag) = buf.split_at_mut(buf.len() - TAG_LEN);
        self.aead.open(&nonce, body, tag)
    }

    /// 把 plain 加密后追加到 out（密文 + 标签）。
    pub(crate) fn seal_into(&mut self, plain: &[u8], out: &mut Vec<u8>) {
        let nonce = self.next_nonce();
        let start = out.len();
        out.extend_from_slice(plain);
        let tag = self.aead.seal(&nonce, &mut out[start..]);
        out.extend_from_slice(&tag);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use base64::Engine;

    #[test]
    fn user_psk_vectors() {
        let b64 = |v: &[u8]| base64::engine::general_purpose::STANDARD.encode(v);
        let id = "5f8c6a2e-3b1d-4c7a-9e2f-0a1b2c3d4e5f";
        assert_eq!(b64(&user_psk(id, 16)), "LSrMru66REBR94HS3SQJUQ==");
        assert_eq!(
            b64(&user_psk(id, 32)),
            "LSrMru66REBR94HS3SQJUYSSXOqFXz50ARjdL6oJuzM="
        );
        assert_eq!(user_psk(&id.to_uppercase(), 16), user_psk(id, 16));
    }

    #[test]
    fn stream_roundtrip() {
        let key = [7u8; 16];
        let (mut w, mut r) = (StreamCipher::new(&key), StreamCipher::new(&key));
        for msg in [&b"hello"[..], b"", b"world"] {
            let mut out = Vec::new();
            w.seal_into(msg, &mut out);
            assert!(r.open(&mut out));
            assert_eq!(&out[..msg.len()], msg);
        }
        let mut bad = Vec::new();
        w.seal_into(b"x", &mut bad);
        bad[0] ^= 1;
        assert!(!r.open(&mut bad));
    }
}
