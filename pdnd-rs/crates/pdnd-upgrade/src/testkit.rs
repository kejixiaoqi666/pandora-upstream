//! 测试用：现场生成的发版密钥、按 Go 格式签清单。不含任何真实密钥。

pub(crate) use base64::Engine;
use ring::rand::{SecureRandom, SystemRandom};
use ring::signature::{Ed25519KeyPair, KeyPair};
use sha2::{Digest, Sha256};

use crate::keyring::{Keyring, key_id};
use crate::manifest::{Artifact, Manifest, arch_key, local_goarch};

pub(crate) const B64: base64::engine::GeneralPurpose = base64::engine::general_purpose::STANDARD;

pub(crate) struct TestKey {
    pub pair: Ed25519KeyPair,
    pub pub_key: [u8; 32],
}

impl TestKey {
    pub(crate) fn from_seed(seed: &[u8; 32]) -> Self {
        let pair = Ed25519KeyPair::from_seed_unchecked(seed).unwrap();
        let pub_key: [u8; 32] = pair.public_key().as_ref().try_into().unwrap();
        Self { pair, pub_key }
    }

    /// 每次现场随机生成。
    pub(crate) fn random() -> Self {
        let mut seed = [0u8; 32];
        SystemRandom::new().fill(&mut seed).unwrap();
        Self::from_seed(&seed)
    }

    /// Go `signmanifest -gen` 写出的私钥文件格式：base64(种子 32 字节 || 公钥 32 字节)。
    pub(crate) fn from_go_private_key_file(text: &str) -> Self {
        let raw = B64.decode(text.trim()).unwrap();
        assert_eq!(raw.len(), 64);
        let k = Self::from_seed(raw[..32].try_into().unwrap());
        assert_eq!(&raw[32..], &k.pub_key);
        k
    }

    pub(crate) fn keyring(&self) -> Keyring {
        Keyring::from_keys(&[self.pub_key])
    }

    /// Go 格式的签名文件 `{"key_id":…,"sig":…}`。
    pub(crate) fn sign(&self, manifest: &[u8]) -> Vec<u8> {
        let sig = self.pair.sign(manifest);
        format!(
            r#"{{"key_id":"{}","sig":"{}"}}"#,
            key_id(&self.pub_key),
            B64.encode(sig.as_ref())
        )
        .into_bytes()
    }
}

pub(crate) fn sha256_hex(b: &[u8]) -> String {
    hex::encode(Sha256::digest(b))
}

/// 本机架构一项的清单字节（字段顺序同 Go 的 json.Marshal）。
pub(crate) fn manifest_for(serial: u64, binary: &[u8]) -> Vec<u8> {
    let mut m = Manifest {
        schema: 1,
        version: "v2026.12.03".into(),
        serial,
        ..Manifest::default()
    };
    m.artifacts.insert(
        arch_key(local_goarch()),
        Artifact {
            file: "pandora-native-linux".into(),
            sha256: sha256_hex(binary),
        },
    );
    serde_json::to_vec(&m).unwrap()
}
