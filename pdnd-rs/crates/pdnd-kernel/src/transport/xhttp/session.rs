//! xhttp 会话：按序号排队的上 / 下行、会话、会话中转，同 Go 版 session.go、packet.go、budget.go、packet_conn.go。

use std::collections::{BTreeMap, HashMap};
use std::sync::{Mutex, MutexGuard, Weak};
use std::task::Waker;
use std::time::Duration;

use super::super::{Arc, BoxError, Bytes, Context, Frame, Pin, Poll, ReadBuf, io, ready};
use super::{
    Config, Kind, MAX_SESSIONS, MAX_UNAUTH_SESSIONS, UNATTACHED_GRACE, UNAUTH_SESSION_POSTS,
    UNAUTH_TOTAL_POSTS, XErr,
};

/// 一个入站所有未认证会话共享的待读字节预算。
pub(super) struct Budget {
    pub(super) used: Mutex<i64>,
    pub(super) limit: i64,
}

impl Budget {
    pub(super) fn take(&self, n: i64) -> bool {
        let mut u = lock(&self.used);
        if *u + n > self.limit {
            return false;
        }
        *u += n;
        true
    }

    pub(super) fn give(&self, n: i64) {
        *lock(&self.used) -= n;
    }
}

pub(super) fn lock<T>(m: &Mutex<T>) -> MutexGuard<'_, T> {
    m.lock().unwrap_or_else(|e| e.into_inner())
}

/// 按序号排队的上 / 下行（同 Go 版 `PacketQueue`）：重发的序号幂等，读严格按序。
pub(super) struct Queue {
    pub(super) st: Mutex<QState>,
}

pub(super) struct QState {
    pub(super) next: u64,
    /// 下一个由本端分配的序号（已收到的最大序号 + 1）。
    pub(super) tail: u64,
    pub(super) pending: BTreeMap<u64, Bytes>,
    pub(super) max: usize,
    /// Some(true)：正常结束（读完返回 EOF）；Some(false)：出错结束。
    pub(super) closed: Option<bool>,
    pub(super) bytes: i64,
    /// 会话未认证时：共享预算与单会话上限。
    pub(super) budget: Option<(Arc<Budget>, i64)>,
    pub(super) wakers: Vec<Waker>,
}

impl QState {
    pub(super) fn wake(&mut self) {
        for w in self.wakers.drain(..) {
            w.wake();
        }
    }

    pub(super) fn register(&mut self, cx: &Context<'_>) {
        if !self.wakers.iter().any(|w| w.will_wake(cx.waker())) {
            self.wakers.push(cx.waker().clone());
        }
    }

    pub(super) fn charge(&mut self, n: usize) -> bool {
        let n = n as i64;
        if let Some((b, limit)) = &self.budget
            && (self.bytes + n > *limit || !b.take(n))
        {
            return false;
        }
        self.bytes += n;
        true
    }

    pub(super) fn release(&mut self, n: usize) {
        self.bytes -= n as i64;
        if let Some((b, _)) = &self.budget {
            b.give(n as i64);
        }
    }

    pub(super) fn store(&mut self, seq: u64, payload: Bytes) {
        self.pending.insert(seq, payload);
        if seq >= self.tail {
            self.tail = seq + 1;
        }
        self.wake();
    }
}

impl Queue {
    pub(super) fn new(max: usize) -> Self {
        Self {
            st: Mutex::new(QState {
                next: 0,
                tail: 0,
                pending: BTreeMap::new(),
                max,
                closed: None,
                bytes: 0,
                budget: None,
                wakers: Vec::new(),
            }),
        }
    }

