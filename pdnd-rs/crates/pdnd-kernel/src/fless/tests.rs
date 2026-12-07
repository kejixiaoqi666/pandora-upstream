//! fless 用例：三种外壳下的认证、目标确认、分帧与半关闭、目标拒绝、UoT、认证失败直接断、
//! 认证后没有子流的时限、流量记账；配置口径同 Go 版 `flessAdapter.Validate`。
//! 本机没有 REALITY 客户端，这里走测试专用的明文入口，只测 REALITY 以内的部分。

use std::net::SocketAddr;
use std::time::{Duration, Instant};

use pdnd_node::Kernel;
use serde_json::json;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::net::{TcpStream, UdpSocket};

use super::carrier::{self, Carrier};
use crate::connerr::tests::{Cap, kernel, wait_lines};
use crate::connerr::{Category, Stage};
use crate::streamframe::{self, Decoder};
use crate::tests_transport::{T, U1, echo, start_proto};
use crate::vless::anytls_client as c;
use crate::{NativeKernel, target, uot};

fn start(carrier: &str) -> (NativeKernel, SocketAddr) {
    start_proto(
        "fless",
        json!({"security": "test-plain", "wire_version": 1, "carrier": carrier}),
    )
}

pub(super) fn addr(a: SocketAddr) -> Vec<u8> {
    let mut out = Vec::new();
    target::Target::write_addr(a, &mut out);
    out
}

/// 外壳握手后的客户端一侧。
pub(super) struct Client<S = TcpStream> {
    pub(super) s: S,
    /// 外壳握手时多读到的字节。
    pub(super) pending: Vec<u8>,
}

impl Client {
    async fn dial(a: SocketAddr, carrier: Carrier, password: &str) -> Self {
        let mut s = TcpStream::connect(a).await.unwrap();
        let pending = carrier::connect(&mut s, carrier).await.unwrap();
        let mut b = c::auth(password, 30);
        b.extend_from_slice(&c::settings());
        s.write_all(&b).await.unwrap();
        Self { s, pending }
    }
}

impl<S: AsyncRead + AsyncWrite + Unpin> Client<S> {
    async fn fill(&mut self, n: usize) {
        while self.pending.len() < n {
            let mut b = [0u8; 4096];
            let got = tokio::time::timeout(T, self.s.read(&mut b))
                .await
                .expect("读帧超时")
                .unwrap();
            assert!(got > 0, "连接提前结束");
            self.pending.extend_from_slice(&b[..got]);
        }
    }

    /// 读一帧：(cmd, 流号, 数据)。
    pub(super) async fn frame(&mut self) -> (u8, u32, Vec<u8>) {
        self.fill(7).await;
        let h: Vec<u8> = self.pending.drain(..7).collect();
        let len = usize::from(u16::from_be_bytes([h[5], h[6]]));
        self.fill(len).await;
        let d = self.pending.drain(..len).collect();
        (h[0], u32::from_be_bytes([h[1], h[2], h[3], h[4]]), d)
    }

    /// 读到指定流号的指定命令为止（途中的会话级帧丢掉）。
    pub(super) async fn wait(&mut self, cmd: u8, sid: u32) -> Vec<u8> {
        loop {
            let (got, id, d) = self.frame().await;
            if got == cmd && id == sid {
                return d;
            }
        }
    }

    /// 开一条子流并发目标地址。
    pub(super) async fn open(&mut self, sid: u32, target: &[u8]) {
        let mut b = c::frame(c::CMD_SYN, sid, &[]);
        b.extend_from_slice(&c::frame(c::CMD_PSH, sid, target));
        self.s.write_all(&b).await.unwrap();
    }

    /// 子流里发一段原始字节。
    pub(super) async fn raw(&mut self, sid: u32, data: &[u8]) {
        self.s
            .write_all(&c::frame(c::CMD_PSH, sid, data))
            .await
            .unwrap();
    }

    /// 子流里发数据帧。
    pub(super) async fn data(&mut self, sid: u32, data: &[u8]) {
        let mut f = Vec::new();
        streamframe::encode(data, &mut f);
        self.raw(sid, &f).await;
    }

