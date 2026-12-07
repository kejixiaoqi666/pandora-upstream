//! 分流规则引擎（Go 版 `route/rule.go` 同口径）。
//!
//! 规则从上到下第一条命中即用它的出站，全不中走 `final`。一条规则里多个条件是与，
//! 同一条件的多个取值是或；空匹配器无条件命中。匹配器键、取值写法与报错文字同 Go 版。
//!
//! 嗅探信息还没有时，`app_protocol` 条件与没域名时的域名类条件判「待定」，见 [`Engine::needs_sniff`]。

mod set;
#[cfg(test)]
mod tests;

use std::collections::{HashMap, HashSet};
use std::net::IpAddr;
use std::sync::Arc;

use serde_json::{Map, Value};

pub(crate) use set::RuleSet;
use set::{IpSet, SuffixSet, parse_cidr};

/// 选出站时看的连接信息。
#[derive(Debug, Clone, Default)]
pub(crate) struct Meta {
    /// 目标域名（目标是 IP 时为空）。
    pub(crate) domain: String,
    pub(crate) ip: Option<IpAddr>,
    pub(crate) port: u16,
    pub(crate) source_ip: Option<IpAddr>,
    pub(crate) source_port: u16,
    /// `tcp` / `udp`。
    pub(crate) network: &'static str,
    /// 入站协议名。
    pub(crate) protocol: String,
    /// 嗅探出的应用层协议（没嗅探或没认出为空）。
    pub(crate) app_protocol: &'static str,
    pub(crate) chain_code: i64,
}

/// 面板下发的一条规则。
pub(crate) struct RawRule<'a> {
    pub(crate) matcher: Option<&'a Map<String, Value>>,
    pub(crate) outbound: &'a str,
    pub(crate) audit: i64,
}

#[derive(Default)]
struct Rule {
    outbound: String,
    audit: i64,
    empty: bool,
    networks: Option<HashSet<String>>,
    protos: Option<HashSet<String>>,
    chain_codes: Option<HashSet<i64>>,
    ports: Option<Ports>,
    source_ports: Option<Ports>,
    cidrs: Option<IpSet>,
    source_cidrs: Option<IpSet>,
    app_protos: Option<HashSet<String>>,
    domains: HashSet<String>,
    suffixes: SuffixSet,
    keywords: Vec<String>,
    regexes: Vec<regex::Regex>,
    rule_sets: Vec<Arc<RuleSet>>,
}

#[derive(Default)]
struct Ports {
    exact: HashSet<u16>,
    ranges: Vec<(u16, u16)>,
}

impl Ports {
    fn add(&mut self, list: &[String]) -> Result<(), String> {
        for s in list {
            let s = s.trim();
            if let Some((lo, hi)) = s.split_once('-') {
                match (lo.trim().parse::<u16>(), hi.trim().parse::<u16>()) {
                    (Ok(a), Ok(b)) if a <= b => self.ranges.push((a, b)),
                    _ => return Err(format!("端口区间 {s:?} 无效")),
                }
                continue;
            }
            let v: u16 = s.parse().map_err(|_| format!("端口 {s:?} 无效"))?;
            self.exact.insert(v);
        }
        Ok(())
    }

    fn matches(&self, p: u16) -> bool {
        self.exact.contains(&p) || self.ranges.iter().any(|&(a, b)| p >= a && p <= b)
    }
}

/// 把面板给的值归一成字符串列表：单值或数组、字符串或整数都收。
fn to_strings(v: &Value) -> Result<Vec<String>, String> {
    match v {
        Value::String(s) if s.trim().is_empty() => Err("值不能为空".into()),
        Value::String(s) => Ok(vec![s.trim().to_owned()]),
        Value::Number(n) => {
            let int = n.as_i64().or_else(|| {
                n.as_f64()
                    .filter(|f| f.fract() == 0.0 && f.abs() < 9e15)
                    .map(|f| f as i64)
            });
            int.map(|i| vec![i.to_string()])
                .ok_or_else(|| format!("数值 {n} 必须是整数"))
        }
        Value::Array(a) => {
            let mut out = Vec::with_capacity(a.len());
            for e in a {
                match to_strings(e) {
                    Ok(v) => out.extend(v),
                    Err(e) if e == "值不能为空" => return Err("列表不能包含空值".into()),
                    Err(e) => return Err(e),
                }
            }
            Ok(out)
        }
        _ => Err("不支持的值类型".into()),
    }
}

fn lower_set(list: Vec<String>, into: &mut Option<HashSet<String>>) {
    into.get_or_insert_default()
        .extend(list.into_iter().map(|s| s.to_lowercase()));
}

const APP_PROTOCOLS: [&str; 4] = ["tls", "http", "quic", "bittorrent"];

