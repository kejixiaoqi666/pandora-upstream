//! UDP 会话的上游（Go 版各出站的 `ListenUDP`）：入站把它当 socket 用（`send_to` / `recv_from` / `connect`）。
//!
//! 会话建起时多半还没选出站（要看首包），所以先绑一个双栈直连 socket；闸门定下出站后：
//! - 直连：就用这个 socket，与原来一样；配了 `send_through` 的直连另绑一个源 IP 上的 socket（同 Go）；
//! - socks5：后台做 UDP ASSOCIATE（控制 TCP 连接一直开着，RFC 1928 规定它断了关联即失效），
//!   之后每包加 SOCKS5 UDP 头发往上游给的中继地址（上游回 0.0.0.0 时用连它的那个地址）；
//! - shadowsocks：每包按方法加密发往上游，回包解密取出源地址（见 [`super::ssudp`]）；
//! - hy3：在出站共用的连接上开一个 UDP 会话（DATAGRAM，见 [`crate::hysteria2::client`]），只收来源是 IP 的回包。
//!
//! 出站组按健康顺序逐个试，建不起来的成员记一次失败、换下一个（同 Go `groupDial`）；都建不起来这个会话作废：
//! 发包报错，收包一直等，由入站的空闲超时收走会话。
//!
//! 与 Go 的差别：
//! - 转发/加密出站在后台建，不挡入站的读循环；建好之前要发的包等它（各入站自己的发送超时照旧）；
//! - SOCKS5 UDP ASSOCIATE 请求里的地址填 0.0.0.0:0（Go 填会话目标；RFC 1928 这里应是客户端自己的发包地址，
//!   填目标会被按来源限制的上游拒掉）；
//! - 私网目标闸照旧由入站在发包前查（Go 只对直连查）；
//! - 域名目标按会话首选直连出站的 `domain_strategy` / `send_through` 解析（见 [`UdpUp::resolve`]）。
//!   Go 内核一律用系统解析取第一个地址，与直连出站按策略绑的 socket 族可能对不上（如 ipv4_only 绑了 udp4、
//!   解析却给了 v6），第一个包就失败。

use std::io;
use std::net::{IpAddr, Ipv4Addr, SocketAddr};
use std::ops::Range;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, OnceLock};

use tokio::io::AsyncReadExt;
use tokio::net::UdpSocket;
use tokio::sync::{Notify, OnceCell};
use tokio::task::AbortHandle;

use super::flessout::{FlessOut, FlessUdp};
use super::group::Health;
use super::hy3out::Hy3Out;
use super::ssudp::Codec as SsCodec;
use super::{Core, HANDSHAKE_TIMEOUT, Out, Proxy, proto_err, socks5_handshake};
use crate::hysteria2::client::{UdpSession, addr_string};
use crate::outbound::{self, Direct};
use crate::target::Target;

/// 闸门定下的 UDP 出站：要依次尝试的成员（单个出站就一项，组按健康顺序）。
pub(super) struct Choice {
    pub(super) core: Arc<Core>,
    pub(super) members: Vec<(String, Option<Arc<Health>>)>,
}

impl Choice {
    /// 首选成员是没绑源 IP 的直连：用会话的直连 socket，不另建。
    fn plain(&self) -> bool {
        matches!(self.first_direct(), Some(d) if d.source.is_none())
    }

    fn first_direct(&self) -> Option<Direct> {
        match &self.core.outs[&self.members.first()?.0] {
            Out::Direct(d) => Some(*d),
            _ => None,
        }
    }

    async fn open(&self) -> Option<Inner> {
        for (tag, health) in &self.members {
            let r = match &self.core.outs[tag] {
                Out::Direct(Direct {
                    source: Some(src), ..
                }) => bind_source(*src).map(Inner::Relay),
                Out::Direct(_) => Ok(Inner::Plain),
                Out::Socks(p) => within(socks_relay(p), "socks5").await,
                Out::Ss(o) => within(ss_relay(o.proxy(), o.udp_codec()), "Shadowsocks").await,
                Out::Hy3(h) => within(hy3_relay(h), "hy3").await,
                Out::Fless(f) => within(fless_relay(f), "fless").await,
                Out::Block | Out::Http(..) => continue,
            };
            match r {
                Ok(i) => {
                    if let Some(h) = health {
                        h.report(true);
                    }
                    return Some(i);
                }
                Err(e) => {
                    tracing::debug!(outbound = %tag, err = %e, "UDP 出站建不起来");
                    if let Some(h) = health {
                        h.report(false);
                    }
                }
            }
        }
        None
    }
}

