//! TLS 记录与 ClientHello / ServerHello 的最小解析，同 Go `v3_server.go` / `v3_constrat.go`。

use std::io;

use hmac::{Hmac, Mac};
use sha1::Sha1;
use sha2::{Digest, Sha256};
use tokio::io::AsyncRead;

use crate::connerr::read_full;

pub(crate) const HEADER: usize = 5;
pub(super) const HMAC_LEN: usize = 4;
pub(crate) const HMAC_HEADER: usize = HEADER + HMAC_LEN;
pub(crate) const ALERT: u8 = 21;
pub(super) const HANDSHAKE: u8 = 22;
pub(crate) const APP_DATA: u8 = 23;
const RANDOM: usize = 32;
const SESSION_ID: usize = 32;
const SERVER_RANDOM_AT: usize = HEADER + 1 + 3 + 2;
const SESSION_ID_LEN_AT: usize = SERVER_RANDOM_AT + RANDOM;

pub(crate) type HmacSha1 = Hmac<Sha1>;

pub(crate) fn mac(password: &str) -> HmacSha1 {
    HmacSha1::new_from_slice(password.as_bytes()).expect("HMAC 接受任意长度的键")
}

/// 当前状态的 HMAC 前 4 字节（不重置，同 Go `Sum(nil)[:4]`）。
pub(crate) fn sum4(m: &HmacSha1) -> [u8; HMAC_LEN] {
    let o = m.clone().finalize().into_bytes();
    [o[0], o[1], o[2], o[3]]
}

/// 握手期服务端应用数据的异或密钥：SHA256(口令 | ServerRandom)。
pub(crate) fn kdf(password: &str, server_random: &[u8]) -> [u8; 32] {
    let mut h = Sha256::new();
    h.update(password.as_bytes());
    h.update(server_random);
    h.finalize().into()
}

/// 读一条完整的 TLS 记录（含 5 字节头）。两段都按 Go `io.ReadFull`（同 `extractFrame`）：
/// 一个字节都没读到对端就关是正常关闭，读了半截是截断。
pub(crate) async fn read_frame<R: AsyncRead + Unpin>(r: &mut R) -> io::Result<Vec<u8>> {
    let mut h = [0u8; HEADER];
    read_full(r, &mut h).await?;
    let len = usize::from(u16::from_be_bytes([h[3], h[4]]));
    let mut f = Vec::with_capacity(HEADER + len);
    f.extend_from_slice(&h);
    f.resize(HEADER + len, 0);
    read_full(r, &mut f[HEADER..]).await?;
    Ok(f)
}

/// v3 认证：SessionID 32 字节，末 4 字节 = HMAC-SHA1(口令, 握手消息体，这 4 字节置 0) 前 4 字节。
/// 不过时给 Go `verifyClientHello` 同款原因。
pub(super) fn verify_client_hello(frame: &[u8], password: &str) -> Result<(), &'static str> {
    const MIN: usize = HEADER + 1 + 3 + 2 + RANDOM + 1 + SESSION_ID;
    const AT: usize = SESSION_ID_LEN_AT + 1 + SESSION_ID - HMAC_LEN;
    if frame.len() < MIN {
        return Err("unexpected EOF");
    }
    if frame[0] != HANDSHAKE {
        return Err("unexpected record type");
    }
    if frame[5] != 1 {
        return Err("unexpected handshake type");
    }
    if usize::from(frame[SESSION_ID_LEN_AT]) != SESSION_ID {
        return Err("unexpected session id length");
    }
    let mut m = mac(password);
    m.update(&frame[HEADER..AT]);
    m.update(&[0; HMAC_LEN]);
    m.update(&frame[AT + HMAC_LEN..]);
    m.verify_truncated_left(&frame[AT..AT + HMAC_LEN])
        .map_err(|_| "hmac mismatch")
}

pub(crate) fn server_random(frame: &[u8]) -> Option<[u8; RANDOM]> {
    if frame.len() < SESSION_ID_LEN_AT || frame[0] != HANDSHAKE || frame[5] != 2 {
        return None;
    }
    frame[SERVER_RANDOM_AT..SESSION_ID_LEN_AT].try_into().ok()
}

/// 小游标：越界一律 None。
struct Cur<'a>(&'a [u8]);

impl<'a> Cur<'a> {
    fn take(&mut self, n: usize) -> Option<&'a [u8]> {
        if self.0.len() < n {
            return None;
        }
        let (a, b) = self.0.split_at(n);
        self.0 = b;
        Some(a)
    }
    fn u8(&mut self) -> Option<u8> {
        self.take(1).map(|b| b[0])
    }
    fn u16(&mut self) -> Option<u16> {
        self.take(2).map(|b| u16::from_be_bytes([b[0], b[1]]))
    }
}

/// ServerHello 的 supported_versions 是否为 TLS 1.3（同 Go `isServerHelloSupportTLS13`，含其按扩展总长计次的写法）。
pub(super) fn server_hello_tls13(frame: &[u8]) -> bool {
    let Some(rest) = frame.get(SESSION_ID_LEN_AT..) else {
        return false;
    };
    let mut c = Cur(rest);
    (|| {
        let sid = c.u8()?;
        c.take(usize::from(sid))?;
        c.take(3)?;
        let n = c.u16()?;
        for _ in 0..n {
            let ty = c.u16()?;
            let len = c.u16()?;
            if ty != 43 {
                c.take(usize::from(len))?;
                continue;
            }
            if len != 2 {
                return Some(false);
            }
            return Some(c.u16()? == 0x0304);
        }
        Some(false)
    })()
    .unwrap_or(false)
}

