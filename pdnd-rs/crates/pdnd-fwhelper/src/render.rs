//! 由规整后的规则生成 nft 脚本（同 Go `fwhelper/render.go`，表名作参数）。

use std::fmt::Write as _;

use crate::rules::Compiled;

const SYN_ONLY: &str = "tcp flags & (syn|ack) == syn";
/// 一条 add element 命令放多少个元素；整个脚本仍是一个事务。
const ELEMS_PER_LINE: usize = 500;

struct Family {
    /// nft 里的地址匹配关键字
    ip: &'static str,
    /// 集合名后缀
    suffix: &'static str,
    addr_typ: &'static str,
    /// 端口扫描检测集合里的键。IPv6 取 /64（与节点的来源口径一致）：扫描器在自己的 /64 里换地址换不掉标记。
    scan_key: &'static str,
}

const FAMILIES: [Family; 2] = [
    Family {
        ip: "ip",
        suffix: "4",
        addr_typ: "ipv4_addr",
        scan_key: "ip saddr",
    },
    Family {
        ip: "ip6",
        suffix: "6",
        addr_typ: "ipv6_addr",
        scan_key: "ip6 saddr & ffff:ffff:ffff:ffff::",
    },
];

/// 生成整份 nft 脚本。脚本是一个事务（nft -f 要么全部生效要么全部不生效）：
/// 先用 add 建表、集合、链、计数器（已存在且定义一致时什么都不做，所以检测用的动态集合与里面已标记的来源会保留），
/// 再清空静态集合与规则链并重填。集合定义固定，参数只写在规则里，改参数不会和已有集合冲突。
#[must_use]
pub fn render(c: &Compiled, table: &str) -> String {
    let t = format!("inet {table}");
    let mut b = String::new();
    let _ = writeln!(b, "add table {t}");
    if !c.enabled {
        let _ = writeln!(b, "delete table {t}");
        return b;
    }
    render_definitions(&mut b, &t);
    render_flush(&mut b, &t);
    render_elements(&mut b, &t, c);
    render_rules(&mut b, &t, c);
    b
}

/// 「已有表的集合定义和这一版助手不一致」时的退路：先删表再整体重建（已标记的来源会丢）。
#[must_use]
pub fn render_reset(c: &Compiled, table: &str) -> String {
    format!("add table inet {table}\ndelete table inet {table}\n") + &render(c, table)
}

fn render_definitions(b: &mut String, t: &str) {
    let _ = writeln!(b, "add set {t} served {{ type inet_service; }}");
    for f in &FAMILIES {
        let (s, ty) = (f.suffix, f.addr_typ);
        let _ = writeln!(b, "add set {t} never{s} {{ type {ty}; flags interval; }}");
        let _ = writeln!(
            b,
            "add set {t} deny{s} {{ type {ty}; flags interval,timeout; }}"
        );
        for (name, timeout) in [("fast", "1m"), ("slow", "10m"), ("scanners", "10m")] {
            let _ = writeln!(
                b,
                "add set {t} {name}{s} {{ type {ty}; flags dynamic,timeout; timeout {timeout}; size 65536; }}"
            );
        }
    }
    for name in ["deny_dropped", "scan_flagged", "scan_dropped"] {
        let _ = writeln!(b, "add counter {t} {name}");
    }
    let _ = writeln!(
        b,
        "add chain {t} in {{ type filter hook prerouting priority -300; policy accept; }}"
    );
}

fn render_flush(b: &mut String, t: &str) {
    let _ = writeln!(b, "flush chain {t} in");
    let _ = writeln!(b, "flush set {t} served");
    for f in &FAMILIES {
        let _ = writeln!(b, "flush set {t} never{}", f.suffix);
        let _ = writeln!(b, "flush set {t} deny{}", f.suffix);
    }
}

fn render_elements(b: &mut String, t: &str, c: &Compiled) {
    let served: Vec<String> = c.served.iter().map(u16::to_string).collect();
    add_elements(b, t, "served", &served);
    for (f, ps) in FAMILIES.iter().zip([&c.never4, &c.never6]) {
        let items: Vec<String> = ps.iter().map(ToString::to_string).collect();
        add_elements(b, t, &format!("never{}", f.suffix), &items);
    }
    for (f, es) in FAMILIES.iter().zip([&c.deny4, &c.deny6]) {
        let items: Vec<String> = es
            .iter()
            .map(|e| format!("{} timeout {}s", e.prefix, e.ttl.as_secs()))
            .collect();
        add_elements(b, t, &format!("deny{}", f.suffix), &items);
    }
}

fn add_elements(b: &mut String, t: &str, set: &str, items: &[String]) {
    for chunk in items.chunks(ELEMS_PER_LINE) {
        let _ = writeln!(b, "add element {t} {set} {{ {} }}", chunk.join(", "));
    }
}

fn render_rules(b: &mut String, t: &str, c: &Compiled) {
    for f in &FAMILIES {
        let _ = writeln!(
            b,
            "add rule {t} in {} saddr @never{} accept",
            f.ip, f.suffix
        );
    }
    for f in &FAMILIES {
        let _ = writeln!(
            b,
            "add rule {t} in {SYN_ONLY} {} saddr @deny{} counter name deny_dropped drop",
            f.ip, f.suffix
        );
    }
    let s = &c.scan;
    if !s.enabled {
        return;
    }
    let drop = if s.drop { " drop" } else { "" };
    if s.drop {
        for f in &FAMILIES {
            let _ = writeln!(
                b,
                "add rule {t} in {SYN_ONLY} {} @scanners{} counter name scan_dropped drop",
                f.scan_key, f.suffix
            );
        }
    }
    let unserved = format!("{SYN_ONLY} tcp dport != @served");
    for f in &FAMILIES {
        let (k, sf) = (f.scan_key, f.suffix);
        let flag = format!(
            "add @scanners{sf} {{ {k} timeout {}s }} counter name scan_flagged{drop}",
            s.ttl_sec
        );
        let _ = writeln!(
            b,
            "add rule {t} in {unserved} add @fast{sf} {{ {k} limit rate over {}/second burst {} packets }} {flag}",
            s.fast_rate, s.fast_burst
        );
        let _ = writeln!(
            b,
            "add rule {t} in {unserved} add @slow{sf} {{ {k} limit rate over {}/minute burst {} packets }} {flag}",
            s.slow_per_min, s.slow_burst
        );
    }
}