    /// 收子流的下行，解帧到凑够 n 字节或对方 FIN；返回（数据、是否 FIN）。
    pub(super) async fn recv(&mut self, sid: u32, dec: &mut Decoder, n: usize) -> (Vec<u8>, bool) {
        let mut out = Vec::new();
        while out.len() < n && !dec.finished() {
            let d = self.wait(c::CMD_PSH, sid).await;
            dec.feed(&d, &mut out).unwrap();
        }
        (out, dec.finished())
    }

    /// 连接被对方关掉（不再有任何字节）。
    pub(super) async fn closed(&mut self) -> bool {
        let mut rest = Vec::new();
        matches!(
            tokio::time::timeout(T, self.s.read_to_end(&mut rest)).await,
            Ok(Ok(0))
        )
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn tcp_on_every_carrier() {
    let e = echo().await;
    for name in ["direct", "ftps", "webdav", ""] {
        let (mut k, a) = start(name);
        let carrier = Carrier::parse(name).unwrap();
        let mut cl = Client::dial(a, carrier, U1).await;
        cl.open(1, &addr(e)).await;
        // 先是 AnyTLS 的 SYNACK，再是子流里的目标确认
        assert!(cl.wait(c::CMD_SYNACK, 1).await.is_empty(), "{name}");
        assert_eq!(cl.wait(c::CMD_PSH, 1).await, streamframe::ACCEPTED);
        let mut dec = Decoder::default();
        cl.data(1, b"hello").await;
        assert_eq!(cl.recv(1, &mut dec, 5).await, (b"hello".to_vec(), false));
        // 一帧装不下的数据：按 16384 切帧，回来的也一样能拼上
        let big: Vec<u8> = (0..40000u32).map(|i| (i % 251) as u8).collect();
        cl.data(1, &big).await;
        assert_eq!(cl.recv(1, &mut dec, big.len()).await.0, big, "{name}");

        // 同一会话上第二条子流，与第一条互不影响
        cl.open(3, &addr(e)).await;
        assert!(cl.wait(c::CMD_SYNACK, 3).await.is_empty());
        assert_eq!(cl.wait(c::CMD_PSH, 3).await, streamframe::ACCEPTED);
        let mut dec3 = Decoder::default();
        cl.data(3, b"two").await;
        assert_eq!(cl.recv(3, &mut dec3, 3).await.0, b"two");

        // 半关闭：客户端先结束上行，目标随后关，下行 FIN 到了子流才收尾
        cl.raw(3, &streamframe::FIN).await;
        assert_eq!(cl.recv(3, &mut dec3, 1).await, (Vec::new(), true));
        assert!(cl.wait(c::CMD_FIN, 3).await.is_empty());
        cl.raw(1, &streamframe::FIN).await;
        assert_eq!(cl.recv(1, &mut dec, 1).await, (Vec::new(), true));
        assert!(cl.wait(c::CMD_FIN, 1).await.is_empty());

        // 只计应用字节，不含分帧
        let want = (5 + big.len() + 3) as i64;
        let t = k.get_traffic("tr").unwrap();
        assert_eq!(t.len(), 1, "{name}");
        assert_eq!((t[0].id, t[0].upload, t[0].download), (1, want, want));
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn refused_target_and_bad_frames() {
    let e = echo().await;
    let dead = std::net::TcpListener::bind("127.0.0.1:0")
        .unwrap()
        .local_addr()
        .unwrap();
    let (_k, a) = start("direct");
    let mut cl = Client::dial(a, Carrier::Direct, U1).await;
    // 拨不通：SYNACK 带中性文字，子流里是不带原因的拒绝，随后 FIN；会话本身不断
    cl.open(1, &addr(dead)).await;
    assert_eq!(cl.wait(c::CMD_SYNACK, 1).await, b"connection failed");
    assert_eq!(cl.wait(c::CMD_PSH, 1).await, streamframe::REFUSED);
    assert!(cl.wait(c::CMD_FIN, 1).await.is_empty());
    // （UoT 只认 v2：v1 的魔术地址按普通域名拨，要走解析，这里不测）
    // 不合法的帧：子流直接关，不发本方向 FIN
    cl.open(5, &addr(e)).await;
    assert!(cl.wait(c::CMD_SYNACK, 5).await.is_empty());
    assert_eq!(cl.wait(c::CMD_PSH, 5).await, streamframe::ACCEPTED);
    cl.raw(5, &[9, 0, 1, 0]).await;
    assert!(cl.wait(c::CMD_FIN, 5).await.is_empty());
    // FIN 之前就关子流算截断：同样直接收尾
    cl.open(7, &addr(e)).await;
    assert_eq!(cl.wait(c::CMD_PSH, 7).await, streamframe::ACCEPTED);
    cl.data(7, b"x").await;
    let mut dec = Decoder::default();
    assert_eq!(cl.recv(7, &mut dec, 1).await.0, b"x");
    cl.s.write_all(&c::frame(c::CMD_FIN, 7, &[])).await.unwrap();
    // 之后会话照常
    cl.open(9, &addr(e)).await;
    assert_eq!(cl.wait(c::CMD_PSH, 9).await, streamframe::ACCEPTED);
}

#[tokio::test(flavor = "multi_thread")]
async fn uot_v2() {
    crate::set_block_private_destinations(false);
    let u = UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let ua = u.local_addr().unwrap();
    tokio::spawn(async move {
        let mut b = [0u8; 2048];
        while let Ok((n, from)) = u.recv_from(&mut b).await {
            let _ = u.send_to(&b[..n], from).await;
        }
    });
    let (mut k, a) = start("webdav");
    let mut cl = Client::dial(a, Carrier::Webdav, U1).await;
    let mut magic = vec![3, u8::try_from(uot::MAGIC_V2.len()).unwrap()];
    magic.extend_from_slice(uot::MAGIC_V2.as_bytes());
    magic.extend_from_slice(&[0, 0]);
    cl.open(1, &magic).await;
    assert!(cl.wait(c::CMD_SYNACK, 1).await.is_empty());
    assert_eq!(cl.wait(c::CMD_PSH, 1).await, streamframe::ACCEPTED);
    // UoT v2 connect：isConnect(1) | SOCKS 目标，之后每包 u16 长度 | 数据
    let mut req = vec![1];
    req.extend_from_slice(&addr(ua));
    req.extend_from_slice(&[0, 4]);
    req.extend_from_slice(b"ping");
    cl.data(1, &req).await;
    let mut dec = Decoder::default();
    assert_eq!(cl.recv(1, &mut dec, 6).await.0, b"\x00\x04ping");
    let t = k.get_traffic("tr").unwrap();
    assert_eq!((t[0].upload, t[0].download), (4, 4));
}

#[tokio::test(flavor = "multi_thread")]
async fn auth_failure_and_idle_outer() {
    let (_k, a) = start("ftps");
    // 口令不对：直接关，不回落、不回任何字节
    let mut cl = Client::dial(a, Carrier::Ftps, "wrong-password").await;
    assert!(cl.closed().await);
    // 外壳不对（配的是 ftps，来的是 webdav）：握手失败直接关
    let mut s = TcpStream::connect(a).await.unwrap();
    s.write_all(b"OPTIONS / HTTP/1.1\r\nHost: x\r\n\r\n")
        .await
        .unwrap();
    let mut rest = Vec::new();
    let _ = tokio::time::timeout(T, s.read_to_end(&mut rest)).await;
    assert!(!rest.starts_with(b"HTTP/"), "{rest:?}");

    // 认证通过但一直不开子流：10 秒后关；开过子流的不受这个时限
    let e = echo().await;
    let mut idle = Client::dial(a, Carrier::Ftps, U1).await;
    let mut busy = Client::dial(a, Carrier::Ftps, U1).await;
    busy.open(1, &addr(e)).await;
    assert_eq!(busy.wait(c::CMD_PSH, 1).await, streamframe::ACCEPTED);
    let begin = Instant::now();
    let mut rest = Vec::new();
    let r = tokio::time::timeout(Duration::from_secs(13), idle.s.read_to_end(&mut rest)).await;
    assert!(r.is_ok(), "没有子流的外层连接应被关掉");
    assert!(begin.elapsed() >= Duration::from_millis(9500));
    busy.data(1, b"still").await;
    let mut dec = Decoder::default();
    assert_eq!(busy.recv(1, &mut dec, 5).await.0, b"still");
}

#[tokio::test(flavor = "multi_thread")]
async fn del_user_drops_session() {
    let e = echo().await;
    let (mut k, a) = start("direct");
    let mut cl = Client::dial(a, Carrier::Direct, U1).await;
    cl.open(1, &addr(e)).await;
    assert_eq!(cl.wait(c::CMD_PSH, 1).await, streamframe::ACCEPTED);
    k.del_users("tr", &[U1.to_owned()]).unwrap();
    let mut rest = Vec::new();
    let r = tokio::time::timeout(T, cl.s.read_to_end(&mut rest)).await;
    assert!(r.is_ok(), "删人后整条会话应断开");
}

#[test]
fn config_rules() {
    let key = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA";
    let base = json!({"security": "reality", "wire_version": 1, "dest": "a.com:443",
        "server_names": ["a.com"], "private_key": key});
    let with = |extra: serde_json::Value| {
        let mut m = base.as_object().unwrap().clone();
        for (k, v) in extra.as_object().unwrap() {
            if v.is_null() {
                m.remove(k);
            } else {
                m.insert(k.clone(), v.clone());
            }
        }
        m
    };
    let err = |extra: serde_json::Value| {
        super::parse_spec(&with(extra), 443, "192.0.2.1")
            .err()
            .unwrap()
    };

    let ok = super::parse_spec(&with(json!({})), 443, "").unwrap();
    assert!(ok.reality.is_some() && ok.tls.is_none() && ok.proto == crate::vless::Proto::Fless);
    assert_eq!(ok.fless.as_ref().unwrap().carrier, Carrier::Ftps);
    // 信封键放行；整数也收整数串
    let ok = super::parse_spec(
        &with(
            json!({"server_port": 443, "routes": [], "carrier": "webdav",
            "wire_version": "1", "network": "tcp", "topology": "standard"}),
        ),
        443,
        "",
    )
    .unwrap();
    assert_eq!(ok.fless.as_ref().unwrap().carrier, Carrier::Webdav);

    assert_eq!(
        super::parse_spec(&with(json!({})), 8443, "").err().unwrap(),
        "fless 需要 protocol=fless 与端口 443"
    );
    assert_eq!(err(json!({"fallback": "x:1"})), "fless 配置含未支持字段");
    assert_eq!(err(json!({"carrier": 1})), "fless 配置字段类型不合法");
    for bad in [
        json!({"security": "none"}),
        json!({"wire_version": 2}),
        json!({"wire_version": null}),
    ] {
        assert_eq!(err(bad), "fless 需要 security=reality 与 wire_version=1");
    }
    assert_eq!(err(json!({"network": "ws"})), "fless 外层仅支持 TCP");
    assert_eq!(err(json!({"carrier": "smtp"})), "fless 承载不支持");
    assert_eq!(err(json!({"topology": "mesh"})), "fless topology 不合法");
    assert_eq!(err(json!({"topology": 1})), "fless topology 不合法");
    assert_eq!(
        err(json!({"scope": "00112233445566778899aabbccddeeff"})),
        "standard 不接受非对称scope"
    );
    assert_eq!(
        err(json!({"topology": "asymmetric", "scope": "abc"})),
        "非对称scope必须为32位十六进制"
    );
    assert_eq!(
        err(json!({"topology": "asymmetric", "scope": "0".repeat(32)})),
        "非对称scope不能为空"
    );
    // REALITY 配置的错误原样带出
    assert!(err(json!({"dest": null})).contains("dest"));
    assert!(err(json!({"additional_listeners": []})).starts_with("fless 附加入口需要非对称模式"));
    assert!(err(json!({"relay": {}})).starts_with("fless内部链需要非对称模式"));
    // 非对称本身可用；内部链还没搬
    let scope = "00112233445566778899aabbccddeeff";
    let asym = |extra: serde_json::Value| {
        let mut m = with(json!({"topology": "asymmetric", "scope": scope}));
        m.extend(extra.as_object().unwrap().clone());
        m
    };
    let ok = super::parse_spec(&asym(json!({})), 443, "").unwrap();
    let state = ok.fless.as_ref().unwrap();
    assert!(state.asym.is_some() && state.extra.is_empty());
    assert!(
        err(json!({"topology": "asymmetric", "scope": scope, "relay": {}})).contains("内部链需要")
    );

    // 附加入口：各有自己的地址、外壳与 REALITY
    let entry = |ip: &str| {
        json!({"listen": ip, "carrier": "webdav", "dest": "b.com:443",
        "server_names": ["b.com"], "private_key": key, "short_ids": ["ab"], "xver": 0})
    };
    let two = json!({"additional_listeners": [entry("192.0.2.2"), entry("2001:db8::2")]});
    let ok = super::parse_spec(&asym(two), 443, "192.0.2.1").unwrap();
    let state = ok.fless.as_ref().unwrap();
    assert_eq!(super::binds(&ok, 443).len(), 2);
    assert_eq!(state.carrier, Carrier::Ftps);
    // IPv4 映射的本地地址也认得出是哪个入口
    let hit = state.endpoint("::ffff:192.0.2.2".parse().unwrap()).unwrap();
    assert!(hit.reality.is_some());
    assert!(state.endpoint("192.0.2.1".parse().unwrap()).is_none());
    let invalid = "fless 附加入口需要非对称模式、1至3个独立IP地址及完整REALITY配置";
    let mut bad_key = entry("192.0.2.2");
    bad_key["fallback"] = json!("x");
    let mut nulled = entry("192.0.2.2");
    nulled["short_ids"] = json!([null]);
    let mut xver = entry("192.0.2.2");
    xver["xver"] = json!("1");
    let mut no_dest = entry("192.0.2.2");
    no_dest.as_object_mut().unwrap().remove("dest");
    let mut bad_carrier = entry("192.0.2.2");
    bad_carrier["carrier"] = json!("smtp");
    for list in [
        json!([]),
        json!("x"),
        json!([
            entry("192.0.2.2"),
            entry("192.0.2.3"),
            entry("192.0.2.4"),
            entry("192.0.2.5")
        ]),
        json!([entry("192.0.2.1")]),
        json!([entry("::ffff:192.0.2.1")]),
        json!([entry("192.0.2.2"), entry("192.0.2.2")]),
        json!([entry("0.0.0.0")]),
        json!([entry("224.0.0.1")]),
        json!([entry("b.com")]),
        json!([entry("fe80::1%eth0")]),
        json!(["192.0.2.2"]),
        json!([bad_key]),
        json!([nulled]),
        json!([xver]),
        json!([no_dest]),
        json!([bad_carrier]),
    ] {
        let m = asym(json!({"additional_listeners": list}));
        let got = super::parse_spec(&m, 443, "192.0.2.1").err();
        assert_eq!(got.as_deref(), Some(invalid), "{list}");
    }
    // 主入口监听通配地址时不能有附加入口
    for listen in ["", "0.0.0.0", "::"] {
        let m = asym(json!({"additional_listeners": [entry("192.0.2.2")]}));
        assert_eq!(
            super::parse_spec(&m, 443, listen).err().as_deref(),
            Some(invalid)
        );
    }
}

/// 同 Go `handleAccepted` 与 sing-anytls：外壳不对、口令不对（标准拓扑不打标）、拨不通目标各报一条；对端打码。
#[tokio::test(flavor = "multi_thread")]
async fn reports_failures() {
    let cap = Cap::default();
    let raw = json!({"security": "test-plain", "wire_version": 1, "carrier": "ftps"});
    let (_k, a) = kernel(&cap, "fless", raw, U1);
    let mut s = TcpStream::connect(a).await.unwrap();
    s.write_all(b"OPTIONS / HTTP/1.1\r\nHost: x\r\n\r\n")
        .await
        .unwrap();
    let mut rest = Vec::new();
    let _ = tokio::time::timeout(T, s.read_to_end(&mut rest)).await;
    let l = wait_lines(&cap, 1).await.remove(0);
    assert_eq!(
        (l.stage, l.category, l.reason.as_str(), l.remote.as_str()),
        (
            Stage::Session,
            Category::Protocol,
            "fless 承载握手失败",
            "127.0.0.0/24"
        ),
        "{l:?}"
    );
    let mut cl = Client::dial(a, Carrier::Ftps, "wrong-password").await;
    assert!(cl.closed().await);
    let l = wait_lines(&cap, 2).await.remove(1);
    assert_eq!(
        (l.category, l.reason.as_str()),
        (
            Category::Protocol,
            "unknown user password: fallback disabled"
        ),
        "{l:?}"
    );
    let dead = std::net::TcpListener::bind("127.0.0.1:0")
        .unwrap()
        .local_addr()
        .unwrap();
    let mut cl = Client::dial(a, Carrier::Ftps, U1).await;
    cl.open(1, &addr(dead)).await;
    assert_eq!(cl.wait(c::CMD_PSH, 1).await, streamframe::REFUSED);
    let l = wait_lines(&cap, 3).await.remove(2);
    assert_eq!(l.category, Category::Upstream, "{l:?}");
}
