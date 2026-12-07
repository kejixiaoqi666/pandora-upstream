//! 规则引擎：各匹配器、与 / 或、首条命中、最终出站、审计编号与报错文字。

use serde_json::{Value, json};

use super::*;

fn compile_with(
    rules: &Value,
    final_tag: &str,
    sets: &HashMap<String, Arc<RuleSet>>,
) -> Result<Engine, String> {
    let outs: HashSet<String> = ["direct", "block", "a", "b"].map(String::from).into();
    let raws: Vec<RawRule<'_>> = rules
        .as_array()
        .unwrap()
        .iter()
        .map(|r| RawRule {
            matcher: r.get("matcher").and_then(Value::as_object),
            outbound: r.get("outbound").and_then(Value::as_str).unwrap_or(""),
            audit: r.get("audit").and_then(Value::as_i64).unwrap_or(0),
        })
        .collect();
    Engine::compile(&raws, &outs, final_tag, sets)
}

fn compile(rules: &Value) -> Engine {
    compile_with(rules, "direct", &HashMap::new()).unwrap()
}

fn err(rules: &Value) -> String {
    compile_with(rules, "direct", &HashMap::new())
        .err()
        .unwrap()
}

/// 一条规则（匹配器 `m`）走 `a`，其余走 `direct`。
fn one(m: Value) -> Engine {
    compile(&json!([{"matcher": m, "outbound": "a"}]))
}

fn dom(d: &str, port: u16) -> Meta {
    Meta {
        domain: d.into(),
        port,
        network: "tcp",
        protocol: "vless".into(),
        source_ip: Some("192.0.2.9".parse().unwrap()),
        source_port: 40000,
        ..Meta::default()
    }
}

fn ip(a: &str, port: u16) -> Meta {
    Meta {
        ip: Some(a.parse().unwrap()),
        ..dom("", port)
    }
}

#[test]
fn first_match_then_final() {
    let e = compile(&json!([
        {"matcher": {"domain_suffix": "example.com"}, "outbound": "a"},
        {"matcher": {"port": 443}, "outbound": "b"},
        {"matcher": {"domain": "x.example.com"}, "outbound": "block"},
    ]));
    assert_eq!(e.select(&dom("x.example.com", 443)), "a");
    assert_eq!(e.select(&dom("other.net", 443)), "b");
    assert_eq!(e.select(&dom("other.net", 80)), "direct");
    // 没有规则：全走最终出站
    let none = compile_with(&json!([]), "block", &HashMap::new()).unwrap();
    assert_eq!(none.select(&dom("a.b", 1)), "block");
    // 空匹配器无条件命中
    let all = compile(&json!([{"outbound": "b"}, {"matcher": {}, "outbound": "a"}]));
    assert_eq!(all.select(&ip("1.1.1.1", 53)), "b");
}

#[test]
fn domain_matchers() {
    let e = one(json!({"domain": ["A.com", "b.org"]}));
    // 大小写不敏感，结尾的点不算
    assert_eq!(e.select(&dom("a.COM.", 1)), "a");
    assert_eq!(e.select(&dom("x.a.com", 1)), "direct");
    let e = one(json!({"domain_suffix": ".Example.com"}));
    assert_eq!(e.select(&dom("example.com", 1)), "a");
    assert_eq!(e.select(&dom("a.b.example.com", 1)), "a");
    assert_eq!(e.select(&dom("notexample.com", 1)), "direct");
    let e = one(json!({"domain_keyword": "ADS"}));
    assert_eq!(e.select(&dom("myads.net", 1)), "a");
    assert_eq!(e.select(&dom("clean.net", 1)), "direct");
    let e = one(json!({"domain_regex": ["^cdn\\d+\\.x\\.test$"]}));
    assert_eq!(e.select(&dom("cdn12.x.test", 1)), "a");
    assert_eq!(e.select(&dom("cdn.x.test", 1)), "direct");
    // 域名条件遇到没有域名的目标：不中
    let e = one(json!({"domain_suffix": "com", "domain_keyword": "x"}));
    assert_eq!(e.select(&ip("1.2.3.4", 1)), "direct");
    // 几种域名条件之间是或
    assert_eq!(e.select(&dom("x.net", 1)), "a");
    assert_eq!(e.select(&dom("y.com", 1)), "a");
}

