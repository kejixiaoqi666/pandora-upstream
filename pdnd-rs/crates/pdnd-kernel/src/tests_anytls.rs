//! anytls 入站接线用例：裸 TCP / TLS 上的认证、settings 协商、子流转发、SYNACK 成败、UoT、
//! 认证失败交回落、删人断整条会话；配置口径同 Go 版 `anytls.go` Validate。

use std::net::SocketAddr;

use serde_json::json;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::net::{TcpStream, UdpSocket};

use super::tests_transport::{T, U1, echo, self_tls, start_proto};
use super::vless::anytls_client as c;
use super::*;

fn addr(a: SocketAddr) -> Vec<u8> {
    let mut out = Vec::new();
    target::Target::write_addr(a, &mut out);
    out
}

fn domain(h: &str, port: u16) -> Vec<u8> {
    let mut out = vec![3, u8::try_from(h.len()).unwrap()];
    out.extend_from_slice(h.as_bytes());
    out.extend_from_slice(&port.to_be_bytes());
    out
}

/// 读一帧：(cmd, 流号, 数据)。
async fn read_frame<S: AsyncRead + Unpin>(s: &mut S) -> (u8, u32, Vec<u8>) {
    tokio::time::timeout(T, async {
        let mut h = [0u8; 7];
        s.read_exact(&mut h).await.unwrap();
        let len = usize::from(u16::from_be_bytes([h[5], h[6]]));
        let mut d = vec![0u8; len];
        s.read_exact(&mut d).await.unwrap();
        (h[0], u32::from_be_bytes([h[1], h[2], h[3], h[4]]), d)
    })
    .await
    .expect("读帧超时")
}

/// 读到指定流号的指定命令为止，返回其数据（途中的其他帧丢掉）。
async fn wait_for<S: AsyncRead + Unpin>(s: &mut S, cmd: u8, sid: u32) -> Vec<u8> {
    loop {
        let (c, id, d) = read_frame(s).await;
        if c == cmd && id == sid {
            return d;
        }
    }
}

/// 认证 + settings + 打开子流 1（目标 + 首包），同一次写出（同客户端的缓冲首写）。
fn open(password: &str, target: &[u8], data: &[u8]) -> Vec<u8> {
    let mut b = c::auth(password, 30);
    b.extend_from_slice(&c::settings());
    b.extend_from_slice(&c::frame(c::CMD_SYN, 1, &[]));
    let mut first = target.to_vec();
    first.extend_from_slice(data);
    b.extend_from_slice(&c::frame(c::CMD_PSH, 1, &first));
    b
}

async fn session_roundtrip<S: AsyncRead + AsyncWrite + Unpin>(s: &mut S, e: SocketAddr) {
    s.write_all(&open(U1, &addr(e), b"hello")).await.unwrap();
    // v2 客户端：先收 ServerSettings，拨号成功后 SYNACK 无数据，再是回显
    assert_eq!(wait_for(s, c::CMD_SERVER_SETTINGS, 0).await, b"v=2");
    assert!(wait_for(s, c::CMD_SYNACK, 1).await.is_empty());
    assert_eq!(wait_for(s, c::CMD_PSH, 1).await, b"hello");
    // 同一会话上再开一条
    let mut b = c::frame(c::CMD_SYN, 3, &[]);
    let mut first = addr(e);
    first.extend_from_slice(b"two");
    b.extend_from_slice(&c::frame(c::CMD_PSH, 3, &first));
    s.write_all(&b).await.unwrap();
    assert!(wait_for(s, c::CMD_SYNACK, 3).await.is_empty());
    assert_eq!(wait_for(s, c::CMD_PSH, 3).await, b"two");
    s.write_all(&c::frame(c::CMD_PSH, 1, b"again"))
        .await
        .unwrap();
    assert_eq!(wait_for(s, c::CMD_PSH, 1).await, b"again");
}

#[tokio::test(flavor = "multi_thread")]
async fn anytls_tcp_plain_and_tls() {
    let e = echo().await;
    let (_k, a) = start_proto("anytls", json!({}));
    let mut s = TcpStream::connect(a).await.unwrap();
    session_roundtrip(&mut s, e).await;
    let (_k2, a2) = start_proto("anytls", self_tls(json!({})));
    let mut t = super::tests_tls::connect(a2, &[b"h2", b"http/1.1"]).await;
    session_roundtrip(&mut t, e).await;
}

#[tokio::test(flavor = "multi_thread")]
async fn anytls_refused_stream_and_padding_update() {
    set_block_private_destinations(false);
    let dead = {
        let l = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        l.local_addr().unwrap()
    };
    let (_k, a) = start_proto("anytls", json!({"padding_scheme": ["stop=3", "0=10-20"]}));
    let mut s = TcpStream::connect(a).await.unwrap();
    s.write_all(&open(U1, &addr(dead), b"x")).await.unwrap();
    // 客户端带的是缺省方案的 md5：服务端下发自己的方案原文
    assert_eq!(
        wait_for(&mut s, c::CMD_UPDATE_PADDING, 0).await,
        b"stop=3\n0=10-20"
    );
    // 拨号失败：回中性的失败文字，随后 FIN；会话本身不断
    assert_eq!(
        wait_for(&mut s, c::CMD_SYNACK, 1).await,
        b"connection failed"
    );
    assert!(wait_for(&mut s, c::CMD_FIN, 1).await.is_empty());
    let e = echo().await;
    let mut b = c::frame(c::CMD_SYN, 2, &[]);
    let mut first = addr(e);
    first.extend_from_slice(b"ok");
    b.extend_from_slice(&c::frame(c::CMD_PSH, 2, &first));
    s.write_all(&b).await.unwrap();
    assert_eq!(wait_for(&mut s, c::CMD_PSH, 2).await, b"ok");
}

