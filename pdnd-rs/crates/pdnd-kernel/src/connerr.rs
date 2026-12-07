//! 入站连接失败的分类、脱敏与限流日志（D4c，同 Go 版 `kernel/base/connerror.go`、`kernel/connerror_log.go`）。
//!
//! 各协议在失败点经 [`crate::stats::Stats::report`] 报一条失败：先跳过正常关闭，再按 Go 的先后归类
//! （打过标记的 → 超时 → 截断 → 重置 → TLS → 其余 protocol）。日志只留脱敏后的原因与对端网段；
//! 每个（入站, 协议, 阶段, 分类）每个窗口只写前几条，其余到点记一条摘要。
//! 同 Go，只报建立连接的各步（握手、认证、读请求、名额、拨上游），连上之后转发中的读写错误不报。

use std::collections::HashMap;
use std::error::Error;
use std::fmt;
use std::io;
use std::net::{IpAddr, Ipv6Addr, SocketAddr};
use std::sync::{Arc, LazyLock, Mutex};
use std::time::Duration;

use regex::Regex;
use tokio::io::{AsyncRead, AsyncReadExt};
use tokio::runtime::Handle;
use tokio::task::AbortHandle;

/// 每个键每个窗口写出的条数（Go `connErrorLogBurst`）。
const BURST: u32 = 5;
/// 限流窗口（Go `connErrorLogWindow`）。
const WINDOW: Duration = Duration::from_secs(60);
/// 单条原因的字节上限（Go `connReasonMaxBytes`），超出截断并补「…」。
const REASON_MAX: usize = 160;

/// 失败发生在哪一步（文本同 Go `Stage*`）。
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub(crate) enum Stage {
    /// TLS / REALITY / QUIC 握手没过。
    Tls,
    /// 握手已过，协议层出错：用户未授权、请求头非法、名额已满、上游连不上等。
    Session,
}

impl Stage {
    pub(crate) fn as_str(self) -> &'static str {
        match self {
            Self::Tls => "tls-handshake",
            Self::Session => "session",
        }
    }
}

/// 失败分类（文本同 Go `ConnErr*`）。
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub(crate) enum Category {
    Auth,
    Limit,
    Upstream,
    Tls,
    Timeout,
    Truncated,
    Reset,
    Protocol,
}

impl Category {
    pub(crate) fn as_str(self) -> &'static str {
        match self {
            Self::Auth => "auth",
            Self::Limit => "limit",
            Self::Upstream => "upstream",
            Self::Tls => "tls",
            Self::Timeout => "timeout",
            Self::Truncated => "truncated",
            Self::Reset => "reset",
            Self::Protocol => "protocol",
        }
    }
}

/// 失败点打上的分类标记（Go `MarkConnError`）：文本不变，归类时优先于其余判断。
#[derive(Debug)]
struct Marked {
    cat: Category,
    err: Box<dyn Error + Send + Sync>,
}

impl fmt::Display for Marked {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        fmt::Display::fmt(&*self.err, f)
    }
}

impl Error for Marked {
    fn source(&self) -> Option<&(dyn Error + 'static)> {
        Some(&*self.err)
    }
}

/// 给错误打上分类。kind 沿用原错误的（不是 io::Error 的记 Other），按 kind 判断的老代码不受影响。
pub(crate) fn mark(cat: Category, err: impl Into<Box<dyn Error + Send + Sync>>) -> io::Error {
    let err = err.into();
    let kind = err
        .downcast_ref::<io::Error>()
        .map_or(io::ErrorKind::Other, io::Error::kind);
    io::Error::new(kind, Marked { cat, err })
}

/// 用户名额已满（Go `DeviceLimitError`）。
pub(crate) fn device_limit(protocol: &str) -> io::Error {
    mark(Category::Limit, format!("{protocol} device limit"))
}

/// 用户连接数已满（Go `errConnLimit`）。
pub(crate) fn conn_limit() -> io::Error {
    mark(Category::Limit, "已达连接数上限")
}

/// 某一步超时（文本写明哪一步；Go 那边是读写 deadline 到点的 i/o timeout）。
pub(crate) fn timed_out(what: &'static str) -> io::Error {
    io::Error::new(io::ErrorKind::TimedOut, what)
}

/// 同 Go `io.ErrUnexpectedEOF`（文案一致，归截断）。
pub(crate) fn unexpected_eof() -> io::Error {
    io::Error::new(io::ErrorKind::UnexpectedEof, "unexpected EOF")
}

