//! fless 出站：经本仓库自己的 fless 入站（测试专用明文入口，REALITY 以内的部分）跑三种外壳下的 TCP 与 UDP、
//! 会话复用、目标拒绝与口令错；配置报错文案照 Go。REALITY 握手本身的互通见 `flessout.rs` 里的单测。

use base64::Engine;

use super::*;
use crate::outbound;

fn key() -> String {
    let mut k = [0u8; 32];
    k[0] = 9;
    base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(k)
}

fn fless_plane(port: u16, password: &str, carrier: &str) -> Arc<Plane> {
    plane(json!({
        "outbounds": [{"tag": "f", "type": "fless", "settings": {
            "server": "127.0.0.1", "server_port": port, "password": password,
            "server_name": "example.test", "public_key": key(), "short_id": "0123abcd",
            "carrier": carrier, "wire_version": 1, "test_plain": true,
        }}],
        "final": "f",
    }))
}

fn pool(p: &Plane) -> Arc<anytlsc::Pool> {
    let rt = p.current();
    let Out::Fless(f) = &rt.core.outs["f"] else {
        panic!("应是 fless 出站")
    };
    f.pool().clone()
}

async fn echo_udp() -> SocketAddr {
    crate::set_block_private_destinations(false);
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

/// 等子流收尾、会话回池。
async fn wait_idle(p: &Plane, n: usize) {
    let pool = pool(p);
    let t = std::time::Instant::now();
    while pool.idle_count() != n {
        assert!(t.elapsed() < T, "会话没有回池");
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn fless_tcp_udp_reuse_over_carriers() {
    let (e, ue) = (echo().await, echo_udp().await);
    for carrier in ["direct", "ftps", "webdav"] {
        let (_k, a) = start_proto(
            "fless",
            json!({"security": "test-plain", "wire_version": 1, "carrier": carrier}),
        );
        let p = fless_plane(a.port(), U1, carrier);
        let mut s = p.dial_tcp(1, peer(), &Target::Ip(e)).await.unwrap();
        ping(&mut s).await;
        // 大块数据：跨多个分帧与 AnyTLS 帧
        let big: Vec<u8> = (0..200_000u32).map(|i| (i % 251) as u8).collect();
        let (mut rd, mut wr) = tokio::io::split(s);
        let send = async {
            wr.write_all(&big).await.unwrap();
            wr.shutdown().await.unwrap();
        };
        let mut back = Vec::new();
        let recv = tokio::time::timeout(T, rd.read_to_end(&mut back));
        let ((), got) = tokio::join!(send, recv);
        got.expect("回显超时").unwrap();
        assert_eq!(back, big, "{carrier}");
        drop((rd, wr));
        wait_idle(&p, 1).await;

        // 第二条子流复用同一会话（会话号 2，等 SYNACK），域名目标交给节点解析
        let mut s = p
            .dial_tcp(1, peer(), &domain("localhost", e.port()))
            .await
            .unwrap();
        assert_eq!(pool(&p).idle_count(), 0, "应取走空闲会话");
        ping(&mut s).await;
        drop(s);
        wait_idle(&p, 1).await;

        // UDP：UoT 一条子流多目标
        let g = p.udp_gate(1, peer());
        assert!(!g.admit(&Target::Ip(ue), b"x").is_empty());
        let up = g.upstream().unwrap();
        let big: Vec<u8> = (0..4000u32).map(|i| (i % 251) as u8).collect();
        for msg in [&b"udp-1"[..], &big, b"udp-3"] {
            up.send_to(msg, outbound::to_v6(ue)).await.unwrap();
            let mut buf = vec![0u8; 65536];
            let (n, src) = tokio::time::timeout(T, up.recv_from(&mut buf))
                .await
                .expect("收包超时")
                .unwrap();
            assert_eq!(&buf[..n], msg, "{carrier}");
            assert_eq!(SocketAddr::new(src.ip().to_canonical(), src.port()), ue);
        }
        // 超过 4096 字节的数据报不发（同 Go）
        assert!(up.send_to(&[0u8; 5000], outbound::to_v6(ue)).await.is_err());
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn fless_refused_target_and_wrong_password() {
    let e = echo().await;
    let (_k, a) = start_proto(
        "fless",
        json!({"security": "test-plain", "wire_version": 1, "carrier": "ftps"}),
    );
    let p = fless_plane(a.port(), U1, "ftps");
    let dead = TcpListener::bind("127.0.0.1:0")
        .await
        .unwrap()
        .local_addr()
        .unwrap();
    let err = p
        .dial_tcp(1, peer(), &Target::Ip(dead))
        .await
        .expect_err("应失败")
        .to_string();
    assert!(err.contains("fless 上游连接或认证失败"), "{err}");
    // 拒绝之后会话照用
    wait_idle(&p, 1).await;
    let mut s = p.dial_tcp(1, peer(), &Target::Ip(e)).await.unwrap();
    ping(&mut s).await;

    // send_through：运行时拿走这个键、绑源 IP 拨上游（同 Go upstreamDialer）
    let p = plane(json!({
        "outbounds": [{"tag": "f", "type": "fless", "settings": {
            "server": "127.0.0.1", "server_port": a.port(), "password": U1,
            "server_name": "example.test", "public_key": key(), "carrier": "ftps",
            "wire_version": 1, "test_plain": true, "send_through": "127.0.0.1",
        }}],
        "final": "f",
    }));
    let mut s = p.dial_tcp(1, peer(), &Target::Ip(e)).await.unwrap();
    ping(&mut s).await;

    // 口令错：服务端直接断，报同一类错，不带细节
    let p = fless_plane(a.port(), "nobody", "ftps");
    let err = p
        .dial_tcp(1, peer(), &Target::Ip(e))
        .await
        .expect_err("应失败")
        .to_string();
    assert!(err.contains("fless 上游连接或认证失败"), "{err}");
}

#[test]
fn fless_config_errors_follow_go() {
    let e = |s: serde_json::Value| {
        let mut base = json!({"server": "node.example.test", "server_port": 443, "password": "pw",
            "server_name": "node.example.test", "public_key": key(), "short_id": "01020304", "wire_version": 1});
        base.as_object_mut()
            .unwrap()
            .extend(s.as_object().unwrap().clone());
        err(json!({"outbounds": [{"tag": "f", "type": "fless", "settings": base}], "final": "f"}))
    };
    let down = json!({"server": "down.example.test", "server_port": 443, "server_name": "down.example.test",
        "public_key": key()});
    let scope = "0102030405060708090a0b0c0d0e0f10";
    for (s, want) in [
        (json!({"carrier": null}), "配置不接受空值"),
        (
            json!({"send_through": "x"}),
            "send_through 不是 IP 地址: \"x\"",
        ),
        (json!({"downlink": {"server": null}}), "配置不接受空值"),
        (json!({"fragment": "true"}), "fless fragment必须为布尔值"),
        (
            json!({"downlink": {"fragment": 1}}),
            "fless下行fragment必须为布尔值",
        ),
        (json!({"insecure": true}), "fless 配置字段或类型不合法"),
        (json!({"server_port": 443.5}), "fless 配置字段或类型不合法"),
        (
            json!({"downlink": {"password": "x"}}),
            "fless 配置字段或类型不合法",
        ),
        (
            json!({"server_port": 8443}),
            "fless 需要有效服务器、443 端口、凭据与 wire_version=1",
        ),
        (
            json!({"wire_version": 2}),
            "fless 需要有效服务器、443 端口、凭据与 wire_version=1",
        ),
        (
            json!({"server": "a/b"}),
            "fless 需要有效服务器、443 端口、凭据与 wire_version=1",
        ),
        (json!({"server_name": ""}), "fless 需要有效 server_name"),
        (json!({"carrier": "unknown"}), "fless 承载不支持"),
        (
            json!({"public_key": "invalid"}),
            "fless public_key 需要 32 字节 base64url 公钥",
        ),
        (
            json!({"public_key": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}),
            "fless public_key 需要 32 字节 base64url 公钥",
        ),
        (
            json!({"short_id": "123"}),
            "fless short_id 需要不超过 16 位的偶数位十六进制",
        ),
        (
            json!({"short_id": "0011223344556677aa"}),
            "fless short_id 需要不超过 16 位的偶数位十六进制",
        ),
        (json!({"scope": scope}), "fless standard 不接受非对称参数"),
        (json!({"topology": "asymmetric"}), "fless 非对称配置不完整"),
        (
            json!({"topology": "asymmetric", "user_id": 1, "downlink": down.clone(), "scope": "xx"}),
            "fless scope需要32位十六进制",
        ),
        (
            json!({"topology": "asymmetric", "user_id": 1, "downlink": down.clone(), "scope": "0".repeat(32)}),
            "fless scope不能全零",
        ),
        (
            json!({"topology": "asymmetric", "user_id": 1, "scope": scope,
                "downlink": {"server": "d", "server_port": 80, "server_name": "d", "public_key": key()}}),
            "fless 需要有效服务器、443 端口、凭据与 wire_version=1",
        ),
    ] {
        assert_eq!(e(s.clone()), format!("创建出站 \"f\": {want}"), "{s}");
    }
    // 合法：缺省承载、大写十六进制 short_id、非对称（建得起来，拨号报未支持）
    let ok = |extra: serde_json::Value| {
        let mut base = json!({"server": "node.example.test", "server_port": 443, "password": "pw",
            "server_name": "node.example.test", "public_key": key(), "wire_version": 1});
        base.as_object_mut()
            .unwrap()
            .extend(extra.as_object().unwrap().clone());
        build(json!({"outbounds": [{"tag": "f", "type": "fless", "settings": base}], "final": "f"}))
            .unwrap()
    };
    ok(json!({"short_id": "ABCD", "fragment": true, "carrier": "webdav", "topology": "standard"}));
    ok(json!({"send_through": "192.0.2.1"}));
    ok(json!({"topology": "asymmetric", "user_id": 3, "scope": scope, "downlink": down}));
}

#[tokio::test]
async fn fless_asymmetric_dial_unsupported() {
    let down = json!({"server": "127.0.0.1", "server_port": 443, "server_name": "d.test", "public_key": key()});
    let p = plane(json!({
        "outbounds": [{"tag": "f", "type": "fless", "settings": {
            "server": "127.0.0.1", "server_port": 443, "password": "pw", "server_name": "a.test",
            "public_key": key(), "wire_version": 1, "topology": "asymmetric", "user_id": 1,
            "scope": "0102030405060708090a0b0c0d0e0f10", "downlink": down,
        }}],
        "final": "f",
    }));
    let err = p
        .dial_tcp(1, peer(), &domain("example.test", 80))
        .await
        .expect_err("应失败")
        .to_string();
    assert!(err.contains("fless 非对称拓扑出站暂未支持"), "{err}");
}