async fn within(f: impl Future<Output = io::Result<Relay>>, what: &str) -> io::Result<Inner> {
    match tokio::time::timeout(HANDSHAKE_TIMEOUT, f).await {
        Ok(r) => r.map(Inner::Relay),
        Err(_) => Err(io::Error::new(
            io::ErrorKind::TimedOut,
            format!("{what} UDP 上游建立超时"),
        )),
    }
}

enum Inner {
    /// 用会话的直连 socket（组里前面的成员都建不起来、落到直连）
    Plain,
    Relay(Relay),
}

enum Codec {
    /// 绑了源 IP 的直连：原样收发，socket 不 connect
    Bare {
        v4: bool,
    },
    Socks,
    Ss(SsCodec),
}

impl Codec {
    fn seal(&self, to: SocketAddr, data: &[u8]) -> Vec<u8> {
        let to = SocketAddr::new(to.ip().to_canonical(), to.port());
        match self {
            Self::Socks => {
                let mut out = Vec::with_capacity(data.len() + 22);
                out.extend_from_slice(&[0, 0, 0]);
                Target::write_addr(to, &mut out);
                out.extend_from_slice(data);
                out
            }
            Self::Ss(c) => c.seal(to, data),
            Self::Bare { .. } => data.to_vec(),
        }
    }

    /// 解开一个回包：返回（源地址, 负载在 buf 里的范围）。
    fn open(&self, buf: &mut [u8]) -> Option<(SocketAddr, Range<usize>)> {
        match self {
            // RSV 两字节为 0；分片（FRAG≠0）不支持，丢（同 sing）
            Self::Socks => {
                if buf.len() < 4 || buf[..3] != [0, 0, 0] {
                    return None;
                }
                let (t, n) = Target::parse(&buf[3..])?;
                let Target::Ip(src) = t else { return None };
                Some((src, 3 + n..buf.len()))
            }
            Self::Ss(c) => c.open(buf),
            Self::Bare { .. } => None,
        }
    }
}

/// 发包的通道：连到上游的 UDP socket 加包编解码，或 hy3 连接上的一个 UDP 会话。
enum Link {
    Sock { sock: UdpSocket, codec: Codec },
    Hy3(UdpSession),
    Fless(FlessUdp),
}

/// 经转发/加密出站的一路。
struct Relay {
    link: Link,
    /// socks5 控制连接已断（关联随之失效）
    dead: Arc<AtomicBool>,
    ctrl: Option<AbortHandle>,
}

impl Drop for Relay {
    fn drop(&mut self) {
        if let Some(h) = &self.ctrl {
            h.abort();
        }
    }
}

fn canon(a: SocketAddr) -> SocketAddr {
    SocketAddr::new(a.ip().to_canonical(), a.port())
}

impl Relay {
    fn check(&self) -> io::Result<()> {
        if self.dead.load(Ordering::Relaxed) {
            return Err(io::Error::new(
                io::ErrorKind::ConnectionAborted,
                "socks5 控制连接已断，UDP 关联失效",
            ));
        }
        Ok(())
    }

    async fn send(&self, data: &[u8], to: SocketAddr) -> io::Result<usize> {
        self.check()?;
        match &self.link {
            Link::Hy3(_) => self.try_send(data, to),
            Link::Fless(f) => f.send(data, to).await,
            Link::Sock {
                sock,
                codec: Codec::Bare { v4 },
            } => sock.send_to(data, bare_dest(*v4, to)?).await,
            Link::Sock { sock, codec } => {
                sock.send(&codec.seal(to, data)).await?;
                Ok(data.len())
            }
        }
    }

    fn try_send(&self, data: &[u8], to: SocketAddr) -> io::Result<usize> {
        self.check()?;
        match &self.link {
            // hy3 发 DATAGRAM 本来就不等
            Link::Hy3(s) => {
                s.send(data, &addr_string(&Target::Ip(to)))?;
                Ok(data.len())
            }
            Link::Fless(f) => f.try_send(data, to),
            Link::Sock {
                sock,
                codec: Codec::Bare { v4 },
            } => sock.try_send_to(data, bare_dest(*v4, to)?),
            Link::Sock { sock, codec } => {
                sock.try_send(&codec.seal(to, data))?;
                Ok(data.len())
            }
        }
    }