fn compile_one(raw: &RawRule<'_>, sets: &HashMap<String, Arc<RuleSet>>) -> Result<Rule, String> {
    let mut r = Rule {
        outbound: raw.outbound.to_owned(),
        audit: raw.audit,
        ..Rule::default()
    };
    if r.audit < 0 {
        return Err(format!("审计编号 {} 无效", r.audit));
    }
    if r.outbound.is_empty() {
        return Err("缺少出站标签".into());
    }
    let Some(matcher) = raw.matcher.filter(|m| !m.is_empty()) else {
        r.empty = true;
        return Ok(r);
    };
    let (mut suffixes, mut cidrs, mut source_cidrs) = (Vec::new(), Vec::new(), Vec::new());
    for (key, val) in matcher {
        let list = to_strings(val).map_err(|e| format!("匹配器 {key:?}: {e}"))?;
        if list.is_empty() {
            return Err(format!("匹配器 {key:?} 至少需要一个有效值"));
        }
        match key.as_str() {
            "domain" | "domains" => r.domains.extend(list.iter().map(|s| s.to_lowercase())),
            "domain_suffix" | "domain_suffixes" => suffixes.extend(
                list.iter()
                    .map(|s| s.strip_prefix('.').unwrap_or(s).to_lowercase()),
            ),
            "domain_keyword" | "domain_keywords" => {
                r.keywords.extend(list.iter().map(|s| s.to_lowercase()));
            }
            "domain_regex" | "domain_regexes" => {
                for s in &list {
                    let re = regex::Regex::new(s).map_err(|e| format!("正则 {s:?} 无效: {e}"))?;
                    r.regexes.push(re);
                }
            }
            "ip" | "ip_cidr" | "ip_cidrs" => {
                for s in &list {
                    cidrs.push(parse_cidr(s)?);
                }
            }
            "rule_set" | "rule_sets" => {
                for name in &list {
                    let rs = sets
                        .get(name)
                        .ok_or_else(|| format!("引用的规则集 {name:?} 不存在"))?;
                    r.rule_sets.push(rs.clone());
                }
            }
            "port" | "ports" => r.ports.get_or_insert_default().add(&list)?,
            "source" | "source_ip_cidr" | "source_cidrs" => {
                for s in &list {
                    source_cidrs.push(parse_cidr(s).map_err(|e| format!("来源 {e}"))?);
                }
            }
            "source_port" | "source_ports" => r
                .source_ports
                .get_or_insert_default()
                .add(&list)
                .map_err(|e| format!("来源{e}"))?,
            "network" | "networks" => lower_set(list, &mut r.networks),
            "chain_code" | "chain_codes" => {
                let codes = r.chain_codes.get_or_insert_default();
                for s in &list {
                    match s.parse::<i64>() {
                        Ok(n) if n > 0 => codes.insert(n),
                        _ => return Err(format!("chain_code {s:?} 必须是正整数")),
                    };
                }
            }
            "protocol" | "protocols" => lower_set(list, &mut r.protos),
            "app_protocol" | "app_protocols" => {
                // 只收节点认得的取值：写错的值永远不会命中，宁可整表拒绝让面板看到原因
                for s in &list {
                    if !APP_PROTOCOLS.contains(&s.to_lowercase().as_str()) {
                        return Err(format!(
                            "app_protocol {s:?} 不认识（可选 tls、http、quic、bittorrent）"
                        ));
                    }
                }
                lower_set(list, &mut r.app_protos);
            }
            _ => return Err(format!("不认识的匹配器 {key:?}")),
        }
    }
    r.suffixes = SuffixSet::new(suffixes);
    r.cidrs = (!cidrs.is_empty()).then(|| IpSet::new(&cidrs));
    r.source_cidrs = (!source_cidrs.is_empty()).then(|| IpSet::new(&source_cidrs));
    Ok(r)
}

impl Rule {
    fn has_domain_cond(&self) -> bool {
        !self.domains.is_empty()
            || !self.suffixes.is_empty()
            || !self.keywords.is_empty()
            || !self.regexes.is_empty()
    }

    fn matches_domain(&self, d: &str) -> bool {
        self.domains.contains(d)
            || self.suffixes.matches(d)
            || self.keywords.iter().any(|k| d.contains(k.as_str()))
            || self.regexes.iter().any(|re| re.is_match(d))
    }

    fn matches(&self, m: &Meta, domain: &str) -> bool {
        self.judge(m, domain, false) == Verdict::Yes
    }

