//! AnyTLS 入站，同 Go 版 `kernel/anytls.go` 与 fork 的 sing-anytls（`internal/nativewire/anytls`）：
//!
//! - 安全层复用 vless 这一套（证书 TLS 只认 1.3、REALITY、认证失败回落）；
//! - 认证：外层首次读到的数据里 `SHA-256(口令)(32) | 填充长度(u16) | 填充`，口令就是用户 UUID（去首尾空白）；
//!   不足 32 字节、口令不在册、填充没读全 → 交回落（同 Go 版只看第一次读）；
//! - 之后是多路复用帧 `cmd(1) | 流号(u32) | 长度(u16) | 数据`；客户端先发 cmdSettings，
//!   服务端按需回新填充方案（md5 不同）与 cmdServerSettings（v≥2）；服务端自己不加填充（同上游）；
//! - 每条子流先读 SOCKS 目标地址；拨号成功（或 UoT）才回 cmdSYNACK 成功，否则回中性的 "connection failed"；
//!   转发「一侧结束两端全关」；删用户时整条外层会话断开。

use std::collections::HashMap;
use std::io;
use std::net::SocketAddr;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};

use md5::Digest as _;
use md5::Md5;
use sha2::Sha256;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt, BufReader};
use tokio::sync::{mpsc, watch};
use tokio::task::JoinSet;

use super::conn::Step;
use super::request::{CMD_TCP, Request};
use super::{Shared, UserEntry};
use crate::connerr::{self, Stage};
use crate::idle::Activity;
use crate::limit::Bucket;
use crate::stats::Stats;
use crate::target::Target;
use crate::{uot, wait_true};

pub(crate) const CMD_WASTE: u8 = 0;
pub(crate) const CMD_SYN: u8 = 1;
pub(crate) const CMD_PSH: u8 = 2;
pub(crate) const CMD_FIN: u8 = 3;
pub(crate) const CMD_SETTINGS: u8 = 4;
pub(crate) const CMD_ALERT: u8 = 5;
pub(crate) const CMD_UPDATE_PADDING: u8 = 6;
pub(crate) const CMD_SYNACK: u8 = 7;
pub(crate) const CMD_HEART_REQUEST: u8 = 8;
pub(crate) const CMD_HEART_RESPONSE: u8 = 9;
pub(crate) const CMD_SERVER_SETTINGS: u8 = 10;

/// 子流打不开时回给客户端的文字：中性、不带内部原因（同 Go 版 `errAnyTLSStreamRefused`）。
const REFUSED: &[u8] = b"connection failed";
/// 缺省填充方案，同 Go 版 `padding.DefaultPaddingScheme`。
pub(crate) const DEFAULT_PADDING: &str = "stop=8\n0=30-30\n1=100-400\n2=400-500,c,500-1000,c,500-1000,c,500-1000,c,500-1000\n3=9-9,500-1000\n4=500-1000\n5=500-1000\n6=500-1000\n7=500-1000";
/// SOCKS 地址最长：ATYP + 长度 + 255 字节域名 + 端口。
const MAX_ADDR: usize = 1 + 1 + 255 + 2;
const BUF: usize = 16 * 1024;
/// 发往外层连接的帧队列。
const FRAME_QUEUE: usize = 64;
/// 每条子流的上行数据队列：满了读循环等（同 Go 版 pipe 的背压）。
const STREAM_QUEUE: usize = 8;

/// 解析好的填充方案：服务端只用来比 md5、按需下发原文。
#[derive(Debug)]
pub(crate) struct Padding {
    raw: Vec<u8>,
    md5: String,
}

impl Padding {
    /// 同 Go 版 `NewPaddingFactory`：`key=value` 行里必须有整数 `stop`。
    fn new(raw: &str) -> Result<Self, String> {
        let stop = raw
            .split('\n')
            .filter_map(|l| l.split_once('='))
            .find(|(k, _)| *k == "stop")
            .map(|(_, v)| v);
        if stop.and_then(|v| v.parse::<i64>().ok()).is_none() {
            return Err("incorrect padding scheme format".into());
        }
        let md5 = Md5::digest(raw.as_bytes())
            .iter()
            .map(|b| format!("{b:02x}"))
            .collect();
        Ok(Self {
            raw: raw.as_bytes().to_vec(),
            md5,
        })
    }
}

