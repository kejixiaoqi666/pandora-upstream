//! pdnd 的 Rust 版（与 Go 版并行开发，只在测试机跑）。
//!
//! 命令行与 Go 版 `pdnd/main.go` 对齐：不带子命令即守护进程（`-c <config.json>`），子命令与参数名同 Go；
//! Go 的单横线长参数（`-version`、`-panel x`）也认（见 [`argv::normalize`]）。`run` 是 Rust 版早期的测试入口，保留给测试机脚本。

mod addpanel;
#[cfg(target_os = "linux")]
mod alloc;
mod argv;
mod capabilities;
mod certmgr;
mod config;
mod daemon;
mod net_tune_cmd;
mod nettune;
mod runtime_tuning;
mod shutdown;
mod upgrader;
mod validate_install;

use std::io::Read;
use std::path::{Path, PathBuf};
use std::time::Duration;

use anyhow::{Context, Result, bail};
use clap::{Parser, Subcommand};
use pdnd_node::DEFAULT_CACHE_DIR;
use pdnd_panel::{DEFAULT_IDENTITY_DIR, EnrollOptions, enroll, host_info};
use sha2::{Digest, Sha256};

use crate::config::{DEFAULT_CONFIG_PATH, PanelSpec, config_dir, load_config, parse_channels};

/// 大块直接映射、其余交给系统分配器（原因见 [`alloc`]）。
#[cfg(target_os = "linux")]
#[global_allocator]
static GLOBAL: alloc::Alloc = alloc::Alloc;

/// 访问留证配置的缺省位置（与 Go 版同）。
const DEFAULT_ACCESS_CONFIG: &str = "/etc/pandora-native/access.json";
/// 来源防御本机配置的缺省位置（与 Go 版同：节点配置目录下的 defense.json）。
const DEFAULT_DEFENSE_CONFIG: &str = "/etc/pandora-native/defense.json";
/// 内核层规则、状态、快照的目录（与 Go 版 fwhelper 缺省路径同）。
const DEFAULT_DEFENSE_DIR: &str = "/var/lib/pandora-native/defense";

/// 版本串：发布构建以环境变量 `PDND_BUILD_VERSION` 注入，本地构建是 `pdnd-rs/<包版本>`。
pub(crate) fn build_version() -> &'static str {
    option_env!("PDND_BUILD_VERSION").unwrap_or(concat!("pdnd-rs/", env!("CARGO_PKG_VERSION")))
}

#[derive(Parser)]
#[command(
    name = "pdnd-rs",
    about = "Pandora 节点端（Rust 版，测试中）",
    disable_version_flag = true,
    args_conflicts_with_subcommands = true
)]
struct Cli {
    /// 配置文件路径
    #[arg(short = 'c', default_value = DEFAULT_CONFIG_PATH)]
    config: PathBuf,
    /// 打印版本并退出
    #[arg(long)]
    version: bool,
    /// 打印 NativeCore 能力矩阵并退出
    #[arg(long)]
    capabilities: bool,
    /// check native capability registry
    #[arg(long = "self-check")]
    self_check: bool,
    /// 打印版本、与可用的 DNS-01 托管商并退出
    #[arg(long = "build-info")]
    build_info: bool,
    #[command(subcommand)]
    cmd: Option<Cmd>,
}

