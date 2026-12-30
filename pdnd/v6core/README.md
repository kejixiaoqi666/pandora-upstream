# `pdnd/v6core` — V6 外部内核接入说明

`v6core` 将外部 V6 内核二进制（`rn_server_bin`）作为受监管子进程接入 `pdnd`，实现 `core.Core` 与停机排空接口，并复用现有 mTLS / gRPC 面板会话、配置缓存、ACME 证书、流量幂等与升级框架。

默认情况下（未指定 `-v6-bin` 且未设置 `PANDORA_V6_BIN`），`pdnd` 仍启动仓库内的 Go NativeCore，不加载也不依赖 `rn_server_bin`。

## 1. 源码仓库归属与静态构建

- **源码仓库**：`rn_server_bin` 源码位于独立仓库 **`rattle-native-stack`**，不在本仓库（`pandora`）内；本仓库只负责子进程调度、配置翻译、ABI 校验、发布清单与双文件升级。
- **musl 静态编译入口**：在 `rattle-native-stack` 仓库中通过 `scripts/build_v6_musl.py` 构建 Linux musl 静态二进制（`x86_64-linux-musl` 静态 PIE，无动态 glibc / libssl 依赖，适合跨发行版节点部署）。
- **二进制必需接口**：
  - `--abi-version`：输出协议 ABI 版本（纯文本或含 `abi_version` 字段的 JSON）。
  - `--self-check`：在不监听业务端口的前提下执行内核自检，成功时退出码必须为 `0`。

## 2. ABI 契约与双向校验

发布清单与内核二进制分别使用可读标识与十六进制版本号，两者的权威映射定义在 `pdnd/v6core/types.go`：

| 位置 | 标识符 / 常量 | 当前值 | 说明 |
| --- | --- | --- | --- |
| 发布脚本 `pdnd/release/build.sh` | `V6_ABI_VERSION`（缺省值） | `v6-abi-1` | 写入 `manifest.json` / `pdnd-manifest.json` 的 `v6_core.abi_version` |
| `pdnd/v6core/types.go` | `ExpectedManifestABIVersion` | `v6-abi-1` | 清单中 `v6_core.abi_version` 的权威常量 |
| `pdnd/v6core/types.go` | `ExpectedABIVersion` | `0x00010000` | `rn_server_bin --abi-version` 的期望返回值 |
| `pdnd/upgrade/manifest.go` | `abiVersionRegex` | `^[A-Za-z0-9._+-]{1,64}$` | 清单格式校验正则（允许未来演进） |

- `v6core.ValidateManifestABI(manifestABI)` 将清单 `abi_version` 严格映射为对应的二进制 `--abi-version`；空值、含空白字符或未知标识一律拒收，禁止把十六进制串直接当作清单标识。
- `pdnd/release/build.sh` 在 `V6_CORE_DIR` 非空时同时执行格式正则与受支持白名单校验（当前仅放行 `v6-abi-1`），避免写出运行端无法接受的 `abi_version`。
- `pdnd/v6core/abi_test.go` 当前覆盖三类校验：① `ValidateManifestABI` 对 `ExpectedManifestABIVersion` 的映射与异常值拒收；② `pdnd/release/build.sh` 的缺省 `V6_ABI_VERSION` 等于 `ExpectedManifestABIVersion`，且白名单 `case` 分支与 `manifestABIToBinaryABI` 键集合完全一致；③ `ExpectedABIVersion` 与 `manifestABIToBinaryABI` 全量映射项满足：键匹配 `pdnd/upgrade/manifest.go` 的 `abiVersionRegex`、值为 `0x` + 8 位十六进制格式、且与 `ValidateManifestABI` 返回一致（不直接验证远端发布产物本身）。
- 未来升级 ABI 时，必须同时在 `rattle-native-stack`、`pdnd/release/build.sh`、`pdnd/v6core/types.go` 与对应测试中更新映射并保持向后兼容策略明确。

## 3. 版本与 SHA-256 核验流程

1. **打包阶段（`pdnd/release/build.sh`）**：
   - 未设置 `V6_CORE_DIR` 时，保持现有 Go-only 发布产物与 `manifest.json` 格式不变。
   - 显式设置 `V6_CORE_DIR` 时，从该目录纳入 `rn-server-linux-amd64` 与 `rn-server-linux-arm64`，校验为非符号链接的普通文件（Linux 上还要求可执行），计算 SHA-256 并写入 `manifest.json` 的 `v6_core` 字段（含 `abi_version` 与两架构摘要）。
   - 同时显式设置正整数 `PDND_SERIAL` 时，写出供 `pdnd/upgrade` 使用的 `pdnd-manifest.json`（含两架构主程序与 `v6_core` 的 `file`、`sha256`、`abi_version`）。
