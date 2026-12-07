//! 分流用的集合：域名后缀集、网段集、规则集（Go 版 `route/index.go`、`route/ruleset.go` 同口径）。

use std::collections::HashSet;
use std::net::IpAddr;

/// 域名后缀集：后缀必须落在标签边界上（`example.com` 命中自己和 `a.example.com`，不命中 `notexample.com`）。
#[derive(Default)]
pub(crate) struct SuffixSet(HashSet<String>);

impl SuffixSet {
    /// 条目已是小写、不带前导点。
    pub(crate) fn new(list: impl IntoIterator<Item = String>) -> Self {
        Self(list.into_iter().collect())
    }

    pub(crate) fn is_empty(&self) -> bool {
        self.0.is_empty()
    }

    pub(crate) fn matches(&self, mut d: &str) -> bool {
        loop {
            if self.0.contains(d) {
                return true;
            }
            match d.find('.') {
                Some(i) => d = &d[i + 1..],
                None => return false,
            }
        }
    }
}

/// 网段集：编译成合并后的闭区间，二分查找。IPv4 映射地址按 IPv4 判。
#[derive(Default)]
pub(crate) struct IpSet {
    v4: Vec<(u32, u32)>,
    v6: Vec<(u128, u128)>,
}

fn merge<T: Ord + Copy>(mut v: Vec<(T, T)>, next: impl Fn(T) -> Option<T>) -> Vec<(T, T)> {
    v.sort_unstable();
    let mut out: Vec<(T, T)> = Vec::with_capacity(v.len());
    for (lo, hi) in v {
        match out.last_mut() {
            // 重叠或首尾相接的并成一段
            Some(last) if next(last.1).is_none_or(|n| lo <= n) => last.1 = last.1.max(hi),
            _ => out.push((lo, hi)),
        }
    }
    out
}

fn find<T: Ord + Copy>(v: &[(T, T)], x: T) -> bool {
    let i = v.partition_point(|&(lo, _)| lo <= x);
    i > 0 && x <= v[i - 1].1
}

impl IpSet {
    pub(crate) fn new(list: &[(IpAddr, u8)]) -> Self {
        let (mut v4, mut v6) = (Vec::new(), Vec::new());
        for &(ip, bits) in list {
            match ip {
                IpAddr::V4(a) => {
                    let host = u32::MAX.checked_shr(u32::from(bits)).unwrap_or(0);
                    let lo = u32::from(a) & !host;
                    v4.push((lo, lo | host));
                }
                IpAddr::V6(a) => {
                    let host = u128::MAX.checked_shr(u32::from(bits)).unwrap_or(0);
                    let lo = u128::from(a) & !host;
                    v6.push((lo, lo | host));
                }
            }
        }
        Self {
            v4: merge(v4, |x| x.checked_add(1)),
            v6: merge(v6, |x| x.checked_add(1)),
        }
    }

    pub(crate) fn contains(&self, ip: IpAddr) -> bool {
        match ip.to_canonical() {
            IpAddr::V4(a) => find(&self.v4, u32::from(a)),
            IpAddr::V6(a) => find(&self.v6, u128::from(a)),
        }
    }
}

/// 解析网段；单个地址补成 /32 或 /128。报错文字同 Go 版。
pub(crate) fn parse_cidr(s: &str) -> Result<(IpAddr, u8), String> {
    let s = s.trim();
    if let Some((addr, bits)) = s.split_once('/') {
        let bad = || format!("CIDR {s:?} 无效");
        let ip: IpAddr = addr.parse().map_err(|_| bad())?;
        let bits: u8 = bits.parse().map_err(|_| bad())?;
        if bits > if ip.is_ipv4() { 32 } else { 128 } {
            return Err(bad());
        }
        return Ok((ip, bits));
    }
    let ip: IpAddr = s.parse().map_err(|_| format!("IP {s:?} 无效"))?;
    Ok((ip, if ip.is_ipv4() { 32 } else { 128 }))
}

/// 面板下发的大列表（内容 JSON 只认 `domain`、`domain_suffix`、`domain_keyword`、`ip_cidr`）。
/// 命中 = 域名类任一命中，或 IP 落在网段里。
#[derive(Default)]
pub(crate) struct RuleSet {
    domains: HashSet<String>,
    suffixes: SuffixSet,
    keywords: Vec<String>,
    cidrs: IpSet,
}