#[test]
fn address_and_port_matchers() {
    let e = one(json!({"ip_cidr": ["10.0.0.0/8", "2001:db8::/32", "1.2.3.4"]}));
    for (a, want) in [
        ("10.9.9.9", "a"),
        ("::ffff:10.1.1.1", "a"),
        ("2001:db8::1", "a"),
        ("1.2.3.4", "a"),
        ("1.2.3.5", "direct"),
    ] {
        assert_eq!(e.select(&ip(a, 1)), want, "{a}");
    }
    // 网段条件遇到域名目标（还没解析）：不中
    assert_eq!(e.select(&dom("ten.test", 1)), "direct");
    // 端口：整数、字符串、区间混写
    let e = one(json!({"port": [53, "443", "8000-8100"]}));
    for (p, want) in [
        (53, "a"),
        (443, "a"),
        (8000, "a"),
        (8100, "a"),
        (8101, "direct"),
    ] {
        assert_eq!(e.select(&dom("x", p)), want, "{p}");
    }
    let e = one(json!({"source_ip_cidr": "192.0.2.0/24", "source_port": "40000-40010"}));
    assert_eq!(e.select(&dom("x", 1)), "a");
    let mut m = dom("x", 1);
    m.source_port = 50000;
    assert_eq!(e.select(&m), "direct");
    m = dom("x", 1);
    m.source_ip = Some("198.51.100.1".parse().unwrap());
    assert_eq!(e.select(&m), "direct");
}

#[test]
fn network_protocol_chain_and_app() {
    let e = one(json!({"network": "UDP"}));
    let mut m = dom("x", 1);
    assert_eq!(e.select(&m), "direct");
    m.network = "udp";
    assert_eq!(e.select(&m), "a");
    let e = one(json!({"protocol": ["trojan", "VLESS"]}));
    assert_eq!(e.select(&dom("x", 1)), "a");
    m = dom("x", 1);
    m.protocol = "shadowsocks".into();
    assert_eq!(e.select(&m), "direct");
    let e = one(json!({"chain_code": [7, "9"]}));
    m = dom("x", 1);
    assert_eq!(e.select(&m), "direct");
    m.chain_code = 9;
    assert_eq!(e.select(&m), "a");
    // 没有嗅探信息时应用层协议条件不中
    let e = one(json!({"app_protocol": ["tls", "QUIC"]}));
    assert_eq!(e.select(&dom("x", 443)), "direct");
    m = dom("x", 443);
    m.app_protocol = "quic";
    assert_eq!(e.select(&m), "a");
}

#[test]
fn conditions_are_anded() {
    let e = one(json!({"domain_suffix": "example.com", "port": 443, "network": "tcp"}));
    assert_eq!(e.select(&dom("a.example.com", 443)), "a");
    assert_eq!(e.select(&dom("a.example.com", 80)), "direct");
    assert_eq!(e.select(&dom("a.other.com", 443)), "direct");
}

