//! 预共享回环：测试里用 str0m DirectApi 当 `controlling` 一侧（照 Go 客户端：建好后在带内开 `stream` 通道）。

use std::sync::Arc;
use std::time::Duration;

use str0m::Event;
use str0m::channel::ChannelId;

use super::super::peer::tests::{Client, echo, loopback};
use super::super::peer::{CHANNEL_LABEL, CHANNEL_PROTOCOL, MAX_MESSAGE as CHUNK};
use super::super::pool::SERVER_IDLE;
use super::super::preshared::{self, Params};
use super::super::registry::Registry;
use super::super::signal::credential;
use super::*;

pub(crate) const SCOPE: &str = "0123456789abcdef0123456789abcdef";
pub(crate) const SESSION: &str = "00000000000000000000000000000001";

/// 客户端一侧：本端描述（controlling / DTLS 客户端）。
pub(crate) fn client_params(
    c: &mut Client,
    scope: &str,
    user: &str,
    session: &str,
    pw: &str,
) -> String {
    let now = unix_now();
    let mut api = c.rtc.direct_api();
    api.set_local_ice_credentials(IceCreds {
        ufrag: "clientufrag1".into(),
        pass: "clientpassword0123456789abcd".into(),
    });
    let fp = fingerprint_hex(&api.local_dtls_fingerprint().bytes);
    let p = Params {
        version: 1,
        scope: scope.into(),
        user: user.into(),
        session: session.into(),
        role: "controlling".into(),
        issued_at: now,
        expires_at: now + 60,
        ice: Ice {
            ufrag: "clientufrag1".into(),
            password: "clientpassword0123456789abcd".into(),
            ice_lite: false,
        },
        candidates: vec![Candidate {
            foundation: "1".into(),
            priority: 2_130_706_431,
            address: c.local.ip().to_string(),
            protocol: 1,
            port: c.local.port(),
            typ: "host".into(),
            component: 1,
            related_address: String::new(),
            related_port: 0,
            tcp_type: String::new(),
            sdp_mid: String::new(),
            sdp_mline_index: 0,
        }],
        dtls: Dtls {
            role: DTLS_CLIENT,
            fingerprints: vec![Fingerprint {
                algorithm: "sha-256".into(),
                value: fp,
            }],
        },
        sctp: Sctp {
            max_message_size: MAX_MESSAGE,
        },
        proof: String::new(),
    };
    p.sign(&credential(pw)).unwrap().1
}

/// 客户端按服务端描述起 ICE / DTLS / SCTP。
pub(crate) fn client_start(c: &mut Client, server: &Params) {
    for cand in &server.candidates {
        let line = format!(
            "candidate:{} 1 udp {} {} {} typ host",
            cand.foundation, cand.priority, cand.address, cand.port
        );
        c.rtc
            .add_remote_candidate(RtcCandidate::from_sdp_string(&line).unwrap());
    }
    let mut api = c.rtc.direct_api();
    api.set_ice_controlling(true);
    api.set_remote_ice_credentials(IceCreds {
        ufrag: server.ice.ufrag.clone(),
        pass: server.ice.password.clone(),
    });
    api.set_remote_fingerprint(RtcFingerprint {
        hash_func: "sha-256".into(),
        bytes: parse_fingerprint(&server.dtls.fingerprints[0].value).unwrap(),
    });
    api.start_dtls(true).unwrap();
    api.start_sctp(true);
}

