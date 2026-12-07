//! 设备数、连接数上限的接线用例（ss2022 用 shadowsocks-rust 客户端，vless 用手写的裸 TCP 请求）。
//! 两台「设备」靠双栈监听分别从 127.0.0.1 与 ::1 连进来。

use std::net::SocketAddr;
use std::time::Duration;

use pdnd_node::{InboundConfig, Kernel, User};
use serde_json::json;
use shadowsocks::ProxyClientStream;
use shadowsocks::config::{ServerConfig, ServerType};
use shadowsocks::context::Context;
use shadowsocks::crypto::CipherKind;
use shadowsocks::net::TcpStream as SsTcp;
use shadowsocks::relay::socks5::Address;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::{TcpListener, TcpStream};

use super::*;

const T: Duration = Duration::from_secs(5);
const IPSK: [u8; 16] = [5u8; 16];
const U1: &str = "5f8c6a2e-3b1d-4c7a-9e2f-0a1b2c3d4e5f";
const V4: [u8; 4] = [127, 0, 0, 1];

fn free_port() -> u16 {
    crate::free_test_port()
}

fn ss_inbound(port: u16) -> InboundConfig {
    let b64 = |v: &[u8]| base64::Engine::encode(&base64::engine::general_purpose::STANDARD, v);
    InboundConfig {
        tag: "lim".into(),
        listen: String::new(),
        protocol: "shadowsocks".into(),
        port,
        raw: json!({"method": "2022-blake3-aes-128-gcm", "password": b64(&IPSK)})
            .as_object()
            .unwrap()
            .clone(),
    }
}

