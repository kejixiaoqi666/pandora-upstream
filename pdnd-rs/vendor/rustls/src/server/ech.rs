//! 服务端 Encrypted Client Hello（Pandora 补丁，RFC 9849）。
//!
//! 上游 rustls 0.23 只实现了客户端 ECH。本模块在服务端处理 ClientHello 之前：
//! 找到外层 ClientHello 里的 `encrypted_client_hello` 扩展，用 HPKE 解出
//! EncodedClientHelloInner，按 `ech_outer_extensions` 从外层补全扩展、还原出
//! 内层 ClientHello，再交给原有握手流程；解不开即“拒绝”，用外层继续握手，
//! 并在 EncryptedExtensions 里带 retry_configs。接受时的确认值写在 tls13.rs。

use alloc::boxed::Box;
use alloc::format;
use alloc::vec::Vec;
use core::fmt;

use crate::crypto::hpke::{EncapsulatedSecret, Hpke, HpkeOpener, HpkePrivateKey};
use crate::enums::{AlertDescription, ContentType};
use crate::error::Error;
use crate::msgs::codec::{Codec, Reader};
use crate::msgs::handshake::{
    EchConfigPayload, EncryptedClientHello, HandshakePayload, HpkeSymmetricCipherSuite,
};
use crate::msgs::message::{Message, MessagePayload};

/// `encrypted_client_hello` 扩展号。
const EXT_ECH: u16 = 0xfe0d;
/// `ech_outer_extensions` 扩展号。
const EXT_ECH_OUTER: u16 = 0xfd00;

/// 一把服务端 ECH 密钥：ECHConfig 原始编码（含版本与长度）、HPKE 私钥、是否放进 retry_configs。
pub struct EchServerKey {
    /// 单个 ECHConfig 的完整编码（version || length || contents）。
    pub config: Vec<u8>,
    /// HPKE 私钥（KEM 规定的定长编码）。
    pub private_key: Vec<u8>,
    /// 拒绝 ECH 时是否把这份配置发给客户端重试。
    pub send_as_retry: bool,
}

struct Key {
    raw: Vec<u8>,
    config_id: u8,
    sk: HpkePrivateKey,
    suites: Vec<&'static dyn Hpke>,
}

/// 服务端 ECH 配置，挂在 [`crate::ServerConfig::ech`] 上。
pub struct EchServerConfig {
    keys: Vec<Key>,
    retry: Vec<EchConfigPayload>,
}

impl fmt::Debug for EchServerConfig {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("EchServerConfig")
            .field("keys", &self.keys.len())
            .field("retry", &self.retry.len())
            .finish()
    }
}

impl EchServerConfig {
    /// 用一组密钥和可用的 HPKE 实现建配置；每把密钥至少要有一个可用的 HPKE 套件。
    pub fn new(keys: Vec<EchServerKey>, hpke: &[&'static dyn Hpke]) -> Result<Self, Error> {
        if keys.is_empty() {
            return Err(Error::General("ech: no keys".into()));
        }
        let mut out = Vec::with_capacity(keys.len());
        let mut retry = Vec::new();
        for (i, k) in keys.into_iter().enumerate() {
            let mut r = Reader::init(&k.config);
            let parsed = EchConfigPayload::read(&mut r)
                .map_err(|e| Error::General(format!("ech: keys[{i}]: bad config: {e:?}")))?;
            if r.any_left() {
                return Err(Error::General(format!(
                    "ech: keys[{i}]: trailing bytes after config"
                )));
            }
            let EchConfigPayload::V18(contents) = &parsed else {
                return Err(Error::General(format!(
                    "ech: keys[{i}]: unsupported config version"
                )));
            };
            let kc = &contents.key_config;
            let suites: Vec<&'static dyn Hpke> = hpke
                .iter()
                .copied()
                .filter(|h| {
                    let s = h.suite();
                    s.kem == kc.kem_id && kc.symmetric_cipher_suites.contains(&s.sym)
                })
                .collect();
            if suites.is_empty() {
                return Err(Error::General(format!(
                    "ech: keys[{i}]: no supported HPKE suite"
                )));
            }
            if k.send_as_retry {
                retry.push(parsed.clone());
            }
            out.push(Key {
                raw: k.config,
                config_id: kc.config_id,
                sk: HpkePrivateKey::from(k.private_key),
                suites,
            });
        }
        Ok(Self { keys: out, retry })
    }

    pub(crate) fn retry_configs(&self) -> &[EchConfigPayload] {
        &self.retry
    }
}

/// 一次握手里的 ECH 状态，跨 HelloRetryRequest 保留。
pub(crate) enum EchServerState {
    /// 第一个 ClientHello 带了 ECH 但没解开，按外层握手。
    Rejected,
    /// 已接受：保留 HPKE 上下文给 HRR 后的第二个 ClientHello。
    Accepted {
        opener: Box<dyn HpkeOpener>,
        config_id: u8,
        suite: HpkeSymmetricCipherSuite,
    },
}

impl EchServerState {
    pub(crate) fn accepted(&self) -> bool {
        matches!(self, Self::Accepted { .. })
    }
}

impl fmt::Debug for EchServerState {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(if self.accepted() {
            "EchServerState::Accepted"
        } else {
            "EchServerState::Rejected"
        })
    }
}

