# 三协议接入合同 v1（面板 / NativeCore / 统一客户端）

状态：2026-11-15 冻结（用户定方向：hy3、fless、fraw 三协议接入面板、pdnd 节点端与客户端内核；11-16 起客户端内核为 mihomo 分支，见第 5 节）。本文是**接入合同**：协议名、能力名、配置键、订阅表达和门禁语义。线上字节仍以各协议规范为准；实现未完成的项目，仍按照“目标要求”处理。

## 1. 名称与版本

| 面板 node_type | NativeCore 入站 protocol | 客户端 type | wire 版本 | 节点能力（Hello.features） |
|---|---|---|---|---|
| `hy3` | `hy3` | `hy3` | 沿用 hy3.md 基线（无总版本字节） | `proto_hy3_v1` |
| `fless` | `fless` | `fless` | `wire_version=1` | `proto_fless_v1` |
| `fraw` | `fraw` | `fraw` | `wire_version=1` | `proto_fraw_v1`；媒体另有 `fraw_media_v1` |

- `hy3` 在 NativeCore 是 hysteria2 实现的第二个注册名：同一份代码，`Protocol()` 返回 `hy3`，额外接受 `hy3_mode`。`hysteria2` 节点保持现状（HY2 兼容、第三方客户端可用），不因 hy3 上线改变行为。
- 能力名只表示**这个节点进程能运行该入站**，不表示客户端、平台或媒体模式已经就绪。媒体模式单独使用 `fraw_media_v1`（11-15 实现后上报，见 fraw.md 5.2）。
- 字段不认识、版本不对或模式未实现时，一律拒绝；不得退回其它协议或其它模式。

## 2. 面板能力门禁（照 `hy2_hop`）

- 节点端在 Hello.features 中上报上表所列能力。上报来源是 `pdnd/panel/types.go` 的常量，与 `FeatureHy2Hop` 采用相同写法。
- 面板判定：服务器**至少有一个在线实例，并且每个在线实例**都报告了对应能力，才算支持（与 `service/hy2_hop.go` 的 `hy2HopSupported` 判定口径相同）。
- 不支持时：新建（绑了服务器）、绑定 / 改绑、修改 `node_type` 回 422 `node_type`；上线与批量启用回 409（与其它上线前置条件同口径）。只改 `protocol_config` 不重查（协议没变，能力判定不变）。实现 `panel/internal/module/node/service/proto_gate.go`。
- 下发时，如果服务器能力在途变成不支持（例如旧实例重新加入），该节点不进入那台服务器的配置。节点状态保持不变，能力恢复后重新下发。这一条和 hy2_hop 重算的写法相同。
- 原 `reserved` 预留机制随三协议转正整体删除（nodeapi `ReservedNames`、面板 `reserved.go`、前端「（预留）」标签）；“PATCH 改 `node_type` 绕过上线检查”由能力门的换协议检查覆盖，回归测试 `proto_gate_pg_test.go`（撤掉检查即红，11-15 验证）。

## 3. 面板配置 → NativeCore 配置

面板只保存运营人员填写的字段，并由 `KernelConfig` 翻译成节点读取的扁平键。客户端专用参数（fragment、本地候选等）不得混入节点配置。

### hy3

- 面板字段：与 hysteria2 的 stable 字段相同，另加 `hy3_mode`（`turbo` 默认 / `masque` / `auto`）。
- 翻译方式：和 hysteria2 相同，只把 protocol 写成 `hy3`。`masque` 或 `auto` 配了任何 obfs 时拒绝；`hy3_caps` 的依赖关系沿用 `validate_kernel.go`。
- 端口占用：UDP；开启 tcp-fallback 时占用 TCP+UDP（`port_l4.go` 已经有 `hy3` 分支）。

### fless

- 端口固定为 443/TCP，节点只接受 443。
- 面板字段：
  - `carrier`（ftps / webdav / direct）
  - `topology`（standard / asymmetric）
  - REALITY 参数：`dest`、`server_names`、`private_key`（敏感字段）、`short_ids`、`max_time_diff`、`xver`
  - asymmetric 时还有 `additional_listeners`：1–3 项，每项为 `{listen, carrier, dest, server_names, private_key, short_ids}`，`listen` 必须是本机独立的公网 IP。
- 翻译时固定写入 `security=reality`、`network=tcp`、`wire_version=1`。
- asymmetric 的 `scope` 不存入数据库，由面板确定性派生：`hex(SHA256("pandora/fless/scope/v1\x00" + node_id))[:32]`，即前 16 字节的 hex，并且必须非零。
- v1 不向面板开放 `relay`（跨节点 owner 转交），也不开放 `ftps_mode`。现有占位字段 `ftps_mode`、`fragment` 和 `downlink.*` 从 schema 删除：fragment 是客户端开关，downlink 由 `additional_listeners` 派生。

### fraw

- 端口：任意 TCP 端口，承载 HTTPS 信令；WebRTC 媒体和 DataChannel 走 ICE UDP，端口由系统分配。
- 面板字段：
  - `mode`（`datachannel` / `media`）：`media` 另要服务器全部在线实例报 `fraw_media_v1`（新建、绑定、改成 media 时不支持回 422 `node_type`，上线 409，下发与订阅剔除；`proto_gate.go` 的 `nodeFeatures`）。一个入站只跑一种承载，media 入站不接 DataChannel offer、不开预共享。
  - `cert_mode` / `cert_path` / `key_path`：与其它 TLS 入站共用证书写法
  - `candidate_ips`：节点对外宣告的 ICE 候选 IP，1–16 个，不能是通配、组播或链路本地地址
