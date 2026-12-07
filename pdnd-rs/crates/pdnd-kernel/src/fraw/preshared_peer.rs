//! 预共享对端（同 Go `PreparePreshared` / `PresharedPeer.Start`）：不走 SDP，直接用 str0m DirectApi
//! 跑完整的 ICE / DTLS / SCTP。准备阶段只绑 socket、生成证书与 ICE 口令并签出本端描述，不起任务；
//! 启动时校验对端描述后起与动态路径同一个驱动（通道名额、帧、回收口径都共用）。
//!
//! 与 Go 的差别：只宣告信令连接本地 IP 上的一个 host 候选（同动态路径）；准备对象到期由登记表扫走，
//! 不为每个准备对象起计时任务。

use std::net::IpAddr;
use std::time::{Instant, SystemTime, UNIX_EPOCH};

use rand::Rng;
use rand::distr::Alphanumeric;
use str0m::Candidate as RtcCandidate;
use str0m::config::Fingerprint as RtcFingerprint;
use str0m::ice::IceCreds;
use tokio::sync::watch;

use super::peer::{self, Allow, Handle, OnStream, Opts, Parts, Phase};
use super::preshared::{
    Candidate, DTLS_CLIENT, DTLS_SERVER, Dtls, Fingerprint, Ice, MAX_MESSAGE, Params, Sctp,
};
use super::signal::Credential;

/// 当前 Unix 秒。
pub(crate) fn unix_now() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| d.as_secs() as i64)
}

/// 准备参数。
pub(crate) struct PrepOpts<'a> {
    pub(crate) local_ip: IpAddr,
    pub(crate) scope: &'a str,
    pub(crate) user: &'a str,
    pub(crate) session: &'a str,
    /// `controlled`（服务端）或 `controlling`。
    pub(crate) role: &'a str,
    /// 描述有效秒数（1..=300）。
    pub(crate) lifetime: i64,
    pub(crate) cred: &'a Credential,
    /// 本端与远端候选共用的地址策略（同 Go `AllowIP`）。
    pub(crate) allow: Allow,
}

/// 已准备、未启动的对端：持有 socket、证书、ICE 口令与签好的本端描述。
pub(crate) struct Prepared {
    parts: Option<Parts>,
    phase: Option<watch::Sender<Phase>>,
    handle: Handle,
    local: Params,
    wire: String,
    allow: Allow,
}

impl Drop for Prepared {
    fn drop(&mut self) {
        // 没启动就被丢掉（到期、撤销、启动失败）：句柄随即结束，名额跟着释放
        if let Some(tx) = self.phase.take() {
            tx.send_replace(Phase::Done);
        }
    }
}

/// `[A-Za-z0-9]` 随机串（ICE 口令字符集的子集）。
fn ice_text(n: usize) -> String {
    rand::rng()
        .sample_iter(Alphanumeric)
        .take(n)
        .map(char::from)
        .collect()
}

/// 指纹按 `xx:xx:…` 小写输出（pion 比较时不分大小写）。
fn fingerprint_hex(b: &[u8]) -> String {
    let mut s = String::with_capacity(b.len() * 3);
    for (i, x) in b.iter().enumerate() {
        if i > 0 {
            s.push(':');
        }
        s.push_str(&format!("{x:02x}"));
    }
    s
}

fn parse_fingerprint(v: &str) -> Option<Vec<u8>> {
    v.split(':')
        .map(|h| u8::from_str_radix(h, 16).ok())
        .collect()
}

