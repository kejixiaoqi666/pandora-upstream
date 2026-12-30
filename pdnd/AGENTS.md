# pdnd 构建边界与能力矩阵

## 缺省 NativeCore，没有兼容层

- 产品 2026-10-10 定：不支持第三方节点端。节点端缺省的数据面是 `kernel/` 的 NativeCore，没开 V6 时 `main.go` 直接起它；另有可选的 V6 外部内核，见下一节。没有构建标签切换，没有 `native_only` 之类的回落开关（留在配置里按未知字段报错）。兼容层（`core/multi`、`core/sing`、`core/xray`、`core/external`、`runtime_compat.go`）已于 10-14 删除，不再恢复。
- pdnd 的任何二进制（含测试）都不许链 `github.com/sagernet/sing-box`：它在 Go 1.27 下用 `go:linkname` 取 x/net 的私有符号，链接失败。守卫：CI `pandora-native.yml` 的「Default dependency boundary」对 `go list -deps -test ./...` 查，`release/build.sh` 对发布物 `go list -deps .` 查。要 sing-box 当参照只能放在独立 go.mod 的 `tests/subscription-e2e/tools`。
- xray-core、sing-quic、sing-anytls、daeuniverse/outbound 等只在测试里当互通参照客户端，生产代码不 import。
- `sing-vmess` 的生产用途限于 `pdnd/outbound` 的 VLESS、VMess 客户端，入站继续用 NativeCore。升级时对照 `.agents/rules/pdnd-forks.md` 里的 Vision 差异。
- `core/` 只剩编排层抽象（`core.go`、转发、计数、限速）与 `core/mieru`：`kernel/mieru.go` 把它包成 NativeCore 适配器，出站经注入的 Transport 走 NativeCore 的 DataPlane（没注入时拒绝转发、报 `mieru.ErrNoTransport`，不直接拨号），失败经 `SetConnErrorHandler` 交给 OnConnError。

## V6 外部内核（可选，归 kejixiaoqi666）

- 命令行 `-v6-bin` 或环境变量 `PANDORA_V6_BIN`（命令行优先）指向外部的 `rn_server_bin` 时，`main.go` 改走 `runV6`：`v6core/` 把面板下发的配置翻译给这个子进程并把它起起来，数据面由它承担。两者都空时照常起 NativeCore。`rn_server_bin` 的源码不在本仓库。
- 这部分由 kejixiaoqi666 维护：`v6core/`、`v6_mode.go`、`v6_mode_test.go`、`upgrade/v6_core.go`、`upgrade/v6_core_test.go`、`release/pandora-native-v6.conf.example`，以及 `main.go`、`release/build.sh`、`release/verify.sh`、`upgrade/` 里 `helper.go`、`helper_resume.go`、`helper_revert.go`、`agent.go`、`manifest.go` 的 V6 分支。别的线程不改这些文件和分支；发现问题不自己修，把现象和复现步骤写在结尾说明里，由 xiaobai 转给他。
- 改到上面列出文件以外的 pdnd 代码时，不开 V6 的节点要守住三条：
  - 没设 `-v6-bin` 和 `PANDORA_V6_BIN` 时，行为和没有 V6 代码时一样。守卫：`v6_mode_test.go` 的 `TestResolveV6BinPrecedenceAndDropInTemplate/default_empty_uses_native_go`（只钉住两者都空时不选 V6）。
  - 不设 `V6_CORE_DIR` 时 `release/build.sh` 出的是 Go-only 发布物，清单里没有 `v6_core`。
  - 清单没有 `v6_core` 时，升级助手不暂存、不替换、不回滚 `/usr/local/bin/rn_server_bin`。

## 能力矩阵是唯一事实源

- 协议名单与每个协议的传输、安全、特性写在 `nodeapi/protocols/protocols.json`（`nodeapi/protocols` 包 embed 读入）。`kernel/capabilities.go` 的矩阵整份取自它，同时供 `--capabilities` 打印、`selfcheck.go` 对照默认适配器注册表（`adapter_registry.go`）自检、面板做编排前协商。不在矩阵里的组合 fail closed，直接报错。
- 增删协议要改：`nodeapi/protocols/protocols.json`、`kernel/adapter_registry.go` 的注册（两者不一致时 `--self-check` 报 failed，CI 的 Native adapter self-check 还钉着协议个数），以及面板 `panel/internal/module/node/protocol/` 给新协议补 schema（`stableTypes` 就是 `protocols.Names()`，不用另改；`schema_test.go` 会核对名单里每个协议都有 schema），并改 `.github/workflows/pandora-native.yml` 里钉的 `capability_count`。
- CI capability smoke 按字面量检查 `reality-h3-experimental` 与 `external-reality-xhttp-h3-unverified` 两个串，改名要同步 `pandora-native.yml`。
- `cmd/pandora-h3-probe` 只证明「我方客户端 ↔ 我方服务端」，不构成 REALITY+XHTTP+H3 的第三方独立验证；在独立客户端跑通之前不得因它解除 `external-reality-xhttp-h3-unverified` 边界（见 `release/README.md`）。
- 探针只依赖 `internal/reality` 与 `internal/realityquic/http3` 的线协议，刻意不经 NativeCore 运行时，作为日后桌面/移动客户端的验收缝；不要把它改成调 `kernel`。

## 发布物

- `release/runtime-acceptance.sh` 的模拟面板是 `release/acceptancepanel`（Go 写的假 gRPC 面板：自签 CA、Enroll 与 Session），按 `.agents/rules/pdnd-node-panel.md` 与 `pdnd-node-panel-session.md` 的通道契约独立实现，不 import 节点代码。
- `main_test.go` 钉住缺省配置路径与 `release/pandora-native.service` 一致、身份路径缺省值，以及配置严格解析（已删除的字段报错）；改 systemd 单元或安装路径要一起改。
- `build.sh` 写的 `manifest.json` 由 `verify.sh` 校验（`runtime` 必须是 `pandora-native`、Go 工具链与 go.mod 一致、各产物 SHA-256）。

## lint 与死代码

- golangci-lint 配置在 `pdnd/.golangci.yml`（手写，与面板同版本 v2.15.0）：bodyclose、errcheck、govet、ineffassign、staticcheck、unused；不开 gosec（协议实现里整型转换、TLS 选项是常态，噪音盖过信号），依赖边界仍由上面的 `go list -deps` 检查管。fork 来的目录整目录排除（`.agents/rules/pdnd-forks.md`）。CI 是 pandora-native.yml 的 pdnd-lint，只跑 linux 缺省 tag；改了带 build tag（interop、interop_external、interop_mihomo、race）的测试，本地加 `--build-tags=<tag>` 自查。
- 死代码：pdnd-lint 在仓库根跑 `bash .github/scripts/deadcode.sh pdnd . ./cmd/... ./release/...`，从节点端、h3 探测、发布工具与模拟器的 main 出发，只剩测试在调的函数也算死代码。给测试用的构造函数、访问器写在同包 `_test.go`；别的包的测试要用，走生产 API（如 `NewNativeCoreWithLogger`、`upgrade.LoadKeyring`）。误报写进 `pdnd/.deadcode-ignore` 并注明理由。