- 翻译时固定写入 `wire_version=1`、`tls=true`。
- `candidate_ips` **只进订阅、不进节点配置**：它是客户端的远端候选白名单，节点照常收集本机 host 候选。v1 要求节点公网 IP 直接配在网卡上；1:1 NAT 机型（需要 NAT1To1IPs）不在 v1 内，要支持需另起一版合同并改节点端。

## 4. 订阅：只投给声明了能力的 Pandora 客户端

- 识别方式：订阅请求头 `X-Pandora-Core-Types: hy3,fless,fraw`（逗号分隔，只列客户端真正能执行的类型）。模式能力单独列：`fraw-media` 表示能跑 Fraw 媒体模式，没列的客户端拿不到 `mode=media` 的 fraw 节点（旧核心会整条拒绝）。不使用 UA 推断：UA 带品牌名不等于能执行这些协议。
- 格式：仍然按原有 `DetectFormat` 选择 Clash Meta/Mihomo YAML。只有当请求头声明了某个类型时，才在 `proxies` 中输出该类型的扩展节点。其它格式和没有带请求头的请求，继续跳过这三种类型（`filterNodes` 现有守卫不变）。
- 节点写法与 [client-input.md](client-input.md) 一致，客户端直接对每个节点调用 `--import-node mihomo`：
  - `hy3`：顶层 `name/type/server/port/password/sni/udp`，私有设置放在 `pandora:{caps,fec_group,obfs,obfs_password,certificate_sha256}`。节点开了 tcp-fallback 只写进 `caps`，客户端先走 UDP、不通才回落 TCP；不写强制只走 TCP 的 `tcp_fallback`（11-16 实测强制 TCP 时吞吐约减半）。`hy3_mode=masque` 的节点不输出，因为客户端未实现 MASQUE；`auto` 按 turbo 输出。
  - `fless`：`name/type` 加 `pandora:{version:1, settings:{server, server_port:443, password, server_name, public_key, short_id, carrier, wire_version:1, topology, scope, user_id, downlink}}`。
    - `password` 是用户 UUID，`public_key` 由私钥派生，`server_name` 和 `short_id` 取第一项。
    - asymmetric 时，`downlink` 取第一个附加入口。
  - `fraw`：`pandora:{version:1, settings:{endpoint:"https://<host>:<port>", user:"<用户ID>", password:"<UUID>", server_name, certificate_sha256?, candidate_ips, mode:"datachannel"|"media", signaling:"https", wire_version:1}}`。
    - 只有自签证书才输出 `certificate_sha256`。
    - 预共享描述和 challenge 不写进订阅，因为它们是短期材料；客户端用这份凭据自行走 `prepare/start`。
- 订阅只列出节点，DNS、规则和策略组仍由原模板生成；扩展节点能在「节点选择」「流媒体」里手选，另有「专属协议」手动组（11-17）；它们**不进**「自动选择」「故障转移」，没有通用节点时这两个组才放专属节点。
- 实现（11-15）：`panel/internal/module/subscription/render/pandora.go`。hy3 的 `caps` 只写客户端实现了的 fec、tcp-fallback（obfs2 由混淆类型带出），mp、portpool 留给服务端协商；手填证书又开「跳过校验」的 hy3/fraw 节点跳过（扩展只认证书钉扎）；缺 `node_uid` 时 fraw 与非对称 fless 跳过。渲染结果逐个经真实 `clientinput` Mihomo 导入通过（hy3、fraw、非对称 fless 各一；11-15 时经 `pandora-core --import-node`，同一份导入代码）。

## 5. 客户端执行链

- 11-16 起客户端（Windows / Android）的内核换成 Pandora 内核（mihomo 分支，`v1.19.33-pandora.N`）：订阅里的扩展节点由内核直接加载（`adapter/outbound/pandora.go` 经 `clientinput` 导入后交给 pdnd 出站），节点名与策略组引用照常，不再有本地 SOCKS5 中转。11-14 至 11-15 的 `pandora-core` 子进程方案已删除。
- 平台网络：
  - 三协议所有上游 socket（含 ICE UDP）都经 `hostnet` 套宿主的 socket 控制，不能在协议层直连；内核分支把 mihomo 拨号器的网卡绑定、routing-mark 与 Android socket hook 接到这里。
  - Windows：TUN 模式下绑定物理网卡（mihomo auto-detect-interface）。
  - Android：每个 fd 都经过 `VpnService.protect`；VPN 起来后重置三协议与 hysteria2/tuic 的旧会话。
- 升级兼容：旧版客户端不发送请求头，只能拿到普通节点；新版客户端发请求头，执行旧版覆盖升级路径验证。

## 6. 发布顺序

先发节点端（只上报能力，不会启用任何新入站）→ 再发面板（门禁、表单、订阅）→ 再发客户端 → 最后在后台新建节点。每一步都需要用户明确同意；升级节点时按 node-change-protocol 灰度进行。
