//! VMess body：读方向解请求 body，写方向先写 AEAD 响应头再加密分块，与 Go 版 `vmess_codec.go` 同口径。
//!
//! 分块 `[2 字节长度][密文][填充]`：ChunkMasking 时长度与 SHAKE128(IV) 流异或；GlobalPadding 时每块
//! 0–63 字节填充，填充长度先于长度掩码从同一条流取；长度 == 标签 + 填充的空块表示对端写完。
//! 不分块（zero / 无选项的 none）时 body 原样读写。
//!
//! UDP（packet 模式）一块一个包；对内把包表示成 `u16 长度 | 数据` 帧，好与 VLESS UDP 共用转发代码。

use std::io;
use std::pin::Pin;
use std::task::{Context, Poll, ready};

use aes_gcm::aead::{AeadInPlace, KeyInit};
use aes_gcm::{Aes128Gcm, aead::generic_array::GenericArray};
use chacha20poly1305::ChaCha20Poly1305;
use sha2::{Digest, Sha256};
use sha3::Shake128;
use sha3::digest::{ExtendableOutput, Update, XofReader};
use tokio::io::{AsyncRead, AsyncWrite, ReadBuf};

use super::vmess::{Body, OPT_CHUNK, OPT_MASK, OPT_PADDING, SEC_AES128, SEC_CHACHA, kdf, seal};

const TAG: usize = 16;
const MAX_PADDING: u16 = 64;
/// 流式单块明文上限；UDP 一包一块，上限是长度字段减去标签与填充。
const STREAM_CHUNK: usize = 15000;
const PACKET_CHUNK: usize = 65535 - TAG - MAX_PADDING as usize;
const READ_BUF: usize = 16 * 1024;

enum Cipher {
    None,
    Aes(Box<Aes128Gcm>),
    ChaCha(Box<ChaCha20Poly1305>),
}

impl Cipher {
    fn new(security: u8, key: &[u8; 16]) -> Self {
        match security {
            SEC_AES128 => Self::Aes(Box::new(Aes128Gcm::new(GenericArray::from_slice(key)))),
            SEC_CHACHA => {
                // ChaCha 的 32 字节密钥 = MD5(k) || MD5(MD5(k))
                use md5::Digest as _;
                let a: [u8; 16] = md5::Md5::digest(key).into();
                let b: [u8; 16] = md5::Md5::digest(a).into();
                let mut k = [0u8; 32];
                k[..16].copy_from_slice(&a);
                k[16..].copy_from_slice(&b);
                Self::ChaCha(Box::new(ChaCha20Poly1305::new(GenericArray::from_slice(
                    &k,
                ))))
            }
            _ => Self::None,
        }
    }

    fn overhead(&self) -> usize {
        if matches!(self, Self::None) { 0 } else { TAG }
    }
}

/// 一个方向的分块状态（AEAD、计数 nonce、掩码流、是否填充）。
struct Chunker {
    cipher: Cipher,
    nonce: [u8; 12],
    count: u16,
    mask: Option<Box<dyn XofReader + Send + Sync>>,
    padding: bool,
}

impl Chunker {
    fn new(security: u8, option: u8, key: &[u8; 16], iv: &[u8; 16], packet: bool) -> Self {
        let cipher = Cipher::new(security, key);
        let mut nonce = [0u8; 12];
        nonce[2..].copy_from_slice(&iv[2..12]);
        let mask = (option & OPT_MASK != 0).then(|| {
            let mut h = Shake128::default();
            h.update(iv);
            Box::new(h.finalize_xof()) as Box<dyn XofReader + Send + Sync>
        });
        let padding = mask.is_some()
            && option & OPT_PADDING != 0
            && (!matches!(cipher, Cipher::None) || packet);
        Self {
            cipher,
            nonce,
            count: 0,
            mask,
            padding,
        }
    }

    fn next_mask(&mut self) -> u16 {
        let mut b = [0u8; 2];
        if let Some(m) = &mut self.mask {
            m.read(&mut b);
        }
        u16::from_be_bytes(b)
    }

    /// 取本块填充长度（先于长度掩码取，同 Go / Xray）。
    fn take_padding(&mut self) -> usize {
        if self.padding {
            usize::from(self.next_mask() % MAX_PADDING)
        } else {
            0
        }
    }

