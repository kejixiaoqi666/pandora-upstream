//! shadowsocks 出站：上游用本仓库自己的 shadowsocks 入站（AEAD 各方法、2022 两种 AES），
//! 经出站拨到回显服务；另测大包分块、半关、错口令不通与配置报错。

use base64::Engine as _;
use tokio::io::{AsyncReadExt, AsyncWriteExt};

use super::*;
use crate::ss2022;

fn b64(v: &[u8]) -> String {
    base64::engine::general_purpose::STANDARD.encode(v)
}

/// 起一个 shadowsocks 入站当上游，返回（内核, 出站 settings）。
pub(super) fn ss_server(method: &str) -> (crate::NativeKernel, serde_json::Value) {
    let key_len = match method {
        "2022-blake3-aes-128-gcm" => 16,
        "2022-blake3-aes-256-gcm" => 32,
        _ => 0,
    };
    let (raw, password) = if key_len == 0 {
        (json!({"method": method}), U1.to_string())
    } else {
        let ipsk = vec![7u8; key_len];
        let upsk = ss2022::crypto_user_psk(U1, key_len);
        (
            json!({"method": method, "password": b64(&ipsk)}),
            format!("{}:{}", b64(&ipsk), b64(&upsk)),
        )
    };
    let (k, a) = start_proto("shadowsocks", raw);
    let settings = json!({
        "server": "127.0.0.1", "server_port": a.port(), "method": method, "password": password,
    });
    (k, settings)
}

fn via(settings: &serde_json::Value) -> Arc<Plane> {
    plane(json!({
        "outbounds": [{"tag": "ss", "type": "shadowsocks", "settings": settings}],
        "final": "ss",
    }))
}

#[tokio::test(flavor = "multi_thread")]
async fn ss_outbound_all_methods() {
    let e = echo().await;
    for method in [
        "aes-128-gcm",
        "aes-192-gcm",
        "aes-256-gcm",
        "chacha20-ietf-poly1305",
        "xchacha20-ietf-poly1305",
        "2022-blake3-aes-128-gcm",
        "2022-blake3-aes-256-gcm",
    ] {
        let (_k, settings) = ss_server(method);
        let p = via(&settings);
        let mut s = p
            .dial_tcp(1, peer(), &Target::Ip(e))
            .await
            .unwrap_or_else(|err| panic!("{method}: {err}"));
        ping(&mut s).await;
        // 再来一轮，确认两个方向的计数器都在往前走
        ping(&mut s).await;
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn ss_outbound_large_payload_and_half_close() {
    let e = echo().await;
    for method in ["aes-256-gcm", "2022-blake3-aes-128-gcm"] {
        let (_k, settings) = ss_server(method);
        let p = via(&settings);
        let up = p.dial_tcp(1, peer(), &Target::Ip(e)).await.unwrap();
        let (mut r, mut w) = up.into_split();
        let data: Vec<u8> = (0..300_000u32).map(|i| (i % 251) as u8).collect();
        let sent = data.clone();
        let writer = tokio::spawn(async move {
            w.write_all(&sent).await.unwrap();
            // 半关上行：回显服务读到结束后关连接，下行应读到 EOF
            w.shutdown().await.unwrap();
        });
        let mut got = Vec::new();
        tokio::time::timeout(T, r.read_to_end(&mut got))
            .await
            .unwrap_or_else(|_| panic!("{method}: 读超时"))
            .unwrap();
        writer.await.unwrap();
        assert_eq!(got.len(), data.len(), "{method}");
        assert!(got == data, "{method}: 内容不一致");
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn ss_outbound_wrong_password_gets_nothing() {
    let e = echo().await;
    for method in ["aes-128-gcm", "2022-blake3-aes-128-gcm"] {
        let (_k, mut settings) = ss_server(method);
        settings["password"] = if method.starts_with("2022") {
            json!(format!("{}:{}", b64(&[7u8; 16]), b64(&[9u8; 16])))
        } else {
            json!("not-the-password")
        };
        let p = via(&settings);
        // 拨号本身成功（请求头发出去就算连上），但上游不认，读不到任何回显
        let mut s = p.dial_tcp(1, peer(), &Target::Ip(e)).await.unwrap();
        let _ = s.write_all(b"ping-pong").await;
        let mut b = [0u8; 9];
        let r = tokio::time::timeout(Duration::from_millis(800), s.read_exact(&mut b)).await;
        assert!(!matches!(r, Ok(Ok(_))), "{method}: 错口令不该读到数据");
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn ss_outbound_dead_upstream() {
    // 只绑定不监听、整个测试期间不放手：连过去被拒，别的测试也拿不到这个端口
    // （原先取空闲端口后放手，并发测试偶尔占走它，连接反而成功）。
    let hold = tokio::net::TcpSocket::new_v4().unwrap();
    hold.bind("127.0.0.1:0".parse().unwrap()).unwrap();
    let port = hold.local_addr().unwrap().port();
    let p = via(&json!({
        "server": "127.0.0.1", "server_port": port, "method": "aes-128-gcm", "password": "x",
    }));
    let got = p
        .dial_tcp(1, peer(), &domain("x.test", 443))
        .await
        .unwrap_err();
    assert!(
        got.to_string().starts_with("连接 Shadowsocks 上游: "),
        "{got}"
    );
}

#[test]
fn ss_outbound_config_errors() {
    let e = |settings: serde_json::Value| {
        err(json!({"outbounds": [{"tag": "ss", "type": "ss", "settings": settings}]}))
    };
    let base = |extra: serde_json::Value| {
        let mut v = json!({"server": "192.0.2.1", "server_port": 8388, "method": "aes-128-gcm", "password": "p"});
        v.as_object_mut()
            .unwrap()
            .extend(extra.as_object().unwrap().clone());
        v
    };
    assert!(
        build(json!({"outbounds": [{"tag": "ss", "type": "ss", "settings": base(json!({}))}]}))
            .is_ok()
    );
    assert!(
        e(base(json!({"method": "rc4-md5"})))
            .contains("Shadowsocks 方法 \"rc4-md5\" 不安全或不受支持；仅允许 AEAD/2022 方法")
    );
    assert!(e(base(json!({"method": ""}))).contains("不安全或不受支持"));
    assert!(
        e(base(json!({"plugin": "obfs-local"})))
            .contains("Shadowsocks plugin \"obfs-local\" 尚未支持")
    );
    assert!(
        e(base(json!({"tls": {"enabled": true}})))
            .contains("原生 Shadowsocks 不接受 tls；请使用独立 ShadowTLS 出站")
    );
    assert!(build(json!({"outbounds": [{"tag": "ss", "type": "ss", "settings": base(json!({"tls": {"enabled": false}}))}]})).is_ok());
    assert!(
        e(base(
            json!({"method": "2022-blake3-chacha20-poly1305", "password": b64(&[1u8; 32])})
        ))
        .contains("暂不支持方法")
    );
    // 2022 方法的口令每一段都要是对应长度的 base64
    assert!(
        e(base(
            json!({"method": "2022-blake3-aes-128-gcm", "password": "abc"})
        ))
        .contains("每一段都要是 16 字节密钥的标准 base64")
    );
    assert!(
        e(base(
            json!({"method": "2022-blake3-aes-256-gcm", "password": b64(&[1u8; 16])})
        ))
        .contains("32 字节")
    );
    assert!(e(json!({"method": "aes-128-gcm", "password": "p"})).contains("缺少 server"));
}
