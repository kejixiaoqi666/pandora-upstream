//! Go `encoding/json` 的输出口径：fraw 预共享的 MAC 算在 Go `json.Marshal` 的结果上，
//! 两端要逐字节一致，所以字符串转义与 RawMessage 紧凑化照 Go 写（不能用 serde_json 的输出）。
//!
//! - 字符串：`"` `\` 与控制字符转义（`\b \f \n \r \t`，其余 `\u00xx` 小写十六进制），
//!   另按 Go 缺省的 HTML 安全把 `<` `>` `&` 与 U+2028 / U+2029 写成反斜杠 u 加 4 位十六进制；
//! - RawMessage：去掉字符串外的空白，字符串里同样替换 `<` `>` `&` 与 U+2028 / U+2029，其余原样。

const HEX: &[u8; 16] = b"0123456789abcdef";

/// 按 Go 口径写一个 JSON 字符串（带引号）。
pub(crate) fn string(out: &mut String, s: &str) {
    out.push('"');
    for c in s.chars() {
        match c {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\u{8}' => out.push_str("\\b"),
            '\u{c}' => out.push_str("\\f"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            '<' | '>' | '&' | '\u{2028}' | '\u{2029}' => unicode(out, c as u32),
            c if (c as u32) < 0x20 => unicode(out, c as u32),
            c => out.push(c),
        }
    }
    out.push('"');
}

fn unicode(out: &mut String, v: u32) {
    out.push_str("\\u");
    for shift in [12, 8, 4, 0] {
        out.push(HEX[((v >> shift) & 0xf) as usize] as char);
    }
}

/// Go 对 `json.RawMessage`（Marshaler 输出）做的紧凑化 + HTML 转义。输入须已是合法 JSON。
pub(crate) fn compact(out: &mut String, raw: &str) {
    let (mut in_str, mut escaped) = (false, false);
    for c in raw.chars() {
        if in_str {
            if escaped {
                escaped = false;
                out.push(c);
                continue;
            }
            match c {
                '\\' => {
                    escaped = true;
                    out.push(c);
                }
                '"' => {
                    in_str = false;
                    out.push(c);
                }
                '<' | '>' | '&' | '\u{2028}' | '\u{2029}' => unicode(out, c as u32),
                c => out.push(c),
            }
            continue;
        }
        match c {
            ' ' | '\t' | '\n' | '\r' => {}
            '"' => {
                in_str = true;
                out.push(c);
            }
            c => out.push(c),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    /// 反斜杠 u 转义（测试里拼出来，源码里不直接写转义序列）。
    fn u(hex: &str) -> String {
        format!("{}u{hex}", '\\')
    }

    #[test]
    fn strings_like_go() {
        let mut s = String::new();
        string(&mut s, "a<b>&\"\\\n\t\u{1}\u{8}\u{c}\u{2028}é");
        let want = format!(
            r#""a{}b{}{}\"\\\n\t{}\b\f{}é""#,
            u("003c"),
            u("003e"),
            u("0026"),
            u("0001"),
            u("2028")
        );
        assert_eq!(s, want);
    }

    #[test]
    fn compacts_like_go() {
        let mut s = String::new();
        compact(&mut s, "{ \"a\" : [1, 2],\n \"b\": \"x <y> \\\" &\" }");
        let want = format!(
            r#"{{"a":[1,2],"b":"x {}y{} \" {}"}}"#,
            u("003c"),
            u("003e"),
            u("0026")
        );
        assert_eq!(s, want);
    }
}
