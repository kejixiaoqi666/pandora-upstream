//! 与 mihomo 客户端互通（VLESS 裸 TCP / REALITY / REALITY + Vision；TCP 与 XUDP）。
//!
//! 要本机 mihomo 与外网（REALITY 的 dest 是真实 TLS 1.3 站点），默认跳过：
//! `PDND_MIHOMO=<mihomo 路径> cargo test -p pdnd-kernel mihomo -- --ignored`；
//! dest 可用 `PDND_REALITY_DEST=host:443` 换。

use std::net::SocketAddr;
use std::process::{Child, Command, Stdio};
use std::time::Duration;

use aws_lc_rs::agreement::{PrivateKey, X25519};
use base64::Engine;
use pdnd_node::{InboundConfig, Kernel, User};
use rand::RngCore;
use serde_json::json;
use tokio::io::{AsyncBufReadExt, AsyncReadExt, AsyncWriteExt, BufReader};
use tokio::net::{TcpListener, TcpStream, UdpSocket};

use super::*;

const U: &str = "5f8c6a2e-3b1d-4c7a-9e2f-0a1b2c3d4e5f";
const SID: &str = "0123abcd";

fn free_port() -> u16 {
    crate::free_test_port()
}

fn inbound(tag: &str, port: u16, raw: serde_json::Value) -> InboundConfig {
    InboundConfig {
        tag: tag.into(),
        listen: "127.0.0.1".into(),
        protocol: "vless".into(),
        port,
        raw: raw.as_object().unwrap().clone(),
    }
}

