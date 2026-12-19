---
globs:
  - "panel/deploy/build-release*.sh"
  - "panel/deploy/get.sh"
  - "panel/deploy/get_mock_test.sh"
  - "panel/deploy/update-geoip*.sh"
  - "panel/deploy/systemd/pandora-geoip.*"
  - "panel/deploy/release-artifact.env.example"
  - "pdnd/release/build.sh"
  - ".github/workflows/release.yml"
---

# 部署脚本与模板：发布包

`deploy-scripts.md` 的子领域（所有部署脚本共用的约定与索引在那份）。

- 发布包归档一致性：`build-release.sh` 维护发布清单，脚本与数据文件分别列入 `release_scripts`、`release_data`、`release_units`，拷贝与归档共用同一组列表。安装器专用的辅助库（`public-base-url.sh`、`install-lib.sh`、`platform.sh`）只进发布包，不拷贝至主机安装目录（主机仅装 `HOST_SCRIPTS` 与 `HOST_DATA`）。
- 发布构建不带构建标签：`build-release.sh` 与 `release.yml` 编面板时不许出现 `-tags`（带了 `dev` 就把 `/__dev` 一键登录发出去了）。命令行上写 `GOFLAGS=''` 不够：空值在 Go 看来等于没设，会回落到 go env 文件里的 GOFLAGS（如 `go env -w GOFLAGS=-tags=dev`），所以 `require_binary_toolchain` 对面板与节点端的每个产物再跑 `go version -m`，buildinfo 里有 `-tags=` 就失败。守卫：`build-release_toolchain_mock_test.sh` 第 6 段、`panel/internal/app/dev_build_test.go` 的 `TestReleaseScriptsBuildWithoutTags` 与 `TestReleaseBinaryHasNoDevTools`。
- Go 构建工具链锁死：`build-release.sh` 与 `pdnd/release/build.sh` 读取各自 `go.mod` 的 `go` 版本指令，设置 `GOTOOLCHAIN=go<x.y.z>` 并校验产物。实际版本记在包内 `deploy/BUILD-INFO`。守卫：`build-release_toolchain_mock_test.sh`。
- 节点发布清单与签名：`build-release.sh` 只构建一份两架构节点端到 `<输出目录>/pdnd-dist/`，写 `pdnd-manifest.json`（serial 取 `PANDORA_BUILD_SERIAL`，缺省是主线上最近一次改动节点端代码的提交时间：`git log -1 --first-parent --format=%ct HEAD -- pdnd nodeapi`，不算 `pdnd/tests`、`*_test.go`、`*.md`（12-06：面板发版而节点端没改时序号不变，后台不再把所有服务器标成可升级）；浅克隆算不出、直接拒绝，所以 release.yml 两个构建 job 都 `fetch-depth: 0`；同值经 `-X main.buildSerial` 编进 pdnd。守卫：`build-release_toolchain_mock_test.sh` 第 8c 段），再拷进两个包；脚本不碰私钥。`PANDORA_PDND_ONLY=1` 只做到这一步就退出；`PDND_SIGNATURE_DIR` 给出签过名的清单与 `.sig` 时，重新构建出的清单必须与它逐字节相同（可复现构建）才把 `.sig` 放进包里，两者都进 SHA256SUMS。`release.yml` 里签名只在只有 Go 的 `pdnd` job 做（推标签时进 environment `release-signing`，secret `PDND_SIGNING_KEY` 写进 0600 临时文件、用完即删，签完用 `signmanifest -verify` 拿内置公钥核一遍），装 npm 依赖的 `build` job 拿不到私钥。守卫：`build-release_toolchain_mock_test.sh` 第 8 段。密钥运维见 RUNBOOK 第 17 章。

- IP 归属地库只装钉住的版本：ip2region 两份 xdb 由 `build-release.sh` 按钉住的提交与摘要放进发布包，`install.sh` 每次按包里的装（0644，不比新旧）。DB-IP 两份由 `update-geoip.sh`（`pandora-geoip.timer` 每天 04:20 加随机至多 1 小时，启用后 10–70 分钟内先跑一次：随机延迟对 `OnActiveSec` 也生效）装：脚本里钉 `DBIP_MONTH` 与两个 `.mmdb.gz` 的 SHA-256，库目录的 `.dbip-<city|asn>.sha256` 记号与钉的相同就不联网；摘要不符不装、退非零、写库目录的 `.dbip-mismatch`（`healthcheck.sh` 据它告警、随心跳交给探测站与值班；xiaobai 2026-12-19 定，去掉 Telegram），两份都装成钉的版本后删掉；下载失败退非零、不告警、记号不动。不从上游 master 或「最新一个月」拉。`build-release.sh` 拒绝出 `DBIP_MONTH` 早于构建月上一个月的包（下载站只留两个月；`PANDORA_BUILD_MONTH` 只给桩测试固定日期）。系统状态页「库日期超过 90 天」的意思是这一版钉的库旧了，处理是发版换钉（`report/service/system_geo.go`）。换钉见 RUNBOOK 第 20 章。守卫：`update-geoip_mock_test.sh`、`build-release_toolchain_mock_test.sh` 第 7a 段。

- 节点升级包目录 `/opt/pandora/pdnd-dist`：面板只把里面的文件发给节点下载、不在本机执行，安装器（`pandora_install_program`）与 `upgrade.sh`（换上新版、回滚换回快照都过 `tighten_dist`）一律收成目录 root 0755、文件 root 0644，旧安装留下的宽权限随发版收回；不在生产上手动 chmod。守卫：`install_mock_test.sh`、`upgrade_mock_test.sh`。