    /// 线上序号的上行包：满了直接报错（503），不等。
    pub(super) fn push(&self, seq: u64, payload: Bytes) -> Result<(), XErr> {
        let mut st = lock(&self.st);
        if st.closed.is_some() {
            return Err(XErr::Bad);
        }
        if seq < st.next {
            // 已经读走的包被客户端重发，无害
            return Ok(());
        }
        if let Some(old) = st.pending.get(&seq) {
            return if *old == payload {
                Ok(())
            } else {
                Err(XErr::Bad)
            };
        }
        if st.pending.len() >= st.max || !st.charge(payload.len()) {
            return Err(XErr::Capacity);
        }
        st.store(seq, payload);
        Ok(())
    }

    /// 等到有位置再入队；`seq` 为 None 时按下一个序号分配（在确定能入队那一刻才分配）。
    pub(super) fn poll_store(
        &self,
        cx: &Context<'_>,
        seq: Option<u64>,
        payload: &[u8],
    ) -> Poll<Result<(), XErr>> {
        let mut st = lock(&self.st);
        if st.closed.is_some() {
            return Poll::Ready(Err(XErr::Bad));
        }
        let seq = match seq {
            Some(s) if s < st.next => return Poll::Ready(Ok(())),
            Some(s) if st.pending.contains_key(&s) => return Poll::Ready(Err(XErr::Bad)),
            Some(s) => s,
            None => st.tail.max(st.next),
        };
        if st.pending.len() < st.max && st.charge(payload.len()) {
            st.store(seq, Bytes::copy_from_slice(payload));
            return Poll::Ready(Ok(()));
        }
        st.register(cx);
        Poll::Pending
    }

    /// 按序取下一段；结束后返回 None（出错结束返回 Err）。
    pub(super) fn poll_pop(&self, cx: &Context<'_>) -> Poll<Result<Option<Bytes>, ()>> {
        let mut st = lock(&self.st);
        let next = st.next;
        if let Some(b) = st.pending.remove(&next) {
            st.next += 1;
            st.release(b.len());
            st.wake();
            return Poll::Ready(Ok(Some(b)));
        }
        match st.closed {
            Some(true) => Poll::Ready(Ok(None)),
            Some(false) => Poll::Ready(Err(())),
            None => {
                st.register(cx);
                Poll::Pending
            }
        }
    }

    pub(super) fn close(&self, eof: bool) {
        let mut st = lock(&self.st);
        if st.closed.is_none() {
            st.closed = Some(eof);
            st.wake();
        }
    }

    /// 会话结束、不会再有人读：丢掉待读负载并归还预算。
    pub(super) fn discard(&self) {
        let mut st = lock(&self.st);
        let total: usize = st.pending.values().map(Bytes::len).sum();
        st.pending.clear();
        st.release(total);
        st.budget = None;
    }

    pub(super) fn use_budget(&self, b: Arc<Budget>, limit: i64) {
        lock(&self.st).budget = Some((b, limit));
    }

    /// 认证之后：已记的字节还给共享预算，此后只受包数上限约束。
    pub(super) fn leave_budget(&self) {
        let mut st = lock(&self.st);
        if let Some((b, _)) = st.budget.take() {
            b.give(st.bytes);
        }
        st.wake();
    }
}

/// 跨多个 HTTP 请求的一条 xhttp 连接（同 Go 版 `SessionConn`）。
pub(super) struct Session {
    pub(super) up: Queue,
    pub(super) down: Queue,
    pub(super) st: Mutex<SState>,
}

pub(super) struct SState {
    pub(super) downlinks: usize,
    /// 回收定时器的代号：每次接上 / 断开下行都换代，旧定时器到点发现代号变了就作罢。
    pub(super) reap_gen: u64,
    /// 已认定的上行形态：一个会话只许一种上行，stream-up 只许一条。
    pub(super) uplink: Option<Kind>,
}

impl Session {
    pub(super) fn claim(&self, kind: Kind) -> Result<(), XErr> {
        let mut st = lock(&self.st);
        match st.uplink {
            None => {
                st.uplink = Some(kind);
                Ok(())
            }
            Some(Kind::Packet) if kind == Kind::Packet => Ok(()),
            Some(_) => Err(XErr::Conflict),
        }
    }