#[test]
fn rule_sets() {
    let rs = RuleSet::compile(br#"{"domain_suffix":["cn"],"ip_cidr":["203.0.113.0/24"]}"#).unwrap();
    let sets = HashMap::from([("cn".to_owned(), Arc::new(rs))]);
    let rules = json!([{"matcher": {"rule_set": "cn"}, "outbound": "a"}]);
    let e = compile_with(&rules, "direct", &sets).unwrap();
    assert_eq!(e.select(&dom("x.cn", 1)), "a");
    assert_eq!(e.select(&ip("203.0.113.7", 1)), "a");
    assert_eq!(e.select(&dom("x.com", 1)), "direct");
    assert_eq!(e.select(&ip("203.0.114.7", 1)), "direct");
    assert_eq!(err(&rules), "第 1 条规则: 引用的规则集 \"cn\" 不存在");
}

#[test]
fn audit_numbers() {
    let e = compile(&json!([
        {"matcher": {"port": 25}, "outbound": "block", "audit": 12},
        {"matcher": {"port": 80}, "outbound": "a"},
    ]));
    assert_eq!(e.audit_of(&dom("x", 25)), 12);
    assert_eq!(e.audit_of(&dom("x", 80)), 0);
    assert_eq!(e.audit_of(&dom("x", 81)), 0);
    assert_eq!(one(json!({"port": 1})).audit_of(&dom("x", 1)), 0);
}

#[test]
fn compile_errors() {
    for (m, want) in [
        (json!({"geo": "cn"}), "不认识的匹配器 \"geo\""),
        (json!({"port": "9-1"}), "端口区间 \"9-1\" 无效"),
        (json!({"port": 70000}), "端口 \"70000\" 无效"),
        (json!({"source_port": "x"}), "来源端口 \"x\" 无效"),
        (json!({"ip": "1.2.3.4/40"}), "CIDR \"1.2.3.4/40\" 无效"),
        (json!({"source": "nope"}), "来源 IP \"nope\" 无效"),
        (json!({"port": []}), "匹配器 \"port\" 至少需要一个有效值"),
        (
            json!({"domain": ["a", " "]}),
            "匹配器 \"domain\": 列表不能包含空值",
        ),
        (json!({"domain": ""}), "匹配器 \"domain\": 值不能为空"),
        (json!({"port": 1.5}), "匹配器 \"port\": 数值 1.5 必须是整数"),
        (json!({"port": true}), "匹配器 \"port\": 不支持的值类型"),
        (json!({"chain_code": 0}), "chain_code \"0\" 必须是正整数"),
        (
            json!({"app_protocol": "ssh"}),
            "app_protocol \"ssh\" 不认识（可选 tls、http、quic、bittorrent）",
        ),
    ] {
        let got = err(&json!([{"matcher": m, "outbound": "a"}]));
        assert_eq!(got, format!("第 1 条规则: {want}"));
    }
    assert!(
        err(&json!([{"matcher": {"domain_regex": "("}, "outbound": "a"}]))
            .starts_with("第 1 条规则: 正则 \"(\" 无效: ")
    );
    assert_eq!(
        err(&json!([{"outbound": "a"}, {"outbound": "nope"}])),
        "第 2 条规则指向不存在的出站 \"nope\""
    );
    assert_eq!(err(&json!([{"matcher": {}}])), "第 1 条规则: 缺少出站标签");
    let e = |f: &str| compile_with(&json!([]), f, &HashMap::new()).err().unwrap();
    assert_eq!(e("nope"), "最终出站 \"nope\" 不存在");
    assert_eq!(e(""), "缺少最终出站");
}

#[test]
fn needs_sniff() {
    let e = compile(&json!([
        {"matcher": {"port": 22}, "outbound": "a"},
        {"matcher": {"domain_suffix": "example.com", "port": 443}, "outbound": "a"},
        {"matcher": {"app_protocol": "bittorrent", "network": "tcp"}, "outbound": "a"},
    ]));
    // 确定命中的规则在前：不嗅探
    assert!(!e.needs_sniff(&ip("198.51.100.1", 22)));
    // 目标没域名、域名条件其余都满足：待定
    assert!(e.needs_sniff(&ip("198.51.100.1", 443)));
    // 应用层协议条件
    assert!(e.needs_sniff(&ip("198.51.100.1", 80)));
    assert!(e.needs_sniff(&dom("other.test", 80)));
    // 目标有域名且不中、网络不对：都不用嗅探
    let mut m = dom("other.test", 80);
    m.network = "udp";
    assert!(!e.needs_sniff(&m));
    // 已经嗅探过
    m = ip("198.51.100.1", 80);
    m.app_protocol = "tls";
    assert!(!e.needs_sniff(&m));
    assert_eq!(e.select(&m), "direct");
    m.app_protocol = "bittorrent";
    assert_eq!(e.select(&m), "a");
    // 嗅到域名后域名规则生效
    m = ip("198.51.100.1", 443);
    m.domain = "a.example.com".into();
    assert_eq!(e.select(&m), "a");

    // 规则集：有域名条目才值得嗅探；IP 已经命中则是确定命中
    let with =
        RuleSet::compile(br#"{"domain_suffix":["cn"],"ip_cidr":["203.0.113.0/24"]}"#).unwrap();
    let only_ip = RuleSet::compile(br#"{"ip_cidr":["203.0.113.0/24"]}"#).unwrap();
    let sets = HashMap::from([
        ("with".to_owned(), Arc::new(with)),
        ("ip".to_owned(), Arc::new(only_ip)),
    ]);
    let e = compile_with(
        &json!([{"matcher": {"rule_set": "with"}, "outbound": "a"}]),
        "direct",
        &sets,
    )
    .unwrap();
    assert!(e.needs_sniff(&ip("198.51.100.1", 443)));
    assert!(!e.needs_sniff(&ip("203.0.113.5", 443)));
    assert!(!e.needs_sniff(&dom("x.test", 443)));
    let e = compile_with(
        &json!([{"matcher": {"rule_set": "ip"}, "outbound": "a"}]),
        "direct",
        &sets,
    )
    .unwrap();
    assert!(!e.needs_sniff(&ip("198.51.100.1", 443)));
}
