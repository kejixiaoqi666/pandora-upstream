//! UDP 会话的逐包路由闸门（Go 版 `kernel/udp_route_guard.go` 与 `kernel/sniff_packet.go`）。
//!
//! 会话的出站按第一个放行包的目标选定（被拦或出站不承载 UDP 的包丢掉，会话仍算没建）；之后发往
//! 别的目标的包按该目标再查一次，选出的出站与会话的不一致（含 block）就丢，不改会话的上游。
//! 定出站时的目标和最近通过的目标不再查。
//!
//! 规则用得上嗅探信息时（`Engine::needs_sniff`：目标没域名而规则看域名，或规则看应用层协议），
//! 首包不当场定出站：先攒客户端发往这个目标的头几个包（≤8 个、≤18KiB）认 QUIC Initial 里的 SNI，
//! 认全、攒满或超时后按嗅探结果选出站，放行就把攒的包原样交回入站依次发出；首包不是 QUIC 立即定。
//! 嗅探结果只用于选出站，不改发包目标。
//!
//! 审计命中在每次定出站时计（嗅探过的按嗅探后的结果）：被拦时会话仍算没建，之后的包重新定、再计一次；
//! 会话定下后对别的目标的复查不计。访问留证与审计同处记：每次定出站记一笔，被拦或出站不承载 UDP 记失败。
//!
//! 与 Go 版的差别：
//! - 超时在这个会话的下一个包到来时才生效，不另起定时器：客户端超时前不再发包时，攒的包要等到它的
//!   下一个包（QUIC 客户端握手超时重发会带上完整的 ClientHello）；
//! - 嗅探期间发往别的目标的包直接丢（Go 一起攒下）；
//! - 会话定下来之后，别的目标比对的是嗅探后实际选中的出站（Go 比未嗅探口径的出站：白名单式规则下
//!   一次嗅探放行后，发往任意目标的包都能跟着出去）。

use std::net::SocketAddr;
use std::sync::{Arc, Mutex, OnceLock};
use std::time::Instant;

use super::udpout::{Choice, UdpUp};
use super::{Plane, Runtime, Who, meta};
use crate::lock;
use crate::route::Meta;
use crate::sniff::{self, QuicSniffer, Sniffed};
use crate::target::Target;

/// 嗅探最多攒的包数：ClientHello 再大也装得进几个 Initial，再多不是正常的首批（同 Go `sniffMaxPackets`）。
const SNIFF_MAX_PACKETS: usize = 8;

pub(crate) struct UdpGate {
    plane: Arc<Plane>,
    /// 会话的账号（审计计数用）
    user: i64,
    /// 入口链式成员编号
    chain: i64,
    peer: SocketAddr,
    state: Mutex<State>,
    /// 定下的 UDP 出站，会话的上游（[`UdpUp`]）按它发包
    choice: Arc<OnceLock<Choice>>,
}

enum State {
    /// 还没定出站
    Fresh,
    Sniffing(Box<Sniffing>),
    Open(Open),
}

/// 已定出站的会话。
struct Open {
    tag: String,
    /// 定出站时的目标：嗅探得出的结论只对它成立，之后发往它的包一直放行
    first: Target,
    /// 最近通过复查的目标（同一目标连续发包只查一次规则）
    last: Target,
}

impl Open {
    fn new(tag: &str, dest: &Target) -> Self {
        Self {
            tag: tag.to_owned(),
            first: dest.clone(),
            last: dest.clone(),
        }
    }
}

struct Sniffing {
    /// 首包的目标：嗅探期间只收发往它的包
    dest: Target,
    meta: Meta,
    sniffer: QuicSniffer,
    pending: Vec<Vec<u8>>,
    size: usize,
    deadline: Instant,
}

impl Sniffing {
    /// 攒下一个包；该定出站时返回嗅探结论。
    fn feed(&mut self, data: &[u8]) -> Option<Sniffed> {
        let late = Instant::now() >= self.deadline;
        self.pending.push(data.to_vec());
        self.size += data.len();
        let (r, done) = self.sniffer.add(data);
        let full = self.pending.len() >= SNIFF_MAX_PACKETS || self.size >= sniff::MAX_BYTES;
        (done || full || late).then_some(r)
    }
}

/// [`UdpGate::admit`] 的结果：此刻要依次发往该目标的包。
pub(crate) enum Admit<'a> {
    /// 一个也不发（被拦，或嗅探中已攒下）
    None,
    /// 照常发这一个
    One(&'a [u8]),
    /// 嗅探放行：依次发攒下的包（含这一个）
    Many(Vec<Vec<u8>>),
}

impl Admit<'_> {
    pub(crate) fn is_empty(&self) -> bool {
        matches!(self, Self::None)
    }

    pub(crate) fn iter(&self) -> impl Iterator<Item = &[u8]> {
        let (one, many): (Option<&[u8]>, &[Vec<u8>]) = match self {
            Self::None => (None, &[]),
            Self::One(d) => (Some(d), &[]),
            Self::Many(v) => (None, v),
        };
        one.into_iter().chain(many.iter().map(Vec::as_slice))
    }
}