    fn take_mask(&mut self) -> u16 {
        if self.mask.is_some() {
            self.next_mask()
        } else {
            0
        }
    }

    fn step_nonce(&mut self) -> [u8; 12] {
        self.nonce[..2].copy_from_slice(&self.count.to_be_bytes());
        self.count = self.count.wrapping_add(1);
        self.nonce
    }

    /// 把一块明文编码追加到 `out`（空明文即结束块）。
    fn encode(&mut self, pt: &[u8], out: &mut Vec<u8>) {
        let start = out.len();
        out.extend_from_slice(&[0, 0]);
        out.extend_from_slice(pt);
        let body = start + 2;
        let n = self.step_nonce();
        let n = GenericArray::from_slice(&n);
        let tag = match &self.cipher {
            Cipher::None => None,
            Cipher::Aes(c) => Some(c.encrypt_in_place_detached(n, &[], &mut out[body..])),
            Cipher::ChaCha(c) => Some(c.encrypt_in_place_detached(n, &[], &mut out[body..])),
        };
        if let Some(t) = tag {
            out.extend_from_slice(&t.expect("AEAD 加密不会失败"));
        }
        let pad = self.take_padding();
        let len = (out.len() - body + pad) as u16 ^ self.take_mask();
        out[start..body].copy_from_slice(&len.to_be_bytes());
        if pad > 0 {
            let at = out.len();
            out.resize(at + pad, 0);
            rand::fill(&mut out[at..]);
        }
    }

    fn open(&mut self, buf: &mut [u8]) -> io::Result<usize> {
        let n = self.step_nonce();
        let n = GenericArray::from_slice(&n);
        let bad = |_| io::Error::new(io::ErrorKind::InvalidData, "vmess 块认证失败");
        let Some(split) = buf.len().checked_sub(self.cipher.overhead()) else {
            return Err(io::Error::new(io::ErrorKind::InvalidData, "vmess 块过短"));
        };
        let (data, tag) = buf.split_at_mut(split);
        match &self.cipher {
            Cipher::None => {}
            Cipher::Aes(c) => c
                .decrypt_in_place_detached(n, &[], data, GenericArray::from_slice(tag))
                .map_err(bad)?,
            Cipher::ChaCha(c) => c
                .decrypt_in_place_detached(n, &[], data, GenericArray::from_slice(tag))
                .map_err(bad)?,
        }
        Ok(split)
    }
}

/// 读方向状态：原始输入缓冲、已解出的明文、当前块的长度与填充。
struct Reader {
    chunk: Option<Chunker>,
    packet: bool,
    raw: Vec<u8>,
    plain: Vec<u8>,
    pos: usize,
    /// 已读出长度字段的当前块：(总长, 填充)。
    cur: Option<(usize, usize)>,
    done: bool,
}

impl Reader {
    /// 从 `raw` 里解出尽可能多的块到 `plain`；遇到结束块置 done。
    fn decode(&mut self) -> io::Result<()> {
        let Some(ch) = &mut self.chunk else {
            if self.plain.len() == self.pos {
                self.plain.clear();
                self.pos = 0;
            }
            self.plain.append(&mut self.raw);
            return Ok(());
        };
        let mut at = 0;
        loop {
            let (len, pad) = match self.cur {
                Some(c) => c,
                None => {
                    let Some(b) = self.raw.get(at..at + 2) else {
                        break;
                    };
                    let raw_len = u16::from_be_bytes([b[0], b[1]]);
                    let pad = ch.take_padding();
                    let len = usize::from(raw_len ^ ch.take_mask());
                    at += 2;
                    if len < ch.cipher.overhead() + pad {
                        return Err(io::Error::new(
                            io::ErrorKind::InvalidData,
                            format!("vmess 块长度 {len} 无效"),
                        ));
                    }
                    self.cur = Some((len, pad));
                    (len, pad)
                }
            };
            if len == ch.cipher.overhead() + pad {
                // 空块：对端写完（标签与填充仍在线上，等它到齐再算，免得半块留在缓冲里）
                if self.raw.len() < at + len {
                    break;
                }
                self.done = true;
                self.cur = None;
                at += len;
                break;
            }
            if self.raw.len() < at + len {
                break;
            }
            let block = &mut self.raw[at..at + len - pad];
            let n = ch.open(block)?;
            if self.pos == self.plain.len() {
                self.plain.clear();
                self.pos = 0;
            }
            if self.packet {
                self.plain
                    .extend_from_slice(&u16::try_from(n).unwrap_or(u16::MAX).to_be_bytes());
            }
            self.plain.extend_from_slice(&block[..n]);
            at += len;
            self.cur = None;
        }
        self.raw.drain(..at);
        Ok(())
    }
}

