//! hy3 出站：经本仓库自己的 hysteria2 / HY3 入站跑 TCP 与 UDP（证书钉扎、fec、obfs2、显式与自动 TCP 回落），
//! 认证失败、钉扎不符、目标连不上各回对应类别；同一出站共用一条连接；配置报错文案照 Go。

use std::time::Instant;

use sha2::{Digest, Sha256};

use super::*;
use crate::NativeKernel;
use crate::outbound;

/// 起一个 hysteria2 入站（自签证书），返回内核、端口与叶证书的 SHA-256（hex）。
fn server(extra: serde_json::Value) -> (NativeKernel, u16, String) {
    let c = rcgen::generate_simple_self_signed(vec!["example.test".into()]).unwrap();
    let mut raw = json!({"cert_mode": "self", "cert_pem": c.cert.pem(), "key_pem": c.signing_key.serialize_pem()});
    raw.as_object_mut()
        .unwrap()
        .extend(extra.as_object().unwrap().clone());
    let (k, a) = start_proto("hysteria2", raw);
    let pin = Sha256::digest(c.cert.der())
        .iter()
        .map(|b| format!("{b:02x}"))
        .collect();
    (k, a.port(), pin)
}

fn hy3_plane(port: u16, extra: serde_json::Value) -> Arc<Plane> {
    let mut s = json!({"server": "127.0.0.1", "server_port": port, "password": U1});
    s.as_object_mut()
        .unwrap()
        .extend(extra.as_object().unwrap().clone());
    plane(json!({
        "outbounds": [{"tag": "h", "type": "hy3", "settings": s}],
        "final": "h",
    }))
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

/// TCP 往返一次。
async fn tcp_ok(p: &Plane, e: SocketAddr, what: &str) {
    let mut s = p
        .dial_tcp(1, peer(), &Target::Ip(e))
        .await
        .unwrap_or_else(|err| panic!("{what}: {err}"));
    ping(&mut s).await;
}

/// 经闸门走 hy3 UDP，往返几个包（含一个要分片的大包）。
async fn udp_ok(p: &Arc<Plane>, e: SocketAddr, what: &str) {
    let g = p.udp_gate(1, peer());
    assert!(!g.admit(&Target::Ip(e), b"x").is_empty(), "{what}");
    let up = g.upstream().unwrap();
    let big: Vec<u8> = (0..4000u32).map(|i| (i % 251) as u8).collect();
    for msg in [&b"udp-1"[..], &big, b"udp-3"] {
        up.send_to(msg, outbound::to_v6(e))
            .await
            .unwrap_or_else(|err| panic!("{what}: {err}"));
        let mut buf = vec![0u8; 65536];
        let (n, src) = tokio::time::timeout(T, up.recv_from(&mut buf))
            .await
            .unwrap_or_else(|_| panic!("{what}: 收包超时"))
            .unwrap();
        assert_eq!(&buf[..n], msg, "{what}");
        assert_eq!(SocketAddr::new(src.ip().to_canonical(), src.port()), e);
    }
}

async fn dial_err(p: &Plane, e: SocketAddr) -> String {
    p.dial_tcp(1, peer(), &Target::Ip(e))
        .await
        .expect_err("应失败")
        .to_string()
}

#[tokio::test(flavor = "multi_thread")]
async fn hy3_pinned_fec_tcp_udp_and_shared_connection() {
    let (e, ue) = (echo().await, echo_udp().await);
    let (_k, port, pin) = server(json!({"protocol": "hy3", "hy3_caps": "fec"}));
    let p = hy3_plane(
        port,
        json!({"certificate_sha256": pin, "server_name": "example.test", "caps": "fec", "fec_group": 4}),
    );
    tcp_ok(&p, e, "钉扎").await;
    // 域名目标交给节点解析
    let mut s = p
        .dial_tcp(1, peer(), &Target::Domain("localhost".into(), e.port()))
        .await
        .unwrap();
    ping(&mut s).await;
    udp_ok(&p, ue, "fec").await;

    // 同一出站共用一条连接
    let rt = p.current();
    let Out::Hy3(h) = &rt.core.outs["h"] else {
        panic!("应是 hy3 出站")
    };
    let (a, b) = (h.session().await.unwrap(), h.session().await.unwrap());
    assert!(Arc::ptr_eq(&a, &b));

    // 目标连不上：类别是目标未确认，连接照用。只绑定不监听、到用完都不放手：连过去被拒，
    // 别的并发测试也拿不到这个端口（原先取空闲端口后放手，偶尔被占走，连接反而成功）
    let hold = tokio::net::TcpSocket::new_v4().unwrap();
    hold.bind("127.0.0.1:0".parse().unwrap()).unwrap();
    let dead = hold.local_addr().unwrap();
    assert!(dial_err(&p, dead).await.contains("hy3 目标连接未确认"));
    drop(hold);
    tcp_ok(&p, e, "目标失败之后").await;
}

#[tokio::test(flavor = "multi_thread")]
async fn hy3_obfs2_and_explicit_tcp_fallback() {
    let (e, ue) = (echo().await, echo_udp().await);
    let (_k, port, _) = server(json!({"obfs": {"type": "obfs2", "password": "s3cret"}}));
    let p = hy3_plane(
        port,
        json!({"insecure": true, "obfs": "obfs2", "obfs_password": "s3cret", "caps": "obfs2"}),
    );
    tcp_ok(&p, e, "obfs2").await;
    udp_ok(&p, ue, "obfs2").await;

    let (_k2, port, _) = server(json!({"hy3_caps": "tcp-fallback"}));
    let p = hy3_plane(port, json!({"insecure": true, "tcp_fallback": true}));
    tcp_ok(&p, e, "TCP 回落").await;
    udp_ok(&p, ue, "TCP 回落").await;
}

/// 声明了 tcp-fallback 而 UDP 握不上（这里用错的 obfs2 口令模拟）：4 秒后改走 TCP（不带混淆）。
#[tokio::test(flavor = "multi_thread")]
async fn hy3_auto_fallback_after_udp_fails() {
    let e = echo().await;
    let (_k, port, _) = server(json!({
        "hy3_caps": "tcp-fallback",
        "obfs": {"type": "obfs2", "password": "s3cret"},
    }));
    let p = hy3_plane(
        port,
        json!({"insecure": true, "obfs": "obfs2", "obfs_password": "wrong", "caps": "obfs2,tcp-fallback"}),
    );
    let t = Instant::now();
    tcp_ok(&p, e, "自动回落").await;
    assert!(t.elapsed() >= Duration::from_secs(4), "先试满 UDP");
}

#[tokio::test(flavor = "multi_thread")]
async fn hy3_auth_tls_errors_and_retry_window() {
    let e = echo().await;
    let (_k, port, pin) = server(json!({}));
    // 口令错：认证失败；1 秒内再拨直接回同一错误，不重新握手
    let mut s =
        json!({"server": "127.0.0.1", "server_port": port, "password": "nobody", "insecure": true});
    let p = plane(
        json!({"outbounds": [{"tag": "h", "type": "hy3", "settings": s.clone()}], "final": "h"}),
    );
    assert!(dial_err(&p, e).await.contains("hy3 上游认证失败"));
    let t = Instant::now();
    assert!(dial_err(&p, e).await.contains("hy3 上游认证失败"));
    assert!(t.elapsed() < Duration::from_millis(200));

    // 钉扎不符、不信自签证书：TLS 类别
    let mut wrong = pin.clone().into_bytes();
    wrong[0] = if wrong[0] == b'0' { b'1' } else { b'0' };
    s["password"] = json!(U1);
    s["insecure"] = json!(false);
    s["certificate_sha256"] = json!(String::from_utf8(wrong).unwrap());
    let p = plane(
        json!({"outbounds": [{"tag": "h", "type": "hy3", "settings": s.clone()}], "final": "h"}),
    );
    assert!(
        dial_err(&p, e)
            .await
            .contains("hy3 上游 TLS 校验或握手失败")
    );
    s.as_object_mut().unwrap().remove("certificate_sha256");
    let p = plane(json!({"outbounds": [{"tag": "h", "type": "hy3", "settings": s}], "final": "h"}));
    assert!(
        dial_err(&p, e)
            .await
            .contains("hy3 上游 TLS 校验或握手失败")
    );

    // 节点不在：连接类别
    let dead = UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let p = hy3_plane(dead.local_addr().unwrap().port(), json!({"insecure": true}));
    drop(dead);
    assert!(dial_err(&p, e).await.contains("hy3 上游连接或协议握手失败"));
}

#[test]
fn hy3_config_errors_follow_go() {
    let e = |s: serde_json::Value| {
        let mut base = json!({"server": "node.test", "server_port": 443, "password": "pw"});
        base.as_object_mut()
            .unwrap()
            .extend(s.as_object().unwrap().clone());
        err(json!({"outbounds": [{"tag": "h", "type": "hy3", "settings": base}], "final": "h"}))
    };
    for (s, want) in [
        (json!({"extra": 1}), "hy3 配置字段或类型不合法"),
        (json!({"server_port": "443"}), "hy3 配置字段或类型不合法"),
        (json!({"server_port": 70000}), "hy3 配置字段或类型不合法"),
        (json!({"insecure": "true"}), "hy3 配置字段或类型不合法"),
        (json!({"fec_group": 2.5}), "hy3 配置字段或类型不合法"),
        (
            json!({"server_port": 0}),
            "hy3 需要有效 server、server_port 和 password",
        ),
        (
            json!({"server": "a b"}),
            "hy3 需要有效 server、server_port 和 password",
        ),
        (
            json!({"password": ""}),
            "hy3 需要有效 server、server_port 和 password",
        ),
        (json!({"mode": "brutal"}), "hy3 客户端当前仅支持 turbo"),
        (json!({"caps": "fec,???"}), "hy3 能力名称不合法"),
        (json!({"caps": "mp"}), "hy3 客户端暂未支持指定扩展"),
        (
            json!({"fec_group": 4}),
            "hy3 fec_group 需要 fec 能力且在 2–32 内",
        ),
        (
            json!({"caps": "fec", "fec_group": 33}),
            "hy3 fec_group 需要 fec 能力且在 2–32 内",
        ),
        (
            json!({"obfs": "salamander", "obfs_password": "x"}),
            "hy3 客户端暂只支持 obfs2 混淆",
        ),
        (json!({"obfs": "obfs2"}), "hy3 obfs2 类型与密码必须同时设置"),
        (
            json!({"obfs_password": "x"}),
            "hy3 obfs2 类型与密码必须同时设置",
        ),
        (json!({"caps": "obfs2"}), "hy3 obfs2 能力需要相应混淆配置"),
        (
            json!({"tcp_fallback": true, "obfs": "obfs2", "obfs_password": "x"}),
            "hy3 TCP 回落不接受额外 UDP 混淆",
        ),
        (
            json!({"certificate_sha256": "abcd"}),
            "hy3 certificate_sha256 必须为 64 位十六进制",
        ),
        (
            json!({"certificate_sha256": "zz".repeat(32)}),
            "hy3 certificate_sha256 必须为 64 位十六进制",
        ),
    ] {
        assert_eq!(e(s.clone()), format!("创建出站 \"h\": {want}"), "{s}");
    }
    // 合法的：null 当没写，mode turbo
    let ok = json!({"server": "node.test", "server_port": 443, "password": "pw", "mode": "turbo",
        "server_name": null, "caps": "fec,obfs2,tcp-fallback", "fec_group": 8,
        "obfs": "obfs2", "obfs_password": "x", "certificate_sha256": "ab".repeat(32),
        "send_through": "192.0.2.1"});
    build(json!({"outbounds": [{"tag": "h", "type": "hy3", "settings": ok}], "final": "h"}))
        .unwrap();
}
