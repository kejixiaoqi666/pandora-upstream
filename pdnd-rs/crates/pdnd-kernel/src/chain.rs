//! 入口链式组（配置文档的 `chain` 段，Go 版 `node/chain_alias.go`）：每个用户对每个成员编号多一个别名账号。
//!
//! 别名的凭据由（用户凭据、组 ID、编号）派生，用户号仍是本人，所以流量、限速、设备数都记在本人名下；
//! 认到别名的连接带着编号（[`User::chain_code`]），分流的 `chain_code` 匹配器据此选落地出站。
//! 派生算法与面板 `subscription/render.ChainCredential`、Go 节点端相同，三边各有一张相同的向量表。
//!
//! 与 Go 的差别：Go 在编排层展开别名；这里在内核按入站当前的 `chain` 段展开（装入站、增删改名单都经它），
//! 编排层不用知道链式。Go 只有 vless（含 mux / UDP）、anytls、mieru 把编号带进分流，别的协议认到别名也按普通账号选出站；
//! 这里所有协议都带（别名本来就是给链式用的，按普通账号出站等于链式没生效）。

use hmac::{Hmac, Mac};
use pdnd_node::User;
use serde_json::{Map, Value};
use sha2::Sha256;

/// 当前生效的链式组：组 ID 与成员编号（升序去重）；没有链式时编号为空。
#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub(crate) struct Chain {
    group: String,
    codes: Vec<i64>,
}

/// 派生成员别名凭据（标准 UUID 字符串，版本 8）。
pub(crate) fn credential(user: &str, group: &str, code: i64) -> String {
    let mut mac = Hmac::<Sha256>::new_from_slice(user.trim().to_lowercase().as_bytes())
        .expect("HMAC 接受任意长度的密钥");
    mac.update(format!("pandora-chain-v1\0{}\0{code}", group.trim().to_lowercase()).as_bytes());
    let mut b = [0u8; 16];
    b.copy_from_slice(&mac.finalize().into_bytes()[..16]);
    b[6] = (b[6] & 0x0f) | 0x80;
    b[8] = (b[8] & 0x3f) | 0x80;
    let h = |r: std::ops::Range<usize>| b[r].iter().map(|x| format!("{x:02x}")).collect::<String>();
    format!(
        "{}-{}-{}-{}-{}",
        h(0..4),
        h(4..6),
        h(6..8),
        h(8..10),
        h(10..16)
    )
}

impl Chain {
    /// 读配置文档的 `chain` 段；没有这个键（或为 null）是没有链式。
    pub(crate) fn parse(raw: &Map<String, Value>) -> Result<Self, String> {
        let m = match raw.get("chain") {
            None | Some(Value::Null) => return Ok(Self::default()),
            Some(Value::Object(m)) => m,
            Some(_) => return Err("chain 必须是对象".into()),
        };
        let group = m
            .get("group_id")
            .and_then(Value::as_str)
            .map_or("", str::trim);
        if group.is_empty() {
            return Err("chain 缺少 group_id".into());
        }
        let Some(Value::Array(members)) = m.get("members") else {
            return Err("chain.members 必须是数组".into());
        };
        let mut codes = Vec::with_capacity(members.len());
        for (i, item) in members.iter().enumerate() {
            let Some(mm) = item.as_object() else {
                return Err(format!("chain.members[{i}] 必须是对象"));
            };
            let code = mm.get("code").and_then(|v| {
                v.as_i64()
                    .or_else(|| v.as_f64().filter(|f| f.fract() == 0.0).map(|f| f as i64))
                    .or_else(|| v.as_str()?.trim().parse().ok())
            });
            match code {
                Some(c) if c > 0 => codes.push(c),
                _ => return Err(format!("chain.members[{i}].code 必须是正整数")),
            }
        }
        codes.sort_unstable();
        codes.dedup();
        if codes.is_empty() {
            return Ok(Self::default());
        }
        Ok(Self {
            group: group.to_owned(),
            codes,
        })
    }

    fn alias(&self, u: &User, code: i64) -> User {
        User {
            uuid: credential(&u.uuid, &self.group, code),
            chain_code: code,
            ..u.clone()
        }
    }

    /// users 加上它们的全部别名（本人在前）。
    pub(crate) fn expand(&self, users: &[User]) -> Vec<User> {
        let mut out = Vec::with_capacity(users.len() * (1 + self.codes.len()));
        for u in users {
            out.push(u.clone());
            if u.uuid.is_empty() {
                continue;
            }
            out.extend(self.codes.iter().map(|&c| self.alias(u, c)));
        }
        out
    }

    /// 凭据列表加上它们的全部别名凭据（删用户时用）。
    pub(crate) fn expand_credentials(&self, creds: &[String]) -> Vec<String> {
        let mut out = Vec::with_capacity(creds.len() * (1 + self.codes.len()));
        for id in creds {
            out.push(id.clone());
            out.extend(self.codes.iter().map(|&c| credential(id, &self.group, c)));
        }
        out
    }