/// 写方向状态：待发字节（含未发出的响应头）、UDP 帧拼接缓冲。
struct Writer {
    chunk: Option<Chunker>,
    packet: bool,
    out: Vec<u8>,
    sent: usize,
    frames: Vec<u8>,
    eof_written: bool,
}

impl Writer {
    fn push(&mut self, data: &[u8]) {
        match &mut self.chunk {
            None => self.out.extend_from_slice(data),
            Some(ch) => {
                let limit = if self.packet {
                    PACKET_CHUNK
                } else {
                    STREAM_CHUNK
                };
                for c in data.chunks(limit) {
                    ch.encode(c, &mut self.out);
                }
            }
        }
    }
}

/// 已认证的 VMess 会话流：读出明文、写入明文（首次写或冲刷时先发响应头）。
pub(super) struct VmessStream<S> {
    inner: S,
    rd: Reader,
    wr: Writer,
}

impl<S> VmessStream<S> {
    /// `rest` 是请求头之后已读到的 body 字节；`packet` 为 UDP（一块一包）。
    pub(super) fn new(inner: S, b: &Body, rest: Vec<u8>, packet: bool) -> Self {
        let chunked = b.option & OPT_CHUNK != 0 || matches!(b.security, SEC_AES128 | SEC_CHACHA);
        let rkey: [u8; 16] = Sha256::digest(b.key)[..16].try_into().expect("16 字节");
        let riv: [u8; 16] = Sha256::digest(b.iv)[..16].try_into().expect("16 字节");
        let chunker = |key: &[u8; 16], iv: &[u8; 16]| {
            chunked.then(|| Chunker::new(b.security, b.option, key, iv, packet))
        };
        Self {
            inner,
            rd: Reader {
                chunk: chunker(&b.key, &b.iv),
                packet,
                raw: rest,
                plain: Vec::new(),
                pos: 0,
                cur: None,
                done: false,
            },
            wr: Writer {
                chunk: chunker(&rkey, &riv),
                packet,
                out: response_header(&rkey, &riv, b.resp_v, b.option),
                sent: 0,
                frames: Vec::new(),
                eof_written: false,
            },
        }
    }
}

/// AEAD 响应头：长度密文（明文固定 `[0, 4]`）+ 载荷密文 `[V, option, 0, 0]`。
fn response_header(rkey: &[u8; 16], riv: &[u8; 16], v: u8, option: u8) -> Vec<u8> {
    let mut out = seal(
        &kdf(rkey, &[b"AEAD Resp Header Len Key"])[..16],
        &kdf(riv, &[b"AEAD Resp Header Len IV"])[..12],
        &[0, 4],
    );
    out.extend(seal(
        &kdf(rkey, &[b"AEAD Resp Header Key"])[..16],
        &kdf(riv, &[b"AEAD Resp Header IV"])[..12],
        &[v, option, 0, 0],
    ));
    out
}

impl<S: AsyncWrite + Unpin> VmessStream<S> {
    /// 把待发字节全部写进下层。
    fn poll_drain(&mut self, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        while self.wr.sent < self.wr.out.len() {
            let n = ready!(Pin::new(&mut self.inner).poll_write(cx, &self.wr.out[self.wr.sent..]))?;
            if n == 0 {
                return Poll::Ready(Err(io::ErrorKind::WriteZero.into()));
            }
            self.wr.sent += n;
        }
        self.wr.out.clear();
        self.wr.sent = 0;
        Poll::Ready(Ok(()))
    }
}

