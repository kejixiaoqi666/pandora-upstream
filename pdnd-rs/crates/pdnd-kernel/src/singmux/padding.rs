//! 复用会话的外层流：先吐出请求头之后已读走的字节，开了填充时再按 sing-mux 的填充格式收发。
//!
//! 填充只作用在两个方向各自的前 16 次读写：`原长(u16) | 填充长(u16) | 数据 | 填充`，之后原样透传。

use std::io;
use std::pin::Pin;
use std::task::{Context, Poll, ready};

use tokio::io::{AsyncRead, AsyncWrite, ReadBuf};

/// 两个方向各自带填充的记录数（sing-mux 的 `kFirstPaddings`）。
const FIRST_PADDINGS: u8 = 16;
const SCRATCH: usize = 4096;

pub(super) struct Outer<S> {
    inner: S,
    prefix: Vec<u8>,
    pos: usize,
    /// 客户端请求里要了填充，读完请求头后打开。
    pub(super) pad: bool,
    reads: u8,
    writes: u8,
    /// 当前记录还没读完的数据与还没跳过的填充。
    data_left: usize,
    pad_left: usize,
    hdr: [u8; 4],
    hdr_len: usize,
    /// 还没写完的一条带填充记录。
    wbuf: Vec<u8>,
    wpos: usize,
}

impl<S> Outer<S> {
    pub(super) fn new(inner: S, prefix: Vec<u8>) -> Self {
        Self {
            inner,
            prefix,
            pos: 0,
            pad: false,
            reads: 0,
            writes: 0,
            data_left: 0,
            pad_left: 0,
            hdr: [0; 4],
            hdr_len: 0,
            wbuf: Vec::new(),
            wpos: 0,
        }
    }
}

impl<S: AsyncRead + Unpin> Outer<S> {
    fn poll_raw(&mut self, cx: &mut Context<'_>, buf: &mut ReadBuf<'_>) -> Poll<io::Result<()>> {
        if self.pos < self.prefix.len() {
            let n = (self.prefix.len() - self.pos).min(buf.remaining());
            buf.put_slice(&self.prefix[self.pos..self.pos + n]);
            self.pos += n;
            return Poll::Ready(Ok(()));
        }
        Pin::new(&mut self.inner).poll_read(cx, buf)
    }

    /// 读至多 `want` 字节到 `tmp`，返回读到的字节数（0 = 对端关了）。
    fn poll_some(
        &mut self,
        cx: &mut Context<'_>,
        tmp: &mut [u8; SCRATCH],
        want: usize,
    ) -> Poll<io::Result<usize>> {
        let mut rb = ReadBuf::new(&mut tmp[..want.min(SCRATCH)]);
        ready!(self.poll_raw(cx, &mut rb))?;
        Poll::Ready(Ok(rb.filled().len()))
    }
}

impl<S: AsyncRead + Unpin> AsyncRead for Outer<S> {
    fn poll_read(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        let this = &mut *self;
        let mut tmp = [0u8; SCRATCH];
        loop {
            let framed = this.reads < FIRST_PADDINGS || this.data_left > 0 || this.pad_left > 0;
            if !this.pad || !framed {
                return this.poll_raw(cx, buf);
            }
            if this.data_left > 0 {
                let want = this.data_left.min(buf.remaining());
                if want == 0 {
                    return Poll::Ready(Ok(()));
                }
                let n = ready!(this.poll_some(cx, &mut tmp, want))?;
                buf.put_slice(&tmp[..n]);
                this.data_left -= n;
                return Poll::Ready(Ok(()));
            }
            if this.pad_left > 0 {
                let n = ready!(this.poll_some(cx, &mut tmp, this.pad_left))?;
                if n == 0 {
                    return Poll::Ready(Ok(()));
                }
                this.pad_left -= n;
                continue;
            }
            let n = ready!(this.poll_some(cx, &mut tmp, 4 - this.hdr_len))?;
            if n == 0 {
                return Poll::Ready(Ok(()));
            }
            this.hdr[this.hdr_len..this.hdr_len + n].copy_from_slice(&tmp[..n]);
            this.hdr_len += n;
            if this.hdr_len == 4 {
                this.hdr_len = 0;
                this.reads += 1;
                this.data_left = usize::from(u16::from_be_bytes([this.hdr[0], this.hdr[1]]));
                this.pad_left = usize::from(u16::from_be_bytes([this.hdr[2], this.hdr[3]]));
            }
        }
    }
}

impl<S: AsyncWrite + Unpin> Outer<S> {
    fn poll_drain(&mut self, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        while self.wpos < self.wbuf.len() {
            let n = ready!(Pin::new(&mut self.inner).poll_write(cx, &self.wbuf[self.wpos..]))?;
            if n == 0 {
                return Poll::Ready(Err(io::ErrorKind::WriteZero.into()));
            }
            self.wpos += n;
        }
        self.wbuf.clear();
        self.wpos = 0;
        Poll::Ready(Ok(()))
    }
}

impl<S: AsyncWrite + Unpin> AsyncWrite for Outer<S> {
    fn poll_write(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        b: &[u8],
    ) -> Poll<io::Result<usize>> {
        let this = &mut *self;
        ready!(this.poll_drain(cx))?;
        if !this.pad || this.writes >= FIRST_PADDINGS {
            return Pin::new(&mut this.inner).poll_write(cx, b);
        }
        let data = &b[..b.len().min(usize::from(u16::MAX))];
        let padding = 256 + rand::random::<u16>() % 512;
        let len = u16::try_from(data.len()).unwrap_or(u16::MAX);
        this.wbuf.extend_from_slice(&len.to_be_bytes());
        this.wbuf.extend_from_slice(&padding.to_be_bytes());
        this.wbuf.extend_from_slice(data);
        this.wbuf.resize(this.wbuf.len() + usize::from(padding), 0);
        this.writes += 1;
        // 记录已收下；没写完的部分由下一次写或冲刷接着发
        if let Poll::Ready(Err(e)) = this.poll_drain(cx) {
            return Poll::Ready(Err(e));
        }
        Poll::Ready(Ok(data.len()))
    }

    fn poll_flush(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        let this = &mut *self;
        ready!(this.poll_drain(cx))?;
        Pin::new(&mut this.inner).poll_flush(cx)
    }

    fn poll_shutdown(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        let this = &mut *self;
        ready!(this.poll_drain(cx))?;
        Pin::new(&mut this.inner).poll_shutdown(cx)
    }
}
