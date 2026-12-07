//! mieru UDP 承载的单个会话：可靠传输（序号 / 累计确认 / 重传 / 拥塞窗口 / 接收窗口）与会话内 socks5 的对接。

use super::*;

#[derive(Clone, Copy, PartialEq, Eq)]
enum Kind {
    OpenResp,
    Data,
    CloseReq,
}

/// 发出去还没被确认的段。
struct Sent {
    kind: Kind,
    payload: Vec<u8>,
    tx_count: u32,
    ack_count: u32,
    tx_time: Instant,
    timeout: Duration,
}

fn timeout_for(rto: Duration, tx_count: u32) -> Duration {
    // 上游把倍数截成整数：1、2、3、5、7……
    let factor = BACKOFF.powi(tx_count.min(TX_LIMIT) as i32) as u32;
    rto.saturating_mul(factor.max(1)).min(MAX_BACKOFF)
}

/// 一个会话的可靠传输状态，由一个任务独占。
struct Actor {
    link: Link,
    sid: u32,
    rx: mpsc::Receiver<In>,
    /// 应用 → 对端：每项不超过 [`FRAGMENT`]。
    app_rx: mpsc::Receiver<Vec<u8>>,
    /// 对端 → 应用：空位数就是通告出去的接收窗口。
    app_tx: mpsc::Sender<Vec<u8>>,
    /// 应用取走数据、窗口从接近关死恢复时被通知。
    window_open: Arc<Notify>,
    send_buf: BTreeMap<u32, Sent>,
    recv_buf: BTreeMap<u32, Vec<u8>>,
    next_send: u32,
    next_recv: u32,
    remote_window: u32,
    cubic: Cubic,
    /// 上次降窗口时已经发到的序号：更早的段再丢，算同一次丢包事件，不重复降。
    recover: u32,
    rtt: Rtt,
    ack_due: Option<Instant>,
    next_retx: Instant,
    last_tx: Instant,
    last_rx: Instant,
    app_done: bool,
    closing: Option<Instant>,
    stat: Stat,
}

/// 会话结束时打一行的传输统计。
#[derive(Default)]
struct Stat {
    sent: u64,
    early: u64,
    timeout: u64,
    timeout_rounds: u64,
    min_remote_window: Option<u32>,
}

impl Actor {
    fn window(&self) -> u16 {
        self.app_tx
            .capacity()
            .saturating_sub(self.recv_buf.len())
            .min(WINDOW_MAX as usize) as u16
    }

    /// 发（或重发）发送缓冲里的一个段；数据段带上最新的确认与窗口。
    async fn transmit(&mut self, seq: u32) {
        let (unack, window) = (self.next_recv, self.window());
        let Some(s) = self.send_buf.get(&seq) else {
            return;
        };
        let pkt = match s.kind {
            Kind::OpenResp => self.link.session_packet(OPEN_RESP, self.sid, seq),
            Kind::CloseReq => self.link.session_packet(CLOSE_REQ, self.sid, seq),
            Kind::Data => self
                .link
                .data_packet(DATA_S2C, self.sid, seq, unack, window, &s.payload),
        };
        self.link.send(&pkt).await;
        self.last_tx = Instant::now();
    }

    /// 新段进发送缓冲并发出。
    async fn push(&mut self, kind: Kind, payload: Vec<u8>) {
        let now = Instant::now();
        let seq = self.next_send;
        self.next_send = self.next_send.wrapping_add(1);
        let timeout = timeout_for(self.rtt.rto(), 1);
        self.stat.sent += 1;
        let deadline = now + timeout;
        self.next_retx = if self.send_buf.is_empty() {
            deadline.min(now + RETX_CHECK)
        } else {
            self.next_retx.min(deadline)
        };
        self.send_buf.insert(
            seq,
            Sent {
                kind,
                payload,
                tx_count: 1,
                ack_count: 0,
                tx_time: now,
                timeout,
            },
        );
        self.transmit(seq).await;
    }

    async fn send_ack(&mut self) {
        let pkt = self.link.data_packet(
            ACK_S2C,
            self.sid,
            self.next_send.saturating_sub(1),
            self.next_recv,
            self.window(),
            &[],
        );
        self.link.send(&pkt).await;
        self.last_tx = Instant::now();
        self.ack_due = None;
    }