#[tokio::test(flavor = "multi_thread")]
async fn anytls_syn_before_settings_alerts() {
    let (_k, a) = start_proto("anytls", json!({}));
    let mut s = TcpStream::connect(a).await.unwrap();
    let mut b = c::auth(U1, 0);
    b.extend_from_slice(&c::frame(c::CMD_SYN, 1, &[]));
    s.write_all(&b).await.unwrap();
    let (cmd, _, d) = read_frame(&mut s).await;
    assert_eq!(
        (cmd, d.as_slice()),
        (5, &b"client did not send its settings"[..])
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn anytls_uot_v2() {
    set_block_private_destinations(false);
    let u = UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let ua = u.local_addr().unwrap();
    tokio::spawn(async move {
        let mut b = [0u8; 2048];
        while let Ok((n, from)) = u.recv_from(&mut b).await {
            let _ = u.send_to(&b[..n], from).await;
        }
    });
    let (_k, a) = start_proto("anytls", json!({}));
    let mut s = TcpStream::connect(a).await.unwrap();
    // UoT v2 connect：isConnect(1) | SOCKS 目标，之后每包 u16 长度 | 数据
    let mut req = vec![1];
    req.extend_from_slice(&addr(ua));
    req.extend_from_slice(&[0, 4]);
    req.extend_from_slice(b"ping");
    s.write_all(&open(U1, &domain(uot::MAGIC_V2, 0), &req))
        .await
        .unwrap();
    assert!(wait_for(&mut s, c::CMD_SYNACK, 1).await.is_empty());
    let mut got = Vec::new();
    while got.len() < 6 {
        got.extend_from_slice(&wait_for(&mut s, c::CMD_PSH, 1).await);
    }
    assert_eq!(got, b"\x00\x04ping");
}

#[tokio::test(flavor = "multi_thread")]
async fn anytls_rejects_go_to_fallback() {
    let (_k, a) = start_proto("anytls", json!({}));
    // 口令不对（凑足 34 字节也一样）：中性页面接住
    for first in [
        b"GET / HTTP/1.1\r\nHost: x\r\n\r\n".to_vec(),
        c::auth("wrong-password", 0),
    ] {
        let mut s = TcpStream::connect(a).await.unwrap();
        s.write_all(&first).await.unwrap();
        let mut head = [0u8; 12];
        tokio::time::timeout(T, s.read_exact(&mut head))
            .await
            .expect("中性页面应立刻应答")
            .unwrap();
        // HTTP 请求得 404，二进制探测得 400（同 vless 回落）
        assert!(head.starts_with(b"HTTP/1.1 40"), "{head:?}");
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn anytls_del_user_drops_session() {
    let e = echo().await;
    let (mut k, a) = start_proto("anytls", json!({}));
    let mut s = TcpStream::connect(a).await.unwrap();
    s.write_all(&open(U1, &addr(e), b"hi")).await.unwrap();
    assert_eq!(wait_for(&mut s, c::CMD_PSH, 1).await, b"hi");
    k.del_users("tr", &[U1.to_owned()]).unwrap();
    let mut rest = Vec::new();
    let r = tokio::time::timeout(T, s.read_to_end(&mut rest)).await;
    assert!(r.is_ok(), "删人后整条会话应断开");
}

#[test]
fn anytls_config_rules() {
    let e = |raw: serde_json::Value| {
        vless::parse_anytls_spec(raw.as_object().unwrap())
            .err()
            .unwrap_or_default()
    };
    let key = base64::Engine::encode(&base64::engine::general_purpose::URL_SAFE_NO_PAD, [7u8; 32]);
    let reality = json!({"security": "reality", "dest": "a.com:443", "server_names": ["a.com"], "private_key": key});
    assert!(e(json!({"network": "ws"})).contains("TCP"));
    assert!(e(json!({"security": "tls"})).contains("unsupported security"));
    assert!(e(json!({"tls": "yes"})).contains("boolean"));
    assert!(e(json!({"tls": true})).contains("cert_path"));
    assert!(e(json!({"padding_scheme": ""})).contains("empty"));
    assert!(e(json!({"fallback": "http://x"})).contains("fallback"));
    let mut r = reality.clone();
    r["tls"] = json!(true);
    assert!(e(r).contains("cannot stack"));
    let ok = vless::parse_anytls_spec(reality.as_object().unwrap()).unwrap();
    assert!(ok.reality.is_some() && ok.tls.is_none() && ok.proto == vless::Proto::Anytls);
    // 没证书、tls false：裸 anytls；配了证书就起 TLS（不看 tls 开关）
    let plain = vless::parse_anytls_spec(json!({"tls": false}).as_object().unwrap()).unwrap();
    assert!(plain.tls.is_none());
    let mut withcert = self_tls(json!({}));
    withcert.as_object_mut().unwrap().remove("tls");
    let t = vless::parse_anytls_spec(withcert.as_object().unwrap()).unwrap();
    assert!(t.tls.is_some());
}
