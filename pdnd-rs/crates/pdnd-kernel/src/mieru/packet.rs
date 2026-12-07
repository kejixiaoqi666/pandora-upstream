//! mieru 的 UDP 承载（同上游 `underlay_packet.go` 加包模式的 `session.go`）。
//!
//! 每个数据报自带 nonce：`nonce(24) | 密文元数据(48) | [前填充] | [密文负载] | 尾填充`，负载与元数据用同一个 nonce；
//! 不超过 1400 字节，一段负载最多 1312 字节。会话按会话号分（整个端口一张表），回包发往开会话时的来源地址。
//! UDP 不保序不保达，所以每个会话自带可靠传输：序号、累计确认、超时重传、重复确认触发的早重传、
//! Cubic 拥塞窗口与对端通告的接收窗口。开会话应答与关会话请求也走可靠发送。
//!
//! 与上游的差别：超时后一轮最多重发一个拥塞窗口的段（上游一次全发）；重复确认满 3 次立刻查重传
//! （上游等到下一个重传时刻）；只对开会话请求查 nonce 重放（数据段重放由序号去重）。

use std::collections::{BTreeMap, HashMap};
use std::net::SocketAddr;
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use chacha20poly1305::XChaCha20Poly1305;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::UdpSocket;
use tokio::sync::{Notify, mpsc, watch};

use super::cc::{Cubic, Rtt};
use super::keys::{self, NONCE_LEN, Nonce, TAG_LEN};
use super::meta::{
    ACK_C2S, ACK_S2C, CLOSE_REQ, CLOSE_RESP, DATA_C2S, DATA_C2S_LE, DATA_S2C, DataMeta, META_LEN,
    Meta, OPEN_REQ, OPEN_RESP, SessionMeta,
};
use super::pad::{self, Strategy};
use super::{Shared, UserEntry, socks};
use crate::{Current, lock, wait_true};

mod session;
use session::run_session;

const MTU: usize = 1400;
/// nonce、元数据与两个标签。
const OVERHEAD: usize = NONCE_LEN + META_LEN + 2 * TAG_LEN;
/// 一段负载的上限。
const FRAGMENT: usize = MTU - OVERHEAD;
/// nonce 加密文元数据：比这短的包直接丢。
const HEAD: usize = NONCE_LEN + META_LEN + TAG_LEN;
const WINDOW_MIN: u32 = 16;
const WINDOW_MAX: u32 = 4096;
/// 这么久没发过包就发一个确认段当心跳（顺带通告窗口）。
const HEARTBEAT: Duration = Duration::from_secs(5);
/// 收到数据后攒这么久再发确认。
const ACK_DELAY: Duration = Duration::from_millis(1);
const RETX_CHECK: Duration = Duration::from_millis(10);
/// 同一个待确认序号被重复确认这么多次、且该段只发过一次：不等超时就重发。
const EARLY_RETX_ACKS: u32 = 3;
const EARLY_RETX_LIMIT: u32 = 1;
const BACKOFF: f64 = 1.5;
const MAX_BACKOFF: Duration = Duration::from_secs(10);
/// 一个段发这么多次还没被确认：会话判死。
const TX_LIMIT: u32 = 20;
/// 这么久没收到对端任何段：会话清掉（上游 `idleSessionTimeout`）。
const IDLE: Duration = Duration::from_secs(60);
/// 我方先结束时，发出关会话请求后最多等这么久的应答。
const CLOSE_LINGER: Duration = Duration::from_secs(3);
/// 应用 → 对端方向排队的段数（满了应用那头停写）。
const SEND_QUEUE: usize = 256;
/// 每个会话待处理的入站段数；满了当丢包。
const INBOX: usize = 1024;
/// 整个端口同时开着的会话上限。
const MAX_SESSIONS: usize = 16384;

/// 发给某个会话的入站段。
enum In {
    /// 带序号的段（开会话请求或数据）；`ack` 是对端的（待确认序号，窗口）。
    Seg {
        seq: u32,
        payload: Vec<u8>,
        ack: Option<(u32, u16)>,
    },
    Ack {
        unack: u32,
        window: u16,
    },
    CloseReq,
    CloseResp,
}

struct Handle {
    tx: mpsc::Sender<In>,
    user: i64,
}

/// 同一来源地址上有会话的用户：先拿它的密钥试，免得每个包都遍历用户表。
struct Peer {
    user: Arc<UserEntry>,
    aead: XChaCha20Poly1305,
    sessions: usize,
}

#[derive(Default)]
struct Table {
    sessions: HashMap<u32, Handle>,
    peers: HashMap<SocketAddr, Vec<Peer>>,
}

/// 会话结束（或任务被丢弃）时从表里摘掉。
struct Registered {
    table: Arc<Mutex<Table>>,
    sid: u32,
    addr: SocketAddr,
    user: i64,
    tx: mpsc::Sender<In>,
}