#[derive(Subcommand)]
enum Cmd {
    /// 用一次性令牌接入面板（令牌只从文件或标准输入读，不收命令行明文）。
    Enroll {
        /// 面板节点通道 host:port
        #[arg(long)]
        panel: String,
        /// 备用通道 ws=<host:port>,https=<host:port>（Rust 版只校验，暂不走）
        #[arg(long, default_value = "")]
        channel: String,
        /// 面板 CA 指纹（sha256:<hex>，安装命令给的）
        #[arg(long = "ca-sha256")]
        ca_sha256: String,
        /// 从这个文件读一次性接入令牌
        #[arg(long, conflicts_with = "token_stdin")]
        token_file: Option<PathBuf>,
        /// 从标准输入读一次性接入令牌
        #[arg(long)]
        token_stdin: bool,
        /// 身份目录
        #[arg(long, default_value = DEFAULT_IDENTITY_DIR)]
        identity_dir: PathBuf,
    },
    /// 把本机再接入一个面板：enroll 出它的身份并写 panels.d/<名字>.json（root 运行，重启后生效）。
    AddPanel {
        /// 这个面板的短名（小写字母、数字、连字符）
        #[arg(long, default_value = "")]
        name: String,
        /// 面板节点通道 host:port
        #[arg(long, default_value = "")]
        panel: String,
        /// 备用通道 ws=<host:port>,https=<host:port>
        #[arg(long, default_value = "")]
        channel: String,
        /// 面板 CA 指纹（sha256:<hex>，安装命令给的）
        #[arg(long = "ca-sha256", default_value = "")]
        ca_sha256: String,
        /// 从这个文件读一次性接入令牌
        #[arg(long, conflicts_with = "token_stdin")]
        token_file: Option<PathBuf>,
        /// 从标准输入读一次性接入令牌
        #[arg(long)]
        token_stdin: bool,
        /// 配置文件路径（panels.d/ 在它同目录）
        #[arg(long, default_value = DEFAULT_CONFIG_PATH)]
        config: PathBuf,
        /// 身份目录（缺省 <cache_dir>/panels/<名字>/identity）
        #[arg(long, default_value = "")]
        identity_dir: String,
    },
    /// 安装后自检：配置、身份与 systemd 单元。
    ValidateInstall {
        /// config file
        #[arg(long, default_value = DEFAULT_CONFIG_PATH)]
        config: PathBuf,
        /// 身份目录（缺省取配置里的 panel.identity_dir）
        #[arg(long, default_value = "")]
        identity_dir: String,
        /// systemd unit file
        #[arg(long, default_value = "")]
        unit: String,
    },
    /// 内核层防御助手（root 运行，由 pandora-native-defense.service 触发）：读规则文件，校验后一次事务替换 nft 表。
    /// 不给参数时与 Go 版同路径同表名；参数只供测试实例用独立的表和目录。
    DefenseApply {
        #[arg(long, default_value = pdnd_fwhelper::TABLE_NAME)]
        table: String,
        /// 规则、状态、快照所在目录（rules.json / status.json / scanners.json）。
        #[arg(long, default_value = DEFAULT_DEFENSE_DIR)]
        defense_dir: PathBuf,
        /// 助手自己的状态目录（last-good.json）。
        #[arg(long, default_value = pdnd_fwhelper::DEFAULT_STATE_DIR)]
        state_dir: PathBuf,
    },
    /// 在线升级 root 助手（由 pandora-native-upgrade.service 触发）：不收参数，路径与公钥全部固定。
    UpgradeApply,
    /// 检测本机网络参数，没开 BBR 才调（已开则不动），不重启；还原用 net-restore。
    NetTune {
        /// 只检测、打印方案，不改任何东西（不需要 root）
        #[arg(long)]
        check: bool,
        /// 已开 BBR 也按方案重写
        #[arg(long)]
        force: bool,
    },
    /// 把 net-tune 之前的旧参数写回并删掉持久化配置（root）。
    NetRestore,
    /// Rust 版早期的测试入口：不读 config.json，参数直接给（测试机脚本在用）。正式部署用不带子命令的 `-c`。
    Run {
        #[arg(long)]
        panel: String,
        #[arg(long, default_value = DEFAULT_IDENTITY_DIR)]
        identity_dir: PathBuf,
        /// 落盘缓存（面板不可达时重启照常服务），与 Go 版同目录同格式。
        #[arg(long, default_value = DEFAULT_CACHE_DIR)]
        cache_dir: PathBuf,
        /// 访问留证配置（access.json）：文件不存在、没开或出错都保持关闭，转发不受影响；给空串不读。
        #[arg(long, default_value = DEFAULT_ACCESS_CONFIG)]
        access_config: PathBuf,
        /// 来源防御配置（defense.json）：不存在用缺省，坏文件保留上一份有效配置，每 15 秒检查一次；给空串不读（用缺省）。
        #[arg(long, default_value = DEFAULT_DEFENSE_CONFIG)]
        defense_config: PathBuf,
        /// 内核层防火墙桥接的目录（写 rules.json、读 status.json / scanners.json）；defense.json 里没开 kernel_fw
        /// 时不写任何文件。给空串不起桥接。
        #[arg(long, default_value = DEFAULT_DEFENSE_DIR)]
        defense_fw_dir: PathBuf,
        /// 本机关闭的协议（同配置文件的 disabled_protocols，Rust 版独有）：目前只认 fraw，逗号分隔或重复给；缺省不关。
        #[arg(long, value_delimiter = ',')]
        disabled_protocols: Vec<String>,
    },
}

