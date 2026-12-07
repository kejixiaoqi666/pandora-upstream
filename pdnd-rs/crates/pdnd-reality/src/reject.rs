//! REALITY 认证判定前被拒的子原因（同 Go 版 `internal/reality/handoff.go` 的 `RejectDetail`），给防御层上报细分
//! reality_reject 用。编号写进上报线格式（DefenseBucket.detail），只增不改。错误文本、kind 与错误链都不变。

use std::error::Error;
use std::fmt;
use std::io;

/// 子原因编号。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
#[repr(u8)]
pub enum RejectDetail {
    Unknown = 0,
    /// 读不出 ClientHello：非 TLS、截断。
    NotTls,
    /// 不支持 TLS 1.3。
    Version,
    /// SNI 不在 server_names 里。
    Sni,
    /// ClientHello 没有 X25519 密钥份额。
    NoKeyShare,
    /// 会话 ID 解不开：公钥不对，或根本是普通浏览器。
    Auth,
    /// 客户端时间与本机偏差超过 max_time_diff。
    TimeSkew,
    /// shortId 不在名单。
    ShortId,
    /// 客户端版本越界。
    ClientVer,
}

/// 挂了子原因的错误：显示、来源都是里层错误。
#[derive(Debug)]
pub struct Rejected {
    pub detail: RejectDetail,
    inner: io::Error,
}

impl fmt::Display for Rejected {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        fmt::Display::fmt(&self.inner, f)
    }
}

impl Error for Rejected {
    fn source(&self) -> Option<&(dyn Error + 'static)> {
        Some(&self.inner)
    }
}

/// 给错误挂上子原因，kind 照旧。
pub(crate) fn rejected(detail: RejectDetail, e: io::Error) -> io::Error {
    rejected_as(e.kind(), detail, e)
}

/// 同 [`rejected`]，另指定 kind（握手处理按 PermissionDenied 判「转给 dest」）。
pub(crate) fn rejected_as(kind: io::ErrorKind, detail: RejectDetail, e: io::Error) -> io::Error {
    io::Error::new(kind, Rejected { detail, inner: e })
}

/// 错误链里挂的子原因；没有为 None。
#[must_use]
pub fn reject_detail(e: &io::Error) -> Option<RejectDetail> {
    let mut cur: Option<&(dyn Error + 'static)> = Some(e);
    while let Some(x) = cur {
        if let Some(r) = x.downcast_ref::<Rejected>() {
            return Some(r.detail);
        }
        cur = match x.downcast_ref::<io::Error>() {
            Some(io) => io.get_ref().map(|i| i as &(dyn Error + 'static)),
            None => x.source(),
        };
    }
    None
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn detail_survives_wrapping_and_keeps_text_and_kind() {
        let e = rejected(
            RejectDetail::ShortId,
            io::Error::new(io::ErrorKind::PermissionDenied, "Invalid short_id"),
        );
        assert_eq!(e.kind(), io::ErrorKind::PermissionDenied);
        assert_eq!(e.to_string(), "Invalid short_id");
        assert_eq!(reject_detail(&e), Some(RejectDetail::ShortId));
        let outer = io::Error::other(e);
        assert_eq!(reject_detail(&outer), Some(RejectDetail::ShortId));
        assert_eq!(reject_detail(&io::Error::other("x")), None);
        assert_eq!(RejectDetail::ClientVer as u8, 8);
    }
}