fn limited(devices: u32, conns: u32) -> User {
    User {
        id: 1,
        uuid: U1.into(),
        device_limit: devices,
        conn_limit: conns,
        ..User::default()
    }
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

fn ss_cfg(server: SocketAddr) -> ServerConfig {
    let b64 = |v: &[u8]| base64::Engine::encode(&base64::engine::general_purpose::STANDARD, v);
    let upsk = ss2022::crypto_user_psk(U1, IPSK.len());
    ServerConfig::new(
        server,
        format!("{}:{}", b64(&IPSK), b64(&upsk)),
        CipherKind::AEAD2022_BLAKE3_AES_128_GCM,
    )
    .unwrap()
}

/// 经 ss2022 连上回显并来回一个字节；被拒（连接被关）返回 None。连接留着占名额。
async fn ss_hold(server: SocketAddr, target: SocketAddr) -> Option<ProxyClientStream<SsTcp>> {
    let ctx = Context::new_shared(ServerType::Local);
    let mut s = ProxyClientStream::connect(ctx, &ss_cfg(server), Address::SocketAddress(target))
        .await
        .ok()?;
    s.write_all(b"x").await.ok()?;
    let mut b = [0u8; 1];
    tokio::time::timeout(T, s.read_exact(&mut b))
        .await
        .ok()?
        .ok()?;
    Some(s)
}

/// 等服务端那头收尾（守卫在连接任务结束时释放）。
async fn settle() {
    tokio::time::sleep(Duration::from_millis(200)).await;
}

#[tokio::test(flavor = "multi_thread")]
async fn ss_device_limit() {
    set_block_private_destinations(false);
    let mut k = NativeKernel::new();
    let port = free_port();
    k.apply_inbound_with_users(&ss_inbound(port), &[limited(1, 0)])
        .unwrap();
    let (a, b) = (
        SocketAddr::from((V4, port)),
        SocketAddr::from((std::net::Ipv6Addr::LOCALHOST, port)),
    );
    let e = echo().await;
    let a1 = ss_hold(a, e).await.expect("第一台");
    // 同一设备再开一条照放；第二台被拒
    let a2 = ss_hold(a, e).await.expect("同一设备第二条");
    assert!(ss_hold(b, e).await.is_none(), "第二台应被拒");
    // 关一条不腾名额
    drop(a1);
    settle().await;
    assert!(ss_hold(b, e).await.is_none());
    // 全关才腾
    drop(a2);
    settle().await;
    let b1 = ss_hold(b, e).await.expect("腾出后第二台能连");
    assert_eq!(k.online_ips("lim")[&1], vec!["::/64"]);
    // 名单原地调高上限：不断线、立即放宽
    k.upsert_users("lim", &[limited(2, 0)]).unwrap();
    let a3 = ss_hold(a, e).await.expect("上限调到 2");
    drop((a3, b1));
}

#[tokio::test(flavor = "multi_thread")]
async fn ss_conn_limit() {
    set_block_private_destinations(false);
    let mut k = NativeKernel::new();
    let port = free_port();
    k.apply_inbound_with_users(&ss_inbound(port), &[limited(0, 2)])
        .unwrap();
    let a = SocketAddr::from((V4, port));
    let e = echo().await;
    let c1 = ss_hold(a, e).await.unwrap();
    let c2 = ss_hold(a, e).await.unwrap();
    assert!(ss_hold(a, e).await.is_none(), "第三条应被拒");
    drop(c1);
    settle().await;
    let c3 = ss_hold(a, e).await.expect("还回一条后能连");
    assert!(ss_hold(a, e).await.is_none());
    k.upsert_users("lim", &[limited(0, 3)]).unwrap();
    let c4 = ss_hold(a, e).await.expect("上限调到 3");
    // 删人后名额全部归还（连接被踢）
    k.del_users("lim", &[U1.to_owned()]).unwrap();
    settle().await;
    k.add_users("lim", &[limited(0, 1)]).unwrap();
    let c5 = ss_hold(a, e).await.expect("被踢的连接已还名额");
    drop((c2, c3, c4, c5));
}

/// 手写的 vless 裸 TCP 请求（cmd=TCP，IPv4 目标），成功时读到响应头与回显。
async fn vless_hold(server: SocketAddr, target: SocketAddr) -> Option<TcpStream> {
    let mut s = TcpStream::connect(server).await.ok()?;
    let SocketAddr::V4(t) = target else {
        unreachable!()
    };
    let mut req = vec![0u8];
    req.extend_from_slice(&vless::parse_uuid(U1).unwrap());
    req.extend_from_slice(&[0, 1]);
    req.extend_from_slice(&t.port().to_be_bytes());
    req.push(1);
    req.extend_from_slice(&t.ip().octets());
    req.push(b'x');
    s.write_all(&req).await.ok()?;
    let mut b = [0u8; 3];
    tokio::time::timeout(T, s.read_exact(&mut b))
        .await
        .ok()?
        .ok()?;
    (b == [0, 0, b'x']).then_some(s)
}

#[tokio::test(flavor = "multi_thread")]
async fn vless_device_and_conn_limit() {
    set_block_private_destinations(false);
    let mut k = NativeKernel::new();
    let port = free_port();
    let cfg = InboundConfig {
        tag: "lim".into(),
        listen: String::new(),
        protocol: "vless".into(),
        port,
        raw: json!({}).as_object().unwrap().clone(),
    };
    k.apply_inbound_with_users(&cfg, &[limited(1, 2)]).unwrap();
    let (a, b) = (
        SocketAddr::from((V4, port)),
        SocketAddr::from((std::net::Ipv6Addr::LOCALHOST, port)),
    );
    let e = echo().await;
    let c1 = vless_hold(a, e).await.expect("第一条");
    assert!(vless_hold(b, e).await.is_none(), "第二台应被拒");
    let c2 = vless_hold(a, e).await.expect("同设备第二条");
    assert!(vless_hold(a, e).await.is_none(), "第三条超连接数");
    drop(c1);
    settle().await;
    let c3 = vless_hold(a, e).await.expect("还回一条后能连");
    drop((c2, c3));
    settle().await;
    let d = vless_hold(b, e).await.expect("全关后第二台能连");
    drop(d);
}

/// UDP 会话也占连接数名额，且与 TCP 共用：上限 1 时，会话占着，第二个会话与 TCP 连接都被拒。
#[tokio::test(flavor = "multi_thread")]
async fn ss_udp_session_counts() {
    use shadowsocks::relay::udprelay::ProxySocket;
    use shadowsocks::relay::udprelay::options::UdpSocketControlData;
    use shadowsocks::relay::udprelay::proxy_socket::UdpSocketType;
    set_block_private_destinations(false);
    let mut k = NativeKernel::new();
    let port = free_port();
    // 只听 IPv4：Windows 上双栈 UDP 监听回 IPv4 客户端的包收不到（测试环境问题，同 tests.rs）
    let mut cfg = ss_inbound(port);
    cfg.listen = "127.0.0.1".into();
    k.apply_inbound_with_users(&cfg, &[limited(0, 1)]).unwrap();
    let us = tokio::net::UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let echo_u = us.local_addr().unwrap();
    tokio::spawn(async move {
        let mut buf = vec![0u8; 2048];
        while let Ok((n, from)) = us.recv_from(&mut buf).await {
            let _ = us.send_to(&buf[..n], from).await;
        }
    });
    let server = SocketAddr::from((V4, port));
    let raw = tokio::net::UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let sock = ProxySocket::from_socket(
        UdpSocketType::Client,
        Context::new_shared(ServerType::Local),
        &ss_cfg(server),
        shadowsocks::net::UdpSocket::from(raw),
    );
    let target = Address::SocketAddress(echo_u);
    let send = |sid: u64| {
        let mut c = UdpSocketControlData::default();
        c.client_session_id = sid;
        c.packet_id = 0;
        c
    };
    let mut buf = vec![0u8; 2048];
    sock.send_to_with_ctrl(server, &target, &send(1), b"one")
        .await
        .unwrap();
    let (n, ..) = tokio::time::timeout(T, sock.recv_from(&mut buf))
        .await
        .unwrap()
        .unwrap();
    assert_eq!(&buf[..n], b"one");
    sock.send_to_with_ctrl(server, &target, &send(2), b"two")
        .await
        .unwrap();
    assert!(
        tokio::time::timeout(Duration::from_millis(300), sock.recv_from(&mut buf))
            .await
            .is_err(),
        "第二个会话应被拒"
    );
    assert!(
        ss_hold(server, echo().await).await.is_none(),
        "TCP 与 UDP 共用名额"
    );
}

/// 连接数名额按面板作用域共用（同 Go conn_quota：同一面板的各入站一份，用户同时连同机几个节点也只有一份）：
/// 同一面板的 ss2022 与 vless 两个入站合计到上限后两边都拒；别的面板（标签前缀不同）另算一份；还回一条后恢复。
#[tokio::test(flavor = "multi_thread")]
async fn conn_limit_shared_across_inbounds() {
    set_block_private_destinations(false);
    let mut k = NativeKernel::new();
    let (p1, p2, p3) = (free_port(), free_port(), free_port());
    let mut ss1 = ss_inbound(p1);
    ss1.tag = "n1".into();
    let vl = InboundConfig {
        tag: "n2".into(),
        listen: String::new(),
        protocol: "vless".into(),
        port: p2,
        raw: json!({}).as_object().unwrap().clone(),
    };
    let mut ss3 = ss_inbound(p3);
    ss3.tag = "0123abcd/n3".into();
    for c in [&ss1, &vl, &ss3] {
        k.apply_inbound_with_users(c, &[limited(0, 2)]).unwrap();
    }
    let (a1, a2, a3) = (
        SocketAddr::from((V4, p1)),
        SocketAddr::from((V4, p2)),
        SocketAddr::from((V4, p3)),
    );
    let e = echo().await;
    let c1 = ss_hold(a1, e).await.expect("n1 第一条");
    let c2 = vless_hold(a2, e).await.expect("n2 第一条");
    assert!(ss_hold(a1, e).await.is_none(), "同面板合计已满，n1 应拒");
    assert!(vless_hold(a2, e).await.is_none(), "同面板合计已满，n2 应拒");
    // 别的面板另算
    let o1 = ss_hold(a3, e).await.expect("别的面板不受影响");
    let o2 = ss_hold(a3, e).await.expect("别的面板第二条");
    assert!(ss_hold(a3, e).await.is_none(), "别的面板自己也到上限");
    drop(c1);
    settle().await;
    let c3 = vless_hold(a2, e).await.expect("n1 还回一条后 n2 能连");
    drop((c2, c3, o1, o2));
}
