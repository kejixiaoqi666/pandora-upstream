//! 在线升级的主程序接线（Go 版 `upgrade_cmd.go` 的 `upgradeEnv` / `newUpgrader`）：本机满足四个前提才给节点进程侧助手，
//! 否则不声明 upgrade_v1，面板就不会给这台发升级指令（后台显示「不支持在线升级」）。

use std::path::{Path, PathBuf};
use std::sync::Arc;

use pdnd_node::upgrade::SharedUpgrader;
use pdnd_upgrade::{Agent, Keyring};

/// 发布构建注入的序号；dev 构建 0。
pub(crate) fn build_serial() -> u64 {
    pdnd_upgrade::parse_build_serial(option_env!("PDND_BUILD_SERIAL"))
}

/// 判断本机能否在线升级用到的事实，单独成结构便于测试。
pub(crate) struct UpgradeEnv {
    pub serial: u64,
    pub keyring: Result<Keyring, String>,
    /// 本进程二进制路径。
    pub exe: Option<PathBuf>,
    /// root 助手的 path 单元在不在。
    pub path_unit: bool,
}

impl UpgradeEnv {
    pub(crate) fn current() -> Self {
        Self {
            serial: build_serial(),
            keyring: pdnd_upgrade::builtin_keyring(),
            exe: std::env::current_exe().ok(),
            path_unit: Path::new(pdnd_upgrade::DEFAULT_PATH_UNIT).exists(),
        }
    }

    /// 不能在线升级的原因；None 即可以。发布构建、内置公钥、装在助手替换的固定路径、path 单元已装，缺一不可。
    pub(crate) fn unsupported(&self) -> Option<String> {
        if self.serial == 0 {
            return Some("开发构建（buildSerial=0）".into());
        }
        match &self.keyring {
            Err(e) => return Some(format!("内置公钥无法加载：{e}")),
            Ok(k) if k.is_empty() => return Some("本构建没有内置升级公钥".into()),
            Ok(_) => {}
        }
        let Some(exe) = &self.exe else {
            return Some("取不到本进程二进制路径".into());
        };
        // 同 Go filepath.Clean：只做词法规整，不跟软链
        if exe.components().collect::<PathBuf>() != Path::new(pdnd_upgrade::DEFAULT_BIN_PATH) {
            return Some(format!("二进制不在 {}", pdnd_upgrade::DEFAULT_BIN_PATH));
        }
        if !self.path_unit {
            return Some(format!(
                "没装升级助手单元 {}",
                pdnd_upgrade::DEFAULT_PATH_UNIT
            ));
        }
        None
    }
}

/// 本机满足前提时返回节点进程侧助手，否则 None（并记一行原因）。
pub(crate) fn new_upgrader(
    env: UpgradeEnv,
    binary_sha256: &str,
    allow_http: bool,
) -> Option<SharedUpgrader> {
    if let Some(why) = env.unsupported() {
        tracing::info!(原因 = %why, "本机不支持在线升级");
        return None;
    }
    let keyring = env.keyring.ok()?;
    Some(Arc::new(Agent {
        dir: PathBuf::from(pdnd_upgrade::DEFAULT_STATE_DIR),
        keyring,
        build_serial: env.serial,
        goarch: pdnd_upgrade::local_goarch().into(),
        binary_sha256: binary_sha256.into(),
        allow_http,
        max_bytes: 0,
        roots: None,
    }))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn env() -> UpgradeEnv {
        UpgradeEnv {
            serial: 100,
            keyring: Ok(Keyring::from_keys(&[[7; 32]])),
            exe: Some(PathBuf::from(pdnd_upgrade::DEFAULT_BIN_PATH)),
            path_unit: true,
        }
    }

    #[test]
    fn unsupported_reasons() {
        assert_eq!(env().unsupported(), None);
        // 词法规整后相等也算
        let e = UpgradeEnv {
            exe: Some(PathBuf::from("/usr/local/bin/./pandora-native")),
            ..env()
        };
        assert_eq!(e.unsupported(), None);
        let cases: [(UpgradeEnv, &str); 6] = [
            (UpgradeEnv { serial: 0, ..env() }, "开发构建"),
            (
                UpgradeEnv {
                    keyring: Err("坏".into()),
                    ..env()
                },
                "内置公钥无法加载",
            ),
            (
                UpgradeEnv {
                    keyring: Ok(Keyring::from_keys(&[])),
                    ..env()
                },
                "没有内置升级公钥",
            ),
            (UpgradeEnv { exe: None, ..env() }, "取不到"),
            (
                UpgradeEnv {
                    exe: Some(PathBuf::from("/opt/pdnd")),
                    ..env()
                },
                "二进制不在",
            ),
            (
                UpgradeEnv {
                    path_unit: false,
                    ..env()
                },
                "没装升级助手单元",
            ),
        ];
        for (e, want) in cases {
            let got = e.unsupported().unwrap();
            assert!(got.contains(want), "{got}");
            assert!(new_upgrader(e, "abc", false).is_none());
        }
        assert!(new_upgrader(env(), "abc", false).is_some());
    }
}
