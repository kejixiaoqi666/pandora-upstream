//! 名单增量与连接数上限的本机端到端用例：假面板会话（事件通道 + 记录发出消息的假 Link）驱动真的 Server 与 NativeKernel，
//! 客户端用手写 SOCKS5 真连。对应能力 users_delta、conn_limit_v1。

use std::net::SocketAddr;
use std::sync::{Arc, Mutex};
use std::time::Duration;

use pdnd_kernel::NativeKernel;
use pdnd_node::{Link, Options, Server};
use pdnd_panel::nodev1::session_request::Body;
use pdnd_panel::nodev1::{NodeConfig, ServerConfig, User, UsersDelta, Welcome};
use pdnd_panel::{Event, FullUsers};
use sha2::{Digest, Sha256};
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWriteExt};
use tokio::net::{TcpListener, TcpStream};
use tokio::sync::mpsc;

const T: Duration = Duration::from_secs(5);
const UA: &str = "0d6f1c2a-1111-4a6b-8c7d-9e0f1a2b3c01";
const UB: &str = "0d6f1c2a-2222-4a6b-8c7d-9e0f1a2b3c02";
const UB2: &str = "0d6f1c2a-2222-4a6b-8c7d-9e0f1a2b3c22";
const UC: &str = "0d6f1c2a-3333-4a6b-8c7d-9e0f1a2b3c03";

#[derive(Clone, Default)]
struct RecLink(Arc<Mutex<Vec<Body>>>);

impl Link for RecLink {
    fn send(&self, body: Body) -> bool {
        self.0.lock().unwrap().push(body);
        true
    }
}

