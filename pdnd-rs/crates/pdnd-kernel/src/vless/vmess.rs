//! VMess（AEAD 头）入站请求头，与 Go 版 `kernel/vmess_request.go`、`vmess_codec.go`、`vmess_auth.go` 同口径：
//! `authID[16] | 长度密文[18] | nonce[8] | 头密文[len+16]`；authID 用各用户 cmdKey 派生的 AES 块逐个试解，
//! 时间戳须在 ±120 秒内，authID 2 分钟一代、保 3 代防重放。认证失败、头解不开、重放都排空到对端关
//! （VMess 没有回落）；已认证但请求了不支持的加密或选项则立即断开。body 编解码见 [`super::vmess_body`]。

use std::sync::OnceLock;
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use aes::Aes128;
use aes::cipher::{BlockDecrypt, KeyInit, generic_array::GenericArray};
use aes_gcm::Aes128Gcm;
use aes_gcm::aead::Aead;
use aes_gcm::aead::Payload;
use sha2::{Digest, Sha256};

use super::conn::Step;
use super::request::{CMD_MUX, CMD_TCP, CMD_UDP, Request};
use super::{Shared, UserEntry};
use crate::replay::SaltFilter;
use crate::target::Target;

/// 认证前读请求头的时限，同 Go 版 `requestHeaderTimeout` 默认 10 秒。
pub(super) const HEADER_TIMEOUT: Duration = Duration::from_secs(10);

const VERSION: u8 = 1;
pub(super) const SEC_AES128: u8 = 3;
pub(super) const SEC_CHACHA: u8 = 4;
pub(super) const SEC_NONE: u8 = 5;
pub(super) const SEC_ZERO: u8 = 6;
pub(super) const OPT_CHUNK: u8 = 1;
pub(super) const OPT_MASK: u8 = 4;
pub(super) const OPT_PADDING: u8 = 8;
const OPT_AUTH_LENGTH: u8 = 0x10;
const CMD_KEY_SALT: &[u8] = b"c48619fe-8f02-49e0-b9e9-edf763e17e21";
const KDF_ROOT: &[u8] = b"VMess AEAD KDF";
/// authID 时间戳允许的偏差（秒）。
const MAX_SKEW: i64 = 120;
/// 防重放：2 分钟一代、保 3 代（同 Go 版 vmessAuthIDReplayPeriod / Keep）。
const REPLAY_PERIOD: Duration = Duration::from_secs(120);
const REPLAY_KEEP: usize = 3;
/// 认证前读到这么多字节还凑不出头就排空（头密文上限 4096+16，加 42 字节前缀）。
pub(super) const MAX_HEADER: usize = 42 + 4096 + 16;

/// 每个用户加入时算好：cmdKey 与 authID 解密块（同 Go 版 vmess_auth.go 的预计算）。
pub(crate) struct UserKeys {
    cmd_key: [u8; 16],
    auth: Aes128,
}

impl UserKeys {
    pub(crate) fn new(uuid: &[u8; 16]) -> Self {
        let cmd_key = cmd_key(uuid);
        let k = kdf(&cmd_key, &[b"AES Auth ID Encryption"]);
        Self {
            cmd_key,
            auth: Aes128::new(GenericArray::from_slice(&k[..16])),
        }
    }
}

/// 已认证请求的 body 参数，交给 [`super::vmess_body::VmessStream`]。
pub(crate) struct Body {
    pub(super) key: [u8; 16],
    pub(super) iv: [u8; 16],
    pub(super) resp_v: u8,
    pub(super) option: u8,
    pub(super) security: u8,
}

/// cmdKey = MD5(uuid 16 字节 || 固定盐)。
fn cmd_key(uuid: &[u8; 16]) -> [u8; 16] {
    use md5::Digest as _;
    let mut h = md5::Md5::new();
    h.update(uuid);
    h.update(CMD_KEY_SALT);
    h.finalize().into()
}

/// VMess KDF：以 `"VMess AEAD KDF"` 为根，盐与路径逐层套 HMAC（每层的哈希是上一层的 HMAC）。
pub(super) fn kdf(key: &[u8], path: &[&[u8]]) -> [u8; 32] {
    let mut chain: Vec<&[u8]> = Vec::with_capacity(path.len() + 1);
    chain.push(KDF_ROOT);
    chain.extend_from_slice(path);
    nested(&chain, key)
}

