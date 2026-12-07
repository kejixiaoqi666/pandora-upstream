//! 认证后的内层流：每条应用数据记录 `头(5) | HMAC(4) | 负载`，读按客户端链（"C"）校验，
//! 写按服务端链（"S"）加签，链上每条的 HMAC 都并入下一条（同 Go `verifiedConn`）。

use std::io;
use std::pin::Pin;
use std::task::{Context, Poll, ready};

use hmac::Mac;
use rand::RngCore;
use tokio::io::{AsyncRead, AsyncWrite, ReadBuf};

use super::hello::{ALERT, APP_DATA, HEADER, HMAC_HEADER, HmacSha1, sum4};

/// 单条记录负载上限（同 Go 写侧切 16384）。
const MAX_PAYLOAD: usize = 16384;

pub(crate) struct Verified<S> {
    io: S,
    verify: HmacSha1,
    add: HmacSha1,
    /// 正在读的原始记录与已读字节数。
    raw: Vec<u8>,
    filled: usize,
    /// 已校验、待交付的负载（从 pos 起）。
    plain: Vec<u8>,
    pos: usize,
    wbuf: Vec<u8>,
    wpos: usize,
    alerted: bool,
}

impl<S> Verified<S> {
    pub(super) fn new(io: S, verify: HmacSha1, add: HmacSha1, first: Vec<u8>) -> Self {
        Self {
            io,
            verify,
            add,
            raw: Vec::new(),
            filled: 0,
            plain: first,
            pos: 0,
            wbuf: Vec::new(),
            wpos: 0,
            alerted: false,
        }
    }
}

fn bad(msg: &'static str) -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, msg)
}

impl<S: AsyncRead + AsyncWrite + Unpin> Verified<S> {
    /// 尽力发一条随机内容的 alert 记录（同 Go `sendAlert`）；写不进去就算了，连接反正要断。
    fn send_alert(&mut self, cx: &mut Context<'_>) {
        if self.alerted {
            return;
        }
        self.alerted = true;
        let mut r = [0u8; 31];
        r[..HEADER].copy_from_slice(&[ALERT, 3, 3, 0, 26]);
        rand::rng().fill_bytes(&mut r[HEADER..]);
        let _ = Pin::new(&mut self.io).poll_write(cx, &r);
    }

    fn poll_drain(&mut self, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        while self.wpos < self.wbuf.len() {
            let n = ready!(Pin::new(&mut self.io).poll_write(cx, &self.wbuf[self.wpos..]))?;
            if n == 0 {
                return Poll::Ready(Err(io::ErrorKind::WriteZero.into()));
            }
            self.wpos += n;
        }
        Poll::Ready(Ok(()))
    }
}

impl<S: AsyncRead + AsyncWrite + Unpin> AsyncRead for Verified<S> {
    fn poll_read(
        self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        let this = self.get_mut();
        loop {
            if this.pos < this.plain.len() {
                let n = buf.remaining().min(this.plain.len() - this.pos);
                buf.put_slice(&this.plain[this.pos..this.pos + n]);
                this.pos += n;
                return Poll::Ready(Ok(()));
            }
            // 读一整条记录
            if this.filled == 0 {
                this.raw.resize(HEADER, 0);
            }
            while this.filled < this.raw.len() {
                let mut rb = ReadBuf::new(&mut this.raw[this.filled..]);
                let r = Pin::new(&mut this.io).poll_read(cx, &mut rb);
                let n = match r {
                    Poll::Pending => return Poll::Pending,
                    Poll::Ready(Err(e)) => {
                        if this.filled < HEADER {
                            this.send_alert(cx);
                        }
                        return Poll::Ready(Err(e));
                    }
                    Poll::Ready(Ok(())) => rb.filled().len(),
                };
                if n == 0 {
                    if this.filled == 0 {
                        this.send_alert(cx);
                        return Poll::Ready(Ok(()));
                    }
                    return Poll::Ready(Err(crate::connerr::unexpected_eof()));
                }
                this.filled += n;
                if this.filled == HEADER && this.raw.len() == HEADER {
                    let len = usize::from(u16::from_be_bytes([this.raw[3], this.raw[4]]));
                    this.raw.resize(HEADER + len, 0);
                }
            }
            this.filled = 0;
            match this.raw[0] {
                // 对端发 alert 就是收摊：同 Go `E.Cause(net.ErrClosed, "remote alert")`，不算失败
                ALERT => return Poll::Ready(Err(pdnd_reality::clean_eof("remote alert"))),
                APP_DATA => {
                    let f = &this.raw;
                    let ok = f.len() >= HMAC_HEADER && f[1] == 3 && f[2] == 3 && {
                        this.verify.update(&f[HMAC_HEADER..]);
                        let h = sum4(&this.verify);
                        this.verify.update(&h);
                        h == f[HEADER..HMAC_HEADER]
                    };
                    if !ok {
                        this.send_alert(cx);
                        return Poll::Ready(Err(bad("application data verification failed")));
                    }
                    std::mem::swap(&mut this.plain, &mut this.raw);
                    this.pos = HMAC_HEADER;
                }
                ty => {
                    this.send_alert(cx);
                    let e = format!("unexpected TLS record type: {ty}");
                    return Poll::Ready(Err(io::Error::new(io::ErrorKind::InvalidData, e)));
                }
            }
        }
    }
}

impl<S: AsyncRead + AsyncWrite + Unpin> AsyncWrite for Verified<S> {
    fn poll_write(
        self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &[u8],
    ) -> Poll<io::Result<usize>> {
        let this = self.get_mut();
        if buf.is_empty() {
            return Poll::Ready(Ok(0));
        }
        ready!(this.poll_drain(cx))?;
        let p = &buf[..buf.len().min(MAX_PAYLOAD)];
        this.add.update(p);
        let h = sum4(&this.add);
        this.add.update(&h);
        this.wbuf.clear();
        this.wpos = 0;
        this.wbuf.extend_from_slice(&[APP_DATA, 3, 3]);
        let len = u16::try_from(p.len() + h.len()).expect("≤16388");
        this.wbuf.extend_from_slice(&len.to_be_bytes());
        this.wbuf.extend_from_slice(&h);
        this.wbuf.extend_from_slice(p);
        // 已收下这批：先试写一次，没写完的留到下次写或 flush
        if let Poll::Ready(Err(e)) = this.poll_drain(cx) {
            return Poll::Ready(Err(e));
        }
        Poll::Ready(Ok(p.len()))
    }

    fn poll_flush(self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        let this = self.get_mut();
        ready!(this.poll_drain(cx))?;
        Pin::new(&mut this.io).poll_flush(cx)
    }

    fn poll_shutdown(self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        let this = self.get_mut();
        ready!(this.poll_drain(cx))?;
        Pin::new(&mut this.io).poll_shutdown(cx)
    }
}
