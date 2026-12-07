//! sing-mux 接线用例：手写的 smux / yamux 客户端帧与 hyper 的 HTTP/2 客户端，
//! 经 vless / trojan / shadowsocks 入站进复用会话，再转到本机回显服务。

use std::net::SocketAddr;
use std::time::Duration;

use bytes::Bytes;
use http_body_util::Empty;
use hyper_util::rt::{TokioExecutor, TokioIo};
use pdnd_node::{InboundConfig, Kernel, User};
use serde_json::json;
use shadowsocks::ProxyClientStream;
use shadowsocks::config::{ServerConfig, ServerType};
use shadowsocks::context::Context;
use shadowsocks::crypto::CipherKind;
use shadowsocks::relay::socks5::Address;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::net::{TcpStream, UdpSocket};

use super::{smux, yamux};
use crate::target::Target;
use crate::tests_transport::{T, U1, echo, start_proto};
use crate::{NativeKernel, free_test_port, ss2022, vless};

/// 外层流上的客户端：开了填充时前 16 次读写按填充记录收发。
struct Cl<S> {
    s: S,
    pad: bool,
    wn: usize,
    rn: usize,
    rbuf: Vec<u8>,
}

impl<S: AsyncRead + AsyncWrite + Unpin> Cl<S> {
    /// 发会话请求头并返回客户端。
    async fn open(mut s: S, proto: u8, pad: bool) -> Self {
        let head = if pad {
            let mut h = vec![1, proto, 1, 0, 9];
            h.extend_from_slice(&[0xaa; 9]);
            h
        } else {
            vec![0, proto]
        };
        s.write_all(&head).await.unwrap();
        Self {
            s,
            pad,
            wn: 0,
            rn: 0,
            rbuf: Vec::new(),
        }
    }

    async fn send(&mut self, d: &[u8]) {
        if self.pad && self.wn < 16 {
            self.wn += 1;
            let mut rec = u16::try_from(d.len()).unwrap().to_be_bytes().to_vec();
            rec.extend_from_slice(&300u16.to_be_bytes());
            rec.extend_from_slice(d);
            rec.extend_from_slice(&[0x55; 300]);
            self.s.write_all(&rec).await.unwrap();
        } else {
            self.s.write_all(d).await.unwrap();
        }
    }

    /// 读满 n 字节；对端关了返回 None。
    async fn try_recv(&mut self, n: usize) -> Option<Vec<u8>> {
        let fill = async {
            while self.rbuf.len() < n {
                if self.pad && self.rn < 16 {
                    self.rn += 1;
                    let mut h = [0u8; 4];
                    self.s.read_exact(&mut h).await.ok()?;
                    let len = usize::from(u16::from_be_bytes([h[0], h[1]]));
                    let pad = usize::from(u16::from_be_bytes([h[2], h[3]]));
                    let mut d = vec![0u8; len + pad];
                    self.s.read_exact(&mut d).await.ok()?;
                    self.rbuf.extend_from_slice(&d[..len]);
                } else {
                    let mut b = vec![0u8; 65536];
                    let k = self.s.read(&mut b).await.ok()?;
                    if k == 0 {
                        return None;
                    }
                    self.rbuf.extend_from_slice(&b[..k]);
                }
            }
            Some(())
        };
        tokio::time::timeout(T, fill).await.expect("读超时")?;
        Some(self.rbuf.drain(..n).collect())
    }

    async fn recv(&mut self, n: usize) -> Vec<u8> {
        self.try_recv(n).await.expect("对端提前关闭")
    }

    /// 读一帧 smux：`(命令, 流号, 数据)`。
    async fn smux_frame(&mut self) -> (u8, u32, Vec<u8>) {
        let h = self.recv(8).await;
        assert_eq!(h[0], 1, "smux 版本");
        let len = usize::from(u16::from_le_bytes([h[2], h[3]]));
        let sid = u32::from_le_bytes([h[4], h[5], h[6], h[7]]);
        (h[1], sid, self.recv(len).await)
    }

    /// 收某条 smux 流的数据到 n 字节；中途见到关流就停。
    async fn smux_data(&mut self, sid: u32, n: usize) -> Vec<u8> {
        let mut got = Vec::new();
        while got.len() < n {
            let (cmd, s, d) = self.smux_frame().await;
            assert_eq!(s, sid);
            if cmd == 1 {
                break;
            }
            assert_eq!(cmd, 2);
            got.extend(d);
        }
        got
    }