/// 准备一个预共享对端并签出本端描述。
pub(crate) async fn prepare(o: PrepOpts<'_>) -> Option<Prepared> {
    if !(1..=300).contains(&o.lifetime) {
        return None;
    }
    let (sock, local_addr) = peer::bind(o.local_ip).await?;
    let mut rtc = peer::config(false).build(Instant::now());
    let cand = RtcCandidate::host(local_addr, "udp").ok()?;
    // 外部取不到 str0m 的 foundation 字段，从它的 SDP 文本里拿（`candidate:<foundation> 1 udp ...`）
    let sdp = cand.to_sdp_string();
    let foundation = sdp
        .strip_prefix("candidate:")?
        .split(' ')
        .next()?
        .to_string();
    let priority = cand.prio();
    rtc.add_local_candidate(cand)?;
    let creds = IceCreds {
        ufrag: ice_text(16),
        pass: ice_text(32),
    };
    let mut api = rtc.direct_api();
    api.set_local_ice_credentials(creds.clone());
    let fp = api.local_dtls_fingerprint();
    if fp.hash_func != "sha-256" {
        return None;
    }
    let fp = fingerprint_hex(&fp.bytes);
    let now = unix_now();
    let ip = local_addr.ip().to_canonical();
    let params = Params {
        version: 1,
        scope: o.scope.to_string(),
        user: o.user.to_string(),
        session: o.session.to_string(),
        role: o.role.to_string(),
        issued_at: now,
        expires_at: now + o.lifetime,
        ice: Ice {
            ufrag: creds.ufrag,
            password: creds.pass,
            ice_lite: false,
        },
        candidates: vec![Candidate {
            foundation,
            priority,
            address: ip.to_string(),
            protocol: 1,
            port: local_addr.port(),
            typ: "host".into(),
            component: 1,
            related_address: String::new(),
            related_port: 0,
            tcp_type: String::new(),
            sdp_mid: String::new(),
            sdp_mline_index: 0,
        }],
        dtls: Dtls {
            role: if o.role == "controlling" {
                DTLS_CLIENT
            } else {
                DTLS_SERVER
            },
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
    if !params.validate(now, &*o.allow) {
        return None;
    }
    let (local, wire) = params.sign(o.cred)?;
    let (handle, phase) = Handle::new();
    Some(Prepared {
        parts: Some(Parts {
            rtc,
            sock,
            local: local_addr,
        }),
        phase: Some(phase),
        handle,
        local,
        wire,
        allow: o.allow,
    })
}

impl Prepared {
    pub(crate) fn wire(&self) -> &str {
        &self.wire
    }

    pub(crate) fn handle(&self) -> &Handle {
        &self.handle
    }

    pub(crate) fn expires_at(&self) -> i64 {
        self.local.expires_at
    }

    /// 解码并核对对端描述（同 Go `Start` 开头与登记表的配对检查）：同 scope / 用户 / 会话、角色相反。
    pub(crate) fn check_remote(&self, wire: &[u8], cred: &Credential, now: i64) -> Option<Params> {
        let r = super::preshared::decode(wire, cred, now, &*self.allow)?;
        let ok = r.scope == self.local.scope
            && r.user == self.local.user
            && r.session == self.local.session
            && r.role != self.local.role
            && now < self.local.expires_at;
        ok.then_some(r)
    }

    /// 按对端描述起 ICE / DTLS / SCTP 并起驱动；之后用句柄等建好（15 秒限期在驱动里）。
    pub(crate) fn start(
        mut self,
        remote: &Params,
        idle: std::time::Duration,
        on_stream: OnStream,
    ) -> bool {
        if self.handle.killed() {
            return false;
        }
        let (Some(mut parts), Some(phase)) = (self.parts.take(), self.phase.take()) else {
            return false;
        };
        let Some(fp) = parse_fingerprint(&remote.dtls.fingerprints[0].value) else {
            return false;
        };
        let controlling = self.local.role == "controlling";
        let rtc = &mut parts.rtc;
        for c in &remote.candidates {
            let line = format!(
                "candidate:{} 1 udp {} {} {} typ host",
                c.foundation, c.priority, c.address, c.port
            );
            let Ok(c) = RtcCandidate::from_sdp_string(&line) else {
                return false;
            };
            rtc.add_remote_candidate(c);
        }
        let mut api = rtc.direct_api();
        api.set_ice_controlling(controlling);
        api.set_remote_ice_credentials(IceCreds {
            ufrag: remote.ice.ufrag.clone(),
            pass: remote.ice.password.clone(),
        });
        api.set_remote_fingerprint(RtcFingerprint {
            hash_func: "sha-256".into(),
            bytes: fp,
        });
        // DTLS 角色随描述（受控 = 服务端）；pion ORTC 无论角色都发 SCTP INIT，受控一侧等对方发起
        if api.start_dtls(controlling).is_err() {
            return false;
        }
        api.start_sctp(controlling);
        let opts = Opts {
            local_ip: parts.local.ip(),
            idle,
            allow_remote: self.allow.clone(),
            media: false,
        };
        peer::spawn(parts, &self.handle, phase, opts, on_stream);
        true
    }
}

#[cfg(test)]
#[path = "preshared_peer_tests.rs"]
pub(crate) mod tests;
