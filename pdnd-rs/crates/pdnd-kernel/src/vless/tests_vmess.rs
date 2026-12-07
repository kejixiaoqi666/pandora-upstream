//! VMess 入站接线用例：各加密 / 选项的 TCP 转发、TLS 与 ws 承载、UDP 一块一包、
//! 认证失败与重放排空（不回字节、不先断）、不支持的选项立即断开、配置口径同 Go 版 `vmess.go` Validate。

use std::net::SocketAddr;

use serde_json::json;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::net::{TcpStream, UdpSocket};

use super::vmess::{
    self, Body, OPT_CHUNK, OPT_MASK, OPT_PADDING, SEC_AES128, SEC_CHACHA, SEC_NONE, SEC_ZERO,
};
use super::vmess_body::client::Client;
use crate::tests_transport::{T, U1, WsLike, echo, self_tls, start_proto};

fn uuid() -> [u8; 16] {
    super::parse_uuid(U1).unwrap()
}

fn addr(to: SocketAddr) -> Vec<u8> {
    let SocketAddr::V4(v4) = to else {
        panic!("测试只用 IPv4")
    };
    let mut a = v4.port().to_be_bytes().to_vec();
    a.push(1);
    a.extend_from_slice(&v4.ip().octets());
    a
}

/// 请求头密文 + 客户端 body 编解码器。
fn request(uuid: &[u8; 16], sec: u8, opt: u8, cmd: u8, to: &[u8]) -> (Vec<u8>, Client) {
    let (key, iv): ([u8; 16], [u8; 16]) = (rand::random(), rand::random());
    let h = vmess::client::header(uuid, vmess::client::now(), key, iv, 0x42, opt, sec, cmd, to);
    let b = Body {
        key,
        iv,
        resp_v: 0x42,
        option: opt,
        security: sec,
    };
    (h, Client::new(&b, cmd == 2))
}

/// 读到客户端解出至少 `n` 字节明文。
async fn read_plain<S: AsyncRead + Unpin>(s: &mut S, cl: &mut Client, n: usize) -> Vec<u8> {
    let mut got = Vec::new();
    let mut buf = vec![0u8; 65536];
    while got.len() < n {
        let k = tokio::time::timeout(T, s.read(&mut buf))
            .await
            .expect("读超时")
            .unwrap();
        assert!(k > 0, "对端提前关闭，已收 {got:?}");
        got.extend(cl.feed(&buf[..k]).0);
    }
    got
}

async fn roundtrip<S: AsyncRead + AsyncWrite + Unpin>(s: &mut S, sec: u8, opt: u8, to: SocketAddr) {
    let (mut h, mut cl) = request(&uuid(), sec, opt, 1, &addr(to));
    h.extend(cl.encode(b"hello"));
    s.write_all(&h).await.unwrap();
    assert_eq!(
        read_plain(s, &mut cl, 5).await,
        b"hello",
        "sec {sec} opt {opt}"
    );
    let big = vec![0x33u8; 50_000];
    let mut up = Vec::new();
    for c in big.chunks(8000) {
        up.extend(cl.encode(c));
    }
    s.write_all(&up).await.unwrap();
    assert_eq!(read_plain(s, &mut cl, big.len()).await, big);
}

