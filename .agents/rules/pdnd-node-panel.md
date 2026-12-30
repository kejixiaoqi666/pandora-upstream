---
globs:
  - "pdnd/node/**"
  - "pdnd/panel/**"
  - "pdnd/release/acceptancepanel/**"
  - "pdnd/main.go"
  - "pdnd/panels.go"
  - "pdnd/tenants.go"
  - "pdnd/addpanel.go"
  - "pdnd/acme_config.go"
  - "pdnd/certs/**"
  - "pdnd/upgrade_cmd.go"
  - "pdnd/upgrade/**"
  - "pdnd/release/signmanifest/**"
  - "pdnd/release/pandora-native*.service"
  - "pdnd/release/pandora-native-upgrade.path"
  - "panel/internal/module/fleet/service/pdnd_install.sh.tmpl"
  - "proto/pandora/node/**"
---

# 节点端与面板的闭环（pdnd/node、pdnd/panel）

通道是一条 gRPC 双向流（`proto/pandora/node/v1/node.proto`，设计见 `docs/architecture.md` 第 11 节）：`EnrollmentService.Enroll` 一次性接入换客户端证书，`ControlService.Session` 是 mTLS 长连接会话。一台服务器一个身份、一条会话，名下多个节点（入站）在同一条流里。

本文件只放通道总述与分层。其余按子领域拆在下面几份，改到对应代码时自动加载，也可以直接打开：

| 文件 | 管什么（原来这份里的哪几节） |
| --- | --- |
| `pdnd-node-panel-session.md` | 接入与身份、会话 |
| `pdnd-node-panel-orchestration.md` | 编排不变式：单 goroutine 主循环、配置版本与坏版本台账、回执、用户镜像、名单、流量不丢、落盘缓存 |
| `pdnd-node-panel-upgrade.md` | 在线升级 |
| `pdnd-node-panel-runtime.md` | 心跳与运行状态（含 REALITY 目标站自测与数据面只连公网） |
| `pdnd-node-panel-certs.md` | 自动申请入站证书 |
| `pdnd-node-panel-config-keys.md` | 节点配置文档里节点端读取的键 |
| `pdnd-node-panel-routing.md` | 分流规则集、分流规则审计 |
| `pdnd-node-panel-multipanel.md` | 多面板（一个进程接多个面板） |

## 分层

- `panel/` 只管协议与线格式，不做编排：接入（`enroll.go`）、身份目录（`identity.go`）、会话（`session.go`）。会话收到的配置、名单、流量回执经 `Events()` 交给编排层；编排层要发的心跳、流量、在线、回执经 `Send*` 交回来。
- `node/` 是编排，只认 `core.Core` 抽象，发布物里背后缺省是 NativeCore（`kernel.NativeCore`；开了 V6 外部内核时是 `v6core` 的 Engine，见 `pdnd/AGENTS.md`），测试里换成 fake。NativeCore 要提供的能力（整代装入站 `ApplyInbound` / `ApplyInboundWithUsers`、就绪探测 `InboundReady`、入站归属 `SetInboundOwner`）都是 `core.Core` 接口本身的方法，编排层不做可选接口断言；fake 实现完整接口（`node/fixture_test.go` 的 `fakeKernel`）。
- `release/acceptancepanel` 按面板契约独立实现 CA 指纹、证书签发与会话规则，刻意不 import `pdnd/panel`：夹具借用被测代码，两边一起错时验收照样变绿。只有它的 `main_test.go` 可以用 `pdnd/panel` 对打。