/// 给错误加一段前缀（Go `E.Cause`）：文本是「前缀: 原错误」，kind 与错误链不变，归类、跳过照旧看里层。
pub(crate) fn cause(what: &'static str, err: io::Error) -> io::Error {
    io::Error::new(err.kind(), Caused { what, err })
}

#[derive(Debug)]
struct Caused {
    what: &'static str,
    err: io::Error,
}

impl fmt::Display for Caused {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{}: {}", self.what, self.err)
    }
}

impl Error for Caused {
    fn source(&self) -> Option<&(dyn Error + 'static)> {
        Some(&self.err)
    }
}

/// 同 Go `io.ReadFull`：一个字节都没读到对端就关了是正常关闭（不上报），读了半截才算截断。
pub(crate) async fn read_full<R: AsyncRead + Unpin + ?Sized>(
    r: &mut R,
    buf: &mut [u8],
) -> io::Result<()> {
    let mut n = 0;
    while n < buf.len() {
        match r.read(&mut buf[n..]).await? {
            0 if n == 0 => return Err(pdnd_reality::clean_eof("EOF")),
            0 => return Err(unexpected_eof()),
            k => n += k,
        }
    }
    Ok(())
}

/// 错误链：io::Error 往里走 `get_ref`（它的 `source` 会跳过被包的那层），其余走 `source`。
fn chain(err: &io::Error) -> impl Iterator<Item = &(dyn Error + 'static)> {
    std::iter::successors(Some(err as &(dyn Error + 'static)), |&e| {
        match e.downcast_ref::<io::Error>() {
            Some(io) => io.get_ref().map(|i| i as &(dyn Error + 'static)),
            None => e.source(),
        }
    })
}

/// 错误链里有没有某个类型的错误（防御层按类型认重放、REALITY 拒绝、握手限流）。
pub(crate) fn find<T: Error + 'static>(err: &io::Error) -> bool {
    chain(err).any(|e| e.is::<T>())
}

fn kind_of(e: &(dyn Error + 'static)) -> Option<io::ErrorKind> {
    e.downcast_ref::<io::Error>().map(io::Error::kind)
}

fn quic_of<'a>(e: &'a (dyn Error + 'static)) -> Option<&'a quinn::ConnectionError> {
    e.downcast_ref()
}

/// QUIC 握手里的 TLS 失败：错误码落在 CRYPTO_ERROR 段（0x100–0x1ff，RFC 9000 §20.1）。
fn quic_crypto(e: &quinn::ConnectionError) -> bool {
    let code = match e {
        quinn::ConnectionError::TransportError(te) => te.code,
        quinn::ConnectionError::ConnectionClosed(cc) => cc.error_code,
        _ => return false,
    };
    (0x100..0x200).contains(&u64::from(code))
}

/// 不算失败的：对端在消息边界上正常关闭（Go `io.EOF`）、我们自己关的 QUIC 连接（Go `net.ErrClosed`）、
/// 对端以错误码 0 正常关的 QUIC 连接（Go `isQUICNormalClose`）。
fn skip(err: &io::Error) -> bool {
    chain(err).any(|e| {
        e.downcast_ref::<io::Error>()
            .is_some_and(pdnd_reality::is_clean_eof)
            || match quic_of(e) {
                Some(quinn::ConnectionError::LocallyClosed) => true,
                Some(quinn::ConnectionError::ApplicationClosed(c)) => {
                    c.error_code.into_inner() == 0
                }
                _ => false,
            }
    })
}

/// 归类，先后同 Go `ClassifyConnError`：打过标记的 → 超时 → 截断 → 重置 → TLS → 其余 protocol。
/// 握手阶段的 InvalidData 归 tls：Go 靠 crypto/tls 的 RecordHeaderError 与「tls: 」文本认出这类错误，
/// Rust 自己解析 ClientHello 时它们就是 InvalidData。
pub(crate) fn classify(stage: Stage, err: &io::Error) -> Category {
    if let Some(m) = chain(err).find_map(|e| e.downcast_ref::<Marked>()) {
        return m.cat;
    }
    let timeout = |e: &(dyn Error + 'static)| {
        kind_of(e) == Some(io::ErrorKind::TimedOut)
            || e.is::<tokio::time::error::Elapsed>()
            || matches!(quic_of(e), Some(quinn::ConnectionError::TimedOut))
    };
    let reset = |e: &(dyn Error + 'static)| {
        matches!(
            kind_of(e),
            Some(
                io::ErrorKind::ConnectionReset
                    | io::ErrorKind::BrokenPipe
                    | io::ErrorKind::ConnectionAborted
            )
        ) || matches!(quic_of(e), Some(quinn::ConnectionError::Reset))
    };
    let tls = |e: &(dyn Error + 'static)| {
        e.is::<tokio_rustls::rustls::Error>()
            || quic_of(e).is_some_and(quic_crypto)
            || (stage == Stage::Tls && kind_of(e) == Some(io::ErrorKind::InvalidData))
    };
    if chain(err).any(timeout) {
        Category::Timeout
    } else if chain(err).any(|e| kind_of(e) == Some(io::ErrorKind::UnexpectedEof)) {
        Category::Truncated
    } else if chain(err).any(reset) {
        Category::Reset
    } else if chain(err).any(tls) {
        Category::Tls
    } else {
        Category::Protocol
    }
}

/// 脱敏正则，顺序同 Go `connReasonScrubbers`：UUID → IPv6 → IPv4 → 域名 → 长串。
static SCRUBBERS: LazyLock<[(Regex, &str); 5]> = LazyLock::new(|| {
    let re = |p: &str| Regex::new(p).expect("常量正则");
    [
        (
            re(r"(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}"),
            "<uuid>",
        ),
        (
            re(r"(?i)\[?[0-9a-f]{0,4}(:[0-9a-f]{0,4}){2,7}(%[0-9a-z]+)?\]?(:[0-9]+)?"),
            "<addr>",
        ),
        (re(r"[0-9]{1,3}(\.[0-9]{1,3}){3}(:[0-9]+)?"), "<addr>"),
        (
            re(r"(?i)[a-z0-9_-]+(\.[a-z0-9_-]+)*\.[a-z][a-z0-9-]+(:[0-9]+)?"),
            "<host>",
        ),
        // 长串：hex 哈希、base64 密钥。不含 '-'，免得把 xtls-rprx-vision-udp443 这类 flow 名也抹掉
        (re(r"[A-Za-z0-9+/=_]{20,}"), "<redacted>"),
    ]
});

/// 可以落盘的原因（Go `SanitizeConnErrorReason`）：抹掉凭据、地址、域名与长串，控制字符换空格，超长截断。
pub(crate) fn sanitize(reason: &str) -> String {
    let mut s = reason.to_owned();
    for (re, rep) in SCRUBBERS.iter() {
        s = re.replace_all(&s, *rep).into_owned();
    }
    let mut s: String = s
        .chars()
        .map(|c| if c.is_control() { ' ' } else { c })
        .collect();
    if s.len() > REASON_MAX {
        let mut cut = REASON_MAX;
        while !s.is_char_boundary(cut) {
            cut -= 1;
        }
        s.truncate(cut);
        s.push('…');
    }
    s
}

/// 对端只留网段（Go `MaskRemoteAddr`，与面板按 IP 前缀限流同粒度）：IPv4 /24、IPv6 /48，丢掉端口。
pub(crate) fn mask_remote(peer: SocketAddr) -> String {
    match peer.ip().to_canonical() {
        IpAddr::V4(v4) => {
            let [a, b, c, _] = v4.octets();
            format!("{a}.{b}.{c}.0/24")
        }
        IpAddr::V6(v6) => {
            let s = v6.segments();
            format!("{}/48", Ipv6Addr::new(s[0], s[1], s[2], 0, 0, 0, 0, 0))
        }
    }
}

/// Go `time.Duration.String` 的写法（"1m0s"、"20ms"），摘要里的 window 与 Go 版一致。
fn go_duration(d: Duration) -> String {
    let ns = d.as_nanos();
    if ns == 0 {
        return "0s".into();
    }
    if ns < 1_000_000_000 {
        let (div, unit) = match ns {
            0..1_000 => (1, "ns"),
            1_000..1_000_000 => (1_000, "µs"),
            _ => (1_000_000, "ms"),
        };
        return format!("{}{unit}", decimal(ns, div));
    }
    let h = ns / 3_600_000_000_000;
    let m = ns / 60_000_000_000 % 60;
    let s = decimal(ns % 60_000_000_000, 1_000_000_000);
    match (h, m) {
        (0, 0) => format!("{s}s"),
        (0, _) => format!("{m}m{s}s"),
        _ => format!("{h}h{m}m{s}s"),
    }
}

/// v / div 写成去掉尾零的小数（div 是 10 的幂）。
fn decimal(v: u128, div: u128) -> String {
    let (int, frac) = (v / div, v % div);
    if frac == 0 {
        return int.to_string();
    }
    let width = div.ilog10() as usize;
    let frac = format!("{frac:0width$}");
    format!("{int}.{}", frac.trim_end_matches('0'))
}

/// 一条失败日志（已归类、脱敏、打码）。
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) struct Line {
    pub(crate) inbound: Arc<str>,
    pub(crate) protocol: Arc<str>,
    pub(crate) stage: Stage,
    pub(crate) category: Category,
    pub(crate) reason: String,
    pub(crate) remote: String,
}

/// 一个窗口里被压下的条数。
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) struct Suppressed {
    pub(crate) inbound: Arc<str>,
    pub(crate) protocol: Arc<str>,
    pub(crate) stage: Stage,
    pub(crate) category: Category,
    pub(crate) suppressed: u64,
    pub(crate) window: Duration,
}

/// 日志出口（测试换成抓取用的）。
pub(crate) trait Out: Send + Sync {
    fn line(&self, l: &Line);
    fn suppressed(&self, s: &Suppressed);
}

/// 写进节点日志，消息与字段名同 Go。
struct TracingOut;

impl Out for TracingOut {
    fn line(&self, l: &Line) {
        tracing::info!(
            inbound = %l.inbound,
            protocol = %l.protocol,
            stage = l.stage.as_str(),
            category = l.category.as_str(),
            reason = ?l.reason,
            remote = %l.remote,
            "入站连接失败"
        );
    }

    fn suppressed(&self, s: &Suppressed) {
        tracing::info!(
            inbound = %s.inbound,
            protocol = %s.protocol,
            stage = s.stage.as_str(),
            category = s.category.as_str(),
            suppressed = s.suppressed,
            window = %go_duration(s.window),
            "入站连接失败已限流"
        );
    }
}

type Key = (Arc<str>, Arc<str>, Stage, Category);

#[derive(Default)]
struct Count {
    logged: u32,
    suppressed: u64,
}

#[derive(Default)]
struct State {
    counts: HashMap<Key, Count>,
    /// 本轮窗口的定时器，这一轮第一条失败时才起（Go `time.AfterFunc`）。
    timer: Option<AbortHandle>,
    closed: bool,
}

/// 按（入站, 协议, 阶段, 分类）固定窗口限流的日志出口（Go `connErrorLogSink`），整个内核一份。
pub(crate) struct Sink {
    out: Box<dyn Out>,
    burst: u32,
    window: Duration,
    rt: Handle,
    st: Mutex<State>,
    /// 来源防御（D5a）：上报漏斗同时是信号漏斗，整个内核一份。
    guard: Arc<crate::defense::Guard>,
    /// 写摘要时持有：Close 等在途的那一轮写完再写最后一轮（Go 的 `flushing` WaitGroup）。
    flushing: Mutex<()>,
}

impl Sink {
    pub(crate) fn new(rt: Handle) -> Self {
        Self::with(Box::new(TracingOut), BURST, WINDOW, rt)
    }

    fn with(out: Box<dyn Out>, burst: u32, window: Duration, rt: Handle) -> Self {
        Self {
            out,
            burst,
            window,
            rt,
            st: Mutex::default(),
            guard: Arc::new(crate::defense::Guard::new(Box::new(
                std::time::Instant::now,
            ))),
            flushing: Mutex::new(()),
        }
    }

    pub(crate) fn guard(&self) -> &Arc<crate::defense::Guard> {
        &self.guard
    }

    /// 报一条失败，同时把它变成防御信号（Go `emitSignal`）。`udp`：对端地址在握手校验前可伪造，
    /// 防御层只计数。锁内只计数，日志写在锁外。
    pub(crate) fn report(
        self: &Arc<Self>,
        inbound: &Arc<str>,
        protocol: &Arc<str>,
        stage: Stage,
        peer: SocketAddr,
        udp: bool,
        err: &io::Error,
    ) {
        if skip(err) {
            return;
        }
        let category = classify(stage, err);
        if let Some(sc) = crate::defense::scenario_for(stage, category, err) {
            // REALITY 拒绝带上子原因（Go signalExtraOf），其余为 0
            let detail = pdnd_reality::reject_detail(err).map_or(0, |d| d as u8);
            let x = crate::defense::Extra { detail, cred: None };
            self.guard.signal_ex(peer, udp, sc, inbound, x);
        }
        {
            let mut st = crate::lock(&self.st);
            if st.closed {
                return;
            }
            if st.timer.is_none() {
                st.timer = Some(self.arm());
            }
            let key = (inbound.clone(), protocol.clone(), stage, category);
            let c = st.counts.entry(key).or_default();
            if c.logged >= self.burst {
                c.suppressed += 1;
                return;
            }
            c.logged += 1;
        }
        // 刻意不记原文与完整对端地址（同 Go）：原因已抹掉凭据、目标地址与域名，对端只留网段
        self.out.line(&Line {
            inbound: inbound.clone(),
            protocol: protocol.clone(),
            stage,
            category,
            reason: sanitize(&err.to_string()),
            remote: mask_remote(peer),
        });
    }

    fn arm(self: &Arc<Self>) -> AbortHandle {
        let weak = Arc::downgrade(self);
        let window = self.window;
        self.rt
            .spawn(async move {
                tokio::time::sleep(window).await;
                if let Some(s) = weak.upgrade() {
                    s.flush();
                }
            })
            .abort_handle()
    }

    /// 窗口到点：写出本轮被压下的条数，开始新一轮。
    fn flush(&self) {
        let _writing = crate::lock(&self.flushing);
        let counts = {
            let mut st = crate::lock(&self.st);
            if st.closed {
                return;
            }
            st.timer = None;
            std::mem::take(&mut st.counts)
        };
        self.summarize(counts);
    }

    /// 停掉定时器、等在途的摘要写完，补写最后一轮；之后的上报一律丢弃。
    pub(crate) fn close(&self) {
        let counts = {
            let mut st = crate::lock(&self.st);
            if st.closed {
                return;
            }
            st.closed = true;
            if let Some(t) = st.timer.take() {
                t.abort();
            }
            std::mem::take(&mut st.counts)
        };
        let _writing = crate::lock(&self.flushing);
        self.summarize(counts);
    }

    /// 按（入站, 协议, 阶段, 分类）的文本排序写摘要（同 Go）。
    fn summarize(&self, counts: HashMap<Key, Count>) {
        let mut v: Vec<(Key, u64)> = counts
            .into_iter()
            .filter(|(_, c)| c.suppressed > 0)
            .map(|(k, c)| (k, c.suppressed))
            .collect();
        v.sort_by(|(a, _), (b, _)| sort_key(a).cmp(&sort_key(b)));
        for ((inbound, protocol, stage, category), suppressed) in v {
            self.out.suppressed(&Suppressed {
                inbound,
                protocol,
                stage,
                category,
                suppressed,
                window: self.window,
            });
        }
    }
}

fn sort_key(k: &Key) -> (&str, &str, &str, &str) {
    (&k.0, &k.1, k.2.as_str(), k.3.as_str())
}

/// 绑好入站 tag 与协议名的上报口（Go `connErrorReporter`）。零值可用：没绑时什么也不做。
#[derive(Clone, Default)]
pub(crate) struct Errs(Option<Arc<Bound>>);

struct Bound {
    sink: Arc<Sink>,
    inbound: Arc<str>,
    protocol: Arc<str>,
}

impl Errs {
    pub(crate) fn new(sink: &Arc<Sink>, tag: &str, protocol: &str) -> Self {
        Self(Some(Arc::new(Bound {
            sink: sink.clone(),
            inbound: tag.into(),
            protocol: protocol.into(),
        })))
    }

    pub(crate) fn report(&self, stage: Stage, peer: SocketAddr, err: &io::Error) {
        if let Some(b) = &self.0 {
            b.sink
                .report(&b.inbound, &b.protocol, stage, peer, false, err);
        }
    }

    /// 同 [`Self::report`]，对端是 UDP / QUIC 地址（防御层只计数，不处置）。
    pub(crate) fn report_udp(&self, stage: Stage, peer: SocketAddr, err: &io::Error) {
        if let Some(b) = &self.0 {
            b.sink
                .report(&b.inbound, &b.protocol, stage, peer, true, err);
        }
    }

    /// 绑的内核的来源守卫（没绑时为空）。
    pub(crate) fn guard(&self) -> Option<Arc<crate::defense::Guard>> {
        self.0.as_ref().map(|b| b.sink.guard.clone())
    }

    /// 绑的协议名（没绑时为空）。
    pub(crate) fn protocol(&self) -> &str {
        self.0.as_ref().map_or("", |b| &*b.protocol)
    }
}

#[cfg(test)]
#[path = "connerr/tests.rs"]
pub(crate) mod tests;