fn init_logging(level: &str) {
    let default = match level {
        "debug" | "warn" | "error" => level,
        _ => "info",
    };
    tracing_subscriber::fmt()
        .with_env_filter(
            tracing_subscriber::EnvFilter::try_from_default_env()
                .unwrap_or_else(|_| default.into()),
        )
        // systemd 等非终端输出不带颜色码，免得日志文件里全是转义序列
        .with_ansi(std::io::IsTerminal::is_terminal(&std::io::stdout()))
        .init();
}

fn main() {
    let cli = Cli::parse_from(argv::normalize(std::env::args_os()));
    let (label, res) = dispatch(cli);
    if let Err(e) = res {
        eprintln!("{label}: {e:#}");
        std::process::exit(1);
    }
}

/// 返回（失败时的前缀，结果）。前缀同 Go：`enroll failed:` 等。
fn dispatch(cli: Cli) -> (&'static str, Result<()>) {
    let rt = || {
        tokio::runtime::Builder::new_multi_thread()
            .enable_all()
            .build()
            .expect("建 tokio 运行时")
    };
    match cli.cmd {
        None => ("pdnd-rs", top_level(&cli, rt)),
        Some(Cmd::Enroll {
            panel,
            channel,
            ca_sha256,
            token_file,
            token_stdin,
            identity_dir,
        }) => {
            init_logging("info");
            let r = (|| {
                if !parse_channels(&channel).context("--channel")?.is_empty() {
                    tracing::warn!("Rust 版暂不支持备用通道接入，只走 gRPC");
                }
                let token = read_token(token_file, token_stdin)?;
                rt().block_on(async {
                    let id = enroll(EnrollOptions {
                        panel,
                        ca_fingerprint: ca_sha256,
                        token,
                        dir: identity_dir,
                        agent_version: build_version().into(),
                        host: Some(host_info()),
                        timeout: Duration::from_secs(60),
                    })
                    .await?;
                    println!(
                        "enrolled\n  server id: {}\n  identity: {}\n  certificate expires: {}",
                        id.server_id,
                        id.dir.display(),
                        rfc3339(id.not_after_unix)
                    );
                    Ok(())
                })
            })();
            ("enroll failed", r)
        }
        Some(Cmd::AddPanel {
            name,
            panel,
            channel,
            ca_sha256,
            token_file,
            token_stdin,
            config,
            identity_dir,
        }) => {
            init_logging("info");
            let r = read_token(token_file, token_stdin).and_then(|token| {
                let args = addpanel::Args {
                    name,
                    panel,
                    channel,
                    ca_sha256,
                    token,
                    config,
                    identity_dir,
                    agent_version: build_version().into(),
                };
                rt().block_on(addpanel::run(
                    args,
                    &addpanel::real_deps(),
                    &mut std::io::stdout(),
                ))
            });
            ("add-panel failed", r)
        }
        Some(Cmd::ValidateInstall {
            config,
            identity_dir,
            unit,
        }) => (
            "install validation failed",
            validate_install::run(&config, &identity_dir, &unit, &mut std::io::stdout()),
        ),
        Some(Cmd::DefenseApply {
            table,
            defense_dir,
            state_dir,
        }) => {
            init_logging("info");
            (
                "defense-apply failed",
                defense_apply(&table, &defense_dir, state_dir),
            )
        }
        Some(Cmd::UpgradeApply) => {
            init_logging("info");
            ("upgrade-apply failed", upgrade_apply())
        }
        Some(Cmd::NetTune { check, force }) => (
            "net-tune failed",
            net_tune_cmd::net_tune(
                check,
                force,
                is_root(),
                &mut std::io::stdout(),
                std::path::Path::new("/"),
                Some(&net_tune_cmd::exec_runner),
            ),
        ),
        Some(Cmd::NetRestore) => (
            "net-restore failed",
            net_tune_cmd::net_restore(is_root(), &mut std::io::stdout(), std::path::Path::new("/")),
        ),
        Some(Cmd::Run {
            panel,
            identity_dir,
            cache_dir,
            access_config,
            defense_config,
            defense_fw_dir,
            disabled_protocols,
        }) => {
            // 写错就不起（同配置文件的校验），免得以为关了其实没关
            if let Err(e) = config::validate_disabled_protocols(&disabled_protocols) {
                return ("pdnd-rs", Err(e.context("--disabled-protocols")));
            }
            init_logging("info");
            let plan = daemon::Plan {
                specs: vec![PanelSpec {
                    name: config::PRIMARY_PANEL_NAME.into(),
                    primary: true,
                    address: panel,
                    channels: Vec::new(),
                    identity_dir,
                    state_dir: cache_dir,
                }],
                access_config,
                defense_config,
                defense_fw_dir,
                drain: runtime_tuning::DEFAULT_SHUTDOWN_DRAIN,
                agent_version: build_version().into(),
                binary_sha256: binary_sha256(),
                acme: config::AcmeConfig::default(),
                upgrade_allow_http: false,
                disabled_protocols,
            };
            ("pdnd-rs", rt().block_on(daemon::run(plan)))
        }
    }
}

