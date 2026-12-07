//! 申请失败的原因码，同 Go 版 `certs/reason.go`（面板 `certReasonText` 与 RUNBOOK 11.5 按这张表翻译）。

use std::time::Duration;

pub const CHALLENGE_PORT_BUSY: &str = "challenge_port_busy";
pub const VALIDATION_FAILED: &str = "validation_failed";
pub const DNS_FAILED: &str = "dns_failed";
pub const DNS_CONFIG_INVALID: &str = "dns_config_invalid";
pub const DNS_PROVIDER_FAILED: &str = "dns_provider_failed";
pub const CAA_FORBIDDEN: &str = "caa_forbidden";
pub const REJECTED_IDENTIFIER: &str = "rejected_identifier";
pub const RATE_LIMITED: &str = "rate_limited";
pub const PAUSED: &str = "paused";
pub const PROFILE_UNSUPPORTED: &str = "profile_unsupported";
pub const ACME_UNREACHABLE: &str = "acme_unreachable";
pub const ACCOUNT_FAILED: &str = "account_failed";
pub const STORE_FAILED: &str = "store_failed";
pub const UNKNOWN: &str = "unknown";

/// 详情最长字节数，同 Go `maxDetailBytes`。
const MAX_DETAIL_BYTES: usize = 1024;

/// 一次申请失败：原因码、详情、CA 要求的等待。
#[derive(Debug, Clone)]
pub(crate) struct IssueError {
    pub code: &'static str,
    pub detail: String,
    pub retry_after: Option<Duration>,
    /// CA 说账户不存在：下次强制重新注册。
    pub account_missing: bool,
}

impl IssueError {
    pub fn new(code: &'static str, detail: impl std::fmt::Display) -> Self {
        Self {
            code,
            detail: clean_detail(&detail.to_string()),
            retry_after: None,
            account_missing: false,
        }
    }
}

impl std::fmt::Display for IssueError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "{}: {}", self.code, self.detail)
    }
}

/// 去掉控制字符与双向排版控制符并按字节截断（在字符边界）。
/// Go `cleanDetail` 只留可打印 ASCII，会把节点端自己的中文报错整句删光；这里保留可打印 Unicode。
pub(super) fn clean_detail(s: &str) -> String {
    let mut out = String::new();
    for c in s.chars() {
        let bidi = matches!(c, '\u{200e}' | '\u{200f}' | '\u{202a}'..='\u{202e}' | '\u{2066}'..='\u{2069}');
        if c.is_control() || bidi {
            continue;
        }
        if out.len() + c.len_utf8() > MAX_DETAIL_BYTES {
            break;
        }
        out.push(c);
    }
    out
}

/// 类型 URN 的末段（`urn:ietf:params:acme:error:dns` → `dns`）。
fn kind(type_urn: &str) -> &str {
    match type_urn.rfind(':') {
        Some(i) if i + 1 < type_urn.len() => &type_urn[i + 1..],
        _ => type_urn,
    }
}

/// 按 CA 返回的问题文档分类（同 Go `classifyProblemDetails`）：有子问题时看第一个子问题的类型。
pub(super) fn from_problem(p: &instant_acme::Problem) -> IssueError {
    let mut type_str = p.r#type.clone().unwrap_or_default();
    let mut detail = p.detail.clone().unwrap_or_default();
    if let Some(sub) = p.subproblems.first() {
        type_str = sub.r#type.clone().unwrap_or_default();
        if let Some(d) = sub.detail.as_deref().filter(|d| !d.is_empty()) {
            detail = if detail.is_empty() {
                d.to_owned()
            } else {
                format!("{detail}; {d}")
            };
        }
    }
    let top = p.r#type.as_deref().map(kind).unwrap_or_default();
    let code = match kind(&type_str) {
        "rateLimited" if detail.to_ascii_lowercase().contains("paused") => PAUSED,
        "rateLimited" => RATE_LIMITED,
        "caa" => CAA_FORBIDDEN,
        "dns" => DNS_FAILED,
        "connection" | "unauthorized" | "incorrectResponse" | "tls" => VALIDATION_FAILED,
        "rejectedIdentifier" | "unsupportedIdentifier" => REJECTED_IDENTIFIER,
        "invalidProfile" => PROFILE_UNSUPPORTED,
        _ => UNKNOWN,
    };
    let mut e = IssueError::new(code, detail);
    e.account_missing = top == "accountDoesNotExist";
    e
}

