use super::*;

/// 公开夹具（同 Go `frawwire/testdata/preshared-vector.cjs`）。
const VECTOR_JSON: &str = r#"{"version":1,"scope":"01010101010101010101010101010101","user":"public-user-fixture","session":"02020202020202020202020202020202","role":"controlling","issued_at":1800000000,"expires_at":1800000060,"ice":{"usernameFragment":"publicIceUser","password":"publicIceFixturepublicIceFixture","iceLite":false},"candidates":[{"foundation":"1234","priority":2130706431,"address":"192.0.2.1","protocol":1,"port":23456,"type":"host","component":1,"relatedAddress":"","relatedPort":0,"tcpType":"","sdpMid":"","sdpMLineIndex":0}],"dtls":{"role":2,"fingerprints":[{"algorithm":"sha-256","value":"01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01:01"}]},"sctp":{"maxMessageSize":16384},"proof":""}"#;
const VECTOR_PW: &str = "public-preshared-password";
const VECTOR_PROOF_HEX: &str = "00b35ef9c5e6468f9c2f792ec90b89245004c378aaf147bbb0e10a5d04295c88";

fn hex(b: &[u8]) -> String {
    b.iter().map(|x| format!("{x:02x}")).collect()
}

fn any(_: IpAddr) -> bool {
    true
}

/// 对描述做一处改动。
type Mutate = Box<dyn Fn(&mut Params)>;

fn vector() -> Params {
    serde_json::from_str(VECTOR_JSON).unwrap()
}

#[test]
fn marshal_and_mac_match_public_vector() {
    let p = vector();
    assert_eq!(p.marshal(), VECTOR_JSON);
    assert_eq!(
        hex(&p.mac(&credential(VECTOR_PW)).unwrap()),
        VECTOR_PROOF_HEX
    );
    let (signed, wire) = p.sign(&credential(VECTOR_PW)).unwrap();
    let back = decode(wire.as_bytes(), &credential(VECTOR_PW), 1_800_000_010, &any).unwrap();
    assert_eq!(back, signed);
    // 口令不对、过期、未生效、改一个字段都拒
    assert!(decode(wire.as_bytes(), &credential("x"), 1_800_000_010, &any).is_none());
    assert!(decode(wire.as_bytes(), &credential(VECTOR_PW), 1_800_000_060, &any).is_none());
    assert!(decode(wire.as_bytes(), &credential(VECTOR_PW), 1_799_999_990, &any).is_none());
    let tampered = wire.replace("23456", "23457");
    assert!(
        decode(
            tampered.as_bytes(),
            &credential(VECTOR_PW),
            1_800_000_010,
            &any
        )
        .is_none()
    );
    // 地址策略拒掉候选
    assert!(
        decode(
            wire.as_bytes(),
            &credential(VECTOR_PW),
            1_800_000_010,
            &|_| false
        )
        .is_none()
    );
}

#[test]
fn validate_rejects_shape_errors() {
    let now = 1_800_000_010;
    let ok = vector();
    assert!(ok.validate(now, &any));
    let cases: Vec<Mutate> = vec![
        Box::new(|p| p.scope = "0".repeat(32)),
        Box::new(|p| p.session = "AB".repeat(16)),
        Box::new(|p| p.user.clear()),
        Box::new(|p| p.role = "controlled".into()),
        Box::new(|p| p.dtls.role = DTLS_SERVER),
        Box::new(|p| p.ice.ice_lite = true),
        Box::new(|p| p.ice.password = "short".into()),
        Box::new(|p| p.sctp.max_message_size = 65536),
        Box::new(|p| p.expires_at = p.issued_at + 301),
        Box::new(|p| p.dtls.fingerprints[0].value = ["00"; 32].join(":")),
        Box::new(|p| p.dtls.fingerprints.push(p.dtls.fingerprints[0].clone())),
        Box::new(|p| p.candidates.clear()),
        Box::new(|p| p.candidates.push(p.candidates[0].clone())),
        Box::new(|p| p.candidates[0].address = "0.0.0.0".into()),
        Box::new(|p| p.candidates[0].address = "169.254.1.1".into()),
        Box::new(|p| p.candidates[0].address = "fe80::1".into()),
        Box::new(|p| p.candidates[0].address = "224.0.0.1".into()),
        Box::new(|p| p.candidates[0].address = "example.invalid".into()),
        Box::new(|p| p.candidates[0].protocol = 2),
        Box::new(|p| p.candidates[0].typ = "srflx".into()),
        Box::new(|p| p.candidates[0].port = 0),
        Box::new(|p| p.candidates[0].priority = 0),
        Box::new(|p| p.candidates[0].sdp_mid = "0".into()),
        Box::new(|p| p.candidates[0].foundation = "a-b".into()),
    ];
    for (i, f) in cases.iter().enumerate() {
        let mut p = ok.clone();
        f(&mut p);
        assert!(!p.validate(now, &any), "第 {i} 个变形应被拒");
    }
}