impl Drop for Registered {
    fn drop(&mut self) {
        let mut t = lock(&self.table);
        if t.sessions
            .get(&self.sid)
            .is_some_and(|h| h.tx.same_channel(&self.tx))
        {
            t.sessions.remove(&self.sid);
        }
        if let Some(list) = t.peers.get_mut(&self.addr) {
            if let Some(p) = list.iter_mut().find(|p| p.user.id == self.user) {
                p.sessions = p.sessions.saturating_sub(1);
            }
            list.retain(|p| p.sessions > 0);
            if list.is_empty() {
                t.peers.remove(&self.addr);
            }
        }
    }
}

/// 往一个来源地址发包要用的东西。
struct Link {
    sock: Arc<UdpSocket>,
    addr: SocketAddr,
    aead: XChaCha20Poly1305,
    name: Arc<str>,
    strategy: Strategy,
}

impl Link {
    fn session_packet(&self, proto: u8, sid: u32, seq: u32) -> Vec<u8> {
        let padding = pad::session_within(self.strategy, OVERHEAD, MTU - OVERHEAD);
        let meta = SessionMeta {
            proto,
            sid,
            seq,
            status: 0,
            payload_len: 0,
            suffix_len: padding.len() as u8,
        };
        let nonce = keys::new_nonce(self.name.as_bytes());
        let mut out = Vec::with_capacity(HEAD + padding.len());
        out.extend_from_slice(&nonce);
        keys::seal_with(&self.aead, &nonce, &meta.encode(keys::unix_now()), &mut out);
        out.extend_from_slice(&padding);
        out
    }

    /// 数据段或确认段（`payload` 为空且 `proto` 是确认类）。
    fn data_packet(
        &self,
        proto: u8,
        sid: u32,
        seq: u32,
        unack: u32,
        window: u16,
        payload: &[u8],
    ) -> Vec<u8> {
        let room = MTU.saturating_sub(OVERHEAD + payload.len());
        let prefix = pad::data_within(room);
        let suffix = pad::data_within(room - prefix.len());
        let meta = DataMeta {
            proto,
            sid,
            seq,
            unack,
            window,
            fragment: 0,
            prefix_len: prefix.len() as u8,
            payload_len: payload.len() as u16,
            suffix_len: suffix.len() as u8,
            low_entropy: None,
        };
        let nonce = keys::new_nonce(self.name.as_bytes());
        let mut out = Vec::with_capacity(MTU);
        out.extend_from_slice(&nonce);
        keys::seal_with(&self.aead, &nonce, &meta.encode(keys::unix_now()), &mut out);
        out.extend_from_slice(&prefix);
        if !payload.is_empty() {
            keys::seal_with(&self.aead, &nonce, payload, &mut out);
        }
        out.extend_from_slice(&suffix);
        out
    }

    async fn send(&self, pkt: &[u8]) {
        // 发不出去当丢包，由重传兜底
        let _ = self.sock.send_to(pkt, self.addr).await;
    }
}

pub(crate) async fn serve(sock: Arc<UdpSocket>, current: Current<Shared>) {
    let table: Arc<Mutex<Table>> = Arc::default();
    let mut buf = vec![0u8; 65536];
    loop {
        let (n, peer) = match sock.recv_from(&mut buf).await {
            Ok(v) => v,
            Err(e) => {
                tracing::debug!(err = %e, "mieru UDP 收包失败");
                tokio::time::sleep(Duration::from_millis(10)).await;
                continue;
            }
        };
        let sh = current.read().unwrap_or_else(|e| e.into_inner()).clone();
        if *sh.closed.borrow() {
            continue;
        }
        on_packet(&sock, &sh, &table, peer, &buf[..n]).await;
    }
}

/// 解出 `at` 处长 `len` 的密文负载（后面跟标签）。
fn open_payload(
    aead: &XChaCha20Poly1305,
    nonce: &Nonce,
    pkt: &[u8],
    at: usize,
    len: usize,
) -> Option<Vec<u8>> {
    let mut buf = pkt.get(at..at + len + TAG_LEN)?.to_vec();
    if !keys::open_with(aead, nonce, &mut buf) {
        return None;
    }
    buf.truncate(len);
    Some(buf)
}

