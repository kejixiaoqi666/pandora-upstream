//! hy3_mode=auto 的 SETTINGS 按连接定：客户端自己声明了 H3_DATAGRAM，才回声明 H3_DATAGRAM 与扩展 CONNECT。
//!
//! 为什么不对所有连接都声明：quic-go 的 http3（Go 版 hy2 / HY3 客户端、mihomo 等都用它）只要服务端
//! SETTINGS 带 H3_DATAGRAM，就自己起协程读 QUIC 数据报、按四分之一流号分给请求流，不看本端开没开数据报。
//! hy2 的 UDP 回包被它抢走、找不到流就丢，UDP 全断。客户端自己没声明 H3_DATAGRAM 就用不了 CONNECT-UDP
//! （`masque::admit` 也这样要求），对它不声明不损失什么。
//!
//! 判据（先到先算）：
//! - 读到客户端控制流的 SETTINGS：按里面的 H3_DATAGRAM 定。客户端发 SETTINGS 不等服务端（RFC 9114 §6.2.1），
//!   先读它不会卡住 MASQUE 客户端。
//! - 客户端 SETTINGS 还没到、请求流先到：没等服务端 SETTINGS 就发请求，不是守规矩的扩展 CONNECT 客户端
//!   （要先看到服务端声明），不声明。两者同时到时以 SETTINGS 为准。
//! - 超时：不声明。
//!
//! 为判定先收下的流原样交还 h3：单向流连同读过的字节回放，h3 看到的与没包这一层时一样。

use std::collections::VecDeque;
use std::task::{Context, Poll, ready};
use std::time::Duration;

use bytes::{Bytes, BytesMut};
use h3::quic::{self, ConnectionErrorIncoming, StreamErrorIncoming, StreamId};

use super::wire;

/// 单向流类型「控制流」、帧类型 SETTINGS、设置号 H3_DATAGRAM（RFC 9114、RFC 9297）。
const STREAM_CONTROL: u64 = 0x00;
const FRAME_SETTINGS: u64 = 0x04;
const SETTING_H3_DATAGRAM: u64 = 0x33;
/// 找控制流时最多先收几条单向流（QPACK 编解码流、GREASE 流排在它前面也够用）。
const MAX_PEEK_STREAMS: usize = 8;
/// 一条单向流最多先读多少字节：SETTINGS 很短，这么多还解不出就当没声明。
const MAX_PEEK_BYTES: usize = 4096;

/// 读过开头的单向流：先吐读过的字节，再接着读原流。
pub(super) struct Replay {
    head: BytesMut,
    inner: h3_quinn::RecvStream,
}

impl quic::RecvStream for Replay {
    type Buf = Bytes;

    fn poll_data(
        &mut self,
        cx: &mut Context<'_>,
    ) -> Poll<Result<Option<Bytes>, StreamErrorIncoming>> {
        if !self.head.is_empty() {
            return Poll::Ready(Ok(Some(self.head.split().freeze())));
        }
        self.inner.poll_data(cx)
    }

    fn stop_sending(&mut self, error_code: u64) {
        self.inner.stop_sending(error_code);
    }

    fn recv_id(&self) -> StreamId {
        self.inner.recv_id()
    }
}

/// 包一层 `h3_quinn::Connection`：判定时先收下的流在这里排队，h3 来取时先给它们。
/// 判定状态都存在结构体里，判定被超时打断也不丢字节。
pub(super) struct Conn {
    inner: h3_quinn::Connection,
    peeked: VecDeque<Replay>,
    /// 队尾那条单向流还没认出是不是控制流
    reading: bool,
    first_bidi: Option<h3_quinn::BidiStream<Bytes>>,
}

impl Conn {
    pub(super) fn new(conn: quinn::Connection) -> Self {
        Self {
            inner: h3_quinn::Connection::new(conn),
            peeked: VecDeque::new(),
            reading: false,
            first_bidi: None,
        }
    }

    /// 这条连接该不该声明 H3_DATAGRAM（判据见模块注释）。
    pub(super) async fn peer_datagram(&mut self, limit: Duration) -> bool {
        let decide = std::future::poll_fn(|cx| {
            // 先看 SETTINGS：和请求同时到时以 SETTINGS 为准
            if let Poll::Ready(on) = self.poll_settings(cx) {
                return Poll::Ready(on);
            }
            match quic::Connection::<Bytes>::poll_accept_bidi(&mut self.inner, cx) {
                Poll::Ready(r) => {
                    // 连接出错时不留：h3 建连时会再碰到同一个错误
                    self.first_bidi = r.ok();
                    Poll::Ready(false)
                }
                Poll::Pending => Poll::Pending,
            }
        });
        tokio::time::timeout(limit, decide).await.unwrap_or(false)
    }

    /// 收单向流、读开头，直到认出控制流的 SETTINGS。
    fn poll_settings(&mut self, cx: &mut Context<'_>) -> Poll<bool> {
        loop {
            if !self.reading {
                if self.peeked.len() >= MAX_PEEK_STREAMS {
                    return Poll::Ready(false);
                }
                match ready!(quic::Connection::<Bytes>::poll_accept_recv(
                    &mut self.inner,
                    cx
                )) {
                    Ok(inner) => self.peeked.push_back(Replay {
                        head: BytesMut::new(),
                        inner,
                    }),
                    Err(_) => return Poll::Ready(false),
                }
                self.reading = true;
            }
            let r = self
                .peeked
                .back_mut()
                .expect("reading 时队尾就是在读的那条");
            match parse(&r.head) {
                Some(None) => {
                    self.reading = false;
                    continue;
                }
                Some(Some(on)) => {
                    self.reading = false;
                    return Poll::Ready(on);
                }
                None if r.head.len() >= MAX_PEEK_BYTES => {
                    self.reading = false;
                    return Poll::Ready(false);
                }
                None => {}
            }
            match ready!(quic::RecvStream::poll_data(&mut r.inner, cx)) {
                Ok(Some(b)) => r.head.extend_from_slice(&b),
                // 还没认出就结束或出错：这条交给 h3 处理，接着看下一条
                _ => self.reading = false,
            }
        }
    }
}

