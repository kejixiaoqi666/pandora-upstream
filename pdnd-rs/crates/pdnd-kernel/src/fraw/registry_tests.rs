//! 准备表上限、墓碑、撤销、到期；对端池名额。

use super::super::peer::Phase;
use super::super::peer::tests::loopback;
use super::super::pool::{MAX_PEERS, Pool};
use super::super::signal::credential;
use super::*;

const SCOPE: &str = "0123456789abcdef0123456789abcdef";

fn sid(n: u32) -> String {
    format!("{n:032x}")
}

async fn prep(reg: &Arc<Registry>, user: &str, session: &str, lifetime: i64) -> Option<Handle> {
    let cred = credential("pw");
    reg.prepare(
        user,
        session,
        "controlled",
        lifetime,
        cred,
        "127.0.0.1".parse().unwrap(),
        loopback(),
        move |_| Some(cred),
    )
    .await
    .map(|(_, h)| h)
}

#[tokio::test]
async fn limits_tombstones_and_revoke() {
    assert!(Registry::new("bad".into()).is_none());
    let reg = Registry::new(SCOPE.into()).unwrap();
    assert_eq!(reg.scope(), SCOPE);
    let mut hs = Vec::new();
    for i in 1..=4 {
        hs.push(prep(&reg, "a", &sid(i), 60).await.unwrap());
    }
    // 每用户 4 个
    assert!(prep(&reg, "a", &sid(5), 60).await.is_none());
    // 会话号唯一、非法会话号与时效
    assert!(prep(&reg, "b", &sid(1), 60).await.is_none());
    assert!(prep(&reg, "b", &sid(0), 60).await.is_none());
    assert!(prep(&reg, "b", &sid(9), 0).await.is_none());
    assert!(prep(&reg, "b", &sid(9), 301).await.is_none());
    let hb = prep(&reg, "b", &sid(6), 60).await.unwrap();
    assert_eq!(reg.counts(), (5, 5));
    assert!(!reg.watch("a", &sid(1)));
    assert!(reg.watch("b", &sid(1)), "别人的会话算关闭");
    assert!(reg.watch("a", &sid(77)), "没有记录算关闭");
    reg.revoke("a");
    for h in &hs {
        tokio::time::timeout(Duration::from_secs(1), h.done())
            .await
            .unwrap();
    }
    assert!(reg.watch("a", &sid(1)));
    // 墓碑还在：同一会话号不能再准备；名额已归还
    assert_eq!(reg.counts(), (5, 1));
    assert!(prep(&reg, "a", &sid(1), 60).await.is_none());
    assert!(prep(&reg, "a", &sid(7), 60).await.is_some());
    assert!(!hb.is_done());
    // 收集后凭据变了：拒，名额归还
    let cred = credential("pw");
    let r = reg
        .prepare(
            "c",
            &sid(8),
            "controlled",
            60,
            cred,
            "127.0.0.1".parse().unwrap(),
            loopback(),
            |_| Some(credential("changed")),
        )
        .await;
    assert!(r.is_none());
    assert_eq!(reg.counts().1, 2);
    reg.close();
    assert_eq!(reg.counts(), (0, 0));
    tokio::time::timeout(Duration::from_secs(1), hb.done())
        .await
        .unwrap();
    assert!(prep(&reg, "d", &sid(10), 60).await.is_none());
}

#[tokio::test]
async fn expired_prepared_peer_is_swept() {
    let reg = Registry::new(SCOPE.into()).unwrap();
    let h = prep(&reg, "a", &sid(1), 1).await.unwrap();
    tokio::time::timeout(Duration::from_secs(4), h.done())
        .await
        .unwrap();
    assert!(reg.watch("a", &sid(1)));
    // 被关的准备对象也会被扫走
    let h = prep(&reg, "a", &sid(2), 60).await.unwrap();
    h.close();
    tokio::time::timeout(Duration::from_secs(3), h.done())
        .await
        .unwrap();
    assert_eq!(reg.counts().1, 0);
}

#[tokio::test]
async fn pool_caps_and_releases() {
    let pool = Arc::new(Pool::default());
    let mut rs: Vec<_> = (0..MAX_PEERS).map(|_| pool.reserve().unwrap()).collect();
    assert!(pool.reserve().is_none());
    drop(rs.pop());
    assert_eq!(pool.len(), MAX_PEERS - 1);
    let (h, tx) = Handle::new();
    assert!(pool.reserve().unwrap().commit(&h));
    assert!(pool.reserve().is_none());
    // 对端结束后腾位
    tx.send_replace(Phase::Done);
    tokio::time::sleep(Duration::from_millis(50)).await;
    assert_eq!(pool.len(), MAX_PEERS - 1);
    drop(rs);
    assert_eq!(pool.len(), 0);
    pool.close();
    assert!(pool.reserve().is_none());
}
