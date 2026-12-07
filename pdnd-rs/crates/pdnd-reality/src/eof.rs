//! 对端在消息边界上正常关闭（pdnd 新增，不来自 shoes）。
//!
//! Go 版区分 `io.EOF`（一条消息一个字节都还没收到就关了：扫描器连上就断、客户端主动收摊）
//! 与 `io.ErrUnexpectedEOF`（消息收了半截）。前者不算连接失败、不上报；后者归 truncated。
//! Rust 两种都是 `UnexpectedEof`，这里用一个标记把前者分出来；kind 不变，按 kind 判断的老代码不受影响。

use std::fmt;
use std::io;

/// 正常关闭的标记，经 [`clean_eof`] 包进 `io::Error`。
#[derive(Debug)]
struct CleanEof(&'static str);

impl fmt::Display for CleanEof {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.0)
    }
}

impl std::error::Error for CleanEof {}

/// 一条消息还没收到任何字节对端就关了（Go `io.EOF`）。kind 是 `UnexpectedEof`。
#[must_use]
pub fn clean_eof(what: &'static str) -> io::Error {
    io::Error::new(io::ErrorKind::UnexpectedEof, CleanEof(what))
}

/// 是否 [`clean_eof`] 造出来的错误。
#[must_use]
pub fn is_clean_eof(e: &io::Error) -> bool {
    e.get_ref().is_some_and(|i| i.is::<CleanEof>())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn marks_only_clean_eof() {
        let e = clean_eof("EOF");
        assert_eq!(e.kind(), io::ErrorKind::UnexpectedEof);
        assert_eq!(e.to_string(), "EOF");
        assert!(is_clean_eof(&e));
        assert!(!is_clean_eof(&io::ErrorKind::UnexpectedEof.into()));
        assert!(!is_clean_eof(&io::Error::other("EOF")));
    }
}