    /// 收一个能解开的回包，负载挪到 buf 开头。connect 过的只收那个源地址的。
    async fn recv_from(
        &self,
        buf: &mut [u8],
        fixed: Option<SocketAddr>,
    ) -> io::Result<(usize, SocketAddr)> {
        let (sock, codec) = match &self.link {
            Link::Hy3(s) => return hy3_recv(s, buf, fixed).await,
            Link::Fless(f) => return fless_recv(f, buf, fixed).await,
            Link::Sock { sock, codec } => (sock, codec),
        };
        if matches!(codec, Codec::Bare { .. }) {
            loop {
                let (n, src) = sock.recv_from(buf).await?;
                if fixed.is_none_or(|f| canon(f) == canon(src)) {
                    return Ok((n, src));
                }
            }
        }
        loop {
            let n = match sock.recv(buf).await {
                Ok(n) => n,
                Err(e) if e.kind() == io::ErrorKind::ConnectionRefused => continue,
                Err(e) => return Err(e),
            };
            let Some((src, r)) = codec.open(&mut buf[..n]) else {
                continue;
            };
            if fixed.is_some_and(|f| canon(f) != canon(src)) {
                continue;
            }
            let len = r.len();
            buf.copy_within(r, 0);
            return Ok((len, src));
        }
    }
}

/// hy3 回包：来源不是 IP 字面量的丢（服务端照理只回 IP）；负载比 buf 长就截断（同 UDP socket）。
async fn hy3_recv(
    s: &UdpSession,
    buf: &mut [u8],
    fixed: Option<SocketAddr>,
) -> io::Result<(usize, SocketAddr)> {
    loop {
        let (from, data) = s.recv().await?;
        let Ok(src) = from.parse::<SocketAddr>() else {
            continue;
        };
        if fixed.is_some_and(|f| canon(f) != canon(src)) {
            continue;
        }
        let n = data.len().min(buf.len());
        buf[..n].copy_from_slice(&data[..n]);
        return Ok((n, src));
    }
}

async fn hy3_relay(h: &Arc<Hy3Out>) -> io::Result<Relay> {
    Ok(Relay {
        link: Link::Hy3(h.listen_udp().await?),
        dead: Arc::default(),
        ctrl: None,
    })
}

/// fless 回包：只收固定目标的（connect 过时），负载比 buf 长就截断。
async fn fless_recv(
    f: &FlessUdp,
    buf: &mut [u8],
    fixed: Option<SocketAddr>,
) -> io::Result<(usize, SocketAddr)> {
    loop {
        let (src, data) = f.recv().await?;
        if fixed.is_some_and(|x| canon(x) != canon(src)) {
            continue;
        }
        let n = data.len().min(buf.len());
        buf[..n].copy_from_slice(&data[..n]);
        return Ok((n, src));
    }
}

async fn fless_relay(f: &Arc<FlessOut>) -> io::Result<Relay> {
    Ok(Relay {
        link: Link::Fless(f.listen_udp().await?),
        dead: Arc::default(),
        ctrl: None,
    })
}

/// 绑了源 IP 的 socket 只能发同一族：目标写成规范形式，族不同报错（同 Go `errSourceFamily`）。
fn bare_dest(v4: bool, to: SocketAddr) -> io::Result<SocketAddr> {
    let to = canon(to);
    if to.is_ipv4() != v4 {
        return Err(io::Error::other(format!(
            "绑定的源 IP 与目标 {} 的地址族不同",
            to.ip()
        )));
    }
    Ok(to)
}

/// 配了 `send_through` 的直连：在源 IP 上绑一个 socket。
fn bind_source(src: IpAddr) -> io::Result<Relay> {
    let src = src.to_canonical();
    let std = std::net::UdpSocket::bind(SocketAddr::new(src, 0))?;
    std.set_nonblocking(true)?;
    Ok(Relay {
        link: Link::Sock {
            sock: UdpSocket::from_std(std)?,
            codec: Codec::Bare { v4: src.is_ipv4() },
        },
        dead: Arc::default(),
        ctrl: None,
    })
}

