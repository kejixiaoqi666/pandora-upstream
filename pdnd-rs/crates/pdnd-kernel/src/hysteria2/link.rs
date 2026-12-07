//! UDP 会话发 DATAGRAM 的出口。
//!
//! - [`ConnLink`]：一条连接一份，协商了 HY3 fec 就经 fec 发端（单包可用负载少 [`fec::OVERHEAD`]）。
//! - [`Hub`]：UDP 会话表与它的下行出口。普通连接是只有自己一个成员的 Hub；协商了 HY3 mp 的连接进会话组
//!   （[`Registry`]）：成员共用一张会话表，任一条断了会话不断、下行改走别的成员，全断了才收尾。
//!   冗余模式下行每个成员各发一份，上行按（包号、分片号）去重。TCP 流仍在各自的连接上。

use std::collections::HashMap;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};

use base64::Engine;
use tokio::sync::mpsc;

use super::wire;

use bytes::Bytes;

use super::fec::{self, SendError};

fn raw_send(conn: &quinn::Connection, b: Bytes) -> Result<(), SendError> {
    conn.send_datagram(b).map_err(|e| match e {
        quinn::SendDatagramError::TooLarge => SendError::TooLarge,
        quinn::SendDatagramError::ConnectionLost(_) => SendError::Lost,
        _ => SendError::Other,
    })
}

pub(crate) struct ConnLink {
    conn: quinn::Connection,
    fec: Option<Arc<fec::Encoder>>,
}

impl ConnLink {
    /// `fec_k` 是认证时定下的 fec 组大小；没协商 fec 为 None，直接发。
    pub(crate) fn new(conn: quinn::Connection, fec_k: Option<usize>) -> Self {
        let fec = fec_k.map(|k| {
            let c = conn.clone();
            fec::Encoder::new(k, Box::new(move |b| raw_send(&c, b)))
        });
        Self { conn, fec }
    }

    pub(crate) fn send(&self, b: Bytes) -> Result<(), SendError> {
        match &self.fec {
            Some(e) => e.send(&b),
            None => raw_send(&self.conn, b),
        }
    }

    /// 这条连接协商了 fec（上行也带 fec 头）。
    pub(crate) fn fec(&self) -> bool {
        self.fec.is_some()
    }

    /// 单条 HY2 消息整包能发的上限；对端不收 DATAGRAM 为 None。
    pub(crate) fn max(&self) -> Option<usize> {
        let max = self.conn.max_datagram_size()?;
        Some(match self.fec {
            Some(_) => max.saturating_sub(fec::OVERHEAD).max(1),
            None => max,
        })
    }
}

impl Drop for ConnLink {
    fn drop(&mut self) {
        if let Some(e) = &self.fec {
            e.close();
        }
    }
}

pub(crate) const HEADER_SESSION: &str = "hysteria-session";
pub(crate) const HEADER_JOIN: &str = "hysteria-join";
pub(crate) const HEADER_MP: &str = "hysteria-mp";
pub(crate) const MP_REDUNDANT: &str = "redundant";
/// 同一组至多几条连接。
const MP_MAX_MEMBERS: usize = 4;
/// 去重窗口的槽数：冗余发送的两份前后到达只差几十毫秒，这个窗口足够。
const DUP_SLOTS: usize = 256;

/// 认出重复到达的 UDP 消息。槽位冲突时旧记录被挤掉，只会让极少数重复包漏过去，不会误丢新包。
pub(crate) struct DupFilter([u32; DUP_SLOTS]);

impl DupFilter {
    pub(crate) fn new() -> Box<Self> {
        Box::new(Self([0; DUP_SLOTS]))
    }

    /// 记下（包号、分片号），之前见过返回 true。
    pub(crate) fn seen(&mut self, packet: u16, frag: u8) -> bool {
        let key = ((u32::from(packet) << 8) | u32::from(frag)) + 1;
        let idx = (usize::from(packet) * 7 + usize::from(frag)) % DUP_SLOTS;
        if self.0[idx] == key {
            return true;
        }
        self.0[idx] = key;
        false
    }
}

/// 一个 UDP 会话在收包这一侧的那一半：重组器与送往会话任务的队列。
pub(crate) struct Session {
    pub(crate) tx: mpsc::Sender<(String, Vec<u8>)>,
    pub(crate) defrag: wire::Defrag,
    /// 只在冗余多路径的会话上有。
    pub(crate) dup: Option<Box<DupFilter>>,
    /// 区分先后占用同一会话号的会话：旧会话任务收尾时不会把新的删掉。
    pub(crate) serial: u64,
}

pub(crate) struct Hub {
    /// 组令牌；普通连接为空。
    token: String,
    user: i64,
    pub(crate) redundant: bool,
    /// 按最近有上行排，第一个是失效切换模式下的下行出口。
    members: Mutex<Vec<Arc<ConnLink>>>,
    pub(crate) sessions: Mutex<HashMap<u32, Session>>,
    serial: AtomicU64,
}