/// 不带子命令：打印类开关，否则读配置起守护进程（Go `main` 的后半段）。
fn top_level(cli: &Cli, rt: impl Fn() -> tokio::runtime::Runtime) -> Result<()> {
    if cli.version {
        println!("{}", build_version());
        return Ok(());
    }
    if cli.build_info {
        // 单行 JSON（同 Go `printBuildInfo`）
        println!(
            "{}",
            serde_json::json!({"version": build_version(), "dns_providers": pdnd_kernel::acme::provider_names()})
        );
        return Ok(());
    }
    if cli.capabilities {
        // 同 Go：打印失败报「打印能力矩阵失败:」退 1
        let mut out = std::io::stdout().lock();
        if let Err(e) = capabilities::write_json(&mut out, &capabilities::capability_report()) {
            eprintln!("打印能力矩阵失败: {e}");
            std::process::exit(1);
        }
        return Ok(());
    }
    if cli.self_check {
        // 同 Go：先打印报告，status 不是 ok 退 1
        let report = capabilities::self_check();
        let mut out = std::io::stdout().lock();
        if let Err(e) = capabilities::write_json(&mut out, &report) {
            eprintln!("self-check output failed: {e}");
            std::process::exit(1);
        }
        if report.status != "ok" {
            std::process::exit(1);
        }
        return Ok(());
    }
    let mut cfg = load_config(&cli.config).context("读取配置失败")?;
    init_logging(&cfg.log_level);
    let dir = config_dir(&cli.config);
    cfg.runtime.apply();
    cfg.note_unsupported();
    let plan = daemon::Plan {
        specs: cfg.panel_specs(),
        // 留证与防御配置与 config.json 同目录（同 Go）
        access_config: dir.join("access.json"),
        defense_config: dir.join("defense.json"),
        defense_fw_dir: PathBuf::from(DEFAULT_DEFENSE_DIR),
        drain: cfg.runtime.shutdown_drain(),
        agent_version: build_version().into(),
        binary_sha256: binary_sha256(),
        acme: std::mem::take(&mut cfg.acme),
        upgrade_allow_http: cfg.upgrade.allow_http,
        disabled_protocols: std::mem::take(&mut cfg.disabled_protocols),
    };
    rt().block_on(daemon::run(plan))
}

