//! ACME 账户私钥（P-256）在 SEC1 与 PKCS#8 之间互转。
//! Go 版 account.json 存 SEC1（PEM 类型 "EC PRIVATE KEY"，带 [0] prime256v1 参数，Go 的 ParseECPrivateKey 要它）；
//! instant-acme 只收 PKCS#8。两边都只认 P-256，结构固定，手写 DER 足够，不引新库。

/// id-ecPublicKey
const OID_EC_PUBLIC_KEY: &[u8] = &[0x2a, 0x86, 0x48, 0xce, 0x3d, 0x02, 0x01];
/// prime256v1
const OID_P256: &[u8] = &[0x2a, 0x86, 0x48, 0xce, 0x3d, 0x03, 0x01, 0x07];

fn tlv(tag: u8, content: &[u8]) -> Vec<u8> {
    let mut out = vec![tag];
    let n = content.len();
    if n < 0x80 {
        out.push(n as u8);
    } else if n <= 0xff {
        out.extend_from_slice(&[0x81, n as u8]);
    } else {
        out.extend_from_slice(&[0x82, (n >> 8) as u8, n as u8]);
    }
    out.extend_from_slice(content);
    out
}

/// 读一个 TLV，返回 (标签, 内容)，并把游标推到它后面。
fn read<'a>(buf: &mut &'a [u8]) -> Option<(u8, &'a [u8])> {
    let (&tag, rest) = buf.split_first()?;
    let (&first, rest) = rest.split_first()?;
    let (len, rest) = match first {
        n if n < 0x80 => (usize::from(n), rest),
        0x81 => (usize::from(*rest.first()?), rest.get(1..)?),
        0x82 => (
            usize::from(*rest.first()?) << 8 | usize::from(*rest.get(1)?),
            rest.get(2..)?,
        ),
        _ => return None,
    };
    let content = rest.get(..len)?;
    *buf = &rest[len..];
    Some((tag, content))
}

/// ECPrivateKey → (32 字节私钥, 65 字节公钥点)。
fn parse_ec_private_key(der: &[u8]) -> Result<([u8; 32], Vec<u8>), String> {
    let mut outer = der;
    let (0x30, mut body) = read(&mut outer).ok_or("ECPrivateKey 结构无效")? else {
        return Err("ECPrivateKey 应为 SEQUENCE".into());
    };
    let (0x02, [1]) = read(&mut body).ok_or("ECPrivateKey 缺版本")? else {
        return Err("ECPrivateKey 版本应为 1".into());
    };
    let (0x04, d) = read(&mut body).ok_or("ECPrivateKey 缺私钥")? else {
        return Err("ECPrivateKey 私钥应为 OCTET STRING".into());
    };
    let priv_key: [u8; 32] = d.try_into().map_err(|_| "账户私钥应为 P-256（32 字节）")?;
    let mut public = None;
    while let Some((tag, content)) = read(&mut body) {
        match tag {
            0xa0 => {
                let mut c = content;
                if read(&mut c) != Some((0x06, OID_P256)) {
                    return Err("账户私钥曲线应为 P-256".into());
                }
            }
            0xa1 => {
                let mut c = content;
                if let Some((0x03, [0, point @ ..])) = read(&mut c) {
                    public = Some(point.to_vec());
                }
            }
            _ => {}
        }
    }
    let public = public.ok_or("账户私钥缺公钥")?;
    if public.len() != 65 || public[0] != 4 {
        return Err("账户私钥公钥点格式无效".into());
    }
    Ok((priv_key, public))
}

fn ec_private_key(priv_key: &[u8; 32], public: &[u8], with_params: bool) -> Vec<u8> {
    let mut body = tlv(0x02, &[1]);
    body.extend(tlv(0x04, priv_key));
    if with_params {
        body.extend(tlv(0xa0, &tlv(0x06, OID_P256)));
    }
    let mut bits = vec![0u8];
    bits.extend_from_slice(public);
    body.extend(tlv(0xa1, &tlv(0x03, &bits)));
    tlv(0x30, &body)
}