/// 绑一个连到上游的 UDP socket：按出站的解析策略与 `send_through` 选地址与源 IP；上游是管理员配的，不过私网闸。
async fn connect_to(via: &Direct, t: &Target) -> io::Result<UdpSocket> {
    let to = *via
        .addrs(t, false)
        .await?
        .first()
        .ok_or_else(|| io::Error::other("无地址可连"))?;
    let sock = match via.source {
        None => {
            let s = outbound::bind_upstream()?;
            s.connect(outbound::to_v6(to)).await?;
            return Ok(s);
        }
        Some(src) => UdpSocket::bind(SocketAddr::new(src.to_canonical(), 0)).await?,
    };
    sock.connect(canon(to)).await?;
    Ok(sock)
}

async fn socks_relay(p: &Proxy) -> io::Result<Relay> {
    let mut ctrl = p.connect("socks5").await?;
    let any = Target::Ip(SocketAddr::new(IpAddr::V4(Ipv4Addr::UNSPECIFIED), 0));
    let bind = socks5_handshake(&mut ctrl, p, 3, &any)
        .await
        .map_err(|e| io::Error::new(e.kind(), format!("socks5 UDP ASSOCIATE: {e}")))?;
    // 上游常回 0.0.0.0（「就用你连我的那个地址」），照着发会发不出去
    let relay = match bind {
        Target::Ip(a) if a.ip().is_unspecified() => match &p.server {
            Target::Ip(s) => Target::Ip(SocketAddr::new(s.ip(), a.port())),
            Target::Domain(h, _) => Target::Domain(h.clone(), a.port()),
        },
        t => t,
    };
    if relay.port() == 0 {
        return Err(proto_err("socks5 上游没有返回 UDP 端口"));
    }
    let sock = connect_to(&p.via, &relay).await?;
    let dead = Arc::new(AtomicBool::new(false));
    let d = dead.clone();
    // 控制连接上不该再有数据：读到 EOF 或出错就是上游撤了关联
    let task = tokio::spawn(async move {
        let mut b = [0u8; 64];
        while matches!(ctrl.read(&mut b).await, Ok(n) if n > 0) {}
        d.store(true, Ordering::Relaxed);
    });
    Ok(Relay {
        link: Link::Sock {
            sock,
            codec: Codec::Socks,
        },
        dead,
        ctrl: Some(task.abort_handle()),
    })
}

async fn ss_relay(p: &Proxy, codec: SsCodec) -> io::Result<Relay> {
    let sock = connect_to(&p.via, &p.server)
        .await
        .map_err(|e| io::Error::new(e.kind(), format!("连接 Shadowsocks UDP 上游: {e}")))?;
    Ok(Relay {
        link: Link::Sock {
            sock,
            codec: Codec::Ss(codec),
        },
        dead: Arc::default(),
        ctrl: None,
    })
}

fn dead_err() -> io::Error {
    io::Error::new(io::ErrorKind::NotConnected, "UDP 出站建不起来")
}

/// 一个 UDP 会话的上游，见模块说明。
pub(crate) struct UdpUp {
    direct: UdpSocket,
    choice: Arc<OnceLock<Choice>>,
    /// 转发/加密出站建好后放这里；None 表示都建不起来
    inner: Arc<OnceCell<Option<Inner>>>,
    started: AtomicBool,
    ready: Arc<Notify>,
    fixed: OnceLock<SocketAddr>,
}

enum Mode<'a> {
    /// 还没定出站
    Undecided,
    Direct,
    /// 选中转发/加密出站，还没建好
    Opening,
    Relay(&'a Relay),
    Dead,
}

impl UdpUp {
    pub(super) fn new(choice: Arc<OnceLock<Choice>>) -> io::Result<Self> {
        Ok(Self {
            direct: outbound::bind_upstream()?,
            choice,
            inner: Arc::default(),
            started: AtomicBool::new(false),
            ready: Arc::default(),
            fixed: OnceLock::new(),
        })
    }