impl<S: AsyncRead + Unpin> AsyncRead for VmessStream<S> {
    fn poll_read(
        self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        let me = self.get_mut();
        loop {
            let rd = &mut me.rd;
            if rd.pos < rd.plain.len() {
                let n = buf.remaining().min(rd.plain.len() - rd.pos);
                buf.put_slice(&rd.plain[rd.pos..rd.pos + n]);
                rd.pos += n;
                return Poll::Ready(Ok(()));
            }
            if rd.done {
                return Poll::Ready(Ok(()));
            }
            rd.decode()?;
            if rd.pos < rd.plain.len() || rd.done {
                continue;
            }
            let mut tmp = [0u8; READ_BUF];
            let mut rb = ReadBuf::new(&mut tmp);
            ready!(Pin::new(&mut me.inner).poll_read(cx, &mut rb))?;
            if rb.filled().is_empty() {
                // 下层 EOF：没收到结束块也按结束处理（同 Go 版读到 EOF 收尾）
                me.rd.done = true;
                continue;
            }
            me.rd.raw.extend_from_slice(rb.filled());
        }
    }
}

impl<S: AsyncWrite + Unpin> AsyncWrite for VmessStream<S> {
    fn poll_write(
        self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        data: &[u8],
    ) -> Poll<io::Result<usize>> {
        let me = self.get_mut();
        ready!(me.poll_drain(cx))?;
        if me.wr.packet {
            // 内部帧 `u16 长度 | 数据` → 一包一块
            me.wr.frames.extend_from_slice(data);
            let mut at = 0;
            while let Some(b) = me.wr.frames.get(at..at + 2) {
                let len = usize::from(u16::from_be_bytes([b[0], b[1]]));
                let Some(p) = me.wr.frames.get(at + 2..at + 2 + len) else {
                    break;
                };
                let p = p.to_vec();
                me.wr.push(&p);
                at += 2 + len;
            }
            me.wr.frames.drain(..at);
            return Poll::Ready(Ok(data.len()));
        }
        let n = data.len().min(STREAM_CHUNK);
        me.wr.push(&data[..n]);
        Poll::Ready(Ok(n))
    }

    fn poll_flush(self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        let me = self.get_mut();
        ready!(me.poll_drain(cx))?;
        Pin::new(&mut me.inner).poll_flush(cx)
    }

    fn poll_shutdown(self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        let me = self.get_mut();
        if !me.wr.eof_written {
            me.wr.eof_written = true;
            if let Some(ch) = &mut me.wr.chunk {
                ch.encode(&[], &mut me.wr.out);
            }
        }
        ready!(me.poll_drain(cx))?;
        Pin::new(&mut me.inner).poll_shutdown(cx)
    }
}

#[cfg(test)]
pub(super) mod client {
    //! 测试用客户端：编码请求 body、解码响应（响应头 + 分块），对照上面的服务端。
    use super::*;

    pub(crate) struct Client {
        up: Option<Chunker>,
        head: Vec<u8>,
        rd: Reader,
    }

    impl Client {
        pub(crate) fn new(b: &Body, packet: bool) -> Self {
            let chunked =
                b.option & OPT_CHUNK != 0 || matches!(b.security, SEC_AES128 | SEC_CHACHA);
            let rkey: [u8; 16] = Sha256::digest(b.key)[..16].try_into().unwrap();
            let riv: [u8; 16] = Sha256::digest(b.iv)[..16].try_into().unwrap();
            let mk = |k: &[u8; 16], iv: &[u8; 16]| {
                chunked.then(|| Chunker::new(b.security, b.option, k, iv, packet))
            };
            Self {
                up: mk(&b.key, &b.iv),
                head: response_header(&rkey, &riv, b.resp_v, b.option),
                rd: Reader {
                    chunk: mk(&rkey, &riv),
                    packet,
                    raw: Vec::new(),
                    plain: Vec::new(),
                    pos: 0,
                    cur: None,
                    done: false,
                },
            }
        }

        pub(crate) fn chunked(&self) -> bool {
            self.up.is_some()
        }

        /// 编码一块上行明文（空即结束块；不分块时原样）。
        pub(crate) fn encode(&mut self, pt: &[u8]) -> Vec<u8> {
            let mut out = Vec::new();
            match &mut self.up {
                Some(c) => c.encode(pt, &mut out),
                None => out.extend_from_slice(pt),
            }
            out
        }

