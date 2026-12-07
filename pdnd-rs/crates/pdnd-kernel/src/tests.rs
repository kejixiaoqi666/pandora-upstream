//! 与 shadowsocks-rust 客户端互通（多用户 EIH）。

use std::net::SocketAddr;
use std::time::Duration;

use base64::Engine;
use pdnd_node::{InboundConfig, Kernel, User};
use serde_json::json;
use shadowsocks::ProxyClientStream;
use shadowsocks::config::{ServerConfig, ServerType};
use shadowsocks::context::Context;
use shadowsocks::crypto::CipherKind;
use shadowsocks::relay::socks5::Address;
use shadowsocks::relay::udprelay::ProxySocket;
use shadowsocks::relay::udprelay::options::UdpSocketControlData;
use shadowsocks::relay::udprelay::proxy_socket::UdpSocketType;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::{TcpListener, UdpSocket};

use super::*;

const T: Duration = Duration::from_secs(5);
const IPSK16: [u8; 16] = [3u8; 16];
const IPSK32: [u8; 32] = [9u8; 32];
const U1: &str = "5f8c6a2e-3b1d-4c7a-9e2f-0a1b2c3d4e5f";
const U2: &str = "0e6e2c86-9f6b-4c43-8d1a-6c5bd1b8e6aa";

fn b64(v: &[u8]) -> String {
    base64::engine::general_purpose::STANDARD.encode(v)
}

fn free_port() -> u16 {
    crate::free_test_port()
}

fn inbound(tag: &str, port: u16, method: &str, ipsk: &[u8]) -> InboundConfig {
    InboundConfig {
        tag: tag.into(),
        listen: "127.0.0.1".into(),
        protocol: "shadowsocks".into(),
        port,
        raw: json!({"method": method, "password": b64(ipsk)})
            .as_object()
            .unwrap()
            .clone(),
    }
}

fn user(id: i64, uuid: &str) -> User {
    User {
        id,
        uuid: uuid.into(),
        ..User::default()
    }
}

fn client_cfg(port: u16, ipsk: &[u8], uuid: &str, kind: CipherKind) -> ServerConfig {
    let upsk = ss2022::crypto_user_psk(uuid, ipsk.len());
    let addr: SocketAddr = ([127, 0, 0, 1], port).into();
    ServerConfig::new(addr, format!("{}:{}", b64(ipsk), b64(&upsk)), kind).unwrap()
}

/// TCP 回显：读到什么回什么。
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
        let mut buf = vec![0u8; 65536];
        while let Ok((n, from)) = s.recv_from(&mut buf).await {
            let _ = s.send_to(&buf[..n], from).await;
        }
    });
    a
}

async fn roundtrip(
    cfg: &ServerConfig,
    target: SocketAddr,
    payload: &[u8],
) -> std::io::Result<Vec<u8>> {
    let ctx = Context::new_shared(ServerType::Local);
    let mut s = ProxyClientStream::connect(ctx, cfg, Address::SocketAddress(target)).await?;
    let first = payload.len().min(1000);
    s.write_all(&payload[..first]).await?;
    s.write_all(&payload[first..]).await?;
    let mut back = vec![0u8; payload.len()];
    tokio::time::timeout(T, s.read_exact(&mut back)).await??;
    Ok(back)
}

fn ctrl(sid: u64, pid: u64) -> UdpSocketControlData {
    let mut c = UdpSocketControlData::default();
    c.client_session_id = sid;
    c.packet_id = pid;
    c
}

fn setup() -> NativeKernel {
    set_block_private_destinations(false);
    NativeKernel::new()
}