    fn mode(&self) -> Mode<'_> {
        match self.inner.get() {
            Some(Some(Inner::Plain)) => Mode::Direct,
            Some(Some(Inner::Relay(r))) => Mode::Relay(r),
            Some(None) => Mode::Dead,
            None => match self.choice.get() {
                None => Mode::Undecided,
                Some(c) if c.plain() => Mode::Direct,
                Some(_) => Mode::Opening,
            },
        }
    }

    /// 在后台建转发/加密出站（只建一次；不随调用方的超时取消）。
    fn start(&self) {
        if self.started.swap(true, Ordering::AcqRel) {
            return;
        }
        let (choice, inner, ready) = (self.choice.clone(), self.inner.clone(), self.ready.clone());
        tokio::spawn(async move {
            let r = match choice.get() {
                Some(c) => c.open().await,
                None => None,
            };
            let _ = inner.set(r);
            ready.notify_waiters();
        });
    }

    /// 解析会话里的域名目标：首选成员是直连时按它的解析策略与源 IP 族取地址，否则按缺省策略
    /// （转发/加密出站同 Go：本地解析后按 IP 发）。去掉私网地址，全被拦报错。
    pub(crate) async fn resolve(&self, t: &Target) -> io::Result<Vec<SocketAddr>> {
        let via = self
            .choice
            .get()
            .and_then(Choice::first_direct)
            .unwrap_or_default();
        via.addrs(t, true).await
    }

    /// 发包走哪一路：None 是直连 socket；转发/加密出站还没建好就等它。
    async fn route(&self) -> io::Result<Option<&Relay>> {
        loop {
            let wake = self.ready.notified();
            tokio::pin!(wake);
            wake.as_mut().enable();
            match self.mode() {
                Mode::Undecided | Mode::Direct => return Ok(None),
                Mode::Relay(r) => return Ok(Some(r)),
                Mode::Dead => return Err(dead_err()),
                Mode::Opening => {
                    self.start();
                    wake.await;
                }
            }
        }
    }

    pub(crate) async fn send_to(&self, data: &[u8], to: SocketAddr) -> io::Result<usize> {
        match self.route().await? {
            None => self.direct.send_to(data, to).await,
            Some(r) => r.send(data, to).await,
        }
    }

    /// 不等：转发/加密出站还没建好时报 WouldBlock（并开始建），调用方转去异步发。
    pub(crate) fn try_send_to(&self, data: &[u8], to: SocketAddr) -> io::Result<usize> {
        match self.mode() {
            Mode::Undecided | Mode::Direct => self.direct.try_send_to(data, to),
            Mode::Relay(r) => r.try_send(data, to),
            Mode::Opening => {
                self.start();
                Err(io::ErrorKind::WouldBlock.into())
            }
            Mode::Dead => Err(dead_err()),
        }
    }

    /// 目标固定的会话：之后用 [`send`](Self::send) / [`recv`](Self::recv)，只收这个地址的回包。
    pub(crate) async fn connect(&self, to: SocketAddr) -> io::Result<()> {
        let _ = self.fixed.set(to);
        // 直连 socket 照旧 connect；选中转发出站时它用不上，连上也无妨
        self.direct.connect(to).await
    }

    pub(crate) async fn send(&self, data: &[u8]) -> io::Result<usize> {
        let to = *self
            .fixed
            .get()
            .ok_or_else(|| io::Error::new(io::ErrorKind::NotConnected, "UDP 上游还没 connect"))?;
        match self.route().await? {
            None => self.direct.send(data).await,
            Some(r) => r.send(data, to).await,
        }
    }

    pub(crate) async fn recv(&self, buf: &mut [u8]) -> io::Result<usize> {
        self.recv_from(buf).await.map(|(n, _)| n)
    }

    pub(crate) async fn recv_from(&self, buf: &mut [u8]) -> io::Result<(usize, SocketAddr)> {
        loop {
            let wake = self.ready.notified();
            tokio::pin!(wake);
            wake.as_mut().enable();
            match self.mode() {
                Mode::Direct => return self.direct.recv_from(buf).await,
                Mode::Relay(r) => return r.recv_from(buf, self.fixed.get().copied()).await,
                // 会话作废：不再有回包，等入站的空闲超时收走（返回错误会让有的入站空转）
                Mode::Dead => return std::future::pending().await,
                Mode::Undecided | Mode::Opening => {
                    tokio::select! {
                        r = self.direct.recv_from(buf) => {
                            // 已选中转发/加密出站：直连 socket 上来的不是回包
                            if matches!(self.mode(), Mode::Opening | Mode::Relay(_) | Mode::Dead) {
                                continue;
                            }
                            return r;
                        }
                        () = &mut wake => {}
                    }
                }
            }
        }
    }
}