async fn on_packet(
    sock: &Arc<UdpSocket>,
    sh: &Arc<Shared>,
    table: &Arc<Mutex<Table>>,
    peer: SocketAddr,
    pkt: &[u8],
) {
    if pkt.len() < HEAD {
        return;
    }
    let nonce: Nonce = pkt[..NONCE_LEN].try_into().expect("定长");
    let sealed = &pkt[NONCE_LEN..HEAD];
    // 先试同来源已有会话的密钥，不行再按用户表找
    let known = lock(table).peers.get(&peer).and_then(|list| {
        list.iter().find_map(|p| {
            let mut buf: [u8; META_LEN + TAG_LEN] = sealed.try_into().expect("定长");
            (!p.user.retired() && keys::open_with(&p.aead, &nonce, &mut buf)).then(|| {
                let plain: [u8; META_LEN] = buf[..META_LEN].try_into().expect("定长");
                (p.user.clone(), p.aead.clone(), plain)
            })
        })
    });
    let (user, aead, plain) = match known {
        Some(v) => v,
        None => {
            let Some(f) = sh.discover(&nonce, sealed, &[]) else {
                return;
            };
            let Ok(plain) = <[u8; META_LEN]>::try_from(&f.plain[..]) else {
                return;
            };
            (f.user, f.aead, plain)
        }
    };
    let Some(meta) = Meta::parse(&plain, keys::unix_now()) else {
        return;
    };
    let find = |sid: u32| {
        lock(table)
            .sessions
            .get(&sid)
            .map(|h| (h.tx.clone(), h.user))
    };
    match meta {
        Meta::Session(m) => match m.proto {
            OPEN_REQ => {
                // 已有的会话：对端在重发开会话请求，确认段会让它停下
                if m.sid == 0 || find(m.sid).is_some() {
                    return;
                }
                let payload = if m.payload_len == 0 {
                    Vec::new()
                } else {
                    let Some(p) =
                        open_payload(&aead, &nonce, pkt, HEAD, usize::from(m.payload_len))
                    else {
                        return;
                    };
                    p
                };
                // 抓到的开会话请求原样重发，nonce 必然相同
                if !super::fresh_nonce(&nonce) {
                    return tracing::debug!(%peer, "mieru UDP 开会话请求重放，丢弃");
                }
                open(sock, sh, table, peer, user, aead, m, payload);
            }
            CLOSE_REQ | CLOSE_RESP => {
                if let Some((tx, owner)) = find(m.sid)
                    && owner == user.id
                {
                    let _ = tx.try_send(if m.proto == CLOSE_REQ {
                        In::CloseReq
                    } else {
                        In::CloseResp
                    });
                }
            }
            _ => {}
        },
        Meta::Data(m) => {
            if !matches!(m.proto, DATA_C2S | DATA_C2S_LE | ACK_C2S) {
                return;
            }
            let Some((tx, owner)) = find(m.sid) else {
                // 不认识的会话：让对端关掉它（序号用对端等着的那个）
                let link = Link {
                    sock: sock.clone(),
                    addr: peer,
                    strategy: Strategy::of(&user.name),
                    name: user.name.clone(),
                    aead,
                };
                return link
                    .send(&link.session_packet(CLOSE_REQ, m.sid, m.unack))
                    .await;
            };
            if owner != user.id {
                return;
            }
            let msg = if m.proto == ACK_C2S {
                In::Ack {
                    unack: m.unack,
                    window: m.window,
                }
            } else {
                let at = HEAD + usize::from(m.prefix_len);
                let len = usize::from(m.payload_len);
                let payload = if len == 0 {
                    Some(Vec::new())
                } else if let Some(le) = m.low_entropy {
                    // 低熵段：线上是编码过的密文，后面跟原样的标签
                    pkt.get(at..at + len + TAG_LEN).and_then(|b| {
                        let (encoded, tag) = b.split_at(len);
                        let mut raw = le.decode(encoded)?;
                        let n = raw.len();
                        raw.extend_from_slice(tag);
                        keys::open_with(&aead, &nonce, &mut raw).then(|| {
                            raw.truncate(n);
                            raw
                        })
                    })
                } else {
                    open_payload(&aead, &nonce, pkt, at, len)
                };
                let Some(payload) = payload else {
                    return;
                };
                In::Seg {
                    seq: m.seq,
                    payload,
                    ack: Some((m.unack, m.window)),
                }
            };
            // 队列满当丢包
            let _ = tx.try_send(msg);
        }
    }
}

/// 登记一个新会话并起它的任务。
#[allow(clippy::too_many_arguments)]
fn open(
    sock: &Arc<UdpSocket>,
    sh: &Arc<Shared>,
    table: &Arc<Mutex<Table>>,
    peer: SocketAddr,
    user: Arc<UserEntry>,
    aead: XChaCha20Poly1305,
    m: SessionMeta,
    payload: Vec<u8>,
) {
    let (tx, rx) = mpsc::channel(INBOX);
    {
        let mut t = lock(table);
        if t.sessions.len() >= MAX_SESSIONS {
            return tracing::debug!(%peer, "mieru UDP 会话太多，丢弃开会话请求");
        }
        t.sessions.insert(
            m.sid,
            Handle {
                tx: tx.clone(),
                user: user.id,
            },
        );
        let list = t.peers.entry(peer).or_default();
        match list.iter_mut().find(|p| p.user.id == user.id) {
            Some(p) => {
                p.sessions += 1;
                p.aead = aead.clone();
                p.user = user.clone();
            }
            None => list.push(Peer {
                user: user.clone(),
                aead: aead.clone(),
                sessions: 1,
            }),
        }
    }
    let reg = Registered {
        table: table.clone(),
        sid: m.sid,
        addr: peer,
        user: user.id,
        tx: tx.clone(),
    };
    let _ = tx.try_send(In::Seg {
        seq: m.seq,
        payload,
        ack: None,
    });
    let link = Link {
        sock: sock.clone(),
        addr: peer,
        strategy: Strategy::of(&user.name),
        name: user.name.clone(),
        aead,
    };
    tokio::spawn(run_session(sh.clone(), user, link, m.sid, rx, reg));
}