#[tokio::test(flavor = "multi_thread")]
async fn tcp_multi_user_interop() {
    let mut k = setup();
    let echo = echo_tcp().await;
    for (port, method, kind, ipsk) in [
        (
            free_port(),
            "2022-blake3-aes-128-gcm",
            CipherKind::AEAD2022_BLAKE3_AES_128_GCM,
            &IPSK16[..],
        ),
        (
            free_port(),
            "2022-blake3-aes-256-gcm",
            CipherKind::AEAD2022_BLAKE3_AES_256_GCM,
            &IPSK32[..],
        ),
    ] {
        let tag = format!("n{port}");
        k.apply_inbound_with_users(
            &inbound(&tag, port, method, ipsk),
            &[user(1, U1), user(2, U2)],
        )
        .unwrap();
        k.inbound_ready(&tag).unwrap();
        let big: Vec<u8> = (0..200_000u32).map(|i| i as u8).collect();
        assert_eq!(
            roundtrip(&client_cfg(port, ipsk, U1, kind), echo, b"hello")
                .await
                .unwrap(),
            b"hello"
        );
        assert_eq!(
            roundtrip(&client_cfg(port, ipsk, U2, kind), echo, &big)
                .await
                .unwrap(),
            big
        );
        tokio::time::sleep(Duration::from_millis(100)).await;
        let tr = k.get_traffic(&tag).unwrap();
        assert_eq!(tr.len(), 2, "{tr:?}");
        assert_eq!((tr[0].id, tr[0].upload, tr[0].download), (1, 5, 5));
        assert_eq!(
            (tr[1].id, tr[1].upload, tr[1].download),
            (2, 200_000, 200_000)
        );
        // 不认识的用户：连接被排空，读不到任何东西
        let r = roundtrip(
            &client_cfg(port, ipsk, "00000000-0000-0000-0000-000000000000", kind),
            echo,
            b"x",
        )
        .await;
        assert!(r.is_err());
    }
}