/// ClientHello 里的 SNI；没有 SNI 扩展返回空串，解析不了返回 None（同 Go 交给 crypto/tls 解析）。
pub(super) fn server_name(frame: &[u8]) -> Option<String> {
    if frame.len() < HEADER || frame[0] != HANDSHAKE {
        return None;
    }
    let mut c = Cur(&frame[HEADER..]);
    if c.u8()? != 1 {
        return None;
    }
    let len = c.take(3)?;
    let len = usize::from(len[0]) << 16 | usize::from(len[1]) << 8 | usize::from(len[2]);
    let mut c = Cur(c.take(len)?);
    c.take(2 + RANDOM)?;
    let sid = c.u8()?;
    c.take(usize::from(sid))?;
    let cs = c.u16()?;
    c.take(usize::from(cs))?;
    let comp = c.u8()?;
    c.take(usize::from(comp))?;
    if c.0.is_empty() {
        return Some(String::new());
    }
    let ext = c.u16()?;
    let mut e = Cur(c.take(usize::from(ext))?);
    while !e.0.is_empty() {
        let ty = e.u16()?;
        let n = e.u16()?;
        let body = e.take(usize::from(n))?;
        if ty != 0 {
            continue;
        }
        let mut s = Cur(body);
        let list = s.u16()?;
        let mut l = Cur(s.take(usize::from(list))?);
        while !l.0.is_empty() {
            let kind = l.u8()?;
            let n = l.u16()?;
            let name = l.take(usize::from(n))?;
            if kind == 0 {
                return std::str::from_utf8(name).ok().map(str::to_owned);
            }
        }
    }
    Some(String::new())
}

#[cfg(test)]
pub(crate) mod client {
    //! 测试用：拼一个带 SNI 与 v3 认证 SessionID 的 ClientHello 记录。
    use super::*;

    pub(crate) fn client_hello(password: &str, sni: &str) -> Vec<u8> {
        let mut body = vec![3, 3];
        body.extend_from_slice(&[0x11; RANDOM]);
        body.push(32);
        body.extend_from_slice(&[0x22; SESSION_ID]);
        body.extend_from_slice(&[0, 2, 0x13, 0x01, 1, 0]);
        let mut sn = vec![0];
        sn.extend_from_slice(&u16::try_from(sni.len()).unwrap().to_be_bytes());
        sn.extend_from_slice(sni.as_bytes());
        let mut list = u16::try_from(sn.len()).unwrap().to_be_bytes().to_vec();
        list.extend_from_slice(&sn);
        let mut ext = vec![0, 0];
        ext.extend_from_slice(&u16::try_from(list.len()).unwrap().to_be_bytes());
        ext.extend_from_slice(&list);
        body.extend_from_slice(&u16::try_from(ext.len()).unwrap().to_be_bytes());
        body.extend_from_slice(&ext);
        let mut hs = vec![1, 0];
        hs.extend_from_slice(&u16::try_from(body.len()).unwrap().to_be_bytes());
        hs.extend_from_slice(&body);
        let mut f = vec![HANDSHAKE, 3, 1];
        f.extend_from_slice(&u16::try_from(hs.len()).unwrap().to_be_bytes());
        f.extend_from_slice(&hs);
        let at = SESSION_ID_LEN_AT + 1 + SESSION_ID - HMAC_LEN;
        f[at..at + HMAC_LEN].fill(0);
        let mut m = mac(password);
        m.update(&f[HEADER..]);
        let h = sum4(&m);
        f[at..at + HMAC_LEN].copy_from_slice(&h);
        f
    }

    /// 带 supported_versions=TLS1.3 的最小 ServerHello 记录。
    pub(crate) fn server_hello(random: [u8; RANDOM], tls13: bool) -> Vec<u8> {
        let mut body = vec![3, 3];
        body.extend_from_slice(&random);
        body.push(0);
        body.extend_from_slice(&[0x13, 0x01, 0]);
        let ext: Vec<u8> = if tls13 {
            vec![0, 43, 0, 2, 3, 4]
        } else {
            Vec::new()
        };
        body.extend_from_slice(&u16::try_from(ext.len()).unwrap().to_be_bytes());
        body.extend_from_slice(&ext);
        let mut hs = vec![2, 0];
        hs.extend_from_slice(&u16::try_from(body.len()).unwrap().to_be_bytes());
        hs.extend_from_slice(&body);
        let mut f = vec![HANDSHAKE, 3, 3];
        f.extend_from_slice(&u16::try_from(hs.len()).unwrap().to_be_bytes());
        f.extend_from_slice(&hs);
        f
    }
}

#[cfg(test)]
mod tests {
    use super::client::*;
    use super::*;

    #[test]
    fn hello_parsing() {
        let f = client_hello("pw", "www.example.com");
        assert_eq!(verify_client_hello(&f, "pw"), Ok(()));
        assert_eq!(verify_client_hello(&f, "pw2"), Err("hmac mismatch"));
        assert_eq!(verify_client_hello(&f[..20], "pw"), Err("unexpected EOF"));
        assert_eq!(server_name(&f).as_deref(), Some("www.example.com"));
        let mut bad = f.clone();
        bad[50] ^= 1;
        assert_eq!(verify_client_hello(&bad, "pw"), Err("hmac mismatch"));
        assert!(server_name(&f[..20]).is_none());
        let s = server_hello([9; 32], true);
        assert_eq!(server_random(&s), Some([9; 32]));
        assert!(server_hello_tls13(&s));
        assert!(!server_hello_tls13(&server_hello([9; 32], false)));
        assert!(server_random(&f).is_none());
    }
}