async fn prepare_on(
    reg: &Arc<Registry>,
    user: &str,
    session: &str,
    pw: &str,
) -> Option<(String, Handle)> {
    let cred = credential(pw);
    reg.prepare(
        user,
        session,
        "controlled",
        60,
        cred,
        "127.0.0.1".parse().unwrap(),
        loopback(),
        move |_| Some(cred),
    )
    .await
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn preshared_round_trip_and_single_use() {
    let reg = Registry::new(SCOPE.into()).unwrap();
    let (wire, h) = prepare_on(&reg, "u1", SESSION, "pw").await.unwrap();
    // 服务端描述可被客户端用同一口令验证；指纹是小写
    let server = preshared::decode(wire.as_bytes(), &credential("pw"), unix_now(), &|ip| {
        ip.is_loopback()
    })
    .unwrap();
    assert_eq!(server.role, "controlled");
    assert_eq!(server.dtls.role, DTLS_SERVER);
    assert!(
        server.dtls.fingerprints[0]
            .value
            .bytes()
            .all(|b| !b.is_ascii_uppercase())
    );

    let mut c = Client::new().await;
    let cw = client_params(&mut c, SCOPE, "u1", SESSION, "pw");
    let cred = Some(credential("pw"));
    // 错的描述（别的口令签的）不消耗资格
    let mut c2 = Client::new().await;
    let bad = client_params(&mut c2, SCOPE, "u1", SESSION, "other");
    assert!(
        reg.start(
            "u1",
            SESSION,
            bad.as_bytes(),
            cred,
            |_| true,
            Duration::ZERO,
            echo()
        )
        .await
        .is_none()
    );
    assert!(!reg.watch("u1", SESSION));
    // setup 收到的就是准备时交出的句柄
    let r2 = reg.clone();
    let cw2 = cw.clone();
    let start = tokio::spawn(async move {
        r2.start(
            "u1",
            SESSION,
            cw2.as_bytes(),
            cred,
            |_| true,
            SERVER_IDLE,
            echo(),
        )
        .await
    });
    client_start(&mut c, &server);
    c.pump(|_, e| matches!(e, Event::Connected).then_some(()))
        .await
        .unwrap();
    let id: ChannelId = c
        .rtc
        .direct_api()
        .create_data_channel(Client::config(CHANNEL_LABEL, CHANNEL_PROTOCOL));
    c.pump(|_, e| matches!(e, Event::ChannelOpen(x, _) if x == id).then_some(()))
        .await
        .unwrap();
    let started = start.await.unwrap().expect("服务端启动失败");
    assert!(!started.is_done());
    assert_eq!(h.channels(), 1);
    // 回显
    let payload: Vec<u8> = (0..40_000).map(|i| (i % 253) as u8).collect();
    for part in payload.chunks(CHUNK) {
        assert!(c.rtc.channel(id).unwrap().write(true, part).unwrap());
    }
    let mut got = Vec::new();
    while got.len() < payload.len() {
        let d = c
            .pump(|_, e| match e {
                Event::ChannelData(d) if d.id == id => Some(d.data),
                _ => None,
            })
            .await
            .expect("等回显超时");
        got.extend_from_slice(&d);
    }
    assert_eq!(got, payload);
    // 已消费：同一描述不能再启动
    assert!(
        reg.start(
            "u1",
            SESSION,
            cw.as_bytes(),
            cred,
            |_| true,
            Duration::ZERO,
            echo()
        )
        .await
        .is_none()
    );
    // 撤销用户：对端被关，watch 报关闭
    reg.revoke("u1");
    tokio::time::timeout(Duration::from_secs(5), h.done())
        .await
        .unwrap();
    assert!(reg.watch("u1", SESSION));
}

#[tokio::test]
async fn setup_failure_closes_and_consumes() {
    let reg = Registry::new(SCOPE.into()).unwrap();
    let (_, h) = prepare_on(&reg, "u1", SESSION, "pw").await.unwrap();
    let mut c = Client::new().await;
    let cw = client_params(&mut c, SCOPE, "u1", SESSION, "pw");
    let cred = Some(credential("pw"));
    // 凭据已变：拒，不消费
    assert!(
        reg.start(
            "u1",
            SESSION,
            cw.as_bytes(),
            Some(credential("new")),
            |_| true,
            Duration::ZERO,
            echo()
        )
        .await
        .is_none()
    );
    assert!(!h.is_done());
    // 宿主登记失败：关对端，资格已用掉
    assert!(
        reg.start(
            "u1",
            SESSION,
            cw.as_bytes(),
            cred,
            |_| false,
            Duration::ZERO,
            echo()
        )
        .await
        .is_none()
    );
    tokio::time::timeout(Duration::from_secs(2), h.done())
        .await
        .unwrap();
    tokio::time::sleep(Duration::from_millis(50)).await;
    assert!(reg.watch("u1", SESSION));
}