/// `chain` 最后一个是最外层 HMAC 的密钥；空链就是 SHA-256。块长 64、输出 32（同 Go hmac.New 嵌套）。
fn nested(chain: &[&[u8]], msg: &[u8]) -> [u8; 32] {
    let Some((key, rest)) = chain.split_last() else {
        return Sha256::digest(msg).into();
    };
    let mut k = [0u8; 64];
    if key.len() > 64 {
        k[..32].copy_from_slice(&nested(rest, key));
    } else {
        k[..key.len()].copy_from_slice(key);
    }
    let mut buf = Vec::with_capacity(64 + msg.len().max(32));
    buf.extend(k.iter().map(|b| b ^ 0x36));
    buf.extend_from_slice(msg);
    let inner = nested(rest, &buf);
    buf.clear();
    buf.extend(k.iter().map(|b| b ^ 0x5c));
    buf.extend_from_slice(&inner);
    nested(rest, &buf)
}

fn open(key: &[u8], nonce: &[u8], ct: &[u8], aad: &[u8]) -> Option<Vec<u8>> {
    Aes128Gcm::new_from_slice(key)
        .ok()?
        .decrypt(GenericArray::from_slice(nonce), Payload { msg: ct, aad })
        .ok()
}

pub(super) fn seal(key: &[u8], nonce: &[u8], pt: &[u8]) -> Vec<u8> {
    Aes128Gcm::new_from_slice(key)
        .expect("16 字节密钥")
        .encrypt(GenericArray::from_slice(nonce), pt)
        .expect("AES-GCM 加密不会失败")
}

fn now_secs() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| i64::try_from(d.as_secs()).unwrap_or(i64::MAX))
}

/// 用这个用户的解密块试解 authID：CRC32 对上且时间戳在窗口内才算。
fn auth_ok(keys: &UserKeys, id: &[u8; 16], now: i64) -> bool {
    let mut b = GenericArray::clone_from_slice(id);
    keys.auth.decrypt_block(&mut b);
    if u32::from_be_bytes([b[12], b[13], b[14], b[15]]) != crc32fast::hash(&b[..12]) {
        return false;
    }
    let ts = i64::from_be_bytes(b[..8].try_into().expect("8 字节"));
    (now - MAX_SKEW..=now + MAX_SKEW).contains(&ts)
}

/// 全进程共用的 authID 防重放表（同 Go 版每个入站一份；进程内 authID 碰撞只来自重放）。
fn replay() -> &'static SaltFilter {
    static F: OnceLock<SaltFilter> = OnceLock::new();
    F.get_or_init(|| SaltFilter::with_period(REPLAY_PERIOD, REPLAY_KEEP))
}

impl Shared {
    /// 按 authID 找用户（逐个试解，同 Go 版）。
    fn vmess_auth(&self, id: &[u8; 16]) -> Option<std::sync::Arc<UserEntry>> {
        let now = now_secs();
        self.users
            .read()
            .unwrap_or_else(|e| e.into_inner())
            .by_uuid
            .values()
            .find(|u| u.vmess.as_ref().is_some_and(|k| auth_ok(k, id, now)))
            .cloned()
    }
}

/// 对已读到的字节判定：认证失败、头解不开、重放返回 Rejected（排空）；不支持的选项返回 Err（断开）。
pub(super) fn judge(b: &[u8], sh: &Shared) -> Result<Step, String> {
    let Some(id) = b.get(..16) else {
        return Ok(Step::More);
    };
    let id: [u8; 16] = id.try_into().expect("16 字节");
    let Some(user) = sh.vmess_auth(&id) else {
        let e = crate::connerr::mark(crate::connerr::Category::Auth, "vmess auth id rejected");
        return Ok(Step::Rejected(e));
    };
    if b.len() < 42 {
        return Ok(Step::More);
    }
    let key = &user.vmess.as_ref().expect("vmess 用户必有密钥").cmd_key;
    let nonce = &b[34..42];
    let k = |salt: &[u8]| kdf(key, &[salt, &id, nonce]);
    let Some(len) = open(
        &k(b"VMess Header AEAD Key_Length")[..16],
        &k(b"VMess Header AEAD Nonce_Length")[..12],
        &b[16..34],
        &id,
    )
    .filter(|p| p.len() == 2) else {
        let e = std::io::Error::other("vmess header length authentication failed");
        return Ok(Step::Rejected(e));
    };
    let len = usize::from(u16::from_be_bytes([len[0], len[1]]));
    if !(42..=4096).contains(&len) {
        let e = std::io::Error::other(format!("vmess header length {len} invalid"));
        return Ok(Step::Rejected(e));
    }
    let used = 42 + len + 16;
    let Some(ct) = b.get(42..used) else {
        return Ok(Step::More);
    };
    let Some(h) = open(
        &k(b"VMess Header AEAD Key")[..16],
        &k(b"VMess Header AEAD Nonce")[..12],
        ct,
        &id,
    ) else {
        let e = std::io::Error::other("vmess header authentication failed");
        return Ok(Step::Rejected(e));
    };
    // 同 Go 版：重放检查在头解开之后
    if !replay().check_and_add(&id) {
        let e = crate::defense::replayed("vmess replayed request");
        return Ok(Step::Rejected(e));
    }
    match parse_header(&h)? {
        Some((req, body)) => Ok(Step::Accepted(
            Request {
                vmess: Some(Box::new(body)),
                reply: Vec::new(),
                ..req
            },
            user,
            used,
        )),
        None => Ok(Step::Rejected(std::io::Error::other(
            "vmess header invalid",
        ))),
    }
}

