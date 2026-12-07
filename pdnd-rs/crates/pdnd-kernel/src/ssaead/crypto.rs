//! 经典 Shadowsocks AEAD 的密钥与加解密（SIP004）。

use aes_gcm::aead::consts::U12;
use aes_gcm::aead::generic_array::GenericArray;
use aes_gcm::aead::{AeadInPlace, KeyInit};
use aes_gcm::{Aes128Gcm, Aes256Gcm, AesGcm};
use chacha20poly1305::{ChaCha20Poly1305, XChaCha20Poly1305};
use hkdf::Hkdf;
use md5::{Digest, Md5};
use sha1::Sha1;

pub(crate) const TAG_LEN: usize = 16;
type Aes192Gcm = AesGcm<aes::Aes192, U12>;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Kind {
    Aes128,
    Aes192,
    Aes256,
    Chacha,
    XChacha,
}

/// 加密方式。salt 长度等于密钥长度。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) struct Method {
    kind: Kind,
    pub(crate) key_len: usize,
}

impl Method {
    pub(crate) fn parse(name: &str) -> Option<Self> {
        let (kind, key_len) = match name {
            "aes-128-gcm" => (Kind::Aes128, 16),
            "aes-192-gcm" => (Kind::Aes192, 24),
            "aes-256-gcm" => (Kind::Aes256, 32),
            "chacha20-ietf-poly1305" => (Kind::Chacha, 32),
            "xchacha20-ietf-poly1305" => (Kind::XChacha, 32),
            _ => return None,
        };
        Some(Self { kind, key_len })
    }

    pub(crate) fn salt_len(self) -> usize {
        self.key_len
    }

    /// 主密钥：EVP_BytesToKey(MD5)。
    pub(crate) fn master_key(self, password: &str) -> Vec<u8> {
        let mut out = Vec::with_capacity(self.key_len + 16);
        let mut prev: Vec<u8> = Vec::new();
        while out.len() < self.key_len {
            let mut h = Md5::new();
            h.update(&prev);
            h.update(password.as_bytes());
            prev = h.finalize().to_vec();
            out.extend_from_slice(&prev);
        }
        out.truncate(self.key_len);
        out
    }

    /// 会话子密钥：HKDF-SHA1(salt, master, "ss-subkey")。
    pub(crate) fn subkey(self, master: &[u8], salt: &[u8]) -> Vec<u8> {
        let mut okm = vec![0u8; self.key_len];
        Hkdf::<Sha1>::new(Some(salt), master)
            .expand(b"ss-subkey", &mut okm)
            .expect("长度合法");
        okm
    }

    /// 解密失败的文案（同 Go：GCM 用标准库 crypto/cipher，ChaCha 用 x/crypto/chacha20poly1305）。
    pub(crate) fn open_error(self) -> &'static str {
        match self.kind {
            Kind::Aes128 | Kind::Aes192 | Kind::Aes256 => "cipher: message authentication failed",
            Kind::Chacha | Kind::XChacha => "chacha20poly1305: message authentication failed",
        }
    }

    pub(crate) fn aead(self, key: &[u8]) -> Aead {
        const LEN: &str = "密钥长度随方法";
        match self.kind {
            Kind::Aes128 => Aead::Aes128(Box::new(Aes128Gcm::new_from_slice(key).expect(LEN))),
            Kind::Aes192 => Aead::Aes192(Box::new(Aes192Gcm::new_from_slice(key).expect(LEN))),
            Kind::Aes256 => Aead::Aes256(Box::new(Aes256Gcm::new_from_slice(key).expect(LEN))),
            Kind::Chacha => {
                Aead::Chacha(Box::new(ChaCha20Poly1305::new_from_slice(key).expect(LEN)))
            }
            Kind::XChacha => {
                Aead::XChacha(Box::new(XChaCha20Poly1305::new_from_slice(key).expect(LEN)))
            }
        }
    }
}

/// 一个会话子密钥上的 AEAD。随机数是小端计数器（XChaCha 24 字节，其余 12 字节）。
pub(crate) enum Aead {
    Aes128(Box<Aes128Gcm>),
    Aes192(Box<Aes192Gcm>),
    Aes256(Box<Aes256Gcm>),
    Chacha(Box<ChaCha20Poly1305>),
    XChacha(Box<XChaCha20Poly1305>),
}

fn nonce<const N: usize>(counter: u64) -> [u8; N] {
    let mut n = [0u8; N];
    n[..8].copy_from_slice(&counter.to_le_bytes());
    n
}