/// `padding_scheme`：字符串，或非空字符串数组（按换行连接）；缺省用 [`DEFAULT_PADDING`]。
pub(crate) fn parse_padding(v: Option<&serde_json::Value>) -> Result<Padding, String> {
    let raw = match v {
        None => DEFAULT_PADDING.to_owned(),
        Some(serde_json::Value::String(s)) => {
            if s.trim().is_empty() {
                return Err("anytls padding_scheme is empty".into());
            }
            s.clone()
        }
        Some(serde_json::Value::Array(a)) => {
            if a.is_empty() {
                return Err("anytls padding_scheme is empty".into());
            }
            let mut parts = Vec::with_capacity(a.len());
            for (i, x) in a.iter().enumerate() {
                match x.as_str() {
                    Some(s) if !s.trim().is_empty() => parts.push(s),
                    _ => {
                        return Err(format!(
                            "anytls padding_scheme[{i}] must be a non-empty string"
                        ));
                    }
                }
            }
            parts.join("\n")
        }
        Some(_) => return Err("anytls padding_scheme must be string or string array".into()),
    };
    Padding::new(&raw).map_err(|e| format!("anytls {e}"))
}

/// 口令 → 查表键（SHA-256 原始 32 字节）。
pub(super) fn proof(password: &str) -> Vec<u8> {
    Sha256::digest(password.as_bytes()).to_vec()
}

/// 认证前的任何不足或不对（文案同 Go 版 anytls 回落前上报的）。
fn auth_failed() -> std::io::Error {
    crate::connerr::mark(
        crate::connerr::Category::Auth,
        "anytls authentication failed",
    )
}

/// 判定外层首次读到的数据（只看这一次，同 Go 版 `ReadOnceFrom`）：认证前的任何不足或不对都交回落。
pub(super) fn judge(b: &[u8], sh: &Shared) -> Step {
    let Some(user) = b.get(..32).and_then(|k| sh.lookup(k)) else {
        return Step::Rejected(auth_failed());
    };
    let Some(p) = b.get(32..34) else {
        return Step::Rejected(auth_failed());
    };
    let used = 34 + usize::from(u16::from_be_bytes([p[0], p[1]]));
    if b.len() < used {
        return Step::Rejected(auth_failed());
    }
    Step::Accepted(
        Request {
            uuid: [0; 16],
            vision: false,
            cmd: CMD_TCP,
            target: None,
            vmess: None,
            reply: Vec::new(),
        },
        user,
        used,
    )
}

pub(crate) fn frame(cmd: u8, sid: u32, data: &[u8]) -> Vec<u8> {
    let mut f = Vec::with_capacity(7 + data.len());
    f.push(cmd);
    f.extend_from_slice(&sid.to_be_bytes());
    f.extend_from_slice(&u16::try_from(data.len()).unwrap_or(u16::MAX).to_be_bytes());
    f.extend_from_slice(data);
    f
}

/// `key=value` 行（同 Go 版 `util.StringMapFromBytes`）。
fn string_map(b: &[u8]) -> HashMap<String, String> {
    String::from_utf8_lossy(b)
        .split('\n')
        .filter_map(|l| l.split_once('='))
        .map(|(k, v)| (k.to_owned(), v.to_owned()))
        .collect()
}

/// 子流在读循环里的登记。
struct Slot {
    tx: mpsc::Sender<Vec<u8>>,
    /// 客户端已发 FIN：子流结束时不再回 FIN（同 Go 版 closeLocally）。
    remote_fin: Arc<AtomicBool>,
}

/// 子流处理要的上下文（与会话同一用户）。
#[derive(Clone)]
pub(crate) struct Ctx {
    pub(crate) user: Arc<UserEntry>,
    pub(crate) stats: Arc<Stats>,
    pub(crate) limiter: Option<Arc<Bucket>>,
    pub(crate) peer: SocketAddr,
    pub(crate) frames: mpsc::Sender<Vec<u8>>,
    /// 客户端协议版本 ≥2：要回 cmdSYNACK。
    pub(crate) v2: bool,
    pub(crate) kick: watch::Receiver<bool>,
    pub(crate) closed: watch::Receiver<bool>,
    /// Fless 会话：子流走 `crate::fless::stream`。
    fless: bool,
    /// Fless：已有子流读到目标地址（之后外层连接不再受认证后的空闲时限约束）。
    pub(crate) first: Arc<AtomicBool>,
}

