//! `pdnd_node::Kernel` 的实现：编排层只经这一层碰内核。

use std::collections::{BTreeMap, BTreeSet};

use pdnd_node::access::{self, Cursor, Pending, Stats};
use pdnd_node::{
    AuditHit, DefenseWindow, GroupMemberHealth, InboundConfig, KResult, Kernel, KernelError,
    PanelDefenseRules, PanelDefenseSettings, RulesError, RulesResult, User, UserTraffic,
};

use crate::{NativeKernel, plane};

impl Kernel for NativeKernel {
    fn set_inbound_owner(&mut self, tag: &str, scope: &str, node_id: &str) {
        self.owners
            .insert(tag.to_owned(), (scope.to_owned(), node_id.to_owned()));
    }

    fn apply_inbound_with_users(&mut self, cfg: &InboundConfig, users: &[User]) -> KResult {
        let r = self.install(cfg, users);
        self.refresh_served();
        r
    }

    fn apply_inbound(&mut self, cfg: &InboundConfig) -> KResult {
        let r = self.install(cfg, &[]);
        self.refresh_served();
        r
    }

    fn del_inbound(&mut self, tag: &str) -> KResult {
        self.inbounds.remove(tag);
        self.refresh_served();
        Ok(())
    }

    fn add_users(&mut self, tag: &str, users: &[User]) -> KResult {
        let ib = self.inbound(tag)?;
        ib.current.add_users(&ib.chain.expand(users));
        Ok(())
    }

    fn upsert_users(&mut self, tag: &str, users: &[User]) -> KResult {
        // 凭据与用户号不变的记录原样保留（不断线），限速、设备数、连接数上限原地更新。
        let ib = self.inbound(tag)?;
        ib.current.add_users(&ib.chain.expand(users));
        Ok(())
    }

    fn del_users(&mut self, tag: &str, credentials: &[String]) -> KResult {
        let ib = self.inbound(tag)?;
        ib.current
            .del_users(&ib.chain.expand_credentials(credentials));
        Ok(())
    }

    fn get_traffic(&mut self, tag: &str) -> KResult<Vec<UserTraffic>> {
        Ok(self.inbound(tag)?.stats.take())
    }

    fn online_ips(&mut self, tag: &str) -> BTreeMap<i64, Vec<String>> {
        self.inbounds
            .get(tag)
            .map(|ib| ib.stats.online())
            .unwrap_or_default()
    }

    fn inbound_ready(&self, tag: &str) -> KResult {
        self.inbound(tag).map(|_| ())
    }

    fn put_rule_set(&mut self, sha: &str, content: &[u8]) -> KResult {
        plane::put_rule_set(sha, content).map_err(KernelError::msg)
    }

    fn retain_rule_sets(&mut self, keep: &BTreeSet<String>) {
        plane::retain_rule_sets(&|sha| keep.contains(sha));
    }

    fn group_health(&self, tag: &str) -> Vec<GroupMemberHealth> {
        self.inbounds
            .get(tag)
            .map_or_else(Vec::new, |ib| ib.stats.plane.group_health())
    }

    fn take_audit_hits(&mut self, tag: &str) -> Vec<AuditHit> {
        // 删入站时不清这个 tag 的计数（同 Go）：编排层删入站前已取走最后一轮
        self.audits.take(tag)
    }

    fn pending_access(&mut self, max_buckets: usize, max_windows: usize) -> Pending {
        self.access.as_ref().map_or_else(Pending::default, |r| {
            r.pending(access::DEFAULT_PANEL, max_buckets, max_windows)
        })
    }

    fn ack_access(&mut self, cursor: &Cursor) -> std::io::Result<()> {
        self.access
            .as_ref()
            .map_or(Ok(()), |r| r.ack(access::DEFAULT_PANEL, cursor))
    }

    fn access_stats(&self) -> Stats {
        self.access
            .as_ref()
            .map_or_else(Stats::default, |r| r.stats())
    }

    fn drain_defense(&mut self, consumer: &str) -> Option<DefenseWindow> {
        Some(self.errs.guard().drain(consumer))
    }

    fn apply_panel_defense(
        &mut self,
        consumer: &str,
        s: &PanelDefenseSettings,
    ) -> Option<Result<(), String>> {
        Some(self.errs.guard().apply_panel_defense(consumer, s))
    }

    fn apply_panel_rules(
        &mut self,
        consumer: &str,
        r: &PanelDefenseRules,
    ) -> Option<Result<RulesResult, RulesError>> {
        Some(self.errs.guard().apply_panel_rules(consumer, r))
    }
}