    /// 判定一条规则。`unknown` 为真表示嗅探信息还没有：应用层协议条件、以及目标没有域名时的
    /// 域名类条件不能下结论，其余条件都满足时判为待定。
    fn judge(&self, m: &Meta, domain: &str, unknown: bool) -> Verdict {
        if self.empty {
            return Verdict::Yes;
        }
        let in_set = |s: &Option<HashSet<String>>, v: &str| {
            s.as_ref().is_none_or(|s| s.contains(&v.to_lowercase()))
        };
        if !in_set(&self.networks, m.network) || !in_set(&self.protos, &m.protocol) {
            return Verdict::No;
        }
        if self
            .chain_codes
            .as_ref()
            .is_some_and(|c| !c.contains(&m.chain_code))
        {
            return Verdict::No;
        }
        if self.ports.as_ref().is_some_and(|p| !p.matches(m.port))
            || self
                .source_ports
                .as_ref()
                .is_some_and(|p| !p.matches(m.source_port))
        {
            return Verdict::No;
        }
        let in_cidrs = |set: &Option<IpSet>, ip: Option<IpAddr>| {
            set.as_ref()
                .is_none_or(|s| ip.is_some_and(|ip| s.contains(ip)))
        };
        if !in_cidrs(&self.cidrs, m.ip) || !in_cidrs(&self.source_cidrs, m.source_ip) {
            return Verdict::No;
        }
        // 以下条件可能取决于嗅探结果
        let mut pending = false;
        if self.app_protos.is_some() {
            if unknown {
                pending = true;
            } else if !in_set(&self.app_protos, m.app_protocol) {
                return Verdict::No;
            }
        }
        if self.has_domain_cond() {
            if !domain.is_empty() {
                if !self.matches_domain(domain) {
                    return Verdict::No;
                }
            } else if unknown {
                pending = true;
            } else {
                return Verdict::No;
            }
        }
        if !self.rule_sets.is_empty() && !self.rule_sets.iter().any(|rs| rs.matches(domain, m.ip)) {
            let may =
                unknown && domain.is_empty() && self.rule_sets.iter().any(|rs| rs.has_domains());
            if !may {
                return Verdict::No;
            }
            pending = true;
        }
        if pending {
            Verdict::Pending
        } else {
            Verdict::Yes
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Verdict {
    Yes,
    No,
    /// 其余条件都满足，只差嗅探信息。
    Pending,
}

/// 编译好的规则表。
pub(crate) struct Engine {
    rules: Vec<Rule>,
    final_tag: String,
    has_audit: bool,
}

impl Engine {
    /// 严格编译：规则写错、指向不存在的出站、最终出站不存在都报错。
    pub(crate) fn compile(
        rules: &[RawRule<'_>],
        outbounds: &HashSet<String>,
        final_tag: &str,
        sets: &HashMap<String, Arc<RuleSet>>,
    ) -> Result<Self, String> {
        if final_tag.is_empty() {
            return Err("缺少最终出站".into());
        }
        if !outbounds.contains(final_tag) {
            return Err(format!("最终出站 {final_tag:?} 不存在"));
        }
        let mut out = Vec::with_capacity(rules.len());
        for (i, raw) in rules.iter().enumerate() {
            let r = compile_one(raw, sets).map_err(|e| format!("第 {} 条规则: {e}", i + 1))?;
            if !outbounds.contains(&r.outbound) {
                return Err(format!(
                    "第 {} 条规则指向不存在的出站 {:?}",
                    i + 1,
                    r.outbound
                ));
            }
            out.push(r);
        }
        Ok(Self {
            has_audit: out.iter().any(|r| r.audit > 0),
            rules: out,
            final_tag: final_tag.to_owned(),
        })
    }

    fn first(&self, m: &Meta) -> Option<&Rule> {
        let domain = m
            .domain
            .strip_suffix('.')
            .unwrap_or(&m.domain)
            .to_lowercase();
        self.rules.iter().find(|r| r.matches(m, &domain))
    }

    /// 这条连接值不值得先嗅探再选出站：按规则顺序，第一条「结果取决于嗅探」的规则出现在任何一条
    /// 确定命中的规则之前才需要。嗅探会推迟拨号，走向已经确定的连接不嗅探。
    pub(crate) fn needs_sniff(&self, m: &Meta) -> bool {
        if !m.app_protocol.is_empty() {
            return false;
        }
        let domain = m
            .domain
            .strip_suffix('.')
            .unwrap_or(&m.domain)
            .to_lowercase();
        for r in &self.rules {
            match r.judge(m, &domain, true) {
                Verdict::Yes => return false,
                Verdict::Pending => return true,
                Verdict::No => {}
            }
        }
        false
    }

    /// 这条连接该走的出站标签。
    pub(crate) fn select(&self, m: &Meta) -> &str {
        self.first(m).map_or(&self.final_tag, |r| &r.outbound)
    }

    /// 首条命中规则的审计编号；没命中或那条规则不审计时为 0。
    pub(crate) fn audit_of(&self, m: &Meta) -> i64 {
        if !self.has_audit {
            return 0;
        }
        self.first(m).map_or(0, |r| r.audit)
    }
}