/// Fless：认证后这么久还没有目标子流就关（同 Go 版外层连接的读截止）。
const FLESS_FIRST_STREAM: std::time::Duration = std::time::Duration::from_secs(10);
/// Fless：一条会话上同时打开的子流上限（同 Go 版 `MaxIncomingStreams`）。
const FLESS_MAX_STREAMS: usize = 256;

/// 外层首次读到的数据里认出用户：返回用户与认证头占用的字节数（Fless 用，失败不回落）。
pub(crate) fn authenticate(b: &[u8], sh: &Shared) -> Option<(Arc<UserEntry>, usize)> {
    match judge(b, sh) {
        Step::Accepted(_, user, used) => Some((user, used)),
        _ => None,
    }
}

/// Fless 非对称：按用户号找口令（凭据原文）与条目；方向票据的 MAC 用口令派生的密钥验。
pub(crate) fn by_id(sh: &Shared, id: i64) -> Option<(String, Arc<UserEntry>)> {
    let t = sh.users.read().unwrap_or_else(|e| e.into_inner()).clone();
    t.by_cred.iter().find_map(|(cred, key)| {
        let e = t.by_uuid.get(key)?;
        (e.id == id).then(|| (cred.clone(), e.clone()))
    })
}

/// 认证通过后跑整条会话，直到客户端断开、出错、删人或关入站。
pub(crate) async fn serve<S>(
    s: S,
    initial: Vec<u8>,
    user: Arc<UserEntry>,
    peer: SocketAddr,
    sh: &Shared,
    closed: watch::Receiver<bool>,
) where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let Some(padding) = sh.spec.anytls.clone() else {
        return;
    };
    let kick = user.kick.subscribe();
    let (r, mut w) = tokio::io::split(s);
    let (ftx, mut frx) = mpsc::channel::<Vec<u8>>(FRAME_QUEUE);
    let ctx = Ctx {
        limiter: sh.limiter(&user),
        user,
        stats: sh.stats.clone(),
        peer,
        frames: ftx,
        v2: false,
        kick: kick.clone(),
        closed: closed.clone(),
        fless: sh.spec.fless.is_some(),
        first: Arc::default(),
    };
    let (fless, first) = (ctx.fless, ctx.first.clone());
    let no_stream = async {
        if fless {
            tokio::time::sleep(FLESS_FIRST_STREAM).await;
            if !first.load(Ordering::Relaxed) {
                return;
            }
        }
        std::future::pending::<()>().await;
    };
    // 本函数是外层连接唯一的写者：队列空了才冲刷，连发的帧合进同一批 TLS 记录
    let writer = async {
        while let Some(f) = frx.recv().await {
            w.write_all(&f).await?;
            if frx.is_empty() {
                w.flush().await?;
            }
        }
        io::Result::Ok(())
    };
    let r = BufReader::with_capacity(BUF, std::io::Cursor::new(initial).chain(r));
    let mut tasks = JoinSet::new();
    let reader = read_loop(r, &padding, ctx, &mut tasks);
    let ended = tokio::select! {
        r = reader => {
            if let Err(e) = &r {
                sh.stats.report(Stage::Session, peer, e);
            }
            r.is_ok()
        }
        _ = writer => false,
        () = no_stream => false,
        () = wait_true(kick) => false,
        () = wait_true(closed) => false,
    };
    // 读循环正常收尾（如回了 cmdAlert）：把已排队的帧发完再断，最多等 1 秒
    if ended {
        let flush = async {
            while let Ok(f) = frx.try_recv() {
                w.write_all(&f).await?;
            }
            w.flush().await
        };
        let _ = tokio::time::timeout(std::time::Duration::from_secs(1), flush).await;
    }
    // JoinSet 析构时中止全部子流
}

