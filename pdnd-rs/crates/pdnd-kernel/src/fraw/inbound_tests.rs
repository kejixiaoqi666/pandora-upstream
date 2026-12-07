//! fraw 入站接线：配置口径、动态信令建对端 → TCP / UoT 转发与记账、预共享经宿主建对端、
//! 撤销用户关对端、设备数、TLS 之后分派到信令服务（只宣告 http/1.1）。

use std::time::Duration;

use pdnd_node::User;
use serde_json::json;
use str0m::Event;
use str0m::change::SdpAnswer;
use str0m::channel::ChannelId;
use tokio::net::UdpSocket;

use super::super::peer::tests::Client;
use super::super::peer::{CHANNEL_LABEL, CHANNEL_PROTOCOL};
use super::super::preshared;
use super::super::preshared_peer::tests::{client_params, client_start};
use super::super::preshared_peer::unix_now;
use super::*;
use crate::streamframe::{self, Decoder};
use crate::target::Target;
use crate::tests_transport::{echo, self_tls};

const PW: &str = "5f8c6a2e-3b1d-4c7a-9e2f-0a1b2c3d4e5f";
const ID: &str = "7";

fn raw(v: serde_json::Value) -> Raw {
    v.as_object().unwrap().clone()
}

fn user(uuid: &str, device_limit: u32) -> User {
    User {
        id: 7,
        uuid: uuid.into(),
        device_limit,
        ..User::default()
    }
}

fn shared(device_limit: u32) -> Arc<Shared> {
    let r = self_tls(json!({"wire_version": 1, "mode": "datachannel", "test_loopback": true}));
    let sh = Arc::new(Shared::new(
        parse_spec(&raw(r), "tr").unwrap(),
        Arc::default(),
        Arc::default(),
        0,
    ));
    sh.add_users(&[user(PW, device_limit)]);
    sh
}

fn host(sh: &Arc<Shared>, peer: &str) -> Conn {
    Conn {
        sh: sh.clone(),
        state: sh.spec.fraw.clone().unwrap(),
        peer: peer.parse().unwrap(),
        local: "127.0.0.1".parse().unwrap(),
    }
}

fn pool_len(sh: &Shared) -> usize {
    sh.spec.fraw.as_ref().unwrap().pool.len()
}

/// 客户端带着 `stream` 通道发 offer，等通道打开。
async fn dial(h: &Conn) -> Option<(Client, ChannelId)> {
    let mut c = Client::new().await;
    let mut api = c.rtc.sdp_api();
    let id = api.add_channel_with_config(Client::config(CHANNEL_LABEL, CHANNEL_PROTOCOL));
    let (offer, pending) = api.apply().unwrap();
    let answer = h
        .accept(ID.into(), offer.to_sdp_string(), credential(PW))
        .await?;
    let answer = SdpAnswer::from_sdp_string(&answer).unwrap();
    c.rtc.sdp_api().accept_answer(pending, answer).unwrap();
    c.pump(|_, e| matches!(e, Event::ChannelOpen(x, _) if x == id).then_some(()))
        .await
        .unwrap();
    Some((c, id))
}

fn send(c: &mut Client, id: ChannelId, b: &[u8]) {
    assert!(c.rtc.channel(id).unwrap().write(true, b).unwrap());
}

/// 收满 `n` 字节。
async fn recv(c: &mut Client, id: ChannelId, n: usize) -> Vec<u8> {
    let mut got = Vec::new();
    while got.len() < n {
        let d = c
            .pump(|_, e| match e {
                Event::ChannelData(d) if d.id == id => Some(d.data),
                _ => None,
            })
            .await
            .expect("等数据超时");
        got.extend_from_slice(&d);
    }
    got
}

fn framed(data: &[u8]) -> Vec<u8> {
    let mut f = Vec::new();
    streamframe::encode(data, &mut f);
    f
}

fn request(cmd: u8, to: SocketAddr) -> Vec<u8> {
    let mut b = vec![1, cmd];
    Target::write_addr(to, &mut b);
    b
}