        /// 喂入下行字节，返回 (新解出的明文, 是否收到结束块)；先逐字节核对响应头。
        pub(crate) fn feed(&mut self, mut b: &[u8]) -> (Vec<u8>, bool) {
            while !self.head.is_empty() && !b.is_empty() {
                assert_eq!(self.head.remove(0), b[0], "响应头不符");
                b = &b[1..];
            }
            self.rd.raw.extend_from_slice(b);
            self.rd.decode().unwrap();
            let out = self.rd.plain[self.rd.pos..].to_vec();
            self.rd.pos = self.rd.plain.len();
            (out, self.rd.done)
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    fn body(security: u8, option: u8) -> Body {
        Body {
            key: [3; 16],
            iv: [9; 16],
            resp_v: 0x5a,
            option,
            security,
        }
    }

    /// 各加密 / 选项组合：上行解开、下行（响应头 + 分块 + 结束块）客户端能解。
    #[tokio::test]
    async fn roundtrip_all_options() {
        let combos = [
            (SEC_AES128, OPT_CHUNK),
            (SEC_AES128, OPT_CHUNK | OPT_MASK),
            (SEC_AES128, OPT_CHUNK | OPT_MASK | OPT_PADDING),
            (SEC_CHACHA, OPT_CHUNK | OPT_MASK | OPT_PADDING),
            (super::super::vmess::SEC_NONE, OPT_CHUNK | OPT_MASK),
            (super::super::vmess::SEC_ZERO, 0),
        ];
        for (sec, opt) in combos {
            let b = body(sec, opt);
            let mut cl = client::Client::new(&b, false);
            let big = vec![7u8; 40_000];
            let mut up = cl.encode(b"hello ");
            up.extend(cl.encode(&big));
            let chunked = cl.chunked();
            if chunked {
                up.extend(cl.encode(&[]));
            }
            let (a, srv) = tokio::io::duplex(1 << 20);
            // 头后已读到的前 5 字节当 rest 传入
            let rest = up[..5].to_vec();
            let mut vs = VmessStream::new(srv, &b, rest, false);
            let mut a = a;
            a.write_all(&up[5..]).await.unwrap();
            if !chunked {
                a.shutdown().await.unwrap();
            }
            let mut got = Vec::new();
            vs.read_to_end(&mut got).await.unwrap();
            assert_eq!(got.len(), 6 + big.len(), "sec {sec} opt {opt}");
            assert_eq!(&got[..6], b"hello ");
            vs.write_all(&big).await.unwrap();
            vs.shutdown().await.unwrap();
            drop(vs);
            let mut down = Vec::new();
            a.read_to_end(&mut down).await.unwrap();
            let (plain, done) = cl.feed(&down);
            assert_eq!(plain, big, "sec {sec} opt {opt}");
            assert_eq!(done, chunked);
        }
    }

    #[tokio::test]
    async fn packet_mode_one_chunk_per_packet() {
        let b = body(SEC_AES128, OPT_CHUNK | OPT_MASK | OPT_PADDING);
        let mut cl = client::Client::new(&b, true);
        let mut up = cl.encode(b"one");
        up.extend(cl.encode(b"two!"));
        let (mut a, srv) = tokio::io::duplex(1 << 16);
        let mut vs = VmessStream::new(srv, &b, Vec::new(), true);
        a.write_all(&up).await.unwrap();
        let mut f = [0u8; 2 + 3 + 2 + 4];
        vs.read_exact(&mut f).await.unwrap();
        assert_eq!(&f, b"\x00\x03one\x00\x04two!");
        // 下行：帧可以拆开写
        vs.write_all(b"\x00\x05he").await.unwrap();
        vs.write_all(b"llo").await.unwrap();
        vs.flush().await.unwrap();
        let mut buf = vec![0u8; 4096];
        let n = a.read(&mut buf).await.unwrap();
        let (p, _) = cl.feed(&buf[..n]);
        assert_eq!(p, b"\x00\x05hello");
    }

    #[tokio::test]
    async fn bad_tag_is_error() {
        let b = body(SEC_AES128, OPT_CHUNK);
        let mut cl = client::Client::new(&b, false);
        let mut up = cl.encode(b"data");
        let last = up.len() - 1;
        up[last] ^= 1;
        let (mut a, srv) = tokio::io::duplex(1 << 16);
        let mut vs = VmessStream::new(srv, &b, Vec::new(), false);
        a.write_all(&up).await.unwrap();
        let mut x = [0u8; 4];
        assert!(vs.read_exact(&mut x).await.is_err());
    }
}
