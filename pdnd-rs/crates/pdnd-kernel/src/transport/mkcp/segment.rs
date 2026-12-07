//! mKCP 线格式（xray 改过的 KCP，不是标准 KCP），同 Go 版 `nativewire/mkcp/segment.go`。
//! 只管字节编解码，不含重传与拥塞控制。

pub(super) const CMD_ACK: u8 = 0;
pub(super) const CMD_DATA: u8 = 1;
pub(super) const CMD_TERMINATE: u8 = 2;
pub(super) const CMD_PING: u8 = 3;

/// 唯一的选项：告诉对端这条连接要关了。
pub(super) const OPT_CLOSE: u8 = 1;

/// 数据段固定开销：会话 2 + 命令 1 + 选项 1 + 时间戳 4 + 序号 4 + 发送游标 4 + 长度 2。
pub(super) const DATA_OVERHEAD: usize = 18;
/// 一个 ACK 段最多带几个序号（同 xray 取 128）。
pub(super) const ACK_LIMIT: usize = 128;

#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) struct Data {
    pub conv: u16,
    pub opt: u8,
    /// 发送时刻，对端原样回显在 ACK 里算 RTT。
    pub ts: u32,
    pub number: u32,
    /// 发送方窗口里最早未确认的序号，对端据此清掉不必再回的 ACK。
    pub sending_next: u32,
    pub data: Vec<u8>,
}

#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub(super) struct Ack {
    pub conv: u16,
    pub opt: u8,
    pub receiving_window: u32,
    pub receiving_next: u32,
    pub ts: u32,
    pub numbers: Vec<u32>,
}

/// Ping / Terminate。
#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) struct Cmd {
    pub conv: u16,
    pub cmd: u8,
    pub opt: u8,
    pub sending_next: u32,
    pub receiving_next: u32,
    /// 把自己算出的重传超时告诉对端。
    pub peer_rto: u32,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) enum Segment {
    Data(Data),
    Ack(Ack),
    Cmd(Cmd),
}

fn be32(b: &[u8]) -> u32 {
    u32::from_be_bytes([b[0], b[1], b[2], b[3]])
}

impl Segment {
    pub(super) fn conv(&self) -> u16 {
        match self {
            Self::Data(s) => s.conv,
            Self::Ack(s) => s.conv,
            Self::Cmd(s) => s.conv,
        }
    }

    pub(super) fn command(&self) -> u8 {
        match self {
            Self::Data(_) => CMD_DATA,
            Self::Ack(_) => CMD_ACK,
            Self::Cmd(s) => s.cmd,
        }
    }

    pub(super) fn byte_size(&self) -> usize {
        match self {
            Self::Data(s) => DATA_OVERHEAD + s.data.len(),
            Self::Ack(s) => 17 + s.numbers.len() * 4,
            Self::Cmd(_) => 16,
        }
    }

    /// 追加编码到 `out`。数据过长或 ACK 序号过多返回 false（内部不变量被破坏，不截断）。
    pub(super) fn write_to(&self, out: &mut Vec<u8>) -> bool {
        match self {
            Self::Data(s) => {
                let Ok(len) = u16::try_from(s.data.len()) else {
                    return false;
                };
                out.extend_from_slice(&s.conv.to_be_bytes());
                out.extend_from_slice(&[CMD_DATA, s.opt]);
                out.extend_from_slice(&s.ts.to_be_bytes());
                out.extend_from_slice(&s.number.to_be_bytes());
                out.extend_from_slice(&s.sending_next.to_be_bytes());
                out.extend_from_slice(&len.to_be_bytes());
                out.extend_from_slice(&s.data);
            }
            Self::Ack(s) => {
                if s.numbers.len() > ACK_LIMIT {
                    return false;
                }
                out.extend_from_slice(&s.conv.to_be_bytes());
                out.extend_from_slice(&[CMD_ACK, s.opt]);
                out.extend_from_slice(&s.receiving_window.to_be_bytes());
                out.extend_from_slice(&s.receiving_next.to_be_bytes());
                out.extend_from_slice(&s.ts.to_be_bytes());
                out.push(s.numbers.len() as u8);
                for n in &s.numbers {
                    out.extend_from_slice(&n.to_be_bytes());
                }
            }
            Self::Cmd(s) => {
                out.extend_from_slice(&s.conv.to_be_bytes());
                out.extend_from_slice(&[s.cmd, s.opt]);
                out.extend_from_slice(&s.sending_next.to_be_bytes());
                out.extend_from_slice(&s.receiving_next.to_be_bytes());
                out.extend_from_slice(&s.peer_rto.to_be_bytes());
            }
        }
        true
    }

    /// 从头部读一个段，返回它和剩余字节。解不出来返回 None（后面的偏移已不可信）。
    /// 未知命令一律拒绝：段格式没有认证，放行未知命令等于任何 4 字节以上的包都能建会话（同 Go 版）。
    pub(super) fn read(b: &[u8]) -> Option<(Self, &[u8])> {
        if b.len() < 4 {
            return None;
        }
        let conv = u16::from_be_bytes([b[0], b[1]]);
        let (cmd, opt, body) = (b[2], b[3], &b[4..]);
        match cmd {
            CMD_DATA => {
                if body.len() < 14 {
                    return None;
                }
                let len = usize::from(u16::from_be_bytes([body[12], body[13]]));
                let rest = &body[14..];
                if rest.len() < len {
                    return None;
                }
                let s = Data {
                    conv,
                    opt,
                    ts: be32(body),
                    number: be32(&body[4..]),
                    sending_next: be32(&body[8..]),
                    data: rest[..len].to_vec(),
                };
                Some((Self::Data(s), &rest[len..]))
            }
            CMD_ACK => {
                if body.len() < 13 {
                    return None;
                }
                let count = usize::from(body[12]);
                let rest = &body[13..];
                if rest.len() < count * 4 {
                    return None;
                }
                let s = Ack {
                    conv,
                    opt,
                    receiving_window: be32(body),
                    receiving_next: be32(&body[4..]),
                    ts: be32(&body[8..]),
                    numbers: rest[..count * 4].chunks_exact(4).map(be32).collect(),
                };
                Some((Self::Ack(s), &rest[count * 4..]))
            }
            CMD_TERMINATE | CMD_PING => {
                if body.len() < 12 {
                    return None;
                }
                let s = Cmd {
                    conv,
                    cmd,
                    opt,
                    sending_next: be32(body),
                    receiving_next: be32(&body[4..]),
                    peer_rto: be32(&body[8..]),
                };
                Some((Self::Cmd(s), &body[12..]))
            }
            _ => None,
        }
    }
}

/// 一个 UDP 包里的全部段；中途解析失败就停下，保留前面完整的。
pub(super) fn read_all(mut b: &[u8]) -> Vec<Segment> {
    let mut out = Vec::new();
    while !b.is_empty() {
        let Some((s, rest)) = Segment::read(b) else {
            break;
        };
        out.push(s);
        b = rest;
    }
    out
}