/// 运行中新加的用户（面板增量下发）也能连上；收回后连不上。
#[tokio::test(flavor = "multi_thread")]
async fn tcp_user_added_at_runtime() {
    let mut k = setup();
    let echo = echo_tcp().await;
    let port = free_port();
    let kind = CipherKind::AEAD2022_BLAKE3_AES_128_GCM;
    k.apply_inbound_with_users(
        &inbound("r", port, "2022-blake3-aes-128-gcm", &IPSK16),
        &[user(1, U1)],
    )
    .unwrap();
    k.inbound_ready("r").unwrap();
    // 同端口原地换一代（面板重推配置）之后再加人
    k.apply_inbound_with_users(
        &inbound("r", port, "2022-blake3-aes-128-gcm", &IPSK16),
        &[user(1, U1)],
    )
    .unwrap();
    assert!(
        roundtrip(&client_cfg(port, &IPSK16, U2, kind), echo, b"x")
            .await
            .is_err()
    );
    k.add_users("r", &[user(2, U2)]).unwrap();
    assert_eq!(
        roundtrip(&client_cfg(port, &IPSK16, U2, kind), echo, b"hi")
            .await
            .unwrap(),
        b"hi"
    );
    k.del_users("r", &[U2.to_owned()]).unwrap();
    assert!(
        roundtrip(&client_cfg(port, &IPSK16, U2, kind), echo, b"x")
            .await
            .is_err()
    );
    assert_eq!(
        roundtrip(&client_cfg(port, &IPSK16, U1, kind), echo, b"ok")
            .await
            .unwrap(),
        b"ok"
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn tcp_empty_response_and_kick() {
    let mut k = setup();
    let port = free_port();
    k.apply_inbound_with_users(
        &inbound("n", port, "2022-blake3-aes-128-gcm", &IPSK16),
        &[user(1, U1)],
    )
    .unwrap();
    let cfg = client_cfg(port, &IPSK16, U1, CipherKind::AEAD2022_BLAKE3_AES_128_GCM);

    // 目标一句不说就关：客户端读到干净的 EOF
    let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let silent = l.local_addr().unwrap();
    tokio::spawn(async move {
        while let Ok((s, _)) = l.accept().await {
            drop(s);
        }
    });
    let ctx = Context::new_shared(ServerType::Local);
    let mut s = ProxyClientStream::connect(ctx.clone(), &cfg, Address::SocketAddress(silent))
        .await
        .unwrap();
    s.write_all(b"ping").await.unwrap();
    let mut buf = Vec::new();
    let n = tokio::time::timeout(T, s.read_to_end(&mut buf))
        .await
        .unwrap()
        .unwrap();
    assert_eq!(n, 0);

    // 在线时能看到设备；删人后连接断开、设备撤掉
    let echo = echo_tcp().await;
    let mut s = ProxyClientStream::connect(ctx, &cfg, Address::SocketAddress(echo))
        .await
        .unwrap();
    s.write_all(b"a").await.unwrap();
    let mut one = [0u8; 1];
    tokio::time::timeout(T, s.read_exact(&mut one))
        .await
        .unwrap()
        .unwrap();
    assert_eq!(
        k.online_ips("n").get(&1).map(Vec::as_slice),
        Some(&["127.0.0.1".to_owned()][..])
    );
    k.del_users("n", &[U1.to_uppercase()]).unwrap();
    let r = tokio::time::timeout(T, s.read(&mut one)).await.unwrap();
    assert!(matches!(r, Ok(0) | Err(_)), "{r:?}");
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert!(k.online_ips("n").is_empty());
}

#[tokio::test(flavor = "multi_thread")]
async fn udp_interop() {
    let mut k = setup();
    let port = free_port();
    k.apply_inbound_with_users(
        &inbound("n", port, "2022-blake3-aes-256-gcm", &IPSK32),
        &[user(1, U1), user(2, U2)],
    )
    .unwrap();
    let echo = echo_udp().await;
    for (id, u) in [(1, U1), (2, U2)] {
        let cfg = client_cfg(port, &IPSK32, u, CipherKind::AEAD2022_BLAKE3_AES_256_GCM);
        let ctx = Context::new_shared(ServerType::Local);
        // 不用 ProxySocket::connect：Windows 上已连接的双栈 UDP 收不到 IPv4 socket 的回包（测试环境问题）
        let raw = UdpSocket::bind("127.0.0.1:0").await.unwrap();
        let sock = ProxySocket::from_socket(
            UdpSocketType::Client,
            ctx,
            &cfg,
            shadowsocks::net::UdpSocket::from(raw),
        );
        let server: SocketAddr = ([127, 0, 0, 1], port).into();
        let target = Address::SocketAddress(echo);
        for i in 0..3u8 {
            let msg = [id as u8, i, 7, 7];
            let ctrl = ctrl(0x1000 + id as u64, u64::from(i));
            sock.send_to_with_ctrl(server, &target, &ctrl, &msg)
                .await
                .unwrap();
            let mut buf = vec![0u8; 2048];
            let (n, _, from, _) = tokio::time::timeout(T, sock.recv_from(&mut buf))
                .await
                .unwrap()
                .unwrap();
            assert_eq!(&buf[..n], &msg);
            assert_eq!(from, target);
        }
        // 重放同一包号：窗口拒收，没有回包
        let ctrl = ctrl(0x1000 + id as u64, 1);
        sock.send_to_with_ctrl(server, &target, &ctrl, b"dup!")
            .await
            .unwrap();
        let mut buf = vec![0u8; 2048];
        assert!(
            tokio::time::timeout(Duration::from_millis(300), sock.recv_from(&mut buf))
                .await
                .is_err()
        );
    }
    let tr = k.get_traffic("n").unwrap();
    assert_eq!(
        tr.iter()
            .map(|t| (t.id, t.upload, t.download))
            .collect::<Vec<_>>(),
        vec![(1, 12, 12), (2, 12, 12)]
    );
    assert_eq!(k.online_ips("n").len(), 2);
    k.del_inbound("n").unwrap();
}

#[tokio::test(flavor = "multi_thread")]
async fn port_conflict_and_rebuild() {
    let mut k = setup();
    let port = free_port();
    k.set_inbound_owner("a", "s1", "node-a");
    k.set_inbound_owner("b", "s1", "node-b");
    k.apply_inbound(&inbound("a", port, "2022-blake3-aes-128-gcm", &IPSK16))
        .unwrap();
    let e = k
        .apply_inbound(&inbound("b", port, "2022-blake3-aes-128-gcm", &IPSK16))
        .unwrap_err();
    assert_eq!(
        e.runtime_reason.as_deref(),
        Some(format!("port_in_use:{port}/tcp+udp:node-a").as_str())
    );

    // 换配置（端口不变）原地生效：旧 iPSK 的客户端连不上，新的能连
    let echo = echo_tcp().await;
    k.add_users("a", &[user(1, U1)]).unwrap();
    k.apply_inbound_with_users(
        &inbound("a", port, "2022-blake3-aes-256-gcm", &IPSK32),
        &[user(1, U1)],
    )
    .unwrap();
    let ok = roundtrip(
        &client_cfg(port, &IPSK32, U1, CipherKind::AEAD2022_BLAKE3_AES_256_GCM),
        echo,
        b"hi",
    )
    .await;
    assert_eq!(ok.unwrap(), b"hi");
    let old = roundtrip(
        &client_cfg(port, &IPSK16, U1, CipherKind::AEAD2022_BLAKE3_AES_128_GCM),
        echo,
        b"hi",
    )
    .await;
    assert!(old.is_err());

    // 配置非法：旧入站保留
    let mut bad = inbound("a", port, "2022-blake3-chacha20-poly1305", &IPSK32);
    bad.raw.insert("x".into(), json!(1));
    let e = k.apply_inbound(&bad).unwrap_err();
    assert!(e.previous_preserved && e.message.contains("不支持的加密方式"));
    k.inbound_ready("a").unwrap();

    // 端口被本机其他进程占着
    let hold = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
    let busy = hold.local_addr().unwrap().port();
    let e = k
        .apply_inbound(&inbound("c", busy, "2022-blake3-aes-128-gcm", &IPSK16))
        .unwrap_err();
    assert_eq!(
        e.runtime_reason.as_deref(),
        Some(format!("port_in_use:{busy}/tcp:other").as_str())
    );
}

/// 回显 300KB 要搬 600KB（上下行共桶），1600 kbps = 200KB/s、桶 200KB，约 2 秒。
#[tokio::test(flavor = "multi_thread")]
async fn tcp_speed_limit() {
    let mut k = setup();
    let echo = echo_tcp().await;
    let kind = CipherKind::AEAD2022_BLAKE3_AES_128_GCM;
    let method = "2022-blake3-aes-128-gcm";
    let payload: Vec<u8> = (0..300_000u32).map(|i| (i % 251) as u8).collect();
    let timed = |cfg: ServerConfig, payload: Vec<u8>| async move {
        let t0 = std::time::Instant::now();
        let back = roundtrip(&cfg, echo, &payload).await.unwrap();
        assert_eq!(back, payload);
        t0.elapsed()
    };

    // 用户限速
    let p1 = free_port();
    let mut limited = user(1, U1);
    limited.speed_limit_kbps = 1600;
    k.apply_inbound_with_users(&inbound("a", p1, method, &IPSK16), &[limited, user(2, U2)])
        .unwrap();
    // 节点上限：用户不限速也按 1600
    let p2 = free_port();
    let mut capped = inbound("b", p2, method, &IPSK16);
    capped.raw.insert("speed_limit_kbps".into(), json!(1600));
    k.apply_inbound_with_users(&capped, &[user(3, U2)]).unwrap();

    let (slow, fast, cap) = tokio::join!(
        timed(client_cfg(p1, &IPSK16, U1, kind), payload.clone()),
        timed(client_cfg(p1, &IPSK16, U2, kind), payload.clone()),
        timed(client_cfg(p2, &IPSK16, U2, kind), payload.clone()),
    );
    assert!(slow >= Duration::from_millis(1600), "限速用户 {slow:?}");
    assert!(cap >= Duration::from_millis(1600), "节点上限 {cap:?}");
    assert!(fast < Duration::from_millis(1000), "不限速用户 {fast:?}");

    // 改成不限速：名单原地更新，新连接不再等
    k.upsert_users("a", &[user(1, U1)]).unwrap();
    let again = timed(client_cfg(p1, &IPSK16, U1, kind), payload).await;
    assert!(again < Duration::from_millis(1000), "解除限速后 {again:?}");
}

/// 入口链式组：别名账号能连、按编号走分流、流量记本人名下；只换链式段时差集增删；增删名单带上别名。
#[tokio::test(flavor = "multi_thread")]
async fn chain_aliases_route_by_code() {
    let mut k = setup();
    let echo = echo_tcp().await;
    let port = free_port();
    let kind = CipherKind::AEAD2022_BLAKE3_AES_128_GCM;
    let group = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee";
    let cfg = |codes: &[i64]| {
        let mut c = inbound("c", port, "2022-blake3-aes-128-gcm", &IPSK16);
        let members: Vec<_> = codes.iter().map(|c| json!({"code": c})).collect();
        c.raw.insert(
            "chain".into(),
            json!({"group_id": group, "members": members}),
        );
        c.raw.insert(
            "routes".into(),
            json!([{"matcher": {"chain_code": 2}, "outbound": "block"}]),
        );
        c
    };
    let alias = |u: &str, code| chain::credential(u, group, code);
    let ok = async |uuid: &str| {
        roundtrip(&client_cfg(port, &IPSK16, uuid, kind), echo, b"hi")
            .await
            .is_ok()
    };
    k.apply_inbound_with_users(&cfg(&[1, 2]), &[user(1, U1)])
        .unwrap();
    k.inbound_ready("c").unwrap();
    assert!(ok(U1).await);
    assert!(ok(&alias(U1, 1)).await);
    assert!(!ok(&alias(U1, 2)).await, "编号 2 按分流拦下");
    tokio::time::sleep(Duration::from_millis(100)).await;
    let tr = k.get_traffic("c").unwrap();
    assert_eq!(tr.iter().map(|t| t.id).collect::<Vec<_>>(), [1], "{tr:?}");

    // 只换链式段：编号 1 收回、3 新增
    k.apply_inbound_with_users(&cfg(&[2, 3]), &[user(1, U1)])
        .unwrap();
    assert!(!ok(&alias(U1, 1)).await);
    assert!(ok(&alias(U1, 3)).await);

    k.add_users("c", &[user(2, U2)]).unwrap();
    assert!(ok(&alias(U2, 3)).await);
    k.del_users("c", &[U2.to_owned()]).unwrap();
    assert!(!ok(&alias(U2, 3)).await);
    assert!(!ok(U2).await);
    assert!(ok(&alias(U1, 3)).await);
}

/// 入站总带宽（D9）：两个不限速的用户同时各回显 300KB，合计搬 1.2MB；4 Mbps = 500KB/s、桶 256KiB，
/// 合计约 1.9 秒（单个用户单独跑约 0.7 秒）。不配上限的入站不受影响。
#[tokio::test(flavor = "multi_thread")]
async fn tcp_node_bandwidth() {
    let mut k = setup();
    let echo = echo_tcp().await;
    let kind = CipherKind::AEAD2022_BLAKE3_AES_128_GCM;
    let method = "2022-blake3-aes-128-gcm";
    let payload: Vec<u8> = (0..300_000u32).map(|i| (i % 251) as u8).collect();
    let timed = |cfg: ServerConfig, payload: Vec<u8>| async move {
        let t0 = std::time::Instant::now();
        let back = roundtrip(&cfg, echo, &payload).await.unwrap();
        assert_eq!(back, payload);
        t0.elapsed()
    };
    let p1 = free_port();
    let mut capped = inbound("bw", p1, method, &IPSK16);
    capped.raw.insert("bandwidth_limit_mbps".into(), json!(4));
    k.apply_inbound_with_users(&capped, &[user(1, U1), user(2, U2)])
        .unwrap();
    let p2 = free_port();
    k.apply_inbound_with_users(&inbound("free", p2, method, &IPSK16), &[user(3, U1)])
        .unwrap();
    let (a, b, free) = tokio::join!(
        timed(client_cfg(p1, &IPSK16, U1, kind), payload.clone()),
        timed(client_cfg(p1, &IPSK16, U2, kind), payload.clone()),
        timed(client_cfg(p2, &IPSK16, U1, kind), payload.clone()),
    );
    assert!(
        a.max(b) >= Duration::from_millis(1400),
        "总带宽按全部用户合计：{a:?} {b:?}"
    );
    assert!(
        free < Duration::from_millis(1000),
        "不配上限的入站 {free:?}"
    );

    // 改成不限：整代重建后新连接不再等
    let mut open = inbound("bw", p1, method, &IPSK16);
    open.raw.insert("bandwidth_limit_mbps".into(), json!("4"));
    k.apply_inbound_with_users(&open, &[user(1, U1)]).unwrap();
    let again = timed(client_cfg(p1, &IPSK16, U1, kind), payload).await;
    assert!(again < Duration::from_millis(1000), "解除上限后 {again:?}");
}

/// 限速范围（Go `TestSharedBucketAcrossInboundsEndToEnd`）：同一面板作用域的两个入站，同一用户共用一个桶；
/// 不同作用域（多面板 tag 前缀不同）各一个。4800 kbps = 600KB/s、桶 600KB，两边各回显 300KB 合计 1.2MB：
/// 共用时约 1 秒，分开时各自在桶内。
#[tokio::test(flavor = "multi_thread")]
async fn speed_limit_shared_across_inbounds() {
    let mut k = setup();
    let echo = echo_tcp().await;
    let kind = CipherKind::AEAD2022_BLAKE3_AES_128_GCM;
    let method = "2022-blake3-aes-128-gcm";
    let payload: Vec<u8> = (0..300_000u32).map(|i| (i % 251) as u8).collect();
    let timed = |cfg: ServerConfig, payload: Vec<u8>| async move {
        let t0 = std::time::Instant::now();
        let back = roundtrip(&cfg, echo, &payload).await.unwrap();
        assert_eq!(back, payload);
        t0.elapsed()
    };
    let mut limited = user(1, U1);
    limited.speed_limit_kbps = 4800;
    let mut ports = Vec::new();
    for tag in ["0123abcd/a", "0123abcd/b", "89abcdef/c"] {
        let p = free_port();
        k.apply_inbound_with_users(&inbound(tag, p, method, &IPSK16), &[limited.clone()])
            .unwrap();
        ports.push(p);
    }
    let (a, b) = tokio::join!(
        timed(client_cfg(ports[0], &IPSK16, U1, kind), payload.clone()),
        timed(client_cfg(ports[1], &IPSK16, U1, kind), payload.clone()),
    );
    assert!(
        a.max(b) >= Duration::from_millis(700),
        "同作用域应共用桶：{a:?} {b:?}"
    );
    // 等桶补满，再从不同作用域同时跑
    tokio::time::sleep(Duration::from_millis(1100)).await;
    let (a, c) = tokio::join!(
        timed(client_cfg(ports[0], &IPSK16, U1, kind), payload.clone()),
        timed(client_cfg(ports[2], &IPSK16, U1, kind), payload.clone()),
    );
    assert!(
        a.max(c) < Duration::from_millis(600),
        "不同作用域各一个桶：{a:?} {c:?}"
    );
}