2. **发布校验阶段（`pdnd/release/verify.sh`）**：
   - `manifest.json` 若列出 `v6_core`，要求 `rn-server-linux-amd64` 与 `rn-server-linux-arm64` 必须同时存在且同时校验（缺一报错）。
   - 逐项核对文件存在（Linux 上可执行）、SHA-256 与清单一致、以及 ELF 架构（`x86-64` / `aarch64`）与文件名匹配。
3. **在线升级阶段（`pdnd/upgrade`）**：
   - 先对清单做签名验证与 `ParseManifest` 校验（`v6_core.file`、`sha256`、`abi_version`）。
   - 暂存下载后核对 SHA-256，并以低权限运行 `rn_server_bin --self-check`（硬超时 `5s`，退出码必须为 `0`）。
   - 任一步失败即清理全部暂存件，不写升级请求、不重启服务；安装后健康检查失败则成对回滚主程序与 `rn_server_bin`（原本存在则按 `.prev` 摘要校验还原，原本不存在则删除新增件）。
4. **启动与手动自检阶段（`pdnd -self-check -v6-bin` / `v6core.Engine.Start`）**：
   - `v6core.ProbeBinaryABI` 执行 `rn_server_bin --abi-version`（超时 `5s`），与 `ExpectedABIVersion`（`0x00010000`）严格比对。
   - `pdnd -self-check -v6-bin <path>` 在 `15s` 总超时内先做 `ProbeBinaryABI`，再执行 `rn_server_bin --self-check`。

## 4. 环境变量说明

### 运行时与测试环境变量

| 环境变量 | 用途 | 取值与优先级 |
| --- | --- | --- |
| `PANDORA_V6_BIN` | 指定外部 `rn_server_bin` 路径以启用 V6 模式 | 绝对路径；命令行 `-v6-bin` 优先级更高；两者皆空时默认启动 Go NativeCore |
| `PANDORA_V6_WORKERS` | 单入站子进程 worker 数规格 | 空值、`auto` 或 `1..64` 十进制整数；优先级：CLI > 环境变量 > 配置 `v6_workers` > 默认 `1`（注：带用户级限制或协议本身强制单核时自动回退为 `1`） |
| `PANDORA_V6_PIN_WORKERS` | 多核 worker 是否绑核 | 布尔值（`1`/`true`/`yes`/`on` 或 `0`/`false`/`no`/`off`）；仅在实际生效 worker 数 `> 1` 时生效 |
| `PANDORA_V6_TEST_BIN` | 本地真核集成测试使用的 `rn_server_bin` 路径 | 唯一标准测试环境变量；未设置时真核测试自动 `t.Skip("未设置 PANDORA_V6_TEST_BIN，跳过真核测试")`，不影响 CI |

### 发布打包环境变量（`pdnd/release/build.sh`）

| 环境变量 | 用途 | 默认值 |
| --- | --- | --- |
| `V6_CORE_DIR` | 存放 `rn-server-linux-amd64` 与 `rn-server-linux-arm64` 的目录 | 空（Go-only 发布） |
| `V6_ABI_VERSION` | 写入发布清单 `v6_core.abi_version` 的标识 | `v6-abi-1` |
| `PDND_SERIAL` | 可选正整数序列号，用于额外生成 `pdnd-manifest.json` | 空（不生成） |

单机灰度与秒回 Go NativeCore 的 systemd drop-in 模板见 `pdnd/release/pandora-native-v6.conf.example`。

## 5. 本地验证与真核集成测试

在 `pdnd/` 目录下执行（无需真实 `rn_server_bin` 即可通过 CI 常规测试）：

```bash
cd pdnd
go vet ./v6core/...
go test -race ./v6core/...
bash -n ./release/build.sh
```

提供真实 `rn_server_bin` 时，通过唯一标准环境变量 `PANDORA_V6_TEST_BIN` 运行真核集成测试（Linux 环境）：

```bash
cd pdnd
PANDORA_V6_TEST_BIN=/path/to/rn_server_bin go test -race -v -run TestV6PlusLiveKernelBoot ./v6core
PANDORA_V6_TEST_BIN=/path/to/rn_server_bin go test -race -v -run TestParityLive ./v6core
```

手动执行二进制 ABI 与自检探针（先确认目标文件来源与 SHA-256）：

```bash
/path/to/rn_server_bin --abi-version
/path/to/rn_server_bin --self-check
```