/// 停机排空（Go `kernel/shutdown.go`）：先停接新连接，等在途会话自然结束，到时限再强制断开。
/// 只给进程退出用：停接之后不能再装入站（原地换代不会重新监听）。
impl NativeKernel {
    /// 停掉 TCP 类入站的接入任务（TCP 监听、UDP 收包循环），已建立的连接各自的任务不受影响。
    /// QUIC 类（hysteria2/tuic/juicity）同 Go 不在这一步停：关端点就等于断全部连接，留给强制关闭。
    pub fn stop_accepting(&mut self) {
        for ib in self.inbounds.values_mut() {
            if matches!(
                ib.current,
                crate::Gen::Hy2(_) | crate::Gen::Tuic(_) | crate::Gen::Juicity(_)
            ) {
                continue;
            }
            for t in ib.tasks.drain(..) {
                t.abort();
            }
        }
        self.refresh_served();
    }

    /// 仍在线的设备数（各入站按用户去重后的设备之和）；为 0 即没有在途会话。
    #[must_use]
    pub fn live_sessions(&self) -> usize {
        self.inbounds
            .values()
            .map(|ib| ib.stats.online().values().map(Vec::len).sum::<usize>())
            .sum()
    }

    /// 强制断开所有在途连接（关掉每个入站的当前一代）。入站与流量计数保留，之后仍能取最后一轮流量。
    pub fn force_close(&mut self) {
        for ib in self.inbounds.values() {
            ib.current.close();
        }
    }
}

#[cfg(test)]
mod drain_tests {
    use std::net::SocketAddr;
    use std::time::Duration;

    use base64::Engine;
    use pdnd_node::{InboundConfig, Kernel, User};
    use shadowsocks::ProxyClientStream;
    use shadowsocks::config::{ServerConfig, ServerType};
    use shadowsocks::context::Context;
    use shadowsocks::crypto::CipherKind;
    use shadowsocks::relay::socks5::Address;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    use tokio::net::TcpListener;

    use crate::{NativeKernel, set_block_private_destinations, ss2022};

    const U1: &str = "5f8c6a2e-3b1d-4c7a-9e2f-0a1b2c3d4e5f";
    const T: Duration = Duration::from_secs(5);

    fn b64(v: &[u8]) -> String {
        base64::engine::general_purpose::STANDARD.encode(v)
    }

    /// 停接后：新连接连不上，在途连接照常收发；强制关闭后在途连接断开、在线清零，流量仍可取。
    #[tokio::test(flavor = "multi_thread")]
    async fn stop_accept_keeps_live_then_force_close() {
        set_block_private_destinations(false);
        let mut k = NativeKernel::new();
        let port = crate::free_test_port();
        let ipsk = [3u8; 16];
        let cfg = InboundConfig {
            tag: "d".into(),
            listen: "127.0.0.1".into(),
            protocol: "shadowsocks".into(),
            port,
            raw: serde_json::json!({"method": "2022-blake3-aes-128-gcm", "password": b64(&ipsk)})
                .as_object()
                .unwrap()
                .clone(),
        };
        let user = User {
            id: 1,
            uuid: U1.into(),
            ..User::default()
        };
        k.apply_inbound_with_users(&cfg, &[user]).unwrap();

        let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let echo = l.local_addr().unwrap();
        tokio::spawn(async move {
            while let Ok((mut s, _)) = l.accept().await {
                tokio::spawn(async move {
                    let (mut r, mut w) = s.split();
                    let _ = tokio::io::copy(&mut r, &mut w).await;
                });
            }
        });
        let upsk = ss2022::crypto_user_psk(U1, ipsk.len());
        let addr: SocketAddr = ([127, 0, 0, 1], port).into();
        let sc = ServerConfig::new(
            addr,
            format!("{}:{}", b64(&ipsk), b64(&upsk)),
            CipherKind::AEAD2022_BLAKE3_AES_128_GCM,
        )
        .unwrap();
        let ctx = Context::new_shared(ServerType::Local);
        let mut s = ProxyClientStream::connect(ctx.clone(), &sc, Address::SocketAddress(echo))
            .await
            .unwrap();
        let mut one = [0u8; 1];
        s.write_all(b"a").await.unwrap();
        tokio::time::timeout(T, s.read_exact(&mut one))
            .await
            .unwrap()
            .unwrap();
        assert_eq!(k.live_sessions(), 1);

        k.stop_accepting();
        tokio::time::sleep(Duration::from_millis(100)).await;
        assert!(
            tokio::net::TcpStream::connect(addr).await.is_err(),
            "停接后不应再接受新连接"
        );
        s.write_all(b"b").await.unwrap();
        tokio::time::timeout(T, s.read_exact(&mut one))
            .await
            .unwrap()
            .unwrap();
        assert_eq!(&one, b"b");
        assert_eq!(k.live_sessions(), 1);

        k.force_close();
        let r = tokio::time::timeout(T, s.read(&mut one)).await.unwrap();
        assert!(matches!(r, Ok(0) | Err(_)), "{r:?}");
        tokio::time::sleep(Duration::from_millis(100)).await;
        assert_eq!(k.live_sessions(), 0);
        let tr = k.get_traffic("d").unwrap();
        assert_eq!((tr[0].upload, tr[0].download), (2, 2));
    }
}