/// 解开的头：`Ok(None)` 是格式错（排空），`Err` 是已认证但选项不支持（断开）。
fn parse_header(h: &[u8]) -> Result<Option<(Request, Body)>, String> {
    let cmd = h[37];
    if h[0] != VERSION || !matches!(cmd, 1..=3) || !valid_hash(h) {
        return Ok(None);
    }
    let (security, option) = (h[35] & 0x0f, h[34]);
    if !matches!(security, SEC_NONE | SEC_ZERO | SEC_AES128 | SEC_CHACHA) {
        return Err(format!("vmess security {security} 不支持"));
    }
    let chunk = option & OPT_CHUNK != 0;
    let aead = matches!(security, SEC_AES128 | SEC_CHACHA);
    if aead && !chunk {
        return Err("vmess AES-GCM / ChaCha 必须分块".into());
    }
    if option & OPT_AUTH_LENGTH != 0 {
        return Err("vmess AuthenticatedLength（实验）不支持".into());
    }
    if option & OPT_PADDING != 0 && option & OPT_MASK == 0 {
        return Err("vmess GlobalPadding 需要 ChunkMasking".into());
    }
    if !aead && !chunk && option != 0 {
        return Err("vmess 分块选项需要 ChunkStream".into());
    }
    if !aead && cmd == CMD_UDP && !chunk {
        return Err("vmess UDP 必须分块".into());
    }
    let target = if cmd == CMD_MUX {
        None
    } else {
        let Some(t) = parse_addr(&h[38..]) else {
            return Ok(None);
        };
        Some(t)
    };
    let mut key = [0u8; 16];
    let mut iv = [0u8; 16];
    key.copy_from_slice(&h[17..33]);
    iv.copy_from_slice(&h[1..17]);
    let req = Request {
        uuid: [0; 16],
        vision: false,
        cmd: if cmd == CMD_TCP { CMD_TCP } else { cmd },
        target,
        vmess: None,
        reply: Vec::new(),
    };
    Ok(Some((
        req,
        Body {
            key,
            iv,
            resp_v: h[33],
            option,
            security,
        },
    )))
}

/// `port(2) | atyp(1 v4 / 2 域名 / 3 v6) | 地址`。
fn parse_addr(b: &[u8]) -> Option<Target> {
    let port = u16::from_be_bytes([*b.first()?, *b.get(1)?]);
    if port == 0 {
        return None;
    }
    match *b.get(2)? {
        1 => {
            let ip: [u8; 4] = b.get(3..7)?.try_into().ok()?;
            Some(Target::Ip((ip, port).into()))
        }
        2 => {
            let n = usize::from(*b.get(3)?);
            if n == 0 || n > 253 {
                return None;
            }
            let host = String::from_utf8_lossy(b.get(4..4 + n)?).into_owned();
            Some(Target::Domain(host, port))
        }
        3 => {
            let ip: [u8; 16] = b.get(3..19)?.try_into().ok()?;
            Some(Target::Ip((ip, port).into()))
        }
        _ => None,
    }
}

/// 末 4 字节 = FNV-1a 32 位（前面全部）。
fn valid_hash(h: &[u8]) -> bool {
    let (body, sum) = h.split_at(h.len() - 4);
    let mut x: u32 = 0x811c_9dc5;
    for &c in body {
        x ^= u32::from(c);
        x = x.wrapping_mul(0x0100_0193);
    }
    x.to_be_bytes() == sum
}

#[cfg(test)]
pub(super) mod client {
    //! 测试用 VMess 客户端编码（请求头），对照上面的解码。
    use super::*;
    use aes::cipher::BlockEncrypt;

    pub(crate) fn fnv(b: &[u8]) -> [u8; 4] {
        let mut x: u32 = 0x811c_9dc5;
        for &c in b {
            x ^= u32::from(c);
            x = x.wrapping_mul(0x0100_0193);
        }
        x.to_be_bytes()
    }