async fn echo_tcp() -> SocketAddr {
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

async fn echo_udp() -> SocketAddr {
    let s = UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let a = s.local_addr().unwrap();
    tokio::spawn(async move {
        let mut buf = vec![0u8; 65535];
        while let Ok((n, from)) = s.recv_from(&mut buf).await {
            let _ = s.send_to(&buf[..n], from).await;
        }
    });
    a
}

/// 经 mihomo 的 SOCKS5 UDP ASSOCIATE 向两个回显各发几包（同一会话、按包换目标），收齐回包。
async fn via_socks_udp(proxy: u16, targets: [SocketAddr; 2]) {
    let mut c = TcpStream::connect(("127.0.0.1", proxy)).await.unwrap();
    c.write_all(&[5, 1, 0]).await.unwrap();
    let mut b = [0u8; 2];
    c.read_exact(&mut b).await.unwrap();
    c.write_all(&[5, 3, 0, 1, 0, 0, 0, 0, 0, 0]).await.unwrap();
    let mut r = [0u8; 10];
    c.read_exact(&mut r).await.unwrap();
    assert_eq!(r[1], 0, "ASSOCIATE 被拒");
    let relay = SocketAddr::from(([127, 0, 0, 1], u16::from_be_bytes([r[8], r[9]])));
    let u = UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let mut want = Vec::new();
    for (i, size) in [17usize, 1200, 8000].into_iter().enumerate() {
        for t in targets {
            let mut p = vec![0u8; size];
            rand::rng().fill_bytes(&mut p);
            let SocketAddr::V4(v4) = t else {
                unreachable!()
            };
            let mut pkt = vec![0, 0, 0, 1];
            pkt.extend_from_slice(&v4.ip().octets());
            pkt.extend_from_slice(&v4.port().to_be_bytes());
            pkt.extend_from_slice(&p);
            u.send_to(&pkt, relay).await.unwrap();
            want.push((t, p));
            if i == 0 {
                // 首包建会话，稍等再发后面的
                tokio::time::sleep(Duration::from_millis(200)).await;
            }
        }
    }
    let mut buf = vec![0u8; 65535];
    while !want.is_empty() {
        let (n, _) = tokio::time::timeout(Duration::from_secs(5), u.recv_from(&mut buf))
            .await
            .expect("UDP 回包超时")
            .unwrap();
        let from = SocketAddr::from((
            [buf[4], buf[5], buf[6], buf[7]],
            u16::from_be_bytes([buf[8], buf[9]]),
        ));
        let got = &buf[10..n];
        let i = want
            .iter()
            .position(|(t, p)| *t == from && p == got)
            .expect("回包内容或来源不对");
        want.remove(i);
    }
    drop(c);
}

struct Kill(Child);

impl Drop for Kill {
    fn drop(&mut self) {
        let _ = self.0.kill();
        let _ = self.0.wait();
    }
}

/// 经 mihomo 的 HTTP 代理口 CONNECT 到回显，发一段数据看回来的是否一致。
async fn via_proxy(proxy: u16, target: SocketAddr, payload: &[u8]) -> Vec<u8> {
    let mut s = TcpStream::connect(("127.0.0.1", proxy)).await.unwrap();
    s.write_all(format!("CONNECT {target} HTTP/1.1\r\nHost: {target}\r\n\r\n").as_bytes())
        .await
        .unwrap();
    let mut r = BufReader::new(s);
    let mut line = String::new();
    r.read_line(&mut line).await.unwrap();
    assert!(line.contains(" 200"), "CONNECT 回应：{line:?}");
    loop {
        line.clear();
        r.read_line(&mut line).await.unwrap();
        if line == "\r\n" || line.is_empty() {
            break;
        }
    }
    let mut s = r.into_inner();
    let (mut rd, mut wr) = s.split();
    let send = async {
        for c in payload.chunks(7000) {
            wr.write_all(c).await.unwrap();
        }
    };
    let mut back = vec![0u8; payload.len()];
    let recv = tokio::time::timeout(Duration::from_secs(20), rd.read_exact(&mut back));
    let ((), got) = tokio::join!(send, recv);
    got.expect("回显超时").unwrap();
    back
}

#[tokio::test(flavor = "multi_thread")]
#[ignore = "要本机 mihomo 与外网"]
async fn mihomo_interop() {
    let Ok(mihomo) = std::env::var("PDND_MIHOMO") else {
        eprintln!("未设 PDND_MIHOMO，跳过");
        return;
    };
    let dest =
        std::env::var("PDND_REALITY_DEST").unwrap_or_else(|_| "www.microsoft.com:443".into());
    let sni = dest.rsplit_once(':').unwrap().0.to_owned();
    set_block_private_destinations(false);

    let mut sk = [0u8; 32];
    rand::rng().fill_bytes(&mut sk);
    let pk = PrivateKey::from_private_key(&X25519, &sk)
        .unwrap()
        .compute_public_key()
        .unwrap();
    let b64 = base64::engine::general_purpose::URL_SAFE_NO_PAD;
    let reality = json!({
        "security": "reality", "dest": dest, "server_names": [sni],
        "private_key": b64.encode(sk), "short_ids": [SID]
    });

    let mut k = NativeKernel::new();
    let (p_plain, p_real) = (free_port(), free_port());
    let users = [User {
        id: 7,
        uuid: U.into(),
        ..User::default()
    }];
    k.apply_inbound_with_users(&inbound("plain", p_plain, json!({})), &users)
        .unwrap();
    k.apply_inbound_with_users(&inbound("real", p_real, reality.clone()), &users)
        .unwrap();
    // 同一个 REALITY 入站两种 flow 都收：vision 由客户端每条连接自带

    let dir = std::env::temp_dir().join(format!("pdnd-mihomo-{}", std::process::id()));
    std::fs::create_dir_all(&dir).unwrap();
    let (m_plain, m_real, m_vision) = (free_port(), free_port(), free_port());
    let node = |name: &str, port: u16, extra: &str| {
        format!(
            "  - {{name: {name}, type: vless, server: 127.0.0.1, port: {port}, uuid: {U}, network: tcp, udp: true{extra}}}\n"
        )
    };
    let ropts = format!(
        ", tls: true, servername: {sni}, client-fingerprint: chrome, reality-opts: {{public-key: {}, short-id: {SID}}}",
        b64.encode(pk.as_ref())
    );
    let cfg = format!(
        "log-level: warning\nmode: rule\nproxies:\n{}{}{}listeners:\n  - {{name: a, type: mixed, port: {m_plain}, listen: 127.0.0.1, proxy: plain}}\n  - {{name: b, type: mixed, port: {m_real}, listen: 127.0.0.1, proxy: real}}\n  - {{name: c, type: mixed, port: {m_vision}, listen: 127.0.0.1, proxy: vision}}\nrules:\n  - MATCH,DIRECT\n",
        node("plain", p_plain, ""),
        node("real", p_real, &ropts),
        node(
            "vision",
            p_real,
            &format!("{ropts}, flow: xtls-rprx-vision")
        ),
    );
    std::fs::write(dir.join("config.yaml"), cfg).unwrap();
    let _m = Kill(
        Command::new(mihomo)
            .arg("-d")
            .arg(&dir)
            .stdout(Stdio::null())
            .stderr(Stdio::inherit())
            .spawn()
            .unwrap(),
    );
    for p in [m_plain, m_real, m_vision] {
        let mut ok = false;
        for _ in 0..100 {
            if TcpStream::connect(("127.0.0.1", p)).await.is_ok() {
                ok = true;
                break;
            }
            tokio::time::sleep(Duration::from_millis(100)).await;
        }
        assert!(ok, "mihomo 端口 {p} 没起来");
    }

    let echo = echo_tcp().await;
    let mut payload = vec![0u8; 512 * 1024];
    rand::rng().fill_bytes(&mut payload);
    for (name, p) in [
        ("plain", m_plain),
        ("reality", m_real),
        ("vision", m_vision),
    ] {
        let back = via_proxy(p, echo, &payload).await;
        assert!(back == payload, "{name} 回显不一致");
        eprintln!("{name} 通过");
    }
    // UDP 走 XUDP（mux 命令）：两个目标按包切换
    let udp = [echo_udp().await, echo_udp().await];
    for (name, p) in [
        ("plain", m_plain),
        ("reality", m_real),
        ("vision", m_vision),
    ] {
        via_socks_udp(p, udp).await;
        eprintln!("{name} XUDP 通过");
    }
    // 内层 TLS：Vision 识别后切直通，curl 经代理取真实 HTTPS 页面
    let out = dir.join("page");
    let args = [
        "-s".to_owned(),
        "-o".to_owned(),
        out.display().to_string(),
        "-w".to_owned(),
        "%{http_code}".to_owned(),
        "--max-time".to_owned(),
        "20".to_owned(),
        "-x".to_owned(),
        format!("http://127.0.0.1:{m_vision}"),
        format!("https://{sni}/"),
    ];
    let code = tokio::task::spawn_blocking(move || Command::new("curl").args(&args).output())
        .await
        .unwrap()
        .expect("没有 curl");
    let code = String::from_utf8_lossy(&code.stdout).into_owned();
    assert!(
        code.starts_with('2') || code.starts_with('3'),
        "经 Vision 取 HTTPS：{code:?}"
    );
    eprintln!(
        "vision 内层 TLS 通过（HTTP {code}，{} 字节）",
        std::fs::metadata(&out).map(|m| m.len()).unwrap_or(0)
    );
    // 防探测：普通 TLS 客户端直连 REALITY 入站，应被接到 dest，证书校验通过、拿到真站响应
    let args = [
        "-s".to_owned(),
        "-o".to_owned(),
        out.display().to_string(),
        "-w".to_owned(),
        "%{http_code}".to_owned(),
        "--max-time".to_owned(),
        "20".to_owned(),
        "--resolve".to_owned(),
        format!("{sni}:{p_real}:127.0.0.1"),
        format!("https://{sni}:{p_real}/"),
    ];
    let probe = tokio::task::spawn_blocking(move || Command::new("curl").args(&args).output())
        .await
        .unwrap()
        .unwrap();
    let code = String::from_utf8_lossy(&probe.stdout).into_owned();
    assert!(
        probe.status.success() && code != "000",
        "探测未接到 dest：{code:?} {:?}",
        probe.status
    );
    eprintln!("防探测通过（dest 回 HTTP {code}）");
    let t = k.get_traffic("real").unwrap();
    assert!(
        t.iter()
            .any(|u| u.id == 7 && u.upload >= payload.len() as i64 * 2)
    );
    let _ = std::fs::remove_dir_all(&dir);
}