/// 认单向流的开头：`None` 还要再读；`Some(None)` 不是控制流；`Some(Some(x))` 是控制流，x 为声明了 H3_DATAGRAM。
/// 控制流首帧不是 SETTINGS、SETTINGS 内容不合法都按没声明（h3 自己会按协议错误关连接）。
pub(super) fn parse(b: &[u8]) -> Option<Option<bool>> {
    let (typ, n) = wire::get_varint(b)?;
    if typ != STREAM_CONTROL {
        return Some(None);
    }
    let b = &b[n..];
    let (frame, n) = wire::get_varint(b)?;
    if frame != FRAME_SETTINGS {
        return Some(Some(false));
    }
    let b = &b[n..];
    let (len, n) = wire::get_varint(b)?;
    let body = b.get(n..)?.get(..usize::try_from(len).ok()?)?;
    Some(Some(datagram(body).unwrap_or(false)))
}

fn datagram(mut p: &[u8]) -> Option<bool> {
    let mut on = false;
    while !p.is_empty() {
        let (id, a) = wire::get_varint(p)?;
        let (v, c) = wire::get_varint(&p[a..])?;
        if id == SETTING_H3_DATAGRAM {
            on = v == 1;
        }
        p = &p[a + c..];
    }
    Some(on)
}

impl quic::Connection<Bytes> for Conn {
    type RecvStream = Replay;
    type OpenStreams = h3_quinn::OpenStreams;

    fn poll_accept_recv(
        &mut self,
        cx: &mut Context<'_>,
    ) -> Poll<Result<Replay, ConnectionErrorIncoming>> {
        // 判定已结束（建 h3 在判定之后），读到一半的那条连同读过的字节照样交出
        if let Some(r) = self.peeked.pop_front() {
            return Poll::Ready(Ok(r));
        }
        quic::Connection::<Bytes>::poll_accept_recv(&mut self.inner, cx).map_ok(|inner| Replay {
            head: BytesMut::new(),
            inner,
        })
    }

    fn poll_accept_bidi(
        &mut self,
        cx: &mut Context<'_>,
    ) -> Poll<Result<Self::BidiStream, ConnectionErrorIncoming>> {
        if let Some(s) = self.first_bidi.take() {
            return Poll::Ready(Ok(s));
        }
        quic::Connection::<Bytes>::poll_accept_bidi(&mut self.inner, cx)
    }

    fn opener(&self) -> h3_quinn::OpenStreams {
        quic::Connection::<Bytes>::opener(&self.inner)
    }
}

impl quic::OpenStreams<Bytes> for Conn {
    type BidiStream = h3_quinn::BidiStream<Bytes>;
    type SendStream = h3_quinn::SendStream<Bytes>;

    fn poll_open_bidi(
        &mut self,
        cx: &mut Context<'_>,
    ) -> Poll<Result<Self::BidiStream, StreamErrorIncoming>> {
        quic::OpenStreams::<Bytes>::poll_open_bidi(&mut self.inner, cx)
    }

    fn poll_open_send(
        &mut self,
        cx: &mut Context<'_>,
    ) -> Poll<Result<Self::SendStream, StreamErrorIncoming>> {
        quic::OpenStreams::<Bytes>::poll_open_send(&mut self.inner, cx)
    }

    fn close(&mut self, code: h3::error::Code, reason: &[u8]) {
        quic::OpenStreams::<Bytes>::close(&mut self.inner, code, reason);
    }
}

#[cfg(test)]
mod tests {
    use super::parse;

    #[test]
    fn parse_settings() {
        // 控制流 + SETTINGS{H3_DATAGRAM=1}
        assert_eq!(parse(&[0x00, 0x04, 0x02, 0x33, 0x01]), Some(Some(true)));
        // 只有 QPACK 两项、H3_DATAGRAM=0
        assert_eq!(
            parse(&[0x00, 0x04, 0x06, 0x01, 0x00, 0x07, 0x00, 0x33, 0x00]),
            Some(Some(false))
        );
        // 两字节 varint 的未知设置号（0x99）与 H3_DATAGRAM 混排
        assert_eq!(
            parse(&[0x00, 0x04, 0x05, 0x40, 0x99, 0x05, 0x33, 0x01]),
            Some(Some(true))
        );
        // 不是控制流：QPACK 编码流
        assert_eq!(parse(&[0x02]), Some(None));
        // 没读全
        assert_eq!(parse(&[]), None);
        assert_eq!(parse(&[0x00, 0x04]), None);
        assert_eq!(parse(&[0x00, 0x04, 0x02, 0x33]), None);
        // 首帧不是 SETTINGS、SETTINGS 内容截断：按没声明
        assert_eq!(parse(&[0x00, 0x00, 0x00]), Some(Some(false)));
        assert_eq!(parse(&[0x00, 0x04, 0x01, 0x33]), Some(Some(false)));
    }
}
