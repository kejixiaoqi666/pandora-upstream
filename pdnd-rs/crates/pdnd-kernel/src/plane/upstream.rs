//! 出站拨出来的上游连接：直连 / socks / http 是一条 TCP，HTTPS 代理是 TCP 上的 TLS；shadowsocks、fless 是本进程内的一对管道
//! （另一头由桥接任务加解密）；hy3 是共用 QUIC 连接上的一条双向流（两半各持连接，换代后跑完才关）。各协议只管读、写、半关，不关心是哪一种。

use std::io;
use std::net::SocketAddr;
use std::pin::Pin;
use std::task::{Context, Poll};

use tokio::io::{AsyncRead, AsyncWrite, DuplexStream, ReadBuf, ReadHalf, WriteHalf};
use tokio::net::TcpStream;
use tokio::net::tcp::{OwnedReadHalf, OwnedWriteHalf};
use tokio_rustls::client::TlsStream;

use crate::hysteria2::client::{Client, Stream as QuicStream};
use std::sync::Arc;

type Tls = Box<TlsStream<TcpStream>>;

#[derive(Debug)]
pub(crate) enum Upstream {
    Tcp(TcpStream),
    Tls(Tls),
    /// `rd` 下行、`wr` 上行，各是一条单向用的管道；丢掉哪一半，对面就看到那个方向结束。
    Pipe {
        rd: DuplexStream,
        wr: DuplexStream,
        local: SocketAddr,
    },
    Quic(Box<QuicStream>),
}

pub(crate) enum UpRead {
    Tcp(OwnedReadHalf),
    Tls(ReadHalf<Tls>),
    Pipe(DuplexStream),
    /// `_keep` 只为让连接活到两半都丢掉
    Quic {
        s: quinn::RecvStream,
        _keep: Arc<Client>,
    },
}

pub(crate) enum UpWrite {
    Tcp(OwnedWriteHalf),
    Tls(WriteHalf<Tls>),
    Pipe(DuplexStream),
    Quic {
        s: quinn::SendStream,
        _keep: Arc<Client>,
    },
}

impl Upstream {
    pub(crate) fn into_split(self) -> (UpRead, UpWrite) {
        match self {
            Self::Tcp(s) => {
                let (r, w) = s.into_split();
                (UpRead::Tcp(r), UpWrite::Tcp(w))
            }
            Self::Tls(s) => {
                let (r, w) = tokio::io::split(s);
                (UpRead::Tls(r), UpWrite::Tls(w))
            }
            Self::Pipe { rd, wr, .. } => (UpRead::Pipe(rd), UpWrite::Pipe(wr)),
            Self::Quic(s) => {
                let QuicStream {
                    send, recv, keep, ..
                } = *s;
                (
                    UpRead::Quic {
                        s: recv,
                        _keep: keep.clone(),
                    },
                    UpWrite::Quic {
                        s: send,
                        _keep: keep,
                    },
                )
            }
        }
    }

    /// 连上游用的本机地址。
    pub(crate) fn local_addr(&self) -> io::Result<SocketAddr> {
        match self {
            Self::Tcp(s) => s.local_addr(),
            Self::Tls(s) => s.get_ref().0.local_addr(),
            Self::Pipe { local, .. } => Ok(*local),
            Self::Quic(s) => Ok(s.local),
        }
    }
}

impl AsyncRead for Upstream {
    fn poll_read(
        self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        match self.get_mut() {
            Self::Tcp(s) => Pin::new(s).poll_read(cx, buf),
            Self::Tls(s) => Pin::new(s).poll_read(cx, buf),
            Self::Pipe { rd, .. } => Pin::new(rd).poll_read(cx, buf),
            Self::Quic(s) => AsyncRead::poll_read(Pin::new(&mut s.recv), cx, buf),
        }
    }
}

impl AsyncRead for UpRead {
    fn poll_read(
        self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        match self.get_mut() {
            Self::Tcp(s) => Pin::new(s).poll_read(cx, buf),
            Self::Tls(s) => Pin::new(s).poll_read(cx, buf),
            Self::Pipe(s) => Pin::new(s).poll_read(cx, buf),
            Self::Quic { s, .. } => AsyncRead::poll_read(Pin::new(s), cx, buf),
        }
    }
}

macro_rules! impl_write {
    ($ty:ty, $($pat:pat => $s:ident),+) => {
        impl AsyncWrite for $ty {
            fn poll_write(
                self: Pin<&mut Self>,
                cx: &mut Context<'_>,
                buf: &[u8],
            ) -> Poll<io::Result<usize>> {
                match self.get_mut() {
                    $($pat => AsyncWrite::poll_write(Pin::new($s), cx, buf),)+
                }
            }

            fn poll_flush(self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
                match self.get_mut() {
                    $($pat => AsyncWrite::poll_flush(Pin::new($s), cx),)+
                }
            }

            fn poll_shutdown(self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
                match self.get_mut() {
                    $($pat => AsyncWrite::poll_shutdown(Pin::new($s), cx),)+
                }
            }
        }
    };
}

impl_write!(Upstream, Self::Tcp(s) => s, Self::Tls(s) => s, Self::Pipe { wr: s, .. } => s, Self::Quic(q) => q);
impl_write!(UpWrite, Self::Tcp(s) => s, Self::Tls(s) => s, Self::Pipe(s) => s, Self::Quic { s, .. } => s);