    /// 查重传。返回 false 表示有段重发到上限，会话判死。
    async fn retransmit(&mut self, now: Instant) -> bool {
        if self.send_buf.is_empty() || now < self.next_retx {
            return true;
        }
        let rto = self.rtt.rto();
        // 一轮最多重发一个拥塞窗口，剩下的下一轮再发
        let budget = self.cubic.window() as usize;
        let recover = self.recover;
        let mut resend = Vec::new();
        let (mut loss, mut timed_out, mut more) = (false, false, false);
        let mut next: Option<Instant> = None;
        for (seq, s) in &mut self.send_buf {
            if s.tx_count >= TX_LIMIT {
                return false;
            }
            let early = s.ack_count >= EARLY_RETX_ACKS && s.tx_count <= EARLY_RETX_LIMIT;
            if early || now.saturating_duration_since(s.tx_time) >= s.timeout {
                if resend.len() >= budget {
                    more = true;
                    continue;
                }
                if early {
                    loss |= *seq >= recover;
                    self.stat.early += 1;
                } else {
                    timed_out |= *seq >= recover;
                    self.stat.timeout += 1;
                }
                s.ack_count = 0;
                s.tx_count += 1;
                s.tx_time = now;
                s.timeout = timeout_for(rto, s.tx_count);
                resend.push(*seq);
            }
            let at = s.tx_time + s.timeout;
            next = Some(next.map_or(at, |n| n.min(at)));
        }
        if more {
            next = Some(now + RETX_CHECK);
        }
        if let Some(n) = next {
            self.next_retx = n;
        }
        if timed_out {
            self.stat.timeout_rounds += 1;
            self.cubic.on_timeout();
        } else if loss {
            self.cubic.on_loss(now);
        }
        if timed_out || loss {
            self.recover = self.next_send;
        }
        for seq in resend {
            self.transmit(seq).await;
        }
        true
    }

    /// 对端确认到 `unack`（不含）：清掉发送缓冲里更早的段。
    fn acked(&mut self, unack: u32, window: u16, now: Instant) {
        self.remote_window = u32::from(window);
        let w = self.remote_window;
        self.stat.min_remote_window = Some(self.stat.min_remote_window.map_or(w, |m| m.min(w)));
        if unack > self.next_send {
            return;
        }
        let keep = self.send_buf.split_off(&unack);
        for s in std::mem::replace(&mut self.send_buf, keep).into_values() {
            // 重传过的段分不清确认的是哪一次发送，不取样；否则原始包的确认会给出极小的样本，把重传超时压垮
            if s.tx_count == 1 {
                self.rtt.update(now.saturating_duration_since(s.tx_time));
            }
            self.cubic.on_ack(now);
        }
    }

    /// 处理一个入站段。返回 true 表示会话结束。
    async fn input(&mut self, m: In) -> bool {
        let now = Instant::now();
        self.last_rx = now;
        match m {
            In::Seg { seq, payload, ack } => {
                if let Some((unack, window)) = ack {
                    self.acked(unack, window, now);
                }
                self.ack_due.get_or_insert(now + ACK_DELAY);
                // 只收窗口以内的；这样按序交给应用时队列一定有空位
                if seq >= self.next_recv
                    && seq - self.next_recv < WINDOW_MAX
                    && self.recv_buf.len() < self.app_tx.capacity()
                {
                    self.recv_buf.entry(seq).or_insert(payload);
                }
                while let Some(e) = self.recv_buf.first_entry() {
                    if *e.key() != self.next_recv {
                        break;
                    }
                    let p = e.remove();
                    self.next_recv = self.next_recv.wrapping_add(1);
                    if !p.is_empty() {
                        // 应用那头已结束时发不进去，丢掉即可
                        let _ = self.app_tx.try_send(p);
                    }
                }
                false
            }
            In::Ack { unack, window } => {
                self.acked(unack, window, now);
                if let Some(s) = self.send_buf.get_mut(&unack) {
                    s.ack_count += 1;
                    if s.ack_count >= EARLY_RETX_ACKS && s.tx_count <= EARLY_RETX_LIMIT {
                        self.next_retx = now;
                    }
                }
                false
            }
            In::CloseReq => {
                let seq = self.next_send;
                self.next_send = self.next_send.wrapping_add(1);
                let pkt = self.link.session_packet(CLOSE_RESP, self.sid, seq);
                self.link.send(&pkt).await;
                true
            }
            In::CloseResp => true,
        }
    }

