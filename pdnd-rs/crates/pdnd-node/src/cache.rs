//! 落盘缓存（Go 版 `node/cache.go`，文件格式相同，两版能互读）：面板不可达时重启节点照常服务。
//!
//! 布局：`<root>/nodes/server.json` 记归属与节点顺序；`<root>/nodes/<节点>/config.json`、`users.json`。
//! 文件 0600、目录 0700，原子写。没有签名，靠目录权限保护；读回时按 content_sha256 核对配置，
//! 对不上删掉；换了身份（server_id 不同）的缓存整个丢弃。

use std::collections::HashMap;
use std::fs;
use std::path::{Path, PathBuf};

use anyhow::{Result, bail};
use base64::Engine;
use pdnd_panel::nodev1::NodeConfig;
use pdnd_panel::{ensure_private_dir, write_file_atomic};
use serde::{Deserialize, Serialize, de::DeserializeOwned};
use sha2::{Digest, Sha256};

use crate::config::content_digest;
use crate::kernel::User;

/// 落盘缓存的缺省根目录，与 Go 版、systemd 单元的 StateDirectory 一致。
pub const DEFAULT_CACHE_DIR: &str = "/var/lib/pandora-native";
const FORMAT: u32 = 2;

pub(crate) struct ServerCache {
    dir: PathBuf,
    server_id: String,
}

pub(crate) struct NodeCache {
    dir: PathBuf,
    node_id: String,
}

#[derive(Serialize, Deserialize)]
struct ServerFile {
    format: u32,
    server_id: String,
    nodes: Option<Vec<String>>,
    saved_at: String,
}

#[derive(Serialize, Deserialize)]
struct ConfigFile {
    format: u32,
    node_id: String,
    node_type: String,
    content_sha256: String,
    /// 原字节的 base64（标准字母表，与 Go 的 []byte 编码相同）：摘要按原字节算。
    config_json: String,
    saved_at: String,
}

#[derive(Serialize, Deserialize)]
struct CachedUser {
    id: i64,
    uuid: String,
    speed_limit: u32,
    device_limit: u32,
    #[serde(default, skip_serializing_if = "is_zero")]
    conn_limit: u32,
}

fn is_zero(v: &u32) -> bool {
    *v == 0
}

#[derive(Serialize, Deserialize)]
struct UsersFile {
    format: u32,
    node_id: String,
    version: String,
    users: Option<Vec<CachedUser>>,
    saved_at: String,
}

fn now_rfc3339() -> String {
    time::OffsetDateTime::now_utc()
        .format(&time::format_description::well_known::Rfc3339)
        .unwrap_or_default()
}

fn write_json<T: Serialize>(dir: &Path, path: &Path, v: &T) -> Result<()> {
    let body = serde_json::to_vec(v)?;
    ensure_private_dir(dir)?;
    write_file_atomic(path, &body)
}

fn read_json<T: DeserializeOwned>(path: &Path) -> Result<T> {
    let body = fs::read(path)?;
    Ok(serde_json::from_slice(&body)?)
}

/// 节点 id 变成安全的目录名：合规的原样用，否则用哈希。
fn safe_segment(s: &str) -> String {
    let ok = (1..=64).contains(&s.len())
        && s.bytes()
            .all(|c| c.is_ascii_alphanumeric() || matches!(c, b'.' | b'_' | b'-'))
        && s != "."
        && s != "..";
    if ok {
        return s.to_owned();
    }
    let h = hex::encode(Sha256::digest(s.as_bytes()));
    format!("node-{}", &h[..24])
}

impl ServerCache {
    pub(crate) fn new(root: &Path, server_id: String) -> Self {
        Self {
            dir: root.join("nodes"),
            server_id,
        }
    }

    pub(crate) fn node(&self, id: &str) -> NodeCache {
        NodeCache {
            dir: self.dir.join(safe_segment(id)),
            node_id: id.to_owned(),
        }
    }

    fn path(&self) -> PathBuf {
        self.dir.join("server.json")
    }

    pub(crate) fn save_order(&self, ids: &[String]) -> Result<()> {
        write_json(
            &self.dir,
            &self.path(),
            &ServerFile {
                format: FORMAT,
                server_id: self.server_id.clone(),
                nodes: Some(ids.to_vec()),
                saved_at: now_rfc3339(),
            },
        )
    }

    /// 读出缓存的节点顺序；格式或身份不符时整个缓存目录丢弃。
    pub(crate) fn load_order(&self) -> Result<Vec<String>> {
        let f: ServerFile = read_json(&self.path())?;
        if f.format != FORMAT || f.server_id != self.server_id {
            let _ = fs::remove_dir_all(&self.dir);
            bail!("落盘缓存属于另一个身份或格式不符，已丢弃");
        }
        Ok(f.nodes.unwrap_or_default())
    }
}