impl Hub {
    fn new(token: String, user: i64, redundant: bool, first: Arc<ConnLink>) -> Arc<Self> {
        Arc::new(Self {
            token,
            user,
            redundant,
            members: Mutex::new(vec![first]),
            sessions: Mutex::default(),
            serial: AtomicU64::new(0),
        })
    }

    /// 没协商 mp 的连接：只有自己一个成员，不进组表。
    pub(crate) fn solo(link: Arc<ConnLink>) -> Arc<Self> {
        Self::new(String::new(), 0, false, link)
    }

    pub(crate) fn token(&self) -> &str {
        &self.token
    }

    fn snapshot(&self) -> Vec<Arc<ConnLink>> {
        crate::lock(&self.members).clone()
    }

    /// 冗余模式每个成员发一份，有一条成功就算成功；否则发给最近有上行的成员，失败再试下一个。
    pub(crate) fn send(&self, b: &bytes::Bytes) -> Result<(), SendError> {
        let mut err = Some(SendError::Lost);
        for m in self.snapshot() {
            match m.send(b.clone()) {
                Ok(()) => {
                    err = None;
                    if !self.redundant {
                        return Ok(());
                    }
                }
                Err(e) if err.is_some() => err = Some(e),
                Err(_) => {}
            }
        }
        err.map_or(Ok(()), Err)
    }

    /// 取成员里最小的：冗余模式下每个成员都要装得下。
    pub(crate) fn max(&self) -> Option<usize> {
        self.snapshot().iter().filter_map(|m| m.max()).min()
    }

    /// 把收到上行的成员挪到最前（失效切换模式的下行跟着上行走）。
    pub(crate) fn touch(&self, link: &Arc<ConnLink>) {
        if self.token.is_empty() {
            return;
        }
        let mut ms = crate::lock(&self.members);
        if ms.first().is_some_and(|m| Arc::ptr_eq(m, link)) {
            return;
        }
        if let Some(i) = ms.iter().position(|m| Arc::ptr_eq(m, link)) {
            ms[..=i].rotate_right(1);
        }
    }

    pub(crate) fn next_serial(&self) -> u64 {
        self.serial.fetch_add(1, Ordering::Relaxed)
    }

    /// 会话任务收尾：表里还是自己才删。
    pub(crate) fn forget(&self, id: u32, serial: u64) {
        let mut tab = crate::lock(&self.sessions);
        if tab.get(&id).is_some_and(|s| s.serial == serial) {
            tab.remove(&id);
        }
    }
}

/// 节点的会话组表（一代配置一张）。
#[derive(Default)]
pub(crate) struct Registry(Mutex<HashMap<String, Arc<Hub>>>);

impl Registry {
    /// 把连接并进令牌对应的组；令牌不认识、主人不同或组满了就新开一组。
    pub(crate) fn join(
        &self,
        link: Arc<ConnLink>,
        user: i64,
        token: &str,
        redundant: bool,
    ) -> Arc<Hub> {
        let mut groups = crate::lock(&self.0);
        if let Some(g) = groups.get(token).filter(|g| g.user == user) {
            let mut ms = crate::lock(&g.members);
            if ms.len() < MP_MAX_MEMBERS {
                ms.insert(0, link);
                return g.clone();
            }
        }
        let token =
            base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(rand::random::<[u8; 16]>());
        let g = Hub::new(token.clone(), user, redundant, link);
        groups.insert(token, g.clone());
        g
    }

    /// 连接结束：从组里摘掉；组空了才关掉全部 UDP 会话（队列一关，会话任务自己收尾）。
    pub(crate) fn leave(&self, hub: &Arc<Hub>, link: &Arc<ConnLink>) {
        let mut groups = crate::lock(&self.0);
        let mut ms = crate::lock(&hub.members);
        ms.retain(|m| !Arc::ptr_eq(m, link));
        if !ms.is_empty() {
            return;
        }
        if groups.get(&hub.token).is_some_and(|g| Arc::ptr_eq(g, hub)) {
            groups.remove(&hub.token);
        }
        crate::lock(&hub.sessions).clear();
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn dup_filter() {
        let mut f = DupFilter::new();
        assert!(!f.seen(0, 0));
        assert!(f.seen(0, 0));
        assert!(!f.seen(0, 1));
        assert!(!f.seen(1, 0));
        assert!(f.seen(0, 1) && f.seen(1, 0));
        // 槽位冲突（(包号*7+分片号) 同余 256）：旧记录被挤掉，新包不误丢
        assert!(!f.seen(256, 0));
        assert!(!f.seen(0, 0));
    }
}