    async fn run(mut self, kick: watch::Receiver<bool>, closed: watch::Receiver<bool>) {
        loop {
            let now = Instant::now();
            if now.saturating_duration_since(self.last_rx) >= IDLE {
                break;
            }
            if !self.retransmit(now).await {
                break;
            }
            if self.ack_due.is_some_and(|d| now >= d)
                || now.saturating_duration_since(self.last_tx) >= HEARTBEAT
            {
                self.send_ack().await;
            }
            // 我方先结束：数据都被确认后发关会话请求，等应答
            match self.closing {
                None if self.app_done && self.send_buf.is_empty() => {
                    self.push(Kind::CloseReq, Vec::new()).await;
                    self.closing = Some(now);
                }
                Some(since) if now.saturating_duration_since(since) >= CLOSE_LINGER => break,
                _ => {}
            }
            let in_flight = self.send_buf.len() as u32;
            let can_send =
                !self.app_done && in_flight < self.cubic.window().min(self.remote_window);
            let mut deadline = (self.last_tx + HEARTBEAT).min(self.last_rx + IDLE);
            if let Some(d) = self.ack_due {
                deadline = deadline.min(d);
            }
            if !self.send_buf.is_empty() {
                deadline = deadline.min(self.next_retx);
            }
            if let Some(since) = self.closing {
                deadline = deadline.min(since + CLOSE_LINGER);
            }
            tokio::select! {
                biased;
                () = wait_true(kick.clone()) => break,
                () = wait_true(closed.clone()) => break,
                m = self.rx.recv() => {
                    let Some(m) = m else { break };
                    if self.input(m).await {
                        break;
                    }
                }
                d = self.app_rx.recv(), if can_send => match d {
                    Some(data) => self.push(Kind::Data, data).await,
                    None => self.app_done = true,
                },
                () = self.window_open.notified() => {
                    self.ack_due = Some(Instant::now());
                }
                () = tokio::time::sleep_until(deadline.into()) => {}
            }
        }
        tracing::debug!(
            peer = %self.link.addr,
            sid = self.sid,
            sent = self.stat.sent,
            early = self.stat.early,
            timeout = self.stat.timeout,
            timeout_rounds = self.stat.timeout_rounds,
            srtt_ms = self.rtt.smoothed().as_millis() as u64,
            rto_ms = self.rtt.rto().as_millis() as u64,
            cwnd = self.cubic.window(),
            remote_window = self.remote_window,
            min_remote_window = self.stat.min_remote_window,
            in_flight = self.send_buf.len(),
            "mieru UDP 会话结束"
        );
    }
}

/// 一个会话：明文流经内存管道接到 socks5 处理；管道另一头由两个泵接到可靠传输上。
pub(super) async fn run_session(
    sh: Arc<Shared>,
    user: Arc<UserEntry>,
    link: Link,
    sid: u32,
    rx: mpsc::Receiver<In>,
    _reg: Registered,
) {
    let peer = link.addr;
    let (app, pump) = tokio::io::duplex(64 * 1024);
    let (mut pr, mut pw) = tokio::io::split(pump);
    let (out_tx, app_rx) = mpsc::channel::<Vec<u8>>(SEND_QUEUE);
    let (app_tx, mut in_rx) = mpsc::channel::<Vec<u8>>(WINDOW_MAX as usize);
    let window_open = Arc::new(Notify::new());
    let done = watch::Sender::new(false);
    let now = Instant::now();
    let actor = Actor {
        link,
        sid,
        rx,
        app_rx,
        app_tx,
        window_open: window_open.clone(),
        send_buf: BTreeMap::new(),
        recv_buf: BTreeMap::new(),
        next_send: 0,
        next_recv: 0,
        remote_window: WINDOW_MIN,
        cubic: Cubic::new(WINDOW_MIN, WINDOW_MAX),
        recover: 0,
        rtt: Rtt::new(ACK_DELAY, BACKOFF),
        ack_due: None,
        next_retx: now,
        last_tx: now,
        last_rx: now,
        app_done: false,
        closing: None,
        stat: Stat::default(),
    };
    let transport = async {
        let mut actor = actor;
        // 开会话应答走可靠发送（序号 0）
        actor.push(Kind::OpenResp, Vec::new()).await;
        actor
            .run(user.kick.subscribe(), sh.closed.subscribe())
            .await;
        done.send_replace(true);
    };
    let app = async {
        tokio::select! {
            () = socks::serve(app, &sh, &user, peer) => {}
            () = wait_true(done.subscribe()) => {}
        }
    };
    // 对端 → 应用
    let inbound = async {
        while let Some(data) = in_rx.recv().await {
            // 窗口快关死时，应用每取走一段就催一次确认，把新窗口告诉对端
            let low = in_rx.len() + 64 >= WINDOW_MAX as usize;
            if pw.write_all(&data).await.is_err() {
                break;
            }
            if low {
                window_open.notify_one();
            }
        }
        let _ = pw.shutdown().await;
    };
    // 应用 → 对端；应用那头关了，这里读完剩下的就结束，传输层随后收尾
    let outbound = async {
        let out_tx = out_tx;
        let mut buf = vec![0u8; FRAGMENT];
        loop {
            let n = match pr.read(&mut buf).await {
                Ok(0) | Err(_) => break,
                Ok(n) => n,
            };
            if out_tx.send(buf[..n].to_vec()).await.is_err() {
                break;
            }
        }
    };
    tokio::join!(transport, app, inbound, outbound);
}