async fn read_loop<R: AsyncRead + Unpin>(
    mut r: R,
    padding: &Padding,
    mut ctx: Ctx,
    tasks: &mut JoinSet<()>,
) -> io::Result<()> {
    let mut streams: HashMap<u32, Slot> = HashMap::new();
    let mut settings = false;
    let mut hdr = [0u8; 7];
    loop {
        // 同 Go io.ReadFull：帧边界上对端关了是正常结束，帧读到一半才算截断
        connerr::read_full(&mut r, &mut hdr).await?;
        let cmd = hdr[0];
        let sid = u32::from_be_bytes([hdr[1], hdr[2], hdr[3], hdr[4]]);
        let len = usize::from(u16::from_be_bytes([hdr[5], hdr[6]]));
        // 带数据的命令先把数据读出来（同上游：未知命令、心跳不读数据）
        let data = if matches!(
            cmd,
            CMD_PSH
                | CMD_WASTE
                | CMD_SETTINGS
                | CMD_ALERT
                | CMD_UPDATE_PADDING
                | CMD_SYNACK
                | CMD_SERVER_SETTINGS
        ) {
            let mut d = vec![0u8; len];
            connerr::read_full(&mut r, &mut d).await?;
            d
        } else {
            Vec::new()
        };
        match cmd {
            CMD_PSH => {
                if data.is_empty() {
                    continue;
                }
                if let Some(s) = streams.get(&sid)
                    && s.tx.send(data).await.is_err()
                {
                    streams.remove(&sid);
                }
            }
            CMD_SYN => {
                if !settings {
                    let _ = ctx
                        .frames
                        .send(frame(CMD_ALERT, 0, b"client did not send its settings"))
                        .await;
                    return Ok(());
                }
                while tasks.try_join_next().is_some() {}
                // 已结束的子流（我方关过）可以被同一流号重开
                if streams.get(&sid).is_some_and(|s| !s.tx.is_closed()) {
                    continue;
                }
                if ctx.fless {
                    streams.retain(|_, s| !s.tx.is_closed());
                    if streams.len() >= FLESS_MAX_STREAMS {
                        return Err(io::Error::other("fless 子流数超过上限"));
                    }
                }
                let (tx, rx) = mpsc::channel(STREAM_QUEUE);
                let remote_fin = Arc::new(AtomicBool::new(false));
                streams.insert(
                    sid,
                    Slot {
                        tx,
                        remote_fin: remote_fin.clone(),
                    },
                );
                tasks.spawn(stream(sid, rx, remote_fin, ctx.clone()));
            }
            CMD_FIN => {
                if let Some(s) = streams.remove(&sid) {
                    s.remote_fin.store(true, Ordering::Relaxed);
                }
            }
            CMD_SETTINGS if !data.is_empty() => {
                settings = true;
                let m = string_map(&data);
                if m.get("padding-md5").map(String::as_str) != Some(padding.md5.as_str()) {
                    send(&ctx.frames, frame(CMD_UPDATE_PADDING, 0, &padding.raw)).await?;
                }
                if m.get("v")
                    .and_then(|v| v.parse::<i64>().ok())
                    .is_some_and(|v| v >= 2)
                {
                    ctx.v2 = true;
                    send(&ctx.frames, frame(CMD_SERVER_SETTINGS, 0, b"v=2")).await?;
                }
            }
            CMD_ALERT if !data.is_empty() => return Ok(()),
            CMD_HEART_REQUEST => send(&ctx.frames, frame(CMD_HEART_RESPONSE, sid, &[])).await?,
            _ => {}
        }
    }
}

pub(crate) async fn send(frames: &mpsc::Sender<Vec<u8>>, f: Vec<u8>) -> io::Result<()> {
    frames
        .send(f)
        .await
        .map_err(|_| io::Error::from(io::ErrorKind::BrokenPipe))
}

/// 一条子流：读目标、拨号、回 SYNACK、转发；结束时（客户端没先关）回 FIN。
async fn stream(sid: u32, mut rx: mpsc::Receiver<Vec<u8>>, remote_fin: Arc<AtomicBool>, ctx: Ctx) {
    let replied = if ctx.fless {
        crate::fless::stream::handle(sid, &mut rx, &ctx).await
    } else {
        handle(sid, &mut rx, &ctx).await
    };
    if !replied && ctx.v2 {
        let _ = ctx.frames.send(frame(CMD_SYNACK, sid, REFUSED)).await;
    }
    if !replied && ctx.fless {
        // Fless 的目标状态是权威确认，不带原因
        let refused = frame(CMD_PSH, sid, &crate::streamframe::REFUSED);
        let _ = ctx.frames.send(refused).await;
    }
    if !remote_fin.load(Ordering::Relaxed) {
        let _ = ctx.frames.send(frame(CMD_FIN, sid, &[])).await;
    }
}

