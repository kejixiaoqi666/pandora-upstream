//! 流量上报不丢与在线地址（Go 版 `node/report.go`）。
//!
//! 内核的 get_traffic 取出即清零，取出来的流量在面板确认落库之前只在缓冲里：
//! - pending 按 (节点, uid) 累加，内存只随用户数增长、不随断线时长增长。
//! - inflight 是已发出、还没收到 TrafficAck 的那一份，每个上报节拍与每次 Welcome 原样重发
//!   （同一 report_id、同样内容，面板按 report_id 去重）；收到 ack 才丢，pending 有东西立刻封下一份。
//! - 一份至多 5000 条；缓冲上限 2^17 条，超限先丢最旧的 inflight，没有 inflight 时丢新出现的 key，都计数。
//!
//! 缓冲只在内存里：进程崩溃最多丢一个节拍的流量。

use std::collections::BTreeMap;

use pdnd_panel::nodev1::{OnlineEntry, OnlineIPs, TrafficEntry, TrafficReport, session_request};

use crate::kernel::UserTraffic;
use crate::server::Server;

const MAX_BUFFERED: usize = 1 << 17;
const MAX_ENTRIES_PER_REPORT: usize = 5000;
const MAX_ONLINE_PER_MESSAGE: usize = 5000;

pub(crate) struct Sealed {
    pub(crate) id: String,
    pub(crate) entries: Vec<TrafficEntry>,
}

#[derive(Default)]
pub(crate) struct TrafficBuffer {
    pub(crate) inflight: Option<Sealed>,
    /// (节点, uid) → (上行, 下行)；BTreeMap 本身有序，封包时按 (节点, uid) 排好。
    pub(crate) pending: BTreeMap<(String, i64), (u64, u64)>,
    pub(crate) dropped_reports: u64,
    pub(crate) dropped_bytes: u64,
}

fn entries_bytes(e: &[TrafficEntry]) -> u64 {
    e.iter().map(|e| e.upload + e.download).sum()
}

impl TrafficBuffer {
    fn size(&self) -> usize {
        self.pending.len() + self.inflight.as_ref().map_or(0, |s| s.entries.len())
    }

    pub(crate) fn is_empty(&self) -> bool {
        self.size() == 0
    }

    /// 合并进 pending，返回因超限丢掉的字节数。
    pub(crate) fn add(&mut self, node: &str, traffic: &[UserTraffic]) -> u64 {
        let mut dropped = 0;
        for t in traffic {
            let (up, down) = (t.upload.max(0) as u64, t.download.max(0) as u64);
            if up == 0 && down == 0 {
                continue;
            }
            let key = (node.to_owned(), t.id);
            if !self.pending.contains_key(&key) && self.size() >= MAX_BUFFERED {
                if self.inflight.is_some() {
                    dropped += self.drop_inflight();
                } else {
                    self.dropped_bytes += up + down;
                    dropped += up + down;
                    continue;
                }
            }
            let e = self.pending.entry(key).or_default();
            e.0 += up;
            e.1 += down;
        }
        dropped
    }

    fn drop_inflight(&mut self) -> u64 {
        let Some(s) = self.inflight.take() else {
            return 0;
        };
        let b = entries_bytes(&s.entries);
        self.dropped_reports += 1;
        self.dropped_bytes += b;
        b
    }

    /// 没有 inflight 时把 pending 的前 5000 条封成新的一份。
    pub(crate) fn seal(&mut self) {
        if self.inflight.is_some() || self.pending.is_empty() {
            return;
        }
        let keys: Vec<(String, i64)> = self
            .pending
            .keys()
            .take(MAX_ENTRIES_PER_REPORT)
            .cloned()
            .collect();
        let entries = keys
            .into_iter()
            .map(|k| {
                let (upload, download) = self.pending.remove(&k).unwrap_or_default();
                TrafficEntry {
                    node_id: k.0,
                    uid: k.1,
                    upload,
                    download,
                    // 链式入口成员（proto chain_code / chain_group）Rust 版还不支持：按普通账号报 0 / 空，面板只乘入口倍率。
                    chain_code: 0,
                    chain_group: String::new(),
                }
            })
            .collect();
        self.inflight = Some(Sealed {
            id: uuid::Uuid::new_v4().to_string(),
            entries,
        });
    }

    pub(crate) fn bytes(&self) -> u64 {
        self.inflight
            .as_ref()
            .map_or(0, |s| entries_bytes(&s.entries))
            + self.pending.values().map(|(u, d)| u + d).sum::<u64>()
    }
}

impl Server {
    /// 上报节拍：取各入站的流量与审计计数交给面板，报在线地址与访问留证，名单落盘。
    pub(crate) fn report(&mut self) {
        for id in self.order.clone() {
            if self.nodes.get(&id).is_some_and(|n| n.started) {
                self.collect_node_traffic(&id);
                self.collect_node_audit(&id);
            }
        }
        self.flush_traffic();
        self.report_online();
        self.report_access();
        self.report_audit();
        self.report_defense();
        self.flush_users_cache();
    }