impl RecLink {
    /// 等到出现这一版的名单回执，返回 (ok, 原因)。
    async fn users_ack(&self, version: &str) -> (bool, String) {
        let deadline = tokio::time::Instant::now() + T;
        loop {
            let found = self.0.lock().unwrap().iter().find_map(|b| match b {
                Body::UsersAck(a) if a.version == version => Some((a.ok, a.reason_code.clone())),
                _ => None,
            });
            if let Some(r) = found {
                return r;
            }
            assert!(
                tokio::time::Instant::now() < deadline,
                "等不到 {version} 的名单回执"
            );
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
    }
}

fn user(uid: i64, uuid: &str, conns: u32) -> User {
    User {
        uid,
        uuid: uuid.into(),
        conn_limit: conns,
        ..User::default()
    }
}

fn socks_node(id: &str, port: u16) -> NodeConfig {
    let body = format!(r#"{{"server_port":{port},"listen_ip":"127.0.0.1"}}"#).into_bytes();
    NodeConfig {
        node_id: id.into(),
        node_type: "socks".into(),
        content_sha256: hex::encode(Sha256::digest(&body)),
        config_json: body,
    }
}

fn free_port() -> u16 {
    std::net::TcpListener::bind("127.0.0.1:0")
        .unwrap()
        .local_addr()
        .unwrap()
        .port()
}

async fn echo() -> SocketAddr {
    let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let a = l.local_addr().unwrap();
    tokio::spawn(async move {
        while let Ok((mut s, _)) = l.accept().await {
            tokio::spawn(async move {
                let (mut r, mut w) = s.split();
                let _ = tokio::io::copy(&mut r, &mut w).await;
            });
        }
    });
    a
}

async fn read_n<S: AsyncRead + Unpin>(s: &mut S, n: usize) -> Option<Vec<u8>> {
    let mut b = vec![0u8; n];
    tokio::time::timeout(Duration::from_millis(800), s.read_exact(&mut b))
        .await
        .ok()?
        .ok()?;
    Some(b)
}

/// SOCKS5 用户名 = 口令 = uuid，CONNECT 到回显并来回一次；任何一步不通返回 None。连接留着占名额。
async fn socks_hold(server: SocketAddr, uuid: &str, to: SocketAddr) -> Option<TcpStream> {
    let mut s = TcpStream::connect(server).await.ok()?;
    s.write_all(&[5, 1, 2]).await.ok()?;
    if read_n(&mut s, 2).await? != [5, 2] {
        return None;
    }
    let mut m = vec![1, uuid.len() as u8];
    m.extend_from_slice(uuid.as_bytes());
    m.push(uuid.len() as u8);
    m.extend_from_slice(uuid.as_bytes());
    s.write_all(&m).await.ok()?;
    if read_n(&mut s, 2).await? != [1, 0] {
        return None;
    }
    let SocketAddr::V4(t) = to else {
        unreachable!()
    };
    let mut req = vec![5, 1, 0, 1];
    req.extend_from_slice(&t.ip().octets());
    req.extend_from_slice(&t.port().to_be_bytes());
    s.write_all(&req).await.ok()?;
    if read_n(&mut s, 10).await?[1] != 0 {
        return None;
    }
    s.write_all(b"hi").await.ok()?;
    (read_n(&mut s, 2).await? == b"hi").then_some(s)
}

/// 已建好的连接还活着（来回一次）。
async fn alive(s: &mut TcpStream) -> bool {
    if s.write_all(b"ok").await.is_err() {
        return false;
    }
    read_n(s, 2).await.is_some_and(|b| b == b"ok")
}

/// 连接被服务端断开（读到 EOF 或出错）。
async fn closed(s: &mut TcpStream) -> bool {
    let _ = s.write_all(b"x").await;
    let mut b = [0u8; 8];
    loop {
        match tokio::time::timeout(T, s.read(&mut b)).await {
            Ok(Ok(0) | Err(_)) => return true,
            Ok(Ok(_)) => {}
            Err(_) => return false,
        }
    }
}

struct Rig {
    tx: mpsc::Sender<Event>,
    link: RecLink,
    addr: SocketAddr,
}

impl Rig {
    async fn start() -> Rig {
        pdnd_kernel::set_block_private_destinations(false);
        let mut s = Server::new(Options {
            server_id: "s".into(),
            kernel: Box::new(NativeKernel::new()),
            cache_dir: None,
            clock: None,
            metrics: Some(Box::new(Default::default)),
            certs: None,
            cert_updates: None,
            upgrader: None,
            disabled_protocols: Vec::new(),
        });
        let link = RecLink::default();
        let (tx, mut rx) = mpsc::channel(16);
        let l2 = link.clone();
        tokio::spawn(async move {
            s.run(Box::new(l2), &mut rx).await;
        });
        let port = free_port();
        let r = Rig {
            tx,
            link,
            addr: SocketAddr::from(([127, 0, 0, 1], port)),
        };
        r.ev(Event::Connected(Welcome::default(), None)).await;
        r.ev(Event::Config(ServerConfig {
            release_id: "r1".into(),
            nodes: vec![socks_node("n", port)],
        }))
        .await;
        r
    }

    async fn ev(&self, e: Event) {
        self.tx.send(e).await.unwrap();
    }

    async fn full(&self, version: &str, users: Vec<User>) -> (bool, String) {
        self.ev(Event::UsersFull(FullUsers {
            node_id: "n".into(),
            version: version.into(),
            users,
        }))
        .await;
        self.link.users_ack(version).await
    }

    async fn delta(&self, from: &str, to: &str, up: Vec<User>, rm: Vec<i64>) -> (bool, String) {
        self.ev(Event::UsersDelta(UsersDelta {
            node_id: "n".into(),
            from_version: from.into(),
            to_version: to.into(),
            upserted: up,
            removed_uids: rm,
        }))
        .await;
        self.link.users_ack(to).await
    }
}

/// 全量 → 增量（加人、删人、换凭据）→ 基准对不上回 version_mismatch、内核不动 → 再全量回到正轨。
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn users_delta_end_to_end() {
    let r = Rig::start().await;
    let e = echo().await;
    assert_eq!(
        r.full("v1", vec![user(1, UA, 0), user(2, UB, 0)]).await,
        (true, String::new())
    );
    let mut a = socks_hold(r.addr, UA, e).await.expect("A 能连");
    let mut b = socks_hold(r.addr, UB, e).await.expect("B 能连");
    assert!(socks_hold(r.addr, UC, e).await.is_none(), "C 还不在名单");

    // 增量：加 C、删 A、B 换凭据
    assert_eq!(
        r.delta("v1", "v2", vec![user(3, UC, 0), user(2, UB2, 0)], vec![1])
            .await,
        (true, String::new())
    );
    assert!(socks_hold(r.addr, UC, e).await.is_some(), "新增的 C 能连");
    assert!(closed(&mut a).await, "删掉的 A 在线连接应被断");
    assert!(socks_hold(r.addr, UA, e).await.is_none(), "A 不能再连");
    assert!(closed(&mut b).await, "B 换凭据，旧凭据的连接应被断");
    assert!(
        socks_hold(r.addr, UB, e).await.is_none(),
        "B 旧凭据不能再连"
    );
    let mut b2 = socks_hold(r.addr, UB2, e).await.expect("B 新凭据能连");

    // 基准对不上：回 version_mismatch，名单不动（A 仍不能连、B2 照常）
    assert_eq!(
        r.delta("v1", "v3", vec![user(1, UA, 0)], vec![]).await,
        (false, "version_mismatch".into())
    );
    assert!(socks_hold(r.addr, UA, e).await.is_none());
    assert!(alive(&mut b2).await, "对不上的增量不该动在线连接");

    // 面板随后发全量：回到正轨，之后的增量按新基准打
    assert_eq!(
        r.full("v4", vec![user(1, UA, 0), user(2, UB2, 0)]).await,
        (true, String::new())
    );
    assert!(socks_hold(r.addr, UA, e).await.is_some());
    assert!(alive(&mut b2).await, "全量只改差异，B2 不受影响");
    assert_eq!(
        r.delta("v4", "v5", vec![], vec![2]).await,
        (true, String::new())
    );
    assert!(closed(&mut b2).await);
}

/// 名单带来的连接数上限经会话落到内核：超限拒、还回后恢复、增量原地调高上限不断线。
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn conn_limit_end_to_end() {
    let r = Rig::start().await;
    let e = echo().await;
    assert!(r.full("v1", vec![user(1, UA, 1)]).await.0);
    let c1 = socks_hold(r.addr, UA, e).await.expect("第一条");
    assert!(socks_hold(r.addr, UA, e).await.is_none(), "第二条超上限");
    drop(c1);
    tokio::time::sleep(Duration::from_millis(300)).await;
    let mut c2 = socks_hold(r.addr, UA, e).await.expect("还回后能连");
    // 增量把上限调到 2：同凭据原地改，在线连接不断
    assert!(r.delta("v1", "v2", vec![user(1, UA, 2)], vec![]).await.0);
    assert!(alive(&mut c2).await, "调上限不该断线");
    let c3 = socks_hold(r.addr, UA, e).await.expect("上限 2 时第二条");
    assert!(socks_hold(r.addr, UA, e).await.is_none(), "第三条超上限");
    drop(c3);
}