/// 处理失败：要发的告警与错误。
pub(crate) type EchFail = (AlertDescription, Error);

fn fail(alert: AlertDescription, why: &str) -> EchFail {
    (alert, Error::General(format!("ech: {why}")))
}

fn illegal(why: &str) -> EchFail {
    fail(AlertDescription::IllegalParameter, why)
}

/// 处理一个（外层）ClientHello。返回 `Some(内层消息)` 表示接受 ECH，应改用内层继续；
/// `None` 表示没带 ECH 或拒绝，用原消息继续（拒绝时 `state` 置为 `Rejected`）。
pub(crate) fn open(
    cfg: &EchServerConfig,
    state: &mut Option<EchServerState>,
    m: &Message<'_>,
    second: bool,
) -> Result<Option<Message<'static>>, EchFail> {
    let MessagePayload::Handshake { encoded, .. } = &m.payload else {
        return Ok(None);
    };
    let raw = encoded.bytes();
    // 握手头 4 字节之后是 ClientHello 本体
    let Some(body) = raw.get(4..) else {
        return Err(fail(AlertDescription::DecodeError, "short client hello"));
    };
    let outer = parse_hello(body).ok_or_else(|| fail(AlertDescription::DecodeError, "bad outer hello"))?;
    let Some(ext) = outer.ext(EXT_ECH) else {
        if second && matches!(state, Some(EchServerState::Accepted { .. })) {
            return Err(fail(
                AlertDescription::MissingExtension,
                "second client hello lacks ech after acceptance",
            ));
        }
        return Ok(None);
    };
    let data = &body[ext.data.clone()];
    let o = parse_outer_ext(data).ok_or_else(|| illegal("bad outer ech extension"))?;
    let payload_abs = ext.data.start + o.payload.start..ext.data.start + o.payload.end;
    let mut aad = body.to_vec();
    aad[payload_abs.clone()].fill(0);
    let payload = &body[payload_abs];
    let enc = &data[o.enc.clone()];

    let plain = match state {
        Some(EchServerState::Rejected) => return Ok(None),
        Some(EchServerState::Accepted {
            opener,
            config_id,
            suite,
        }) => {
            // HRR 之后：enc 必须为空，配置与套件不能变
            if !enc.is_empty() || o.config_id != *config_id || o.suite != *suite {
                return Err(illegal("ech parameters changed after retry"));
            }
            opener
                .open(&aad, payload)
                .map_err(|_| fail(AlertDescription::DecryptError, "decrypt after retry failed"))?
        }
        None if second => {
            // 第一个 ClientHello 没带 ECH，第二个才带：不接受
            return Ok(None);
        }
        None => {
            let mut got = None;
            for k in cfg.keys.iter().filter(|k| k.config_id == o.config_id) {
                let Some(h) = k.suites.iter().find(|h| h.suite().sym == o.suite) else {
                    continue;
                };
                let mut info = Vec::with_capacity(8 + k.raw.len());
                info.extend_from_slice(b"tls ech\0");
                info.extend_from_slice(&k.raw);
                let Ok(mut opener) =
                    h.setup_opener(&EncapsulatedSecret(enc.to_vec()), &info, &k.sk)
                else {
                    continue;
                };
                if let Ok(p) = opener.open(&aad, payload) {
                    got = Some((p, opener));
                    break;
                }
            }
            let Some((p, opener)) = got else {
                *state = Some(EchServerState::Rejected);
                return Ok(None);
            };
            *state = Some(EchServerState::Accepted {
                opener,
                config_id: o.config_id,
                suite: o.suite,
            });
            p
        }
    };

    let inner = rebuild_inner(&plain, body, &outer).ok_or_else(|| illegal("bad inner hello"))?;
    let mut msg = Vec::with_capacity(4 + inner.len());
    msg.push(1);
    let n = inner.len() as u32;
    msg.extend_from_slice(&n.to_be_bytes()[1..]);
    msg.extend_from_slice(&inner);
    let parsed = MessagePayload::new(ContentType::Handshake, m.version, &msg)
        .map_err(|_| illegal("inner hello does not parse"))?;
    let MessagePayload::Handshake { parsed: hmp, .. } = &parsed else {
        return Err(illegal("inner is not a handshake"));
    };
    let HandshakePayload::ClientHello(ch) = &hmp.0 else {
        return Err(illegal("inner is not a client hello"));
    };
    if !matches!(ch.encrypted_client_hello, Some(EncryptedClientHello::Inner)) {
        return Err(illegal("inner hello lacks inner ech marker"));
    }
    Ok(Some(
        Message {
            version: m.version,
            payload: parsed,
        }
        .into_owned(),
    ))
}

struct Ext {
    typ: u16,
    /// 整个扩展（含类型和长度）在本体里的范围
    whole: core::ops::Range<usize>,
    /// 扩展数据在本体里的范围
    data: core::ops::Range<usize>,
}