/// 读子流开头的 SOCKS 地址；格式不对或流先结束返回 None。
pub(crate) async fn read_target(rx: &mut mpsc::Receiver<Vec<u8>>) -> Option<(Target, Vec<u8>)> {
    let mut buf = Vec::new();
    loop {
        if let Some(&atyp) = buf.first()
            && !matches!(atyp, 1 | 3 | 4)
        {
            return None;
        }
        if let Some((t, n)) = Target::parse(&buf) {
            return Some((t, buf.split_off(n)));
        }
        if buf.len() >= MAX_ADDR {
            return None;
        }
        buf.extend_from_slice(&rx.recv().await?);
    }
}

/// 子流主体，返回是否已回过 SYNACK 成功（没回过的由调用方回失败）。
async fn handle(sid: u32, rx: &mut mpsc::Receiver<Vec<u8>>, ctx: &Ctx) -> bool {
    let peer = ctx.peer;
    let Some((target, rest)) = read_target(rx).await else {
        tracing::debug!(%peer, "anytls 子流目标地址读不出");
        return false;
    };
    let user = &ctx.user;
    let Some(_online) = ctx
        .stats
        .enter(user.id, peer.ip(), user.caps.device_limit())
    else {
        ctx.stats
            .report(Stage::Session, peer, &ctx.stats.device_limit());
        return false;
    };
    let Some(_conn) = user.caps.conn_permit(user.id) else {
        ctx.stats
            .report(Stage::Session, peer, &connerr::conn_limit());
        return false;
    };
    let act = Activity::new();
    let lim = ctx.limiter.as_deref();
    if let Some(v2) = uot::magic(&target) {
        // UoT 不拨上游（出站 socket 按需建），进入前就回成功
        if ctx.v2
            && send(&ctx.frames, frame(CMD_SYNACK, sid, &[]))
                .await
                .is_err()
        {
            return true;
        }
        let (a, b) = tokio::io::duplex(64 * 1024);
        let (mut ar, mut aw) = tokio::io::split(a);
        let (br, bw) = tokio::io::split(b);
        let feed = async {
            aw.write_all(&rest).await?;
            while let Some(d) = rx.recv().await {
                act.touch();
                aw.write_all(&d).await?;
            }
            io::Result::Ok(())
        };
        let back = down(&mut ar, sid, &ctx.frames, None, None, &act);
        let env = uot::Env {
            counter: &user.counter,
            limiter: lim,
            act: &act,
            gate: ctx.user.caps.udp_gate(ctx.user.id, ctx.peer),
        };
        tokio::select! {
            _ = feed => {}
            _ = back => {}
            r = uot::serve(br, bw, v2, env) => if let Err(e) = r {
                ctx.stats.report(Stage::Session, peer, &e);
            },
            () = wait_true(ctx.kick.clone()) => {}
            () = wait_true(ctx.closed.clone()) => {}
            () = act.idle() => {}
        }
        return true;
    }
    let up = tokio::select! {
        r = ctx.user.caps.dial_tcp(ctx.user.id, ctx.peer, &target) => r,
        () = wait_true(ctx.kick.clone()) => return false,
        () = wait_true(ctx.closed.clone()) => return false,
    };
    let up = match up {
        Ok(u) => u,
        Err(e) => {
            ctx.stats.report(Stage::Session, peer, &e);
            return false;
        }
    };
    if ctx.v2
        && send(&ctx.frames, frame(CMD_SYNACK, sid, &[]))
            .await
            .is_err()
    {
        return true;
    }
    let (mut ur, mut uw) = up.into_split();
    let upload = async {
        let mut first = Some(rest);
        loop {
            let d = match first.take() {
                Some(d) => d,
                None => match rx.recv().await {
                    Some(d) => d,
                    None => return io::Result::Ok(()),
                },
            };
            if d.is_empty() {
                continue;
            }
            act.touch();
            if let Some(l) = lim {
                l.wait(d.len()).await;
            }
            uw.write_all(&d).await?;
            user.counter.up.fetch_add(d.len() as u64, Ordering::Relaxed);
        }
    };
    let download = down(
        &mut ur,
        sid,
        &ctx.frames,
        lim,
        Some(&user.counter.down),
        &act,
    );
    // 子流没有半关闭：一侧结束两端全关（同 Go 版 NoHalfClose）
    tokio::select! {
        _ = upload => {}
        _ = download => {}
        () = wait_true(ctx.kick.clone()) => {}
        () = wait_true(ctx.closed.clone()) => {}
        () = act.idle() => {}
    }
    true
}