/// 内核层防御助手（Go 版 `defenseApplyCommand`）。节点没启用内核层（没有规则文件、也没有表）时安静退出，
/// 免得定时器每分钟让单元失败；有结果就把状态 JSON 打到标准输出。
/// 同 Go `upgradeApplyCommand`：root 检查 → 内置公钥环 → 助手跑一轮。
fn upgrade_apply() -> Result<()> {
    if !is_root() {
        bail!("upgrade-apply 只能以 root 运行（由 pandora-native-upgrade.service 触发）");
    }
    let keyring =
        pdnd_upgrade::builtin_keyring().map_err(|e| anyhow::anyhow!("内置公钥无法加载: {e}"))?;
    let serial = pdnd_upgrade::parse_build_serial(option_env!("PDND_BUILD_SERIAL"));
    let h = pdnd_upgrade::Helper::new(
        keyring,
        serial,
        Box::new(pdnd_upgrade::Systemctl::default()),
    );
    h.run().map_err(anyhow::Error::msg)
}

fn defense_apply(table: &str, dir: &Path, state_dir: PathBuf) -> Result<()> {
    if !pdnd_fwhelper::valid_table_name(table) {
        bail!("表名 {table:?} 不合法（字母开头，字母数字下划线，至多 32 个字符）");
    }
    if !is_root() {
        bail!("defense-apply 只能以 root 运行（由 pandora-native-defense.service 触发）");
    }
    let Some(bin) = pdnd_fwhelper::find_nft() else {
        bail!("本机没有 nft（/usr/sbin/nft）");
    };
    let h = pdnd_fwhelper::Helper {
        rules_file: dir.join("rules.json"),
        status_file: dir.join("status.json"),
        scanners_file: Some(dir.join("scanners.json")),
        state_dir,
        table: table.into(),
        runner: Box::new(pdnd_fwhelper::ExecRunner {
            bin,
            table: table.into(),
            timeout: Duration::ZERO,
        }),
        now: Box::new(pdnd_fwhelper::OffsetDateTime::now_utc),
        listening: Box::new(|| pdnd_fwhelper::listening_tcp_ports(Path::new("/proc"))),
    };
    if let Some(st) = h.run().map_err(anyhow::Error::msg)? {
        println!(
            "{}",
            pdnd_fwhelper::status_json(&st).map_err(anyhow::Error::msg)?
        );
    }
    Ok(())
}

#[cfg(unix)]
pub(crate) fn is_root() -> bool {
    // SAFETY: geteuid 没有前置条件，不会失败
    unsafe { libc::geteuid() == 0 }
}

#[cfg(not(unix))]
pub(crate) fn is_root() -> bool {
    false
}

/// Unix 秒 → RFC 3339（UTC）。
pub(crate) fn rfc3339(unix: i64) -> String {
    time::OffsetDateTime::from_unix_timestamp(unix)
        .ok()
        .and_then(|t| {
            t.format(&time::format_description::well_known::Rfc3339)
                .ok()
        })
        .unwrap_or_default()
}

/// 从 --token-file 或 --token-stdin 取令牌，二者必须且只能给一个（同 Go `readToken`）。
fn read_token(file: Option<PathBuf>, stdin: bool) -> Result<String> {
    let raw = match (file, stdin) {
        (Some(_), true) => bail!("--token-file 与 --token-stdin 只能给一个"),
        (Some(f), false) => {
            std::fs::read_to_string(&f).with_context(|| format!("读令牌文件 {}", f.display()))?
        }
        (None, true) => {
            // 只读第一行、至多 4096 字节（同 Go）
            let mut s = String::new();
            std::io::stdin().take(4096).read_to_string(&mut s)?;
            s.lines().next().unwrap_or_default().to_owned()
        }
        (None, false) => bail!("需要 --token-file 或 --token-stdin（令牌不收命令行参数）"),
    };
    let token = raw.trim();
    if token.is_empty() {
        bail!("接入令牌为空");
    }
    Ok(token.to_owned())
}

fn binary_sha256() -> String {
    std::env::current_exe()
        .and_then(std::fs::read)
        .map(|b| hex::encode(Sha256::digest(&b)))
        .unwrap_or_default()
}

#[cfg(test)]
mod capabilities_tests;
#[cfg(test)]
mod cli_tests;
#[cfg(test)]
mod nettune_tests;
#[cfg(test)]
mod users_e2e_tests;