/// SEC1（Go 写的 account.json）→ PKCS#8（instant-acme / ring 要的形状：内层不带 [0] 参数）。
pub(super) fn pkcs8_from_sec1(sec1: &[u8]) -> Result<Vec<u8>, String> {
    let (d, public) = parse_ec_private_key(sec1)?;
    let mut alg = tlv(0x06, OID_EC_PUBLIC_KEY);
    alg.extend(tlv(0x06, OID_P256));
    let mut body = tlv(0x02, &[0]);
    body.extend(tlv(0x30, &alg));
    body.extend(tlv(0x04, &ec_private_key(&d, &public, false)));
    Ok(tlv(0x30, &body))
}

/// PKCS#8 → SEC1（带 [0] 参数，Go 版能读）。
pub(super) fn sec1_from_pkcs8(pkcs8: &[u8]) -> Result<Vec<u8>, String> {
    let mut outer = pkcs8;
    let (0x30, mut body) = read(&mut outer).ok_or("PKCS#8 结构无效")? else {
        return Err("PKCS#8 应为 SEQUENCE".into());
    };
    let _version = read(&mut body).ok_or("PKCS#8 缺版本")?;
    let (0x30, alg) = read(&mut body).ok_or("PKCS#8 缺算法")? else {
        return Err("PKCS#8 算法应为 SEQUENCE".into());
    };
    let mut a = alg;
    if read(&mut a) != Some((0x06, OID_EC_PUBLIC_KEY)) || read(&mut a) != Some((0x06, OID_P256)) {
        return Err("账户私钥应为 P-256".into());
    }
    let (0x04, inner) = read(&mut body).ok_or("PKCS#8 缺私钥")? else {
        return Err("PKCS#8 私钥应为 OCTET STRING".into());
    };
    let (d, public) = parse_ec_private_key(inner)?;
    Ok(ec_private_key(&d, &public, true))
}

pub(super) fn pem(label: &str, der: &[u8]) -> String {
    use base64::Engine;
    let b64 = base64::engine::general_purpose::STANDARD.encode(der);
    let mut out = format!("-----BEGIN {label}-----\n");
    for chunk in b64.as_bytes().chunks(64) {
        out.push_str(std::str::from_utf8(chunk).unwrap_or_default());
        out.push('\n');
    }
    out.push_str(&format!("-----END {label}-----\n"));
    out
}

/// 读单个 PEM 块，要求类型为 `label`。
pub(super) fn unpem(label: &str, text: &str) -> Result<Vec<u8>, String> {
    use base64::Engine;
    let begin = format!("-----BEGIN {label}-----");
    let end = format!("-----END {label}-----");
    let start = text.find(&begin).ok_or_else(|| {
        if text.contains("-----BEGIN ") {
            format!("账户私钥类型应为 {label}")
        } else {
            "账户私钥 PEM 无效".to_owned()
        }
    })?;
    let rest = &text[start + begin.len()..];
    let stop = rest.find(&end).ok_or("账户私钥 PEM 无效")?;
    let body: String = rest[..stop]
        .chars()
        .filter(|c| !c.is_whitespace())
        .collect();
    base64::engine::general_purpose::STANDARD
        .decode(body)
        .map_err(|e| format!("账户私钥 PEM 无效: {e}"))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn roundtrip_with_ring_key() {
        let (_, p8) = instant_acme::Key::generate_pkcs8().unwrap();
        let sec1 = sec1_from_pkcs8(p8.secret_pkcs8_der()).unwrap();
        // Go 的 SEC1 带 [0] 参数，长度固定 121
        assert_eq!(sec1.len(), 121);
        let back = pkcs8_from_sec1(&sec1).unwrap();
        instant_acme::Key::from_pkcs8_der(back.into()).expect("转回的 PKCS#8 instant-acme 能读");
        let text = pem("EC PRIVATE KEY", &sec1);
        assert_eq!(unpem("EC PRIVATE KEY", &text).unwrap(), sec1);
        assert!(
            unpem("PRIVATE KEY", &text)
                .unwrap_err()
                .contains("类型应为")
        );
    }

    #[test]
    fn go_written_sec1() {
        // Go x509.MarshalECPrivateKey 产出的固定样例（测试用随机密钥）
        let sec1 = ec_private_key(&[7u8; 32], &[4u8; 65], true);
        let p8 = pkcs8_from_sec1(&sec1).unwrap();
        assert_eq!(sec1_from_pkcs8(&p8).unwrap(), sec1);
        assert!(parse_ec_private_key(&ec_private_key(&[7u8; 32], &[4u8; 65], false)).is_ok());
    }
}