    /// 从内核取出该入站的增量并入缓冲（删入站前也要调一次）。
    pub(crate) fn collect_node_traffic(&mut self, id: &str) {
        match self.kernel.get_traffic(id) {
            Ok(t) => {
                let dropped = self.traffic.add(id, &t);
                if dropped > 0 {
                    tracing::error!(
                        字节 = dropped,
                        累计丢弃份数 = self.traffic.dropped_reports,
                        累计丢弃字节 = self.traffic.dropped_bytes,
                        "待报流量超过缓冲上限，已丢弃最旧的一批"
                    );
                }
            }
            Err(e) => tracing::error!(node = %id, err = %e, "读取流量失败"),
        }
    }

    /// 有 inflight 就原样重发，没有就封一份新的发出；没连着或队列满就留着。
    pub(crate) fn flush_traffic(&mut self) {
        if !self.connected || self.link.is_none() {
            return;
        }
        self.traffic.seal();
        let Some(s) = &self.traffic.inflight else {
            return;
        };
        let report = TrafficReport {
            report_id: s.id.clone(),
            entries: s.entries.clone(),
        };
        if !self.send(session_request::Body::Traffic(report)) {
            tracing::debug!("流量上报没发出去，留待重发");
        }
    }

    /// 面板已落库这一份：丢掉 inflight，pending 有东西就立刻封下一份发出。
    pub(crate) fn on_traffic_ack(&mut self, report_id: &str) {
        if self
            .traffic
            .inflight
            .as_ref()
            .is_none_or(|s| s.id != report_id)
        {
            tracing::debug!(%report_id, "收到对不上的流量回执，忽略");
            return;
        }
        self.traffic.inflight = None;
        if !self.traffic.pending.is_empty() {
            self.flush_traffic();
        }
    }

    /// 报各节点各用户的在线来源地址；不留缓冲，没连着就跳过（下个节拍是新的快照）。
    fn report_online(&mut self) {
        if !self.connected || self.link.is_none() {
            return;
        }
        let mut entries = Vec::new();
        for id in &self.order {
            if !self.nodes.get(id).is_some_and(|n| n.started) {
                continue;
            }
            // BTreeMap 按 uid 有序。
            for (uid, ips) in self.kernel.online_ips(id) {
                if !ips.is_empty() {
                    entries.push(OnlineEntry {
                        node_id: id.clone(),
                        uid,
                        ips,
                    });
                }
            }
        }
        for chunk in entries.chunks(MAX_ONLINE_PER_MESSAGE) {
            let msg = OnlineIPs {
                entries: chunk.to_vec(),
            };
            if !self.send(session_request::Body::Online(msg)) {
                tracing::debug!("在线地址没发出去，等下个节拍");
                return;
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn t(id: i64, up: i64, down: i64) -> UserTraffic {
        UserTraffic {
            id,
            upload: up,
            download: down,
        }
    }

    #[test]
    fn merges_seals_and_caps() {
        let mut b = TrafficBuffer::default();
        b.add("n2", &[t(1, 5, 5)]);
        b.add("n1", &[t(2, 1, 0), t(1, -3, 2), t(9, 0, 0)]);
        b.add("n1", &[t(2, 1, 1)]);
        b.seal();
        let s = b.inflight.as_ref().unwrap();
        let got: Vec<_> = s
            .entries
            .iter()
            .map(|e| (e.node_id.as_str(), e.uid, e.upload, e.download))
            .collect();
        assert_eq!(got, vec![("n1", 1, 0, 2), ("n1", 2, 2, 1), ("n2", 1, 5, 5)]);
        // 有 inflight 时再封不变
        let id = s.id.clone();
        b.add("n1", &[t(3, 1, 1)]);
        b.seal();
        assert_eq!(b.inflight.as_ref().unwrap().id, id);
        assert_eq!(b.bytes(), 17);

        // 超限：有 inflight 先丢 inflight
        let mut b = TrafficBuffer::default();
        let many: Vec<_> = (0..MAX_BUFFERED as i64).map(|i| t(i, 1, 0)).collect();
        b.add("n", &many);
        b.seal();
        assert_eq!(b.size(), MAX_BUFFERED);
        let dropped = b.add("m", &[t(1, 1, 0)]);
        assert_eq!(dropped, MAX_ENTRIES_PER_REPORT as u64);
        assert_eq!(b.dropped_reports, 1);
        // 没有 inflight 且满了：丢新 key
        let mut b = TrafficBuffer::default();
        b.add("n", &many);
        assert_eq!(b.add("m", &[t(1, 2, 3)]), 5);
        assert_eq!(b.size(), MAX_BUFFERED);
    }
}