impl RuleSet {
    pub(crate) fn compile(content: &[u8]) -> Result<Self, String> {
        let bad = |e: String| format!("规则集不是合法的 JSON 对象: {e}");
        let doc: serde_json::Value =
            serde_json::from_slice(content).map_err(|e| bad(e.to_string()))?;
        let obj = doc.as_object().ok_or_else(|| bad("不是对象".into()))?;
        let mut rs = Self::default();
        let mut suffixes = Vec::new();
        let mut cidrs = Vec::new();
        for (key, val) in obj {
            if !matches!(
                key.as_str(),
                "domain" | "domain_suffix" | "domain_keyword" | "ip_cidr"
            ) {
                return Err(bad(format!("未知字段 {key:?}")));
            }
            let list = match val {
                serde_json::Value::Null => continue,
                serde_json::Value::Array(a) => a,
                _ => return Err(bad(format!("{key} 必须是字符串数组"))),
            };
            for item in list {
                let s = item
                    .as_str()
                    .ok_or_else(|| bad(format!("{key} 必须是字符串数组")))?;
                if key == "ip_cidr" {
                    cidrs.push(parse_cidr(s).map_err(|e| format!("规则集的 ip_cidr: {e}"))?);
                    continue;
                }
                let v = s.trim().to_lowercase();
                if v.is_empty() {
                    return Err(format!("规则集的 {key} 含空值"));
                }
                match key.as_str() {
                    "domain" => {
                        rs.domains.insert(v);
                    }
                    "domain_suffix" => suffixes.push(v.trim_start_matches('.').to_owned()),
                    _ => rs.keywords.push(v),
                }
            }
        }
        rs.suffixes = SuffixSet::new(suffixes);
        rs.cidrs = IpSet::new(&cidrs);
        Ok(rs)
    }

    /// 有没有域名类条目（嗅探判定用）。
    pub(crate) fn has_domains(&self) -> bool {
        !self.domains.is_empty() || !self.suffixes.is_empty() || !self.keywords.is_empty()
    }

    pub(crate) fn matches(&self, domain: &str, ip: Option<IpAddr>) -> bool {
        if !domain.is_empty()
            && (self.domains.contains(domain)
                || self.suffixes.matches(domain)
                || self.keywords.iter().any(|k| domain.contains(k.as_str())))
        {
            return true;
        }
        ip.is_some_and(|ip| self.cidrs.contains(ip))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn suffix_on_label_boundary() {
        let s = SuffixSet::new(["example.com".to_owned(), "cn".to_owned()]);
        assert!(s.matches("example.com") && s.matches("a.b.example.com") && s.matches("x.cn"));
        assert!(!s.matches("notexample.com") && !s.matches("example.org") && !s.matches("cn.org"));
    }

    #[test]
    fn ip_set_merges_and_finds() {
        let list: Vec<_> = ["10.0.0.0/9", "10.128.0.0/9", "1.2.3.4", "2001:db8::/32"]
            .iter()
            .map(|s| parse_cidr(s).unwrap())
            .collect();
        let set = IpSet::new(&list);
        assert_eq!(set.v4.len(), 2, "相接的两段并成一段");
        for (ip, want) in [
            ("10.0.0.1", true),
            ("10.255.255.255", true),
            ("11.0.0.0", false),
            ("1.2.3.4", true),
            ("1.2.3.5", false),
            ("::ffff:10.1.1.1", true),
            ("2001:db8:1::1", true),
            ("2001:db9::1", false),
        ] {
            assert_eq!(set.contains(ip.parse().unwrap()), want, "{ip}");
        }
        let all = IpSet::new(&[
            parse_cidr("0.0.0.0/0").unwrap(),
            parse_cidr("::/0").unwrap(),
        ]);
        assert!(
            all.contains("255.255.255.255".parse().unwrap())
                && all.contains("ffff::1".parse().unwrap())
        );
        // 写了主机位的网段按网段算
        let masked = IpSet::new(&[parse_cidr("192.168.1.5/24").unwrap()]);
        assert!(masked.contains("192.168.1.200".parse().unwrap()));
    }

    #[test]
    fn cidr_errors() {
        assert_eq!(
            parse_cidr("1.2.3.4/33").unwrap_err(),
            "CIDR \"1.2.3.4/33\" 无效"
        );
        assert_eq!(parse_cidr("nope").unwrap_err(), "IP \"nope\" 无效");
    }

    #[test]
    fn rule_set_compile_and_match() {
        let rs = RuleSet::compile(
            br#"{"domain":["A.com"],"domain_suffix":[".b.com"],"domain_keyword":["ads"],"ip_cidr":["10.0.0.0/8"]}"#,
        )
        .unwrap();
        assert!(rs.has_domains());
        assert!(
            rs.matches("a.com", None)
                && rs.matches("x.b.com", None)
                && rs.matches("myads.net", None)
        );
        assert!(!rs.matches("c.com", None) && rs.matches("", Some("10.1.1.1".parse().unwrap())));
        assert!(!rs.matches("", Some("11.1.1.1".parse().unwrap())));
        assert!(
            RuleSet::compile(br#"{"geo":[]}"#)
                .err()
                .unwrap()
                .starts_with("规则集不是合法的 JSON 对象")
        );
        assert_eq!(
            RuleSet::compile(br#"{"domain":[" "]}"#).err().unwrap(),
            "规则集的 domain 含空值"
        );
        assert!(
            RuleSet::compile(br#"{"ip_cidr":["x"]}"#)
                .err()
                .unwrap()
                .starts_with("规则集的 ip_cidr: ")
        );
        assert!(
            !RuleSet::compile(br#"{"ip_cidr":["1.1.1.1"]}"#)
                .unwrap()
                .has_domains()
        );
    }
}