impl NodeCache {
    fn config_path(&self) -> PathBuf {
        self.dir.join("config.json")
    }

    fn users_path(&self) -> PathBuf {
        self.dir.join("users.json")
    }

    pub(crate) fn save_config(&self, nc: &NodeConfig) -> Result<()> {
        write_json(
            &self.dir,
            &self.config_path(),
            &ConfigFile {
                format: FORMAT,
                node_id: self.node_id.clone(),
                node_type: nc.node_type.clone(),
                content_sha256: nc.content_sha256.to_lowercase(),
                config_json: base64::engine::general_purpose::STANDARD.encode(&nc.config_json),
                saved_at: now_rfc3339(),
            },
        )
    }

    /// 读回缓存的配置；格式、节点或摘要不符时删掉这个文件。
    pub(crate) fn load_config(&self) -> Result<NodeConfig> {
        let f: ConfigFile = read_json(&self.config_path())?;
        let raw = base64::engine::general_purpose::STANDARD
            .decode(&f.config_json)
            .ok();
        match raw {
            Some(raw)
                if f.format == FORMAT
                    && f.node_id == self.node_id
                    && content_digest(&raw) == f.content_sha256 =>
            {
                Ok(NodeConfig {
                    node_id: f.node_id,
                    node_type: f.node_type,
                    config_json: raw,
                    content_sha256: f.content_sha256,
                })
            }
            _ => {
                let _ = fs::remove_file(self.config_path());
                bail!("落盘配置缓存格式、节点或摘要不符，已丢弃")
            }
        }
    }

    pub(crate) fn save_users(&self, version: &str, users: &HashMap<i64, User>) -> Result<()> {
        let mut list: Vec<CachedUser> = users
            .values()
            .map(|u| CachedUser {
                id: u.id,
                uuid: u.uuid.clone(),
                speed_limit: u.speed_limit_kbps,
                device_limit: u.device_limit,
                conn_limit: u.conn_limit,
            })
            .collect();
        list.sort_by_key(|u| u.id);
        write_json(
            &self.dir,
            &self.users_path(),
            &UsersFile {
                format: FORMAT,
                node_id: self.node_id.clone(),
                version: version.to_owned(),
                users: Some(list),
                saved_at: now_rfc3339(),
            },
        )
    }

    pub(crate) fn load_users(&self) -> Result<(String, Vec<User>)> {
        let f: UsersFile = read_json(&self.users_path())?;
        if f.format != FORMAT || f.node_id != self.node_id {
            bail!("落盘名单缓存格式或节点不符");
        }
        let users = f
            .users
            .unwrap_or_default()
            .into_iter()
            .map(|u| User {
                id: u.id,
                uuid: u.uuid,
                speed_limit_kbps: u.speed_limit,
                device_limit: u.device_limit,
                conn_limit: u.conn_limit,
                chain_code: 0,
            })
            .collect();
        Ok((f.version, users))
    }

    pub(crate) fn remove(&self) {
        let _ = fs::remove_dir_all(&self.dir);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn roundtrip_and_reject() {
        let tmp = tempfile::tempdir().unwrap();
        let sc = ServerCache::new(tmp.path(), "s1".into());
        sc.save_order(&["a".into(), "../x".into()]).unwrap();
        assert_eq!(sc.load_order().unwrap(), vec!["a", "../x"]);
        assert!(safe_segment("../x").starts_with("node-"));

        let body = br#"{"server_port":443}"#.to_vec();
        let nc = NodeConfig {
            node_id: "a".into(),
            node_type: "vless".into(),
            content_sha256: content_digest(&body).to_uppercase(),
            config_json: body,
        };
        let c = sc.node("a");
        c.save_config(&nc).unwrap();
        let back = c.load_config().unwrap();
        assert_eq!(back.content_sha256, content_digest(&back.config_json));

        let mut users = HashMap::new();
        users.insert(
            7,
            User {
                id: 7,
                uuid: "u".into(),
                conn_limit: 3,
                ..User::default()
            },
        );
        c.save_users("u1-x", &users).unwrap();
        let (v, u) = c.load_users().unwrap();
        assert_eq!((v.as_str(), u[0].conn_limit), ("u1-x", 3));

        // 摘要被改：读回失败并删掉
        let p = c.config_path();
        let s = fs::read_to_string(&p)
            .unwrap()
            .replace("\"vless\"", "\"vmess\"");
        fs::write(&p, s.replace(&back.content_sha256, &"0".repeat(64))).unwrap();
        assert!(c.load_config().is_err());
        assert!(!p.exists());

        // 换了身份：整个丢弃
        let other = ServerCache::new(tmp.path(), "s2".into());
        assert!(other.load_order().is_err());
        assert!(!tmp.path().join("nodes").exists());
    }
}