    pub(super) fn shutdown(&self) {
        self.up.close(false);
        self.down.close(false);
    }

    /// `after` 之后若仍没有下行 GET 就回收。
    pub(super) fn schedule_reap(self: &Arc<Self>, st: &mut SState, after: Duration) {
        st.reap_gen += 1;
        let (gen_, weak) = (st.reap_gen, Arc::downgrade(self));
        tokio::spawn(async move {
            tokio::time::sleep(after).await;
            if let Some(s) = Weak::upgrade(&weak) {
                let detached = {
                    let st = lock(&s.st);
                    st.reap_gen == gen_ && st.downlinks == 0
                };
                if detached {
                    s.shutdown();
                }
            }
        });
    }
}

/// 一个正在服务的下行 GET；丢掉时（GET 结束）登记断开。
pub(super) struct DownGuard {
    pub(super) s: Arc<Session>,
    pub(super) grace: Duration,
}

impl DownGuard {
    pub(super) fn attach(s: &Arc<Session>, grace: Duration) -> Self {
        let mut st = lock(&s.st);
        st.downlinks += 1;
        st.reap_gen += 1;
        drop(st);
        Self {
            s: s.clone(),
            grace,
        }
    }
}

impl Drop for DownGuard {
    fn drop(&mut self) {
        let mut st = lock(&self.s.st);
        st.downlinks -= 1;
        if st.downlinks > 0 {
            return;
        }
        if self.grace.is_zero() {
            drop(st);
            self.s.shutdown();
        } else {
            self.s.schedule_reap(&mut st, self.grace);
        }
    }
}

/// 下行 GET 的响应体：会话下行队列按序写出，结束或出错即结束响应（不再写错误）。
pub(super) struct DownBody {
    pub(super) s: Arc<Session>,
    pub(super) _guard: DownGuard,
}

impl hyper::body::Body for DownBody {
    type Data = Bytes;
    type Error = BoxError;

    fn poll_frame(
        self: Pin<&mut Self>,
        cx: &mut Context<'_>,
    ) -> Poll<Option<Result<Frame<Bytes>, BoxError>>> {
        match ready!(self.s.down.poll_pop(cx)) {
            Ok(Some(b)) => Poll::Ready(Some(Ok(Frame::data(b)))),
            _ => Poll::Ready(None),
        }
    }
}

pub(super) struct Entry {
    pub(super) s: Arc<Session>,
    pub(super) unauth: bool,
}

#[derive(Default)]
pub(super) struct Sessions {
    pub(super) map: HashMap<String, Entry>,
    pub(super) unauth: usize,
}

/// 会话中转（同 Go 版 `PacketBroker` + `NewSessionBroker` 的上限）。
pub(super) struct Broker {
    pub(super) sessions: Mutex<Sessions>,
    pub(super) max_pending: usize,
    pub(super) unauth_session_bytes: i64,
    pub(super) budget: Arc<Budget>,
}

impl Broker {
    pub(super) fn new(cfg: &Config) -> Self {
        let post = cfg.max_post as i64;
        Self {
            sessions: Mutex::default(),
            max_pending: cfg.max_buffered_posts,
            unauth_session_bytes: UNAUTH_SESSION_POSTS * post,
            budget: Arc::new(Budget {
                used: Mutex::new(0),
                limit: UNAUTH_TOTAL_POSTS * post,
            }),
        }
    }