    /// 读一帧 yamux：`(类型, 标志, 流号, 长度字段, 数据)`。
    async fn yamux_frame(&mut self) -> (u8, u16, u32, u32, Vec<u8>) {
        let h = self.recv(12).await;
        assert_eq!(h[0], 0, "yamux 版本");
        let flags = u16::from_be_bytes([h[2], h[3]]);
        let sid = u32::from_be_bytes([h[4], h[5], h[6], h[7]]);
        let len = u32::from_be_bytes([h[8], h[9], h[10], h[11]]);
        let d = if h[1] == 0 {
            self.recv(len as usize).await
        } else {
            Vec::new()
        };
        (h[1], flags, sid, len, d)
    }
}

/// 子流请求头：`标志 | SOCKS 地址`。
fn open_to(flags: u16, to: SocketAddr) -> Vec<u8> {
    let mut v = flags.to_be_bytes().to_vec();
    Target::write_addr(to, &mut v);
    v
}

fn open_domain(flags: u16, host: &str, port: u16) -> Vec<u8> {
    let mut v = flags.to_be_bytes().to_vec();
    v.push(3);
    v.push(u8::try_from(host.len()).unwrap());
    v.extend_from_slice(host.as_bytes());
    v.extend_from_slice(&port.to_be_bytes());
    v
}

/// VLESS 请求头，目标是复用地址；读掉两字节响应头。
async fn vless_outer(a: SocketAddr) -> TcpStream {
    let mut r = vec![0u8];
    r.extend_from_slice(&vless::parse_uuid(U1).unwrap());
    r.extend_from_slice(&[0, 1]);
    r.extend_from_slice(&super::PORT.to_be_bytes());
    r.push(2);
    r.push(u8::try_from(super::HOST.len()).unwrap());
    r.extend_from_slice(super::HOST.as_bytes());
    let mut s = TcpStream::connect(a).await.unwrap();
    s.write_all(&r).await.unwrap();
    let mut h = [0u8; 2];
    tokio::time::timeout(T, s.read_exact(&mut h))
        .await
        .expect("读超时")
        .unwrap();
    assert_eq!(h, [0, 0]);
    s
}

async fn trojan_outer(a: SocketAddr) -> TcpStream {
    use sha2::Digest;
    let mut r: Vec<u8> = sha2::Sha224::digest(U1.as_bytes())
        .iter()
        .flat_map(|b| format!("{b:02x}").into_bytes())
        .collect();
    r.extend_from_slice(b"\r\n\x01");
    r.extend_from_slice(&open_domain(0, super::HOST, super::PORT)[2..]);
    r.extend_from_slice(b"\r\n");
    let mut s = TcpStream::connect(a).await.unwrap();
    s.write_all(&r).await.unwrap();
    s
}