#[tokio::test(flavor = "multi_thread")]
async fn vmess_tcp_all_ciphers() {
    let e = echo().await;
    let (_k, a) = start_proto("vmess", json!({"security": "auto"}));
    for (sec, opt) in [
        (SEC_AES128, OPT_CHUNK),
        (SEC_AES128, OPT_CHUNK | OPT_MASK | OPT_PADDING),
        (SEC_CHACHA, OPT_CHUNK | OPT_MASK | OPT_PADDING),
        (SEC_NONE, OPT_CHUNK | OPT_MASK),
        (SEC_ZERO, 0),
    ] {
        let mut s = TcpStream::connect(a).await.unwrap();
        roundtrip(&mut s, sec, opt, e).await;
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn vmess_tls_and_ws() {
    let e = echo().await;
    let (_k, a) = start_proto("vmess", self_tls(json!({})));
    let mut s = crate::tests_tls::connect(a, &[b"http/1.1"]).await;
    roundtrip(&mut s, SEC_AES128, OPT_CHUNK | OPT_MASK, e).await;

    let (_k2, a) = start_proto("vmess", json!({"network": "ws", "path": "/vm"}));
    let tcp = TcpStream::connect(a).await.unwrap();
    let mut ws = tokio_tungstenite::client_async("ws://x.test/vm", tcp)
        .await
        .unwrap()
        .0;
    let (mut h, mut cl) = request(
        &uuid(),
        SEC_CHACHA,
        OPT_CHUNK | OPT_MASK | OPT_PADDING,
        1,
        &addr(e),
    );
    h.extend(cl.encode(b"over-ws"));
    WsLike::send_bin(&mut ws, h).await;
    let mut got = Vec::new();
    while got.len() < 7 {
        got.extend(cl.feed(&WsLike::recv_bin(&mut ws).await).0);
    }
    assert_eq!(got, b"over-ws");
}

#[tokio::test(flavor = "multi_thread")]
async fn vmess_udp_chunk_per_packet() {
    crate::set_block_private_destinations(false);
    let u = UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let ua = u.local_addr().unwrap();
    tokio::spawn(async move {
        let mut b = [0u8; 2048];
        while let Ok((n, from)) = u.recv_from(&mut b).await {
            let _ = u.send_to(&b[..n], from).await;
        }
    });
    let (_k, a) = start_proto("vmess", json!({}));
    let mut s = TcpStream::connect(a).await.unwrap();
    let (mut h, mut cl) = request(
        &uuid(),
        SEC_AES128,
        OPT_CHUNK | OPT_MASK | OPT_PADDING,
        2,
        &addr(ua),
    );
    h.extend(cl.encode(b"ping-1"));
    s.write_all(&h).await.unwrap();
    // 客户端解码器在 packet 模式下给出 `u16 长度 | 数据`
    assert_eq!(read_plain(&mut s, &mut cl, 8).await, b"\x00\x06ping-1");
    s.write_all(&cl.encode(b"ping-two")).await.unwrap();
    assert_eq!(read_plain(&mut s, &mut cl, 10).await, b"\x00\x08ping-two");
}

/// 1 秒内既没收到字节也没被关：连接在排空。
async fn assert_draining(s: &mut TcpStream) {
    let mut b = [0u8; 16];
    let r = tokio::time::timeout(std::time::Duration::from_secs(1), s.read(&mut b)).await;
    assert!(r.is_err(), "应排空（不回字节、不断开），实际 {r:?}");
}

#[tokio::test(flavor = "multi_thread")]
async fn vmess_auth_fail_and_replay_drain() {
    let e = echo().await;
    let (_k, a) = start_proto("vmess", json!({}));
    // 不在册的 UUID
    let mut s = TcpStream::connect(a).await.unwrap();
    let (h, _) = request(&[9; 16], SEC_AES128, OPT_CHUNK, 1, &addr(e));
    s.write_all(&h).await.unwrap();
    assert_draining(&mut s).await;
    // 乱码
    let mut s = TcpStream::connect(a).await.unwrap();
    s.write_all(&[0x16; 80]).await.unwrap();
    assert_draining(&mut s).await;
    // 同一请求头发两次：第二次是重放
    let (h, _) = request(&uuid(), SEC_AES128, OPT_CHUNK, 1, &addr(e));
    let mut s1 = TcpStream::connect(a).await.unwrap();
    s1.write_all(&h).await.unwrap();
    let mut b = [0u8; 8];
    tokio::time::timeout(T, s1.read_exact(&mut b))
        .await
        .unwrap()
        .unwrap();
    let mut s2 = TcpStream::connect(a).await.unwrap();
    s2.write_all(&h).await.unwrap();
    assert_draining(&mut s2).await;
    // 已认证但选项不支持（AES 不分块）：立即断开
    let mut s3 = TcpStream::connect(a).await.unwrap();
    let (h, _) = request(&uuid(), SEC_AES128, 0, 1, &addr(e));
    s3.write_all(&h).await.unwrap();
    let r = tokio::time::timeout(T, s3.read(&mut b)).await.unwrap();
    assert!(matches!(r, Ok(0) | Err(_)), "{r:?}");
}

#[test]
fn vmess_config_rules() {
    let e = |raw: serde_json::Value| {
        super::parse_vmess_spec(raw.as_object().unwrap())
            .err()
            .unwrap_or_default()
    };
    assert!(e(json!({"security": "aes-256-gcm"})).contains("unsupported"));
    assert!(e(json!({"alterId": 4})).contains("alterId"));
    assert!(e(json!({"alterId": "0", "security": "zero"})).is_empty());
    assert!(e(json!({"network": "quic"})).contains("quic"));
    // security 是 VMess 加密名，不是 TLS：reality 不收
    assert!(e(json!({"security": "reality"})).contains("unsupported"));
    let x = super::parse_vmess_spec(
        json!({"network": "xhttp", "path": "/x"})
            .as_object()
            .unwrap(),
    )
    .unwrap();
    assert!(x.reality.is_none() && x.fallback.is_none() && x.proto == super::Proto::Vmess);
}

/// sing-mux：目标是复用地址时，先回 VMess 响应头，再在 body 里跑 smux 会话。
#[tokio::test(flavor = "multi_thread")]
async fn vmess_singmux_smux() {
    let e = echo().await;
    let (_k, a) = start_proto("vmess", json!({}));
    let host = b"sp.mux.sing-box.arpa";
    let mut to = 444u16.to_be_bytes().to_vec();
    to.push(2);
    to.push(u8::try_from(host.len()).unwrap());
    to.extend_from_slice(host);
    let (mut h, mut cl) = request(&uuid(), SEC_AES128, OPT_CHUNK, 1, &to);
    // 会话请求头（版本 0、smux）+ 开流 + 带子流请求头的首包
    let frame = |cmd: u8, data: &[u8]| {
        let mut f = vec![1, cmd];
        f.extend_from_slice(&u16::try_from(data.len()).unwrap().to_le_bytes());
        f.extend_from_slice(&3u32.to_le_bytes());
        f.extend_from_slice(data);
        f
    };
    let mut first = vec![0u8, 0];
    crate::target::Target::write_addr(e, &mut first);
    first.extend_from_slice(b"hello");
    let mut mux = vec![0u8, 0];
    mux.extend(frame(0, &[]));
    mux.extend(frame(2, &first));
    h.extend(cl.encode(&mux));
    let mut s = TcpStream::connect(a).await.unwrap();
    s.write_all(&h).await.unwrap();
    let mut want = frame(2, b"\0hello");
    assert_eq!(read_plain(&mut s, &mut cl, want.len()).await, want);
    s.write_all(&cl.encode(&frame(1, &[]))).await.unwrap();
    want = frame(1, &[]);
    assert_eq!(read_plain(&mut s, &mut cl, want.len()).await, want);
}