    /// 取或建会话；返回（会话，是否新建）。
    pub(super) fn open(&self, id: &str) -> Result<(Arc<Session>, bool), XErr> {
        if id.is_empty() {
            return Err(XErr::Bad);
        }
        let mut g = lock(&self.sessions);
        if let Some(e) = g.map.get(id) {
            return Ok((e.s.clone(), false));
        }
        if g.map.len() >= MAX_SESSIONS || g.unauth >= MAX_UNAUTH_SESSIONS {
            return Err(XErr::Capacity);
        }
        let s = Arc::new(Session {
            up: Queue::new(self.max_pending),
            down: Queue::new(self.max_pending),
            st: Mutex::new(SState {
                downlinks: 0,
                reap_gen: 0,
                uplink: None,
            }),
        });
        s.up.use_budget(self.budget.clone(), self.unauth_session_bytes);
        s.schedule_reap(&mut lock(&s.st), UNATTACHED_GRACE);
        g.map.insert(
            id.to_owned(),
            Entry {
                s: s.clone(),
                unauth: true,
            },
        );
        g.unauth += 1;
        Ok((s, true))
    }

    /// 协议层认证通过：会话不再计入未认证上限与字节预算。
    pub(super) fn authenticated(&self, id: &str) {
        let mut g = lock(&self.sessions);
        let Some(e) = g.map.get_mut(id).filter(|e| e.unauth) else {
            return;
        };
        e.unauth = false;
        let s = e.s.clone();
        g.unauth -= 1;
        drop(g);
        s.up.leave_budget();
    }

    /// 协议会话结束：删登记、关队列、丢上行待读并归还预算；下行留给 GET 读完。
    pub(super) fn close(&self, id: &str, s: &Arc<Session>) {
        let mut g = lock(&self.sessions);
        if g.map.get(id).is_some_and(|e| Arc::ptr_eq(&e.s, s))
            && let Some(e) = g.map.remove(id)
            && e.unauth
        {
            g.unauth -= 1;
        }
        drop(g);
        s.up.close(false);
        s.up.discard();
        s.down.close(true);
    }

    #[cfg(test)]
    pub(super) fn counts(&self) -> (usize, usize, i64) {
        let g = lock(&self.sessions);
        (g.map.len(), g.unauth, *lock(&self.budget.used))
    }
}

/// 协议会话看到的字节流：读上行队列，写进下行队列（序号本端分配）。
pub(super) struct SessionIo {
    pub(super) broker: Arc<Broker>,
    pub(super) id: String,
    pub(super) s: Arc<Session>,
    pub(super) read_buf: Bytes,
    pub(super) write_seq: u64,
}

impl Drop for SessionIo {
    fn drop(&mut self) {
        self.broker.close(&self.id, &self.s);
    }
}

impl tokio::io::AsyncRead for SessionIo {
    fn poll_read(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        if self.read_buf.is_empty() {
            match ready!(self.s.up.poll_pop(cx)) {
                Ok(Some(b)) => self.read_buf = b,
                Ok(None) => return Poll::Ready(Ok(())),
                Err(()) => return Poll::Ready(Err(io::ErrorKind::ConnectionAborted.into())),
            }
        }
        let n = self.read_buf.len().min(buf.remaining());
        let chunk = self.read_buf.split_to(n);
        buf.put_slice(&chunk);
        Poll::Ready(Ok(()))
    }
}

impl tokio::io::AsyncWrite for SessionIo {
    fn poll_write(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &[u8],
    ) -> Poll<io::Result<usize>> {
        if buf.is_empty() {
            return Poll::Ready(Ok(0));
        }
        let seq = self.write_seq;
        // 下行满了就等客户端的 GET 取走，不报错：上游比客户端快是常态
        match ready!(self.s.down.poll_store(cx, Some(seq), buf)) {
            Ok(()) => {
                self.write_seq += 1;
                Poll::Ready(Ok(buf.len()))
            }
            Err(_) => Poll::Ready(Err(io::ErrorKind::BrokenPipe.into())),
        }
    }

    fn poll_flush(self: Pin<&mut Self>, _: &mut Context<'_>) -> Poll<io::Result<()>> {
        Poll::Ready(Ok(()))
    }

    fn poll_shutdown(self: Pin<&mut Self>, _: &mut Context<'_>) -> Poll<io::Result<()>> {
        self.s.down.close(true);
        Poll::Ready(Ok(()))
    }
}