    /// 生成整个请求头密文。`addr` 是 `port|atyp|addr` 字节（mux 时空）。
    #[allow(clippy::too_many_arguments)]
    pub(crate) fn header(
        uuid: &[u8; 16],
        ts: i64,
        key: [u8; 16],
        iv: [u8; 16],
        resp_v: u8,
        option: u8,
        security: u8,
        cmd: u8,
        addr: &[u8],
    ) -> Vec<u8> {
        let keys = UserKeys::new(uuid);
        let mut a = [0u8; 16];
        a[..8].copy_from_slice(&ts.to_be_bytes());
        a[8..12].copy_from_slice(&rand::random::<[u8; 4]>());
        let crc = crc32fast::hash(&a[..12]);
        a[12..].copy_from_slice(&crc.to_be_bytes());
        let mut blk = GenericArray::clone_from_slice(&a);
        keys.auth.encrypt_block(&mut blk);
        let id: [u8; 16] = blk.into();
        let mut h = vec![VERSION];
        h.extend_from_slice(&iv);
        h.extend_from_slice(&key);
        h.extend_from_slice(&[resp_v, option, security, 0, cmd]);
        h.extend_from_slice(addr);
        h.extend_from_slice(&fnv(&h));
        let nonce: [u8; 8] = rand::random();
        let k = |salt: &[u8]| kdf(&keys.cmd_key, &[salt, &id, &nonce]);
        let len = u16::try_from(h.len()).unwrap().to_be_bytes();
        let enc = |key: &[u8], n: &[u8], pt: &[u8]| {
            Aes128Gcm::new_from_slice(key)
                .unwrap()
                .encrypt(GenericArray::from_slice(n), Payload { msg: pt, aad: &id })
                .unwrap()
        };
        let mut out = id.to_vec();
        out.extend(enc(
            &k(b"VMess Header AEAD Key_Length")[..16],
            &k(b"VMess Header AEAD Nonce_Length")[..12],
            &len,
        ));
        out.extend_from_slice(&nonce);
        out.extend(enc(
            &k(b"VMess Header AEAD Key")[..16],
            &k(b"VMess Header AEAD Nonce")[..12],
            &h,
        ));
        out
    }

    pub(crate) fn now() -> i64 {
        now_secs()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn kdf_matches_hmac_chain() {
        // 只有根一层时就是 HMAC-SHA256(key="VMess AEAD KDF", msg)
        use hmac::Mac;
        let mut m = <hmac::Hmac<Sha256> as Mac>::new_from_slice(KDF_ROOT).unwrap();
        m.update(b"abc");
        let want: [u8; 32] = m.finalize().into_bytes().into();
        assert_eq!(kdf(b"abc", &[]), want);
        // 两层：HMAC(H=HMAC(sha256, root), key=salt)(msg)，与手写的通用 HMAC 对照
        let h1 = |m: &[u8]| {
            let mut x = <hmac::Hmac<Sha256> as Mac>::new_from_slice(KDF_ROOT).unwrap();
            x.update(m);
            <[u8; 32]>::from(x.finalize().into_bytes())
        };
        let salt = b"AES Auth ID Encryption";
        let mut k = [0u8; 64];
        k[..salt.len()].copy_from_slice(salt);
        let mut inner: Vec<u8> = k.iter().map(|b| b ^ 0x36).collect();
        inner.extend_from_slice(b"key");
        let mut outer: Vec<u8> = k.iter().map(|b| b ^ 0x5c).collect();
        outer.extend_from_slice(&h1(&inner));
        assert_eq!(kdf(b"key", &[salt]), h1(&outer));
    }

    #[test]
    fn header_rules() {
        let h = |sec: u8, opt: u8, cmd: u8| {
            let mut h = vec![VERSION];
            h.extend_from_slice(&[1; 32]);
            h.extend_from_slice(&[0, opt, sec, 0, cmd, 0, 80, 1, 127, 0, 0, 1]);
            h.extend_from_slice(&client::fnv(&h));
            parse_header(&h)
        };
        assert!(h(SEC_AES128, OPT_CHUNK, CMD_TCP).unwrap().is_some());
        assert!(h(SEC_AES128, 0, CMD_TCP).is_err());
        assert!(h(2, OPT_CHUNK, CMD_TCP).is_err());
        assert!(h(SEC_CHACHA, OPT_CHUNK | OPT_AUTH_LENGTH, CMD_TCP).is_err());
        assert!(h(SEC_CHACHA, OPT_CHUNK | OPT_PADDING, CMD_TCP).is_err());
        assert!(h(SEC_ZERO, OPT_MASK, CMD_TCP).is_err());
        assert!(h(SEC_ZERO, 0, CMD_UDP).is_err());
        assert!(h(SEC_ZERO, 0, CMD_TCP).unwrap().is_some());
        assert!(h(SEC_NONE, OPT_CHUNK, CMD_UDP).unwrap().is_some());
        // 命令字不认、校验和错：格式错（排空）
        assert!(h(SEC_NONE, 0, 9).unwrap().is_none());
        let mut bad = vec![VERSION];
        bad.extend_from_slice(&[0; 45]);
        assert!(parse_header(&bad).unwrap().is_none());
    }
}
