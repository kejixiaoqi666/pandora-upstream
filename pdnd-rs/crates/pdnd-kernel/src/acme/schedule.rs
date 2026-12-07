//! 续期时刻与失败退避，同 Go 版 `certs/schedule.go`。

use std::time::{Duration, SystemTime};

use super::reason;

/// IP 标识符用的短期证书档位。
pub const PROFILE_SHORTLIVED: &str = "shortlived";
/// 失败后第一次重试。
pub(super) const FIRST_RETRY: Duration = Duration::from_secs(15 * 60);
/// 退避上限。
pub(super) const MAX_RETRY: Duration = Duration::from_secs(4 * 3600);
/// 80 端口被占：不消耗 CA 额度，按这个间隔重试。
pub(super) const PORT_BUSY_RETRY: Duration = Duration::from_secs(5 * 60);
/// 每张证书查 ARI 的间隔。
pub(super) const ARI_POLL_INTERVAL: Duration = Duration::from_secs(6 * 3600);
/// 不再需要的证书保留多久再删。
pub(super) const UNUSED_KEEP: Duration = Duration::from_secs(7 * 24 * 3600);

/// ±10% 抖动，避免多台节点同一时刻打 CA。
fn jitter(d: Duration) -> Duration {
    if d.is_zero() {
        return d;
    }
    d.mul_f64(0.9 + rand::random::<f64>() * 0.2)
}

/// 标识符对应的档位：IP 用 shortlived，域名用 CA 缺省。
pub(super) fn profile_for(id: &str) -> &'static str {
    if id.parse::<std::net::IpAddr>().is_ok() {
        PROFILE_SHORTLIVED
    } else {
        ""
    }
}

/// 没查到 ARI 时的续期时刻：短期证书过半，其余过三分之二。
pub(super) fn fallback_renew_at(
    not_before: SystemTime,
    not_after: SystemTime,
    profile: &str,
) -> SystemTime {
    let Ok(life) = not_after.duration_since(not_before) else {
        return not_before;
    };
    if life.is_zero() {
        return not_before;
    }
    if profile == PROFILE_SHORTLIVED {
        not_before + life / 2
    } else {
        not_before + life * 2 / 3
    }
}

/// 第 `failures` 次失败后的等待：限速按 Retry-After（不少于首次重试），端口被占固定 5 分钟，
/// 其余 15 分钟起翻倍到 4 小时。
pub(super) fn retry_delay(code: &str, failures: u32, retry_after: Option<Duration>) -> Duration {
    let failures = failures.max(1);
    if code == reason::RATE_LIMITED {
        if let Some(ra) = retry_after.filter(|d| !d.is_zero()) {
            return ra.max(FIRST_RETRY);
        }
    }
    if code == reason::CHALLENGE_PORT_BUSY {
        return jitter(PORT_BUSY_RETRY);
    }
    let mut d = FIRST_RETRY;
    for _ in 1..failures {
        if d >= MAX_RETRY {
            break;
        }
        d *= 2;
    }
    jitter(d.min(MAX_RETRY))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn near(d: Duration, want: Duration) -> bool {
        d >= want.mul_f64(0.9) && d <= want.mul_f64(1.1)
    }

    #[test]
    fn delays_and_renew() {
        assert!(near(retry_delay("unknown", 1, None), FIRST_RETRY));
        assert!(near(retry_delay("unknown", 2, None), FIRST_RETRY * 2));
        assert!(near(retry_delay("unknown", 30, None), MAX_RETRY));
        assert!(near(
            retry_delay(reason::CHALLENGE_PORT_BUSY, 9, None),
            PORT_BUSY_RETRY
        ));
        let h = Duration::from_secs(3600);
        assert_eq!(retry_delay(reason::RATE_LIMITED, 1, Some(h)), h);
        assert_eq!(
            retry_delay(reason::RATE_LIMITED, 1, Some(Duration::from_secs(5))),
            FIRST_RETRY
        );
        let t0 = SystemTime::UNIX_EPOCH;
        let t1 = t0 + Duration::from_secs(90);
        assert_eq!(fallback_renew_at(t0, t1, ""), t0 + Duration::from_secs(60));
        assert_eq!(
            fallback_renew_at(t0, t1, PROFILE_SHORTLIVED),
            t0 + Duration::from_secs(45)
        );
        assert_eq!(fallback_renew_at(t1, t0, ""), t1);
        assert_eq!(profile_for("192.0.2.1"), PROFILE_SHORTLIVED);
        assert_eq!(profile_for("2001:db8::1"), PROFILE_SHORTLIVED);
        assert_eq!(profile_for("a.example"), "");
    }
}