struct Hello {
    exts: Vec<Ext>,
}

impl Hello {
    fn ext(&self, typ: u16) -> Option<&Ext> {
        self.exts.iter().find(|e| e.typ == typ)
    }
}

fn u16_at(b: &[u8], i: usize) -> Option<u16> {
    Some(u16::from_be_bytes([*b.get(i)?, *b.get(i + 1)?]))
}

/// 解析 ClientHello 本体到扩展表（只取扩展边界，不解释内容）。
fn parse_hello(b: &[u8]) -> Option<Hello> {
    let mut i = 2 + 32;
    let sid = *b.get(i)? as usize;
    i += 1 + sid;
    let cs = u16_at(b, i)? as usize;
    i += 2 + cs;
    let comp = *b.get(i)? as usize;
    i += 1 + comp;
    let total = u16_at(b, i)? as usize;
    i += 2;
    let end = i.checked_add(total)?;
    if end != b.len() {
        return None;
    }
    let exts = parse_exts(b, i, end)?;
    Some(Hello { exts })
}

fn parse_exts(b: &[u8], mut i: usize, end: usize) -> Option<Vec<Ext>> {
    let mut exts = Vec::new();
    while i < end {
        let typ = u16_at(b, i)?;
        let len = u16_at(b, i + 2)? as usize;
        let ds = i + 4;
        let de = ds.checked_add(len)?;
        if de > end {
            return None;
        }
        exts.push(Ext {
            typ,
            whole: i..de,
            data: ds..de,
        });
        i = de;
    }
    Some(exts)
}

struct OuterExt {
    suite: HpkeSymmetricCipherSuite,
    config_id: u8,
    enc: core::ops::Range<usize>,
    payload: core::ops::Range<usize>,
}

/// 解析外层 ECH 扩展：type(1)=outer, kdf(2), aead(2), config_id(1), enc<0..2^16-1>, payload<1..2^16-1>。
fn parse_outer_ext(d: &[u8]) -> Option<OuterExt> {
    if *d.first()? != 0 {
        return None;
    }
    let mut r = Reader::init(d.get(1..5)?);
    let suite = HpkeSymmetricCipherSuite::read(&mut r).ok()?;
    let config_id = *d.get(5)?;
    let el = u16_at(d, 6)? as usize;
    let enc = 8..8 + el;
    let pl = u16_at(d, enc.end)? as usize;
    let ps = enc.end + 2;
    let payload = ps..ps.checked_add(pl)?;
    if payload.end != d.len() || pl == 0 {
        return None;
    }
    Some(OuterExt {
        suite,
        config_id,
        enc,
        payload,
    })
}

/// 由 EncodedClientHelloInner 还原内层 ClientHello 本体：session_id 用外层的，
/// `ech_outer_extensions` 按顺序换成外层对应扩展；末尾填充必须全为 0。
fn rebuild_inner(p: &[u8], outer_body: &[u8], outer: &Hello) -> Option<Vec<u8>> {
    let mut i = 2 + 32;
    if *p.get(i)? != 0 {
        return None; // 编码后的内层 session_id 必须为空
    }
    i += 1;
    let cs_start = i;
    let cs = u16_at(p, i)? as usize;
    i += 2 + cs;
    let comp = *p.get(i)? as usize;
    i += 1 + comp;
    let cs_end = i;
    let total = u16_at(p, i)? as usize;
    i += 2;
    let end = i.checked_add(total)?;
    if end > p.len() || p[end..].iter().any(|&x| x != 0) {
        return None;
    }
    let inner_exts = parse_exts(p, i, end)?;

    // 外层 session_id
    let sid_len = *outer_body.get(34)? as usize;
    let sid = outer_body.get(34..35 + sid_len)?;

    let mut exts = Vec::new();
    let mut cursor = 0usize; // 外层扩展的查找起点，保证引用顺序递增
    for e in &inner_exts {
        if e.typ != EXT_ECH_OUTER {
            exts.extend_from_slice(&p[e.whole.clone()]);
            continue;
        }
        let d = &p[e.data.clone()];
        let n = *d.first()? as usize;
        if n == 0 || n % 2 != 0 || d.len() != 1 + n {
            return None;
        }
        for k in (1..1 + n).step_by(2) {
            let want = u16_at(d, k)?;
            if want == EXT_ECH || want == EXT_ECH_OUTER {
                return None;
            }
            let pos = outer.exts[cursor..]
                .iter()
                .position(|x| x.typ == want)?;
            let found = &outer.exts[cursor + pos];
            exts.extend_from_slice(&outer_body[found.whole.clone()]);
            cursor += pos + 1;
        }
    }
    if exts.len() > u16::MAX as usize {
        return None;
    }

    let mut out = Vec::with_capacity(p.len() + sid.len() + 256);
    out.extend_from_slice(&p[..34]);
    out.extend_from_slice(sid);
    out.extend_from_slice(&p[cs_start..cs_end]);
    out.extend_from_slice(&(exts.len() as u16).to_be_bytes());
    out.extend_from_slice(&exts);
    Some(out)
}