    /// 从 self 换成 next 时要给 users 增删的别名：组 ID 变了整套换，否则只动编号差集（不在的别名不断线）。
    pub(crate) fn diff(&self, next: &Self, users: &[User]) -> (Vec<User>, Vec<String>) {
        let (mut add, mut del) = (Vec::new(), Vec::new());
        for u in users.iter().filter(|u| !u.uuid.is_empty()) {
            let same = self.group == next.group;
            for &c in &self.codes {
                if !same || !next.codes.contains(&c) {
                    del.push(credential(&u.uuid, &self.group, c));
                }
            }
            for &c in &next.codes {
                if !same || !self.codes.contains(&c) {
                    add.push(next.alias(u, c));
                }
            }
        }
        (add, del)
    }
}

#[cfg(test)]
mod tests {
    use serde_json::json;

    use super::*;

    const USER: &str = "11111111-2222-3333-4444-555555555555";
    const USER2: &str = "66666666-7777-8888-9999-000000000000";
    const GROUP: &str = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee";

    /// 向量与面板、Go 节点端相同。
    #[test]
    fn credential_vectors() {
        for (user, code, want) in [
            (USER, 1, "19c39bff-1534-8d61-b960-fe4ec051cbbb"),
            (USER, 2, "2cb08502-6a66-850e-8d0b-b7dea4e2c020"),
            (USER2, 1, "3683fc4c-627f-89c8-a9e4-783f39c3a10f"),
        ] {
            assert_eq!(credential(user, GROUP, code), want);
        }
        // 大小写与首尾空白不影响
        assert_eq!(
            credential(
                &format!(" {} ", USER.to_uppercase()),
                &GROUP.to_uppercase(),
                1
            ),
            "19c39bff-1534-8d61-b960-fe4ec051cbbb"
        );
    }

    fn parse(v: serde_json::Value) -> Result<Chain, String> {
        Chain::parse(v.as_object().unwrap())
    }

    #[test]
    fn parse_and_expand() {
        let c = parse(json!({"chain": {"group_id": GROUP, "members": [{"code": 3}, {"code": 1.0}, {"code": "3"}]}}))
            .unwrap();
        assert_eq!(c.codes, [1, 3]);
        assert_eq!(parse(json!({})).unwrap(), Chain::default());
        assert_eq!(
            parse(json!({"chain": {"group_id": "g", "members": []}})).unwrap(),
            Chain::default()
        );
        for (bad, want) in [
            (json!(1), "chain 必须是对象"),
            (json!({"members": []}), "chain 缺少 group_id"),
            (
                json!({"group_id": "g", "members": "x"}),
                "chain.members 必须是数组",
            ),
            (
                json!({"group_id": "g", "members": [1]}),
                "chain.members[0] 必须是对象",
            ),
            (
                json!({"group_id": "g", "members": [{"code": 0}]}),
                "chain.members[0].code 必须是正整数",
            ),
        ] {
            assert_eq!(parse(json!({"chain": bad})).unwrap_err(), want);
        }

        let u = User {
            id: 7,
            uuid: USER.into(),
            speed_limit_kbps: 100,
            device_limit: 3,
            ..User::default()
        };
        let empty = User {
            id: 8,
            ..User::default()
        };
        let all = c.expand(&[u.clone(), empty.clone()]);
        assert_eq!(all.len(), 4);
        assert_eq!(all[0], u);
        for (a, code) in all[1..3].iter().zip([1, 3]) {
            assert_eq!(
                (
                    a.id,
                    a.chain_code,
                    a.uuid.as_str(),
                    a.speed_limit_kbps,
                    a.device_limit
                ),
                (7, code, credential(USER, GROUP, code).as_str(), 100, 3)
            );
        }
        assert_eq!(all[3], empty);
        assert_eq!(
            c.expand_credentials(&[USER.into()]),
            [
                USER.to_owned(),
                credential(USER, GROUP, 1),
                credential(USER, GROUP, 3)
            ]
        );
        // 没有链式原样
        assert_eq!(
            Chain::default().expand(std::slice::from_ref(&u)),
            std::slice::from_ref(&u)
        );

        // 同组只动差集；换组整套换
        let next =
            parse(json!({"chain": {"group_id": GROUP, "members": [{"code": 3}, {"code": 4}]}}))
                .unwrap();
        let (add, del) = c.diff(&next, std::slice::from_ref(&u));
        assert_eq!(add.iter().map(|a| a.chain_code).collect::<Vec<_>>(), [4]);
        assert_eq!(del, [credential(USER, GROUP, 1)]);
        let other = parse(json!({"chain": {"group_id": "g2", "members": [{"code": 1}]}})).unwrap();
        let (add, del) = c.diff(&other, std::slice::from_ref(&u));
        assert_eq!(add[0].uuid, credential(USER, "g2", 1));
        assert_eq!(del.len(), 2);
    }
}