/// 上游 → 客户端：读到的数据封成 PSH 帧排进外层写队列。
async fn down<R: AsyncRead + Unpin>(
    r: &mut R,
    sid: u32,
    frames: &mpsc::Sender<Vec<u8>>,
    lim: Option<&Bucket>,
    counter: Option<&std::sync::atomic::AtomicU64>,
    act: &Activity,
) -> io::Result<()> {
    let mut buf = vec![0u8; BUF];
    loop {
        let n = r.read(&mut buf).await?;
        if n == 0 {
            return Ok(());
        }
        act.touch();
        if let Some(l) = lim {
            l.wait(n).await;
        }
        send(frames, frame(CMD_PSH, sid, &buf[..n])).await?;
        if let Some(c) = counter {
            c.fetch_add(n as u64, Ordering::Relaxed);
        }
    }
}

/// 测试用的最小客户端：认证头、帧编解码。
#[cfg(test)]
pub(crate) mod client {
    pub(crate) use super::{
        CMD_FIN, CMD_PSH, CMD_SERVER_SETTINGS, CMD_SETTINGS, CMD_SYN, CMD_SYNACK,
        CMD_UPDATE_PADDING, DEFAULT_PADDING, frame,
    };

    /// 认证头：SHA-256(口令) | 填充长度 | 填充。
    pub(crate) fn auth(password: &str, pad: usize) -> Vec<u8> {
        let mut b = super::proof(password);
        b.extend_from_slice(&u16::try_from(pad).unwrap().to_be_bytes());
        b.resize(b.len() + pad, 0);
        b
    }

    /// 客户端 settings（v=2，带缺省方案的 md5）。
    pub(crate) fn settings() -> Vec<u8> {
        let p = super::Padding::new(DEFAULT_PADDING).unwrap();
        frame(
            CMD_SETTINGS,
            0,
            format!("v=2\nclient=test\npadding-md5={}", p.md5).as_bytes(),
        )
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn padding_scheme() {
        let d = parse_padding(None).unwrap();
        // 与上游缺省方案的 md5 一致（客户端带的就是它，相同则不下发）
        assert_eq!(d.md5.len(), 32);
        assert_eq!(d.raw, DEFAULT_PADDING.as_bytes());
        let a = parse_padding(Some(&json!(["stop=2", "0=10-20"]))).unwrap();
        assert_eq!(a.raw, b"stop=2\n0=10-20");
        assert!(
            parse_padding(Some(&json!("")))
                .unwrap_err()
                .contains("empty")
        );
        assert!(
            parse_padding(Some(&json!([])))
                .unwrap_err()
                .contains("empty")
        );
        assert!(
            parse_padding(Some(&json!(["stop=1", 3])))
                .unwrap_err()
                .contains("[1]")
        );
        assert!(
            parse_padding(Some(&json!(5)))
                .unwrap_err()
                .contains("string")
        );
        assert!(
            parse_padding(Some(&json!("0=1-2")))
                .unwrap_err()
                .contains("format")
        );
    }

    #[test]
    fn frames_and_maps() {
        assert_eq!(frame(CMD_FIN, 7, &[]), [3, 0, 0, 0, 7, 0, 0]);
        assert_eq!(frame(CMD_PSH, 1, b"ab"), [2, 0, 0, 0, 1, 0, 2, b'a', b'b']);
        let m = string_map(b"v=2\npadding-md5=x=y\nbad");
        assert_eq!(m.get("v").map(String::as_str), Some("2"));
        assert_eq!(m.get("padding-md5").map(String::as_str), Some("x=y"));
        assert_eq!(m.len(), 2);
    }
}