/// instant-acme 的错误 → 原因码（同 Go `classify`）：CA 的问题文档按类型分；连不上、超时归 acme_unreachable。
pub(super) fn classify(err: &instant_acme::Error) -> IssueError {
    use instant_acme::Error as E;
    match err {
        E::Api(p) => from_problem(p),
        E::Hyper(_) | E::Http(_) | E::InvalidUri(_) | E::Timeout(_) => {
            IssueError::new(ACME_UNREACHABLE, err)
        }
        E::Other(inner) if is_network(inner.as_ref()) => IssueError::new(ACME_UNREACHABLE, err),
        _ => IssueError::new(UNKNOWN, err),
    }
}

/// 错误链里有 hyper 客户端错误或 IO 错误即算连不上。
fn is_network(mut e: &(dyn std::error::Error + 'static)) -> bool {
    loop {
        if e.is::<hyper_util::client::legacy::Error>() || e.is::<std::io::Error>() {
            return true;
        }
        match e.source() {
            Some(s) => e = s,
            None => return false,
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn problem(json: &str) -> instant_acme::Problem {
        serde_json::from_str(json).unwrap()
    }

    #[test]
    fn classify_problems() {
        let cases = [
            (
                r#"{"type":"urn:ietf:params:acme:error:caa","detail":"x"}"#,
                CAA_FORBIDDEN,
            ),
            (r#"{"type":"urn:ietf:params:acme:error:dns"}"#, DNS_FAILED),
            (
                r#"{"type":"urn:ietf:params:acme:error:connection"}"#,
                VALIDATION_FAILED,
            ),
            (
                r#"{"type":"urn:ietf:params:acme:error:rejectedIdentifier"}"#,
                REJECTED_IDENTIFIER,
            ),
            (
                r#"{"type":"urn:ietf:params:acme:error:invalidProfile"}"#,
                PROFILE_UNSUPPORTED,
            ),
            (
                r#"{"type":"urn:ietf:params:acme:error:rateLimited","detail":"too many"}"#,
                RATE_LIMITED,
            ),
            (
                r#"{"type":"urn:ietf:params:acme:error:rateLimited","detail":"account Paused"}"#,
                PAUSED,
            ),
            (
                r#"{"type":"urn:ietf:params:acme:error:malformed"}"#,
                UNKNOWN,
            ),
            (
                r#"{"type":"urn:ietf:params:acme:error:compound","detail":"a","subproblems":[{"type":"urn:ietf:params:acme:error:unauthorized","detail":"b"}]}"#,
                VALIDATION_FAILED,
            ),
        ];
        for (j, want) in cases {
            assert_eq!(from_problem(&problem(j)).code, want, "{j}");
        }
        let c = from_problem(&problem(
            r#"{"type":"urn:ietf:params:acme:error:compound","detail":"a","subproblems":[{"type":"urn:ietf:params:acme:error:dns","detail":"b"}]}"#,
        ));
        assert_eq!(c.detail, "a; b");
        assert!(
            from_problem(&problem(
                r#"{"type":"urn:ietf:params:acme:error:accountDoesNotExist"}"#
            ))
            .account_missing
        );
        assert_eq!(clean_detail("a\nb\u{4e2d}\u{202e}c"), "ab\u{4e2d}c");
        assert!(clean_detail(&"\u{4e2d}".repeat(400)).len() <= 1024);
        assert_eq!(clean_detail(&"x".repeat(2000)).len(), 1024);
        assert_eq!(
            classify(&instant_acme::Error::Timeout(None)).code,
            ACME_UNREACHABLE
        );
    }
}