impl UdpGate {
    pub(super) fn new(plane: Arc<Plane>, who: Who, peer: SocketAddr) -> Self {
        Self {
            plane,
            user: who.id,
            chain: who.chain,
            peer,
            state: Mutex::new(State::Fresh),
            choice: Arc::default(),
        }
    }

    /// 这个会话的上游：先绑直连 socket，按本闸门定下的出站发包，见 [`UdpUp`]。
    pub(crate) fn upstream(&self) -> std::io::Result<UdpUp> {
        UdpUp::new(self.choice.clone())
    }

    /// 目标固定的会话在建上游前问一次：这个目标能不能走。规则要嗅探时先答应（等首包再定），
    /// 之后每个包仍要经 [`admit`](Self::admit)。
    pub(crate) fn allows(&self, dest: &Target) -> bool {
        let mut st = lock(&self.state);
        match &mut *st {
            State::Open(o) => self.recheck(o, dest),
            State::Sniffing(s) => s.dest == *dest,
            State::Fresh => {
                let rt = self.plane.current();
                let m = meta(&rt.protocol, self.peer, "udp", dest, self.chain);
                if rt.core.engine.needs_sniff(&m) {
                    return true;
                }
                let Some(o) = decide(&rt, self.user, &m, dest, &self.choice) else {
                    return false;
                };
                *st = State::Open(o);
                true
            }
        }
    }

    /// 客户端发往 `dest` 的一个包：返回此刻要依次发往 `dest` 的包。
    pub(crate) fn admit<'a>(&self, dest: &Target, data: &'a [u8]) -> Admit<'a> {
        let mut st = lock(&self.state);
        match &mut *st {
            State::Open(o) => {
                return if self.recheck(o, dest) {
                    Admit::One(data)
                } else {
                    Admit::None
                };
            }
            State::Sniffing(s) if s.dest != *dest => return Admit::None,
            State::Sniffing(_) | State::Fresh => {}
        }
        let (next, out) = match std::mem::replace(&mut *st, State::Fresh) {
            State::Sniffing(mut s) => match s.feed(data) {
                None => (State::Sniffing(s), Admit::None),
                Some(r) => settle(&self.plane.current(), self.user, *s, &r, &self.choice),
            },
            State::Fresh | State::Open(_) => self.open(dest, data),
        };
        *st = next;
        out
    }

    /// 会话已定：定出站时的目标与最近通过的目标直接放行；别的目标按未嗅探口径查出站，
    /// 与会话的一致才放行。
    fn recheck(&self, o: &mut Open, dest: &Target) -> bool {
        if o.last == *dest || o.first == *dest {
            return true;
        }
        let rt = self.plane.current();
        if rt
            .core
            .engine
            .select(&meta(&rt.protocol, self.peer, "udp", dest, self.chain))
            != o.tag
        {
            return false;
        }
        o.last = dest.clone();
        true
    }

    /// 会话的第一个包：用不上嗅探就当场定出站，否则开始攒。
    fn open<'a>(&self, dest: &Target, data: &'a [u8]) -> (State, Admit<'a>) {
        let rt = self.plane.current();
        let m = meta(&rt.protocol, self.peer, "udp", dest, self.chain);
        if rt.core.engine.needs_sniff(&m) {
            let mut s = Box::new(Sniffing {
                dest: dest.clone(),
                meta: m,
                sniffer: QuicSniffer::default(),
                pending: Vec::new(),
                size: 0,
                deadline: Instant::now() + sniff::timeout(),
            });
            return match s.feed(data) {
                None => (State::Sniffing(s), Admit::None),
                Some(r) => settle(&rt, self.user, *s, &r, &self.choice),
            };
        }
        match decide(&rt, self.user, &m, dest, &self.choice) {
            Some(o) => (State::Open(o), Admit::One(data)),
            None => (State::Fresh, Admit::None),
        }
    }
}

/// 按 meta 定出站，计审计命中、记访问留证；被拦或出站不承载 UDP 返回 None（会话仍算没建，记失败）。
/// 定下的出站交给会话的上游（只记第一次：会话定下后不换上游）。
fn decide(
    rt: &Runtime,
    user: i64,
    m: &Meta,
    dest: &Target,
    choice: &OnceLock<Choice>,
) -> Option<Open> {
    let tag = rt.core.engine.select(m);
    rt.count_audit(user, m);
    let c = rt.core.udp(tag, user);
    rt.record_access(user, m, c.is_err());
    let _ = choice.set(c.ok()?);
    Some(Open::new(tag, dest))
}

/// 嗅探有了结论：按结论选出站，放行就交回攒下的包；被拦就一起丢，会话仍算没建。
fn settle(
    rt: &Runtime,
    user: i64,
    s: Sniffing,
    r: &Sniffed,
    choice: &OnceLock<Choice>,
) -> (State, Admit<'static>) {
    let mut m = s.meta;
    m.app_protocol = r.protocol;
    if m.domain.is_empty() {
        m.domain.clone_from(&r.domain);
    }
    match decide(rt, user, &m, &s.dest, choice) {
        Some(o) => (State::Open(o), Admit::Many(s.pending)),
        None => (State::Fresh, Admit::None),
    }
}
