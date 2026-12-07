use crate::testkit::*;
use crate::*;
use base64::Engine;

const GOARCH: &str = "amd64";

fn good_manifest(serial: u64) -> Vec<u8> {
    format!(
        r#"{{"schema":1,"version":"v2026.12.03","serial":{serial},"artifacts":{{"linux-amd64":{{"file":"pandora-native-linux-amd64","sha256":"{}"}},"linux-arm64":{{"file":"pandora-native-linux-arm64","sha256":"{}"}}}}}}"#,
        "a".repeat(64),
        "b".repeat(64)
    )
    .into_bytes()
}

#[test]
fn check_normal() {
    let k = TestKey::random();
    let m = good_manifest(200);
    let (man, art) = check(&k.keyring(), &m, &k.sign(&m), 100, GOARCH).unwrap();
    assert_eq!(man.serial, 200);
    assert_eq!(art.file, "pandora-native-linux-amd64");
    let (_, art) = check(&k.keyring(), &m, &k.sign(&m), 100, "arm64").unwrap();
    assert_eq!(art.sha256, "b".repeat(64));
}

/// 验收用例一：签名错一律拒绝（signature_invalid）。
#[test]
fn bad_signature_rejected() {
    let k = TestKey::random();
    let other = TestKey::random();
    let m = good_manifest(200);
    let sig = k.sign(&m);
    let cases: Vec<(&str, Keyring, Vec<u8>, Vec<u8>)> = vec![
        ("别的私钥签的", k.keyring(), m.clone(), other.sign(&m)),
        ("清单被改过", k.keyring(), good_manifest(201), sig.clone()),
        ("公钥环为空", Keyring::default(), m.clone(), sig.clone()),
        (
            "签名不是 JSON",
            k.keyring(),
            m.clone(),
            b"not json".to_vec(),
        ),
        (
            "key_id 不合规",
            k.keyring(),
            m.clone(),
            br#"{"key_id":"XYZ","sig":"AA=="}"#.to_vec(),
        ),
        (
            "签名长度不对",
            k.keyring(),
            m.clone(),
            format!(r#"{{"key_id":"{}","sig":"AAAA"}}"#, key_id(&k.pub_key)).into_bytes(),
        ),
        ("签名文件超长", k.keyring(), m.clone(), vec![b' '; 5000]),
    ];
    for (name, ring, man, s) in cases {
        let e = check(&ring, &man, &s, 100, GOARCH).unwrap_err();
        assert_eq!(e.code, REASON_SIGNATURE_INVALID, "{name}: {e}");
    }
    // 签名错时先于清单校验报出（同 Go 的顺序）
    let e = check(&k.keyring(), b"{}", &other.sign(b"{}"), 100, GOARCH).unwrap_err();
    assert_eq!(e.code, REASON_SIGNATURE_INVALID);
}

#[test]
fn manifest_invalid_cases() {
    let k = TestKey::random();
    let sha = "c".repeat(64);
    for (name, body) in [
        (
            "schema 不是 1",
            format!(
                r#"{{"schema":2,"version":"v","serial":5,"artifacts":{{"linux-amd64":{{"file":"f","sha256":"{sha}"}}}}}}"#
            ),
        ),
        (
            "version 空",
            format!(
                r#"{{"schema":1,"version":"","serial":5,"artifacts":{{"linux-amd64":{{"file":"f","sha256":"{sha}"}}}}}}"#
            ),
        ),
        (
            "serial 为 0",
            format!(
                r#"{{"schema":1,"version":"v","serial":0,"artifacts":{{"linux-amd64":{{"file":"f","sha256":"{sha}"}}}}}}"#
            ),
        ),
        (
            "artifacts 空",
            r#"{"schema":1,"version":"v","serial":5,"artifacts":{}}"#.to_owned(),
        ),
        (
            "sha256 大写",
            format!(
                r#"{{"schema":1,"version":"v","serial":5,"artifacts":{{"linux-amd64":{{"file":"f","sha256":"{}"}}}}}}"#,
                "C".repeat(64)
            ),
        ),
        (
            "文件名带斜杠",
            format!(
                r#"{{"schema":1,"version":"v","serial":5,"artifacts":{{"linux-amd64":{{"file":"../x","sha256":"{sha}"}}}}}}"#
            ),
        ),
        (
            "后面有多余内容",
            format!(
                r#"{{"schema":1,"version":"v","serial":5,"artifacts":{{"linux-amd64":{{"file":"f","sha256":"{sha}"}}}}}} {{}}"#
            ),
        ),
        (
            "没有本机架构",
            format!(
                r#"{{"schema":1,"version":"v","serial":5,"artifacts":{{"linux-riscv64":{{"file":"f","sha256":"{sha}"}}}}}}"#
            ),
        ),
    ] {
        let b = body.into_bytes();
        let e = check(&k.keyring(), &b, &k.sign(&b), 1, GOARCH).unwrap_err();
        assert_eq!(e.code, REASON_MANIFEST_INVALID, "{name}: {e}");
    }
    // 未知字段忽略、尾部空白可以
    let b = format!(r#"{{"schema":1,"version":"v","serial":5,"extra":true,"artifacts":{{"linux-amd64":{{"file":"f","sha256":"{sha}","size":1}}}}}}  "#).into_bytes();
    check(&k.keyring(), &b, &k.sign(&b), 1, GOARCH).unwrap();
}

#[test]
fn serial_rules() {
    let k = TestKey::random();
    let m = good_manifest(200);
    let s = k.sign(&m);
    for serial in [0, 200, 300] {
        let e = check(&k.keyring(), &m, &s, serial, GOARCH).unwrap_err();
        assert_eq!(e.code, REASON_SERIAL_NOT_NEWER, "build serial {serial}");
    }
}

/// 与 Go 对拍一：ring 的 ed25519 与 Go crypto/ed25519 同为 RFC 8032 实现。用 RFC 8032 第 7.1 节 TEST 2 的向量核对，
/// 再用同一把（公开的测试向量）钥匙按 Go `signmanifest` 的文件格式签清单、验签。
#[test]
fn rfc8032_vector_and_go_file_format() {
    let seed: [u8; 32] =
        hex::decode("4ccd089b28ff96da9db6c346ec114e0f5b8a319f35aba624da8cf6ed4fb8a6fb")
            .unwrap()
            .try_into()
            .unwrap();
    let k = TestKey::from_seed(&seed);
    assert_eq!(
        hex::encode(k.pub_key),
        "3d4017c3e843895a92b70aa74d1b7ebc9c982ccf2ec4968cc0cd55f12af4660c"
    );
    assert_eq!(
        hex::encode(k.pair.sign(&[0x72]).as_ref()),
        "92a009a9f0d4cab8720e820b5f642540a2b27b5416503f8fb3762223ebdb69da085ac1e43e15996e458f3613d0f11d8c387b2eaeb4302aeeb00d291612bb0c00"
    );

    // Go `signmanifest -gen` 的私钥文件（一行 base64 的 64 字节）与公钥文件（一行 base64 的 32 字节）
    let go_key_file = format!("{}\n", B64.encode([seed.as_slice(), &k.pub_key].concat()));
    let go_pub_file = format!("{}\n", B64.encode(k.pub_key));
    let signer = TestKey::from_go_private_key_file(&go_key_file);
    let ring = Keyring::from_keys(&[parse_public_key(&go_pub_file).unwrap()]);
    // Go json.Marshal(Manifest) 的字节：字段按结构体顺序、map 键排序、无空白
    let m = format!(
        r#"{{"schema":1,"version":"v2026.12.03","serial":1764720000,"artifacts":{{"linux-amd64":{{"file":"pandora-native-linux-amd64","sha256":"{}"}},"linux-arm64":{{"file":"pandora-native-linux-arm64","sha256":"{}"}}}}}}"#,
        "0".repeat(64),
        "1".repeat(64)
    );
    let sig = signer.sign(m.as_bytes());
    let sig_obj: SignatureFile = serde_json::from_slice(&sig).unwrap();
    assert_eq!(sig_obj.key_id, key_id(&k.pub_key));
    // Go 与 ring 都是确定性签名：同钥同消息签出同一串
    assert_eq!(
        B64.decode(&sig_obj.sig).unwrap(),
        k.pair.sign(m.as_bytes()).as_ref()
    );
    let (man, _) = check(&ring, m.as_bytes(), &sig, 1, GOARCH).unwrap();
    // Rust 重新序列化与 Go 的格式逐字节一致（发布脚本可用 Rust 生成清单）
    assert_eq!(serde_json::to_string(&man).unwrap(), m);
}

/// 与 Go 对拍二：仓库里 Go 版内置的公钥被编进来，key_id 算法与 Go 产出的文件名一致。
#[test]
fn builtin_go_keys_embedded() {
    let ring = builtin_keyring().unwrap();
    assert!(!ring.is_empty());
    for (name, text) in crate::keyring::builtin_key_files() {
        let id = key_id(&parse_public_key(text).unwrap());
        assert!(id.len() == 16 && id.bytes().all(|b| b.is_ascii_hexdigit()));
        if let Some(stem) = name
            .strip_prefix("release-")
            .and_then(|s| s.strip_suffix(".pub"))
        {
            assert_eq!(stem, id, "{name}");
        }
    }
}

#[test]
fn public_key_parse() {
    assert!(parse_public_key("AAAA").is_err());
    assert!(parse_public_key("!!").is_err());
    let k = TestKey::random();
    assert_eq!(
        parse_public_key(&format!("  {}\n", B64.encode(k.pub_key))).unwrap(),
        k.pub_key
    );
}
