use rcgen::{
    BasicConstraints, CertificateParams, DnType, ExtendedKeyUsagePurpose, IsCa, Issuer, KeyPair,
    KeyUsagePurpose, SanType,
};

use super::*;

const ID_MAIN: &str = "0190a000-0000-7000-8000-00000000000a";
const ID_OTHER: &str = "0190a000-0000-7000-8000-00000000000b";

/// 在 dir 里写一套能通过 `load_identity` 的身份（自签 CA + 带 URI SAN 的客户端证书）。
fn write_identity(dir: &Path, server_id: &str) {
    std::fs::create_dir_all(dir).unwrap();
    let ca_key = KeyPair::generate().unwrap();
    let mut ca = CertificateParams::new(Vec::<String>::new()).unwrap();
    ca.is_ca = IsCa::Ca(BasicConstraints::Unconstrained);
    ca.key_usages = vec![KeyUsagePurpose::KeyCertSign];
    ca.distinguished_name.push(DnType::CommonName, "test-ca");
    let ca_pem = ca.self_signed(&ca_key).unwrap().pem();
    let issuer = Issuer::new(ca, ca_key);
    let key = KeyPair::generate().unwrap();
    let mut leaf = CertificateParams::new(Vec::<String>::new()).unwrap();
    leaf.distinguished_name.push(DnType::CommonName, server_id);
    leaf.extended_key_usages = vec![ExtendedKeyUsagePurpose::ClientAuth];
    leaf.subject_alt_names = vec![SanType::URI(
        format!("spiffe://pandora/server/{server_id}")
            .try_into()
            .unwrap(),
    )];
    let cert = leaf.signed_by(&key, &issuer).unwrap();
    std::fs::write(dir.join("ca.pem"), ca_pem).unwrap();
    std::fs::write(dir.join("cert.pem"), cert.pem()).unwrap();
    std::fs::write(dir.join("key.pem"), key.serialize_pem()).unwrap();
    std::fs::write(dir.join("server_id"), format!("{server_id}\n")).unwrap();
}

fn two_specs(root: &Path) -> Vec<PanelSpec> {
    vec![
        PanelSpec {
            name: "main".into(),
            primary: true,
            address: "a.test:9443".into(),
            channels: Vec::new(),
            identity_dir: root.join("id-main"),
            state_dir: root.to_path_buf(),
        },
        PanelSpec {
            name: "other".into(),
            primary: false,
            address: "b.test:9443".into(),
            channels: Vec::new(),
            identity_dir: root.join("id-other"),
            state_dir: root.join("panels").join("other"),
        },
    ]
}

fn load(d: &Path) -> Result<Identity> {
    load_identity(d)
}

#[test]
fn single_panel_fails_hard_with_enroll_hint() {
    let d = tempfile::tempdir().unwrap();
    let specs = &two_specs(d.path())[..1];
    let e = load_tenants(specs, &load).map(|_| ()).unwrap_err();
    assert!(e.to_string().contains("enroll"), "{e}");
}

#[test]
fn skips_broken_panel_and_all_broken_fails() {
    let d = tempfile::tempdir().unwrap();
    let specs = two_specs(d.path());
    assert!(load_tenants(&specs, &load).is_err());
    write_identity(&specs[1].identity_dir, ID_OTHER);
    let t = load_tenants(&specs, &load).unwrap();
    assert_eq!(t.len(), 1);
    assert_eq!(t[0].spec.name, "other");
}

#[test]
fn loads_both_and_rejects_same_server_id() {
    let d = tempfile::tempdir().unwrap();
    let specs = two_specs(d.path());
    write_identity(&specs[0].identity_dir, ID_MAIN);
    write_identity(&specs[1].identity_dir, ID_OTHER);
    let t = load_tenants(&specs, &load).unwrap();
    assert_eq!(t.len(), 2);
    assert!(t[0].spec.primary);
    write_identity(&specs[1].identity_dir, ID_MAIN);
    let e = load_tenants(&specs, &load).map(|_| ()).unwrap_err();
    assert!(e.to_string().contains("同一个身份"), "{e}");
}

#[test]
fn features_access_only_when_on() {
    assert!(
        !session_features(false, false)
            .iter()
            .any(|f| f == "access_v1")
    );
    assert!(
        session_features(true, false)
            .iter()
            .any(|f| f == "access_v1")
    );
    // defense_v1 同 Go 无条件声明
    assert!(
        session_features(false, false)
            .iter()
            .any(|f| f == "defense_v1")
    );
}

#[test]
fn disabled_fraw_drops_its_features_only() {
    let all = session_features(false, false);
    assert_eq!(without_disabled(all.clone(), &[]), all);
    let off = without_disabled(all.clone(), &["fraw".into()]);
    assert!(
        !off.iter()
            .any(|f| f == "proto_fraw_v1" || f == "fraw_media_v1")
    );
    let kept: Vec<String> = all
        .into_iter()
        .filter(|f| f != "proto_fraw_v1" && f != "fraw_media_v1")
        .collect();
    assert_eq!(off, kept);
}
