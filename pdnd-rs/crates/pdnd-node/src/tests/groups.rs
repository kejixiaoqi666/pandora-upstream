//! 心跳里的出站组成员健康（Go `groupHealth`）：只报已起来的入站，内核没有组时不带。

use pdnd_panel::nodev1::OutboundGroupMember;

use super::*;
use crate::kernel::GroupMemberHealth;

#[test]
fn heartbeat_reports_group_health_for_started_nodes() {
    let mut r = Rig::new(None, "s");
    r.welcome();
    r.k.st().groups.insert(
        "a".into(),
        vec![
            GroupMemberHealth {
                group: "g".into(),
                member: "m1".into(),
                up: true,
            },
            GroupMemberHealth {
                group: "g".into(),
                member: "m2".into(),
                up: false,
            },
        ],
    );
    // b 不在配置里：内核有数据也不报
    r.k.st().groups.insert(
        "b".into(),
        vec![GroupMemberHealth {
            group: "x".into(),
            member: "y".into(),
            up: true,
        }],
    );
    r.config(vec![nc("a", 8443)]);
    r.link.take();
    r.s.send_heartbeat();
    let rts = runtimes(&r.link.take());
    assert_eq!(
        rts[0].outbound_groups,
        vec![
            OutboundGroupMember {
                group: "g".into(),
                member: "m1".into(),
                up: true,
            },
            OutboundGroupMember {
                group: "g".into(),
                member: "m2".into(),
                up: false,
            },
        ]
    );
    // 入站停掉后不再报
    r.config(vec![]);
    r.config(vec![nc("c", 9443)]);
    r.link.take();
    r.s.send_heartbeat();
    let rts = runtimes(&r.link.take());
    assert_eq!(rts.len(), 1);
    assert!(rts[0].outbound_groups.is_empty());
}