impl Aead {
    /// 原地加密 `out[start..]` 并在末尾追加标签。
    pub(crate) fn seal_at(&self, counter: u64, out: &mut Vec<u8>, start: usize) {
        let buf = &mut out[start..];
        let tag = match self {
            Self::Aes128(c) => c.encrypt_in_place_detached(&nonce::<12>(counter).into(), &[], buf),
            Self::Aes192(c) => c.encrypt_in_place_detached(&nonce::<12>(counter).into(), &[], buf),
            Self::Aes256(c) => c.encrypt_in_place_detached(&nonce::<12>(counter).into(), &[], buf),
            Self::Chacha(c) => c.encrypt_in_place_detached(&nonce::<12>(counter).into(), &[], buf),
            Self::XChacha(c) => c.encrypt_in_place_detached(&nonce::<24>(counter).into(), &[], buf),
        }
        .expect("AEAD 加密不会失败");
        out.extend_from_slice(&tag);
    }

    /// buf 末尾 16 字节是标签；成功后前面是明文。失败时 buf 内容不保证（调用方要试多个密钥就先复制）。
    pub(crate) fn open(&self, counter: u64, buf: &mut [u8]) -> bool {
        if buf.len() < TAG_LEN {
            return false;
        }
        let (body, tag) = buf.split_at_mut(buf.len() - TAG_LEN);
        let tag = GenericArray::from_slice(tag);
        match self {
            Self::Aes128(c) => {
                c.decrypt_in_place_detached(&nonce::<12>(counter).into(), &[], body, tag)
            }
            Self::Aes192(c) => {
                c.decrypt_in_place_detached(&nonce::<12>(counter).into(), &[], body, tag)
            }
            Self::Aes256(c) => {
                c.decrypt_in_place_detached(&nonce::<12>(counter).into(), &[], body, tag)
            }
            Self::Chacha(c) => {
                c.decrypt_in_place_detached(&nonce::<12>(counter).into(), &[], body, tag)
            }
            Self::XChacha(c) => {
                c.decrypt_in_place_detached(&nonce::<24>(counter).into(), &[], body, tag)
            }
        }
        .is_ok()
    }
}

/// TCP 流的一个方向：每用一次随机数加一。
pub(crate) struct StreamCipher {
    aead: Aead,
    counter: u64,
}

impl StreamCipher {
    pub(crate) fn new(aead: Aead, counter: u64) -> Self {
        Self { aead, counter }
    }

    pub(crate) fn open(&mut self, buf: &mut [u8]) -> bool {
        let ok = self.aead.open(self.counter, buf);
        self.counter += 1;
        ok
    }

    pub(crate) fn seal_into(&mut self, plain: &[u8], out: &mut Vec<u8>) {
        let start = out.len();
        out.extend_from_slice(plain);
        self.aead.seal_at(self.counter, out, start);
        self.counter += 1;
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn hex(v: &[u8]) -> String {
        v.iter().map(|b| format!("{b:02x}")).collect()
    }

    #[test]
    fn key_derivation_vectors() {
        // EVP_BytesToKey(MD5, "foobar")：前 16 字节即 md5("foobar")
        let m = Method::parse("aes-256-gcm").unwrap();
        let k = m.master_key("foobar");
        assert_eq!(hex(&k[..16]), "3858f62230ac3c915f300c664312c63f");
        assert_eq!(k.len(), 32);
        assert_eq!(
            Method::parse("aes-192-gcm").unwrap().master_key("x").len(),
            24
        );
        // 子密钥长度随方法
        assert_eq!(m.subkey(&k, &[0u8; 32]).len(), 32);
    }

    #[test]
    fn every_method_roundtrips() {
        for name in [
            "aes-128-gcm",
            "aes-192-gcm",
            "aes-256-gcm",
            "chacha20-ietf-poly1305",
            "xchacha20-ietf-poly1305",
        ] {
            let m = Method::parse(name).unwrap();
            let key = m.subkey(&m.master_key("pw"), &vec![1u8; m.salt_len()]);
            let (mut w, mut r) = (
                StreamCipher::new(m.aead(&key), 0),
                StreamCipher::new(m.aead(&key), 0),
            );
            for msg in [&b"hello"[..], b"", b"world"] {
                let mut out = Vec::new();
                w.seal_into(msg, &mut out);
                assert!(r.open(&mut out), "{name}");
                assert_eq!(&out[..msg.len()], msg);
            }
            let mut bad = Vec::new();
            w.seal_into(b"x", &mut bad);
            bad[0] ^= 1;
            assert!(!r.open(&mut bad), "{name}");
        }
    }
}