/// 起一个入站（端口的 TCP 与 UDP 都可绑），用户 1 的连接数上限为 `conns`。
fn start_on(protocol: &str, raw: serde_json::Value, conns: u32) -> (NativeKernel, SocketAddr) {
    let port = free_test_port();
    let mut k = NativeKernel::new();
    let cfg = InboundConfig {
        tag: "tr".into(),
        listen: "127.0.0.1".into(),
        protocol: protocol.into(),
        port,
        raw: raw.as_object().unwrap().clone(),
    };
    let u = User {
        id: 1,
        uuid: U1.into(),
        conn_limit: conns,
        ..User::default()
    };
    k.apply_inbound_with_users(&cfg, &[u]).unwrap();
    (k, SocketAddr::from(([127, 0, 0, 1], port)))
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

/// 一条 smux 流：开流、带请求头发首包、收回显，再来回一大段，最后关流。
async fn smux_echo<S: AsyncRead + AsyncWrite + Unpin>(cl: &mut Cl<S>, sid: u32, e: SocketAddr) {
    cl.send(&smux::frame(0, sid, &[])).await;
    let mut first = open_to(0, e);
    first.extend_from_slice(b"hello");
    cl.send(&smux::frame(2, sid, &first)).await;
    assert_eq!(cl.smux_data(sid, 6).await, b"\0hello");
    let big = vec![0x5au8; 50_000];
    for c in big.chunks(16_000) {
        cl.send(&smux::frame(2, sid, c)).await;
    }
    assert_eq!(cl.smux_data(sid, big.len()).await, big);
    cl.send(&smux::frame(1, sid, &[])).await;
    assert_eq!(cl.smux_frame().await, (1, sid, Vec::new()));
}

#[tokio::test(flavor = "multi_thread")]
async fn smux_tcp_with_and_without_padding() {
    let e = echo().await;
    let (mut k, a) = start_proto("vless", json!({}));
    for pad in [false, true] {
        let mut cl = Cl::open(vless_outer(a).await, 0, pad).await;
        smux_echo(&mut cl, 3, e).await;
        // 同一会话再开一条
        smux_echo(&mut cl, 5, e).await;
    }
    tokio::time::sleep(Duration::from_millis(200)).await;
    // 只记负载：请求头、状态字节、帧头与填充都不算
    let t = k.get_traffic("tr").unwrap();
    assert_eq!((t[0].id, t[0].upload, t[0].download), (1, 200_020, 200_020));
}

#[tokio::test(flavor = "multi_thread")]
async fn yamux_tcp_windows_ping_and_padding() {
    let e = echo().await;
    let (_k, a) = start_proto("vless", json!({}));
    for pad in [false, true] {
        let mut cl = Cl::open(vless_outer(a).await, 1, pad).await;
        cl.send(&yamux::header(2, 1, 0, 77)).await;
        assert_eq!(cl.yamux_frame().await, (2, 2, 0, 77, Vec::new()));
        cl.send(&yamux::header(1, 1, 1, 0)).await;
        assert_eq!(cl.yamux_frame().await, (1, 2, 1, 0, Vec::new()));
        let mut first = open_to(0, e);
        first.extend_from_slice(b"hello");
        let mut f = yamux::header(0, 0, 1, u32::try_from(first.len()).unwrap());
        f.extend_from_slice(&first);
        cl.send(&f).await;
        // 先 200 KiB 再 150 KiB：第二轮要靠双方的窗口更新才发得完
        let mut credit = 256 * 1024 - first.len();
        let mut got = Vec::new();
        for round in 0..2u8 {
            let big = vec![round + 1; if round == 0 { 200 } else { 150 } * 1024];
            assert!(credit >= big.len(), "服务端没按时给窗口：{credit}");
            credit -= big.len();
            for c in big.chunks(16 * 1024) {
                let mut f = yamux::header(0, 0, 1, u32::try_from(c.len()).unwrap());
                f.extend_from_slice(c);
                cl.send(&f).await;
            }
            let want = if round == 0 { 6 + big.len() } else { big.len() };
            while got.len() < want {
                let (typ, flags, sid, len, d) = cl.yamux_frame().await;
                assert_eq!((flags, sid), (0, 1));
                match typ {
                    0 => got.extend(d),
                    1 => credit += len as usize,
                    _ => panic!("意外的帧类型 {typ}"),
                }
            }
            if round == 0 {
                assert_eq!(&got[..6], b"\0hello");
                assert_eq!(&got[6..], &big[..]);
                cl.send(&yamux::header(1, 0, 1, 200 * 1024)).await;
            } else {
                assert_eq!(got, big);
            }
            got.clear();
        }
        // 客户端关流，服务端跟着关
        cl.send(&yamux::header(1, 4, 1, 0)).await;
        loop {
            let (typ, flags, sid, ..) = cl.yamux_frame().await;
            if typ == 1 && flags & 4 != 0 {
                assert_eq!(sid, 1);
                break;
            }
        }
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn h2mux_tcp() {
    let e = echo().await;
    let (mut k, a) = start_proto("vless", json!({}));
    let mut s = vless_outer(a).await;
    s.write_all(&[0, 2]).await.unwrap();
    let (mut tx, conn) =
        hyper::client::conn::http2::handshake(TokioExecutor::new(), TokioIo::new(s))
            .await
            .unwrap();
    tokio::spawn(conn);
    for i in 0..2u8 {
        let req = http::Request::builder()
            .method(http::Method::CONNECT)
            .uri("localhost:443")
            .body(Empty::<Bytes>::new())
            .unwrap();
        let resp = tokio::time::timeout(T, tx.send_request(req))
            .await
            .unwrap()
            .unwrap();
        assert_eq!(resp.status(), 200);
        let mut up = TokioIo::new(hyper::upgrade::on(resp).await.unwrap());
        let mut first = open_to(0, e);
        first.extend_from_slice(b"hello");
        up.write_all(&first).await.unwrap();
        let big = vec![i; 100_000];
        up.write_all(&big).await.unwrap();
        let mut back = vec![0u8; 6 + big.len()];
        tokio::time::timeout(T, up.read_exact(&mut back))
            .await
            .expect("读超时")
            .unwrap();
        assert_eq!(&back[..6], b"\0hello");
        assert_eq!(&back[6..], &big[..]);
    }
    // 不是 CONNECT 的请求不开子流
    let req = http::Request::get("http://localhost/")
        .body(Empty::<Bytes>::new())
        .unwrap();
    let resp = tokio::time::timeout(T, tx.send_request(req))
        .await
        .unwrap()
        .unwrap();
    assert_eq!(resp.status(), 405);
    tokio::time::sleep(Duration::from_millis(200)).await;
    let t = k.get_traffic("tr").unwrap();
    assert_eq!((t[0].upload, t[0].download), (200_010, 200_010));
}

/// 读 `状态 | 变长长度 | 原因`。
fn failure(d: &[u8]) -> String {
    assert_eq!(d[0], 1, "应是失败状态：{d:?}");
    assert!(d[1] < 0x80);
    assert_eq!(d.len(), 2 + usize::from(d[1]));
    String::from_utf8(d[2..].to_vec()).unwrap()
}

#[tokio::test(flavor = "multi_thread")]
async fn dial_failure_and_brutal_reply() {
    let _ = echo().await;
    let (_k, a) = start_proto("vless", json!({}));
    let mut cl = Cl::open(vless_outer(a).await, 0, false).await;
    // 没人监听的端口：回失败状态与原因，再关流
    let dead = SocketAddr::from(([127, 0, 0, 1], free_test_port()));
    cl.send(&smux::frame(0, 3, &[])).await;
    cl.send(&smux::frame(2, 3, &open_to(0, dead))).await;
    let d = cl.smux_data(3, usize::MAX).await;
    assert!(!failure(&d).is_empty());
    // TCP Brutal 协商：回「未启用」
    cl.send(&smux::frame(0, 5, &[])).await;
    let mut ask = open_domain(0, super::BRUTAL_HOST, 444);
    ask.extend_from_slice(&1_000_000u64.to_be_bytes());
    cl.send(&smux::frame(2, 5, &ask)).await;
    let d = cl.smux_data(5, usize::MAX).await;
    assert_eq!(&d[..2], &[0, 0]);
    assert_eq!(&d[3..], b"brutal is not enabled by the server");
    assert_eq!(usize::from(d[2]), d.len() - 3);
}

#[tokio::test(flavor = "multi_thread")]
async fn udp_streams_fixed_and_per_packet_address() {
    let _ = echo().await;
    let (eu, eu2) = (echo_udp().await, echo_udp().await);
    let (mut k, a) = start_proto("vless", json!({}));
    let mut cl = Cl::open(vless_outer(a).await, 0, false).await;
    // 目标固定：每包 `长度 | 数据`
    cl.send(&smux::frame(0, 3, &[])).await;
    let mut first = open_to(super::FLAG_UDP, eu);
    first.extend_from_slice(&[0, 3]);
    first.extend_from_slice(b"one");
    cl.send(&smux::frame(2, 3, &first)).await;
    assert_eq!(cl.smux_data(3, 6).await, b"\0\0\x03one");
    cl.send(&smux::frame(2, 3, b"\0\x05again")).await;
    assert_eq!(cl.smux_data(3, 7).await, b"\0\x05again");
    // 每包带地址：`SOCKS 地址 | 长度 | 数据`，回包带来源地址
    cl.send(&smux::frame(0, 5, &[])).await;
    cl.send(&smux::frame(
        2,
        5,
        &open_to(super::FLAG_UDP | super::FLAG_ADDR, eu),
    ))
    .await;
    let mut status = true;
    for (to, data) in [(eu, &b"two"[..]), (eu2, &b"three"[..])] {
        let mut pkt = Vec::new();
        Target::write_addr(to, &mut pkt);
        pkt.extend_from_slice(&u16::try_from(data.len()).unwrap().to_be_bytes());
        pkt.extend_from_slice(data);
        cl.send(&smux::frame(2, 5, &pkt)).await;
        let mut want = if status { vec![0u8] } else { Vec::new() };
        status = false;
        want.extend_from_slice(&pkt);
        assert_eq!(cl.smux_data(5, want.len()).await, want);
    }
    tokio::time::sleep(Duration::from_millis(100)).await;
    let t = k.get_traffic("tr").unwrap();
    assert_eq!((t[0].upload, t[0].download), (16, 16));
}

#[tokio::test(flavor = "multi_thread")]
async fn each_stream_takes_a_connection_slot() {
    let e = echo().await;
    let (_k, a) = start_on("vless", json!({}), 1);
    let mut cl = Cl::open(vless_outer(a).await, 0, false).await;
    let open = |sid: u32| {
        let mut first = open_to(0, e);
        first.extend_from_slice(b"hi");
        [smux::frame(0, sid, &[]), smux::frame(2, sid, &first)].concat()
    };
    cl.send(&open(3)).await;
    assert_eq!(cl.smux_data(3, 3).await, b"\0hi");
    // 名额被第一条占着：第二条回失败
    cl.send(&open(5)).await;
    assert_eq!(
        failure(&cl.smux_data(5, usize::MAX).await),
        "已达连接数上限"
    );
    // 第一条关掉后名额还回来
    cl.send(&smux::frame(1, 3, &[])).await;
    assert_eq!(cl.smux_frame().await, (1, 3, Vec::new()));
    tokio::time::sleep(Duration::from_millis(200)).await;
    cl.send(&open(7)).await;
    assert_eq!(cl.smux_data(7, 3).await, b"\0hi");
}

#[tokio::test(flavor = "multi_thread")]
async fn revoked_user_and_bad_requests_close_session() {
    let e = echo().await;
    let (mut k, a) = start_proto("vless", json!({}));
    let mut cl = Cl::open(vless_outer(a).await, 0, false).await;
    cl.send(&smux::frame(0, 3, &[])).await;
    let mut first = open_to(0, e);
    first.extend_from_slice(b"hi");
    cl.send(&smux::frame(2, 3, &first)).await;
    assert_eq!(cl.smux_data(3, 3).await, b"\0hi");
    k.del_users("tr", &[U1.to_string()]).unwrap();
    assert!(cl.try_recv(1).await.is_none(), "吊销后会话应断开");

    let (_k, a) = start_proto("vless", json!({}));
    // 版本、协议号不认识；smux 帧版本不对
    for head in [&[2u8, 0][..], &[0, 3], &[0, 0, 9, 0, 0, 0, 0, 0, 0, 0]] {
        let mut s = vless_outer(a).await;
        s.write_all(head).await.unwrap();
        let mut b = [0u8; 1];
        let n = tokio::time::timeout(T, s.read(&mut b))
            .await
            .expect("读超时");
        assert!(matches!(n, Ok(0) | Err(_)), "请求头 {head:?} 应断开");
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn trojan_and_shadowsocks_outer() {
    let e = echo().await;
    let (_k, a) = start_proto("trojan", json!({}));
    let mut cl = Cl::open(trojan_outer(a).await, 0, true).await;
    smux_echo(&mut cl, 3, e).await;

    let dest = Address::DomainNameAddress(super::HOST.into(), super::PORT);
    let b64 = |v: &[u8]| base64::Engine::encode(&base64::engine::general_purpose::STANDARD, v);
    let ipsk = [5u8; 16];
    let upsk = ss2022::crypto_user_psk(U1, ipsk.len());
    let cases = [
        (
            json!({"method": "aes-128-gcm"}),
            U1.to_string(),
            CipherKind::AES_128_GCM,
        ),
        (
            json!({"method": "2022-blake3-aes-128-gcm", "password": b64(&ipsk)}),
            format!("{}:{}", b64(&ipsk), b64(&upsk)),
            CipherKind::AEAD2022_BLAKE3_AES_128_GCM,
        ),
    ];
    for (raw, pw, kind) in cases {
        let (mut k, a) = start_on("shadowsocks", raw, 0);
        let cfg = ServerConfig::new(a, pw, kind).unwrap();
        let ctx = Context::new_shared(ServerType::Local);
        let s = ProxyClientStream::connect(ctx, &cfg, dest.clone())
            .await
            .unwrap();
        let mut cl = Cl::open(s, 0, false).await;
        smux_echo(&mut cl, 3, e).await;
        tokio::time::sleep(Duration::from_millis(200)).await;
        // 复用外层自己不计流量，只有子流的负载
        let t = k.get_traffic("tr").unwrap();
        assert_eq!((t[0].upload, t[0].download), (50_005, 50_005), "{kind:?}");
    }
}