#[test]
fn decode_is_strict_json() {
    let extra = VECTOR_JSON.replacen("{\"version\":1,", "{\"version\":1,\"x\":1,", 1);
    assert!(signal::decode::<Params>(extra.as_bytes()).is_none());
    let bad_type = VECTOR_JSON.replace("\"type\":\"host\"", "\"type\":\"bogus\"");
    assert!(signal::decode::<Params>(bad_type.as_bytes()).is_none());
}

fn request(action: &str, desc: Option<&str>, pw: &str) -> String {
    let ch = URL_SAFE_NO_PAD.encode([7u8; 32]);
    let mut r = Request {
        version: 1,
        action: action.into(),
        user: "42".into(),
        challenge: ch,
        session: "ab".repeat(16),
        description: desc.map(|d| RawValue::from_string(d.into()).unwrap()),
        proof: String::new(),
    };
    r.proof = URL_SAFE_NO_PAD.encode(r.mac(pw).unwrap());
    let mut v = serde_json::json!({
        "version": 1, "action": r.action, "user": r.user, "challenge": r.challenge,
        "session": r.session, "proof": r.proof,
    });
    if let Some(d) = desc {
        v["description"] = serde_json::from_str(d).unwrap();
    }
    v.to_string()
}

#[test]
fn request_proof_and_shape() {
    let w = request("prepare", None, "pw");
    let r: Request = signal::decode(w.as_bytes()).unwrap();
    assert!(r.verify("pw"));
    assert!(!r.verify("px"));

    let d = r#"{"a": "<x>", "b": [1, 2]}"#;
    let w = request("start", Some(d), "pw");
    let r: Request = signal::decode(w.as_bytes()).unwrap();
    assert!(r.verify("pw"));

    // start 缺描述、prepare 带描述、描述含 null、描述非对象都拒
    let mut r: Request = signal::decode(request("prepare", None, "pw").as_bytes()).unwrap();
    r.action = "start".into();
    assert!(r.mac("pw").is_none());
    let mut r: Request = signal::decode(request("start", Some(d), "pw").as_bytes()).unwrap();
    r.action = "watch".into();
    assert!(r.mac("pw").is_none());
    let r: Request = signal::decode(br#"{"version":1,"action":"start","user":"42","challenge":"BwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwc","session":"abababababababababababababababab","description":{"a":null},"proof":""}"#).unwrap();
    assert!(r.mac("pw").is_none());
    let r: Request = signal::decode(br#"{"version":1,"action":"start","user":"42","challenge":"BwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwc","session":"abababababababababababababababab","description":[1],"proof":""}"#).unwrap();
    assert!(r.mac("pw").is_none());
    let r: Request = signal::decode(br#"{"version":1,"action":"watch","user":"42","challenge":"BwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwc","session":"abababababababababababababababab","description":null,"proof":""}"#).unwrap();
    assert!(r.mac("pw").is_none());
}

#[test]
fn request_wire_matches_go_marshal() {
    // Go json.Marshal(PresharedRequest)：字段顺序固定、description 紧凑化并做 HTML 转义、proof 为空串
    let r = Request {
        version: 1,
        action: "start".into(),
        user: "u&1".into(),
        challenge: URL_SAFE_NO_PAD.encode([7u8; 32]),
        session: "ab".repeat(16),
        description: Some(RawValue::from_string(r#"{ "k" : "<v>" }"#.into()).unwrap()),
        proof: String::new(),
    };
    let lt = format!("{}u003c", '\\');
    let gt = format!("{}u003e", '\\');
    let amp = format!("{}u0026", '\\');
    let wire = format!(
        r#"{{"version":1,"action":"start","user":"u{amp}1","challenge":"{}","session":"{}","description":{{"k":"{lt}v{gt}"}},"proof":""}}"#,
        r.challenge, r.session
    );
    let mut mac = HmacSha256::new_from_slice(&credential("pw")).unwrap();
    mac.update(b"pandora/fraw/preshared-request/v1\0");
    mac.update(wire.as_bytes());
    let want: [u8; 32] = mac.finalize().into_bytes().into();
    assert_eq!(r.mac("pw").unwrap(), want);
}

#[test]
fn response_omits_empty_fields() {
    assert_eq!(response_json(None, false), r#"{"version":1}"#);
    assert_eq!(response_json(None, true), r#"{"version":1,"closed":true}"#);
    assert_eq!(
        response_json(Some(r#"{ "a":1 }"#), false),
        r#"{"version":1,"description":{"a":1}}"#
    );
}
