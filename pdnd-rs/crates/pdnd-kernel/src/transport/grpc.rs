//! gRPC（gun）承载：请求体里的 gRPC 消息解出 gun Hunk 数据作上行，下行写成响应体里的消息。

use std::io;
use std::io::Read;
use std::pin::Pin;
use std::task::{Context, Poll, ready};

use bytes::{Bytes, BytesMut};
use futures_channel::mpsc;
use hyper::body::{Body as _, Incoming};
use tokio::io::{AsyncRead, AsyncWrite, ReadBuf};

/// gRPC 单条消息上限，同 Go 版 `16<<20`。
const GRPC_MAX_FRAME: usize = 16 << 20;
/// gun 的 Hunk.data / MultiHunk.data 字段键（字段 1，长度定界）。
const GUN_TAG: u8 = 0x0a;
/// gRPC（gun）双向流 → 字节流：读请求体里的消息，写成响应体里的消息。
pub(super) struct GrpcIo {
    pub(super) body: Incoming,
    pub(super) raw: BytesMut,
    pub(super) pending: Bytes,
    pub(super) gzip: bool,
    pub(super) eof: bool,
    pub(super) tx: mpsc::Sender<Bytes>,
}

fn invalid(m: impl Into<String>) -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, m.into())
}

impl GrpcIo {
    /// 从已收字节里取出一条完整消息的 gun 数据；不够一条返回 None。
    fn take_message(&mut self) -> io::Result<Option<Bytes>> {
        if self.raw.len() < 5 {
            return Ok(None);
        }
        let len = u32::from_be_bytes([self.raw[1], self.raw[2], self.raw[3], self.raw[4]]) as usize;
        if len > GRPC_MAX_FRAME {
            return Err(invalid(format!(
                "grpc message exceeds {GRPC_MAX_FRAME} bytes"
            )));
        }
        if self.raw.len() < 5 + len {
            return Ok(None);
        }
        let flag = self.raw[0];
        let frame = self.raw.split_to(5 + len).freeze().slice(5..);
        match flag {
            0 => decode_gun(frame).map(Some),
            1 if self.gzip => {
                let mut out = Vec::new();
                flate2::read::GzDecoder::new(&frame[..])
                    .take(GRPC_MAX_FRAME as u64 + 1)
                    .read_to_end(&mut out)
                    .map_err(|e| invalid(format!("grpc gzip message: {e}")))?;
                if out.len() > GRPC_MAX_FRAME {
                    return Err(invalid(format!(
                        "grpc decompressed message exceeds {GRPC_MAX_FRAME} bytes"
                    )));
                }
                decode_gun(Bytes::from(out)).map(Some)
            }
            _ => Err(invalid("grpc compressed message encoding is unsupported")),
        }
    }
}

/// gun 的 Hunk / MultiHunk：若干个 `0x0a + varint 长度 + 数据`；单个 Hunk 时不复制。
pub(crate) fn decode_gun(mut msg: Bytes) -> io::Result<Bytes> {
    let mut out: Option<BytesMut> = None;
    let mut first = true;
    while !msg.is_empty() {
        if msg[0] != GUN_TAG {
            return Err(invalid(format!(
                "grpc gun message has unexpected field tag 0x{:02x}",
                msg[0]
            )));
        }
        let (len, n) =
            uvarint(&msg[1..]).ok_or_else(|| invalid("grpc gun hunk length is invalid"))?;
        let start = 1 + n;
        if len > (msg.len() - start) as u64 {
            return Err(invalid("grpc gun hunk length is invalid"));
        }
        let end = start + len as usize;
        if first && end == msg.len() {
            return Ok(msg.slice(start..end));
        }
        first = false;
        out.get_or_insert_with(BytesMut::new)
            .extend_from_slice(&msg[start..end]);
        msg = msg.slice(end..);
    }
    Ok(out.map(BytesMut::freeze).unwrap_or_default())
}

/// protobuf varint；返回（值，占用字节数）。
fn uvarint(b: &[u8]) -> Option<(u64, usize)> {
    let mut v = 0u64;
    for (i, &x) in b.iter().enumerate().take(10) {
        v |= u64::from(x & 0x7f) << (7 * i);
        if x < 0x80 {
            return Some((v, i + 1));
        }
    }
    None
}

fn put_uvarint(out: &mut Vec<u8>, mut v: u64) {
    while v >= 0x80 {
        out.push((v as u8) | 0x80);
        v >>= 7;
    }
    out.push(v as u8);
}

/// 一段数据 → 一条 gRPC 消息（不压缩）+ gun Hunk。
pub(crate) fn encode_gun(data: &[u8]) -> Bytes {
    let mut hunk = Vec::with_capacity(11);
    hunk.push(GUN_TAG);
    put_uvarint(&mut hunk, data.len() as u64);
    let mut out = Vec::with_capacity(5 + hunk.len() + data.len());
    out.push(0);
    out.extend_from_slice(&((hunk.len() + data.len()) as u32).to_be_bytes());
    out.extend_from_slice(&hunk);
    out.extend_from_slice(data);
    Bytes::from(out)
}

impl AsyncRead for GrpcIo {
    fn poll_read(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        loop {
            if !self.pending.is_empty() {
                let n = self.pending.len().min(buf.remaining());
                buf.put_slice(&self.pending.split_to(n));
                return Poll::Ready(Ok(()));
            }
            if let Some(m) = self.take_message()? {
                self.pending = m;
                continue;
            }
            if self.eof {
                return Poll::Ready(if self.raw.is_empty() {
                    Ok(())
                } else {
                    Err(io::ErrorKind::UnexpectedEof.into())
                });
            }
            match ready!(Pin::new(&mut self.body).poll_frame(cx)) {
                None => self.eof = true,
                Some(Err(e)) => return Poll::Ready(Err(io::Error::other(e))),
                Some(Ok(f)) => {
                    if let Ok(d) = f.into_data() {
                        self.raw.extend_from_slice(&d);
                    }
                }
            }
        }
    }
}

impl AsyncWrite for GrpcIo {
    fn poll_write(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &[u8],
    ) -> Poll<io::Result<usize>> {
        ready!(self.tx.poll_ready(cx)).map_err(|_| io::Error::from(io::ErrorKind::BrokenPipe))?;
        let n = buf.len().min(GRPC_MAX_FRAME - 16);
        self.tx
            .start_send(encode_gun(&buf[..n]))
            .map_err(|_| io::Error::from(io::ErrorKind::BrokenPipe))?;
        Poll::Ready(Ok(n))
    }

    fn poll_flush(self: Pin<&mut Self>, _: &mut Context<'_>) -> Poll<io::Result<()>> {
        Poll::Ready(Ok(()))
    }

    fn poll_shutdown(mut self: Pin<&mut Self>, _: &mut Context<'_>) -> Poll<io::Result<()>> {
        self.tx.close_channel();
        Poll::Ready(Ok(()))
    }
}