#[test]
fn spec() {
    let ok = self_tls(
        json!({"wire_version": 1, "mode": "datachannel", "network": "tcp", "server_port": 1}),
    );
    let s = parse_spec(&raw(ok.clone()), "tr").unwrap();
    assert!(s.tls.is_some() && s.fraw.is_some());
    let e = |patch: serde_json::Value| {
        let mut v = ok.clone();
        v.as_object_mut()
            .unwrap()
            .extend(patch.as_object().unwrap().clone());
        parse_spec(&raw(v), "tr").err().unwrap()
    };
    assert!(e(json!({"unknown": 1})).contains("未支持字段"));
    assert!(e(json!({"network": "udp"})).contains("TCP"));
    assert!(e(json!({"wire_version": 2})).contains("wire_version"));
    assert!(e(json!({"mode": "x"})).contains("mode"));
    assert!(e(json!({"tls": "true"})).contains("TLS"));
    let mut m = ok.clone();
    m["mode"] = json!("media");
    assert!(parse_spec(&raw(m), "tr").unwrap().fraw.unwrap().media);
    // 同 Go 的 scope 算法
    assert_eq!(scope("tr").len(), 32);
    assert_ne!(scope("tr"), scope("tr2"));
    // 生产策略不认回环、私网
    assert!(!public_ip("127.0.0.1".parse().unwrap()) && !public_ip("10.0.0.1".parse().unwrap()));
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn tcp_and_uot_over_channels() {
    let sh = shared(0);
    let h = host(&sh, "127.0.0.1:40000");
    // 口令不对、用户号写法不规范：拒
    assert!(
        h.accept(ID.into(), "x".into(), credential("bad"))
            .await
            .is_none()
    );
    assert!(h.password("07").is_none() && h.password(ID).as_deref() == Some(PW));
    let (mut c, id) = dial(&h).await.unwrap();
    assert_eq!(pool_len(&sh), 1);
    // TCP：确认 → 分帧回显 → 两方向 FIN
    let e = echo().await;
    let mut b = request(1, e);
    b.extend_from_slice(&framed(b"hello"));
    send(&mut c, id, &b);
    let got = recv(&mut c, id, 2 + 8).await;
    assert_eq!(&got[..2], streamframe::ACCEPTED);
    let mut dec = Decoder::default();
    let mut out = Vec::new();
    dec.feed(&got[2..], &mut out).unwrap();
    assert_eq!(out, b"hello");
    send(&mut c, id, &streamframe::FIN);
    let fin = recv(&mut c, id, 3).await;
    assert!(dec.feed(&fin, &mut out).unwrap());
    // 目标拒绝：回 [1, 1]
    let id2 = c
        .rtc
        .direct_api()
        .create_data_channel(Client::config(CHANNEL_LABEL, CHANNEL_PROTOCOL));
    c.pump(|_, e| matches!(e, Event::ChannelOpen(x, _) if x == id2).then_some(()))
        .await
        .unwrap();
    let closed = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
    let dead = closed.local_addr().unwrap();
    drop(closed);
    send(&mut c, id2, &request(1, dead));
    assert_eq!(recv(&mut c, id2, 2).await, streamframe::REFUSED);

    // UDP：确认 → UoT v2 connect 请求 → 回显
    let u = UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let ua = u.local_addr().unwrap();
    tokio::spawn(async move {
        let mut b = [0u8; 2048];
        while let Ok((n, from)) = u.recv_from(&mut b).await {
            let _ = u.send_to(&b[..n], from).await;
        }
    });
    let id3 = c
        .rtc
        .direct_api()
        .create_data_channel(Client::config(CHANNEL_LABEL, CHANNEL_PROTOCOL));
    c.pump(|_, e| matches!(e, Event::ChannelOpen(x, _) if x == id3).then_some(()))
        .await
        .unwrap();
    let mut req = request(2, "0.0.0.0:0".parse().unwrap());
    let mut uot = vec![1];
    Target::write_addr(ua, &mut uot);
    uot.extend_from_slice(&[0, 4]);
    uot.extend_from_slice(b"ping");
    req.extend_from_slice(&framed(&uot));
    send(&mut c, id3, &req);
    let got = recv(&mut c, id3, 2 + 3 + 6).await;
    assert_eq!(&got[..2], streamframe::ACCEPTED);
    let mut dec = Decoder::default();
    let mut out = Vec::new();
    dec.feed(&got[2..], &mut out).unwrap();
    assert_eq!(out, b"\x00\x04ping");
    // 记账：TCP 5 + 5，UDP 4 + 4
    let t = sh.stats.take();
    assert_eq!((t[0].upload, t[0].download), (9, 9));

    // 用户删掉：对端被关、腾位
    sh.del_users(&[PW.into()]);
    for _ in 0..100 {
        if pool_len(&sh) == 0 {
            break;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    assert_eq!(pool_len(&sh), 0);
    assert!(
        h.accept(ID.into(), "x".into(), credential(PW))
            .await
            .is_none()
    );
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn device_limit_and_password_reset() {
    let sh = shared(1);
    let a = host(&sh, "127.0.0.1:40000");
    let (_c, _) = dial(&a).await.unwrap();
    // 另一台设备：超过设备数
    let b = host(&sh, "127.0.0.2:40000");
    assert!(dial(&b).await.is_none());
    assert_eq!(pool_len(&sh), 1);
    // 同一用户号换口令：旧口令的对端被关，旧口令认证不了
    let new = "11111111-1111-4111-8111-111111111111";
    sh.add_users(&[user(new, 1)]);
    for _ in 0..100 {
        if pool_len(&sh) == 0 {
            break;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    assert_eq!(pool_len(&sh), 0);
    assert_eq!(a.password(ID).as_deref(), Some(new));
    assert!(a.current(ID, &credential(PW)).is_none());
    // 入站关闭：不再收
    sh.close();
    assert!(a.password(ID).is_none());
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn preshared_through_host() {
    let sh = shared(0);
    let h = host(&sh, "127.0.0.1:40000");
    let session = "00000000000000000000000000000009";
    let wire = h
        .prepare(ID.into(), session.into(), credential(PW))
        .await
        .unwrap();
    assert_eq!(pool_len(&sh), 1, "准备好的对端计入名额");
    let server = preshared::decode(wire.as_bytes(), &credential(PW), unix_now(), &|ip| {
        ip.is_loopback()
    })
    .unwrap();
    assert_eq!(server.scope, scope("tr"));
    let mut c = Client::new().await;
    let cw = client_params(&mut c, &scope("tr"), ID, session, PW);
    let start = {
        let sh = sh.clone();
        tokio::spawn(async move {
            host(&sh, "127.0.0.1:40000")
                .start(ID.into(), session.into(), cw, credential(PW))
                .await
        })
    };
    client_start(&mut c, &server);
    c.pump(|_, e| matches!(e, Event::Connected).then_some(()))
        .await
        .unwrap();
    let id = c
        .rtc
        .direct_api()
        .create_data_channel(Client::config(CHANNEL_LABEL, CHANNEL_PROTOCOL));
    c.pump(|_, e| matches!(e, Event::ChannelOpen(x, _) if x == id).then_some(()))
        .await
        .unwrap();
    assert!(start.await.unwrap());
    assert_eq!(
        h.watch(ID.into(), session.into(), credential(PW)).await,
        Some(false)
    );
    let e = echo().await;
    let mut b = request(1, e);
    b.extend_from_slice(&framed(b"pre"));
    send(&mut c, id, &b);
    assert_eq!(&recv(&mut c, id, 2 + 6).await[2..], framed(b"pre"));
    // 撤销：对端关、记录退休
    sh.del_users(&[PW.into()]);
    for _ in 0..100 {
        if pool_len(&sh) == 0 {
            break;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    assert_eq!(pool_len(&sh), 0);
    assert_eq!(
        h.watch(ID.into(), session.into(), credential(PW)).await,
        Some(true)
    );
}

/// 装进内核：TLS 之后分派到信令服务，ALPN 只认 http/1.1。
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn kernel_dispatch_over_tls() {
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    let (_k, a) = crate::tests_transport::start_proto(
        "fraw",
        self_tls(json!({"wire_version": 1, "mode": "datachannel"})),
    );
    let mut s = crate::tests_tls::connect(a, &[b"h2", b"http/1.1"]).await;
    assert_eq!(s.get_ref().1.alpn_protocol(), Some(&b"http/1.1"[..]));
    let body = r#"{"version":1}"#;
    let req = format!(
        "POST /challenge HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: {}\r\n\r\n{body}",
        body.len()
    );
    s.write_all(req.as_bytes()).await.unwrap();
    let mut buf = vec![0u8; 4096];
    let n = tokio::time::timeout(Duration::from_secs(5), s.read(&mut buf))
        .await
        .unwrap()
        .unwrap();
    let resp = String::from_utf8_lossy(&buf[..n]);
    assert!(resp.starts_with("HTTP/1.1 200"), "{resp}");
    assert!(resp.contains("challenge"), "{resp}");
}

/// 与 Go 客户端互通：`PDND_FRAW_GO_PROBE` 指向 Go 探针（frawwire / outbound 六种模式，见 lead 账本），
/// 没设就跳过。探针跑动态 HTTPS、WebSocket、预共享 × 裸 Peer / 正式出站，TCP（含 200 KiB、半关）、
/// 目标拒绝、UDP 三种大小。
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
#[ignore = "要 Go 探针，手动跑"]
async fn go_client_interop() {
    let Ok(probe) = std::env::var("PDND_FRAW_GO_PROBE") else {
        return;
    };
    let _ = echo().await;
    let all = "peer-https,peer-websocket,peer-preshared,outbound-https,outbound-websocket,outbound-preshared";
    let (ok, text) = run_probe(&probe, "datachannel", all).await;
    assert!(ok, "{text}");
    let media =
        "peer-media-https,peer-media-websocket,outbound-media-https,outbound-media-websocket";
    let (ok, text) = run_probe(&probe, "media", media).await;
    assert!(ok, "{text}");
    // 媒体入站不做预共享
    let (ok, text) = run_probe(&probe, "media", "peer-media-preshared").await;
    assert!(!ok && text.contains("FAIL peer-media-preshared"), "{text}");
}

/// 起一个 fraw 入站跑 Go 探针（探针自带 30 秒一模式的时限）；std 子进程放阻塞线程，内核在运行时里照常跑。
async fn run_probe(probe: &str, mode: &str, modes: &str) -> (bool, String) {
    let (_k, a) = crate::tests_transport::start_proto(
        "fraw",
        self_tls(json!({"wire_version": 1, "mode": mode, "test_loopback": true})),
    );
    let (probe, server, modes) = (probe.to_owned(), a.to_string(), modes.to_owned());
    let out = tokio::task::spawn_blocking(move || {
        std::process::Command::new(probe)
            .args([
                "-server",
                &server,
                "-modes",
                &modes,
                "-user",
                "1",
                "-password",
            ])
            .arg(crate::tests_transport::U1)
            .output()
    })
    .await
    .unwrap()
    .unwrap();
    let text = String::from_utf8_lossy(&out.stdout).into_owned();
    println!("{text}{}", String::from_utf8_lossy(&out.stderr));
    (out.status.success(), text)
}

/// 节点删除（入站 Drop → `Shared::close`）：已建的对端全部关掉（UDP socket、驱动与发送任务随之退出）、名额腾空，之后不再收新对端。
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn close_tears_down_peers() {
    let sh = shared(0);
    let h = host(&sh, "127.0.0.1:40000");
    let (_c, _) = dial(&h).await.unwrap();
    assert_eq!(pool_len(&sh), 1);
    sh.close();
    tokio::time::timeout(Duration::from_secs(5), async {
        while pool_len(&sh) > 0 {
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
    })
    .await
    .expect("关闭后对端没退出");
    assert!(dial(&h).await.is_none());
    assert_eq!(pool_len(&sh), 0);
}

/// 增删 fraw 节点：装上才有信令监听，删掉后端口立即释放、入站状态随之拆掉（弱引用失效）。
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn kernel_add_remove_fraw_node() {
    use pdnd_node::Kernel;
    let (mut k, a) = crate::tests_transport::start_proto(
        "fraw",
        self_tls(json!({"wire_version": 1, "mode": "datachannel"})),
    );
    assert!(std::net::TcpListener::bind(a).is_err(), "装上后应在监听");
    let state = std::sync::Arc::downgrade(&crate::tests_transport::fraw_state(&k, "tr").unwrap());
    k.del_inbound("tr").unwrap();
    tokio::time::timeout(Duration::from_secs(5), async {
        while std::net::TcpListener::bind(a).is_err() || state.upgrade().is_some() {
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
    })
    .await
    .expect("删掉后监听或 fraw 状态没释放");
}
