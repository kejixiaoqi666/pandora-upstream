# 三协议规范入口：HY3 / Fless / Fraw

状态：2026-11-14 规范与实现基线；11-15 服务端与面板转正；11-16 客户端统一经 Pandora 内核（mihomo 分支）出站。

## 1. 阅读顺序与权威范围

1. [统一边界与兼容契约](shared-contract.md)：三个协议共用什么，服务端与客户端分别做什么。
2. [HY3 实现基线](hy3.md)：按当前 `feat/hy3` 源码核对的线上字节格式、参数与缺口。
3. [Fless 设计收敛](fless.md)：已有设计意图、不能直接实现的矛盾、定稿检查表。
4. [Fraw WebRTC 目标](fraw.md)：用户已确认对应历史手册第三篇 WebRTC 隧道；完整范围、工程定稿与验收缺口。
5. [HY3 字节向量](vectors.md)：TCP/UDP/FEC/TCP fallback 的最小可复核示例及未覆盖项。
6. [客户端协议出站](client-outbound.md)：经内核分支的执行链、实际能力、HY3 settings、资源与关闭行为。
7. [单节点导入契约](client-input.md)：Mihomo/Clash Meta 与 sing-box 的本产品扩展字段及拒绝范围；Xray 暂无 HY3 映射。
8. [三协议接入合同 v1](integration.md)（11-15 冻结）：能力名、面板门禁、面板→节点配置键、订阅请求头 `X-Pandora-Core-Types` 与扩展节点写法、客户端执行链、发布顺序。

本文档中的三种标签：
- **实现基线**：有本工作树的代码依据；不自动代表已部署、已兼容第三方或已安全审计。
- **目标要求**：后续开发必须满足的契约；当前代码可能尚未满足。
- **待定 / 阻塞**：缺少可核实来源或语义决策；不得发布支持声明，也不得靠猜测填字节格式。

HY3 当前基线是本分支 `hy3wire` 与 `internal/nativewire/hysteria2`。Fless 的设计与早期服务端样稿已在历史分支 `refs/heads/claude/nervous-noyce-e608a3`（核对 HEAD=`06ffcfda4`）核实，详见 Fless 第 0 节；不在本工作树，且没有实现后期设计的全部功能。Fraw 已由用户在 2026-11-14 确认对应历史提交 `1c12e10d2` 手册第三篇 WebRTC 音视频隧道；方向来源已确认，wire 与实现仍待完成。历史样稿迁入前必须审查并重新验证，不能拿设计替代互通证据。

## 2. 修订旧设计的口径

历史《协议开发手册》与演进设计是方案材料，不是可直接照写的跨端线协议规范。尤其不能沿用：

- HY3 FEC 的“4 字节 GroupID + 2 字节 Seq + K/M”草图：现有实现是 4 字节总头、XOR 单校验，见 HY3 文档。
- “MASQUE 必然穿过任意 CDN/企业网关”：需要对端实际支持 CONNECT-UDP、HTTP Datagram、相应转发策略与认证。
- “auto 自动在同一 QUIC 连接切换两种模式”：当前是服务端接受两类请求，数据报所有权在连接级互斥。
- “多 IP/不同 Ticket 保证不可关联”“分段保证规避识别”“FEC 消除所有卡顿”：均没有这种保证。
- “WebDAV 207 可直接升级任意双向隧道”：207 本身不是隧道升级机制。
- 旧手册第三篇现按用户确认命名为 Fraw；命名确认不代表 DataChannel、媒体承载、预共享 ICE 草图均已工程定稿。

## 3. 就绪矩阵

| 项 | 本工作树状态 | 发布条件 |
|---|---|---|
| HY3 turbo 服务端 | hysteria2 实现以 `hy3` 名注册（11-15），面板 stable，按 `proto_hy3_v1` 门禁投放 | 订阅专属格式、平台客户端与真实端验收 |
| HY3 turbo 参考客户端 | TCP/UDP、FEC、应用层 MP、显式 TCP 回落等参考实现 | 可靠生命周期、平台 socket、安全参数与真实端验收 |
| HY3 MASQUE | 服务端 CONNECT-UDP 子集 | 标准符合性审查、独立客户端互通、能力精确声明 |
| Fless | 11-15 注册进默认适配器、面板 stable（按 `proto_fless_v1` 门禁）； standard/asymmetric三carrier、方向票据/下行迁移、mTLS owner转交；统一核心/扩展导入真实TCP/UDP已验，面板仍预留 | 跨机器/长期资源、面板完整接线及独立互通验收 |
| Fraw | 11-15 注册进默认适配器、面板 stable（按 `proto_fraw_v1` 门禁）；HTTPS/WSS认证信令、DataChannel TCP/UDP；媒体模式（SRTP 承载 + 整形，`fraw_media_v1` 门禁，订阅 `fraw-media` 声明）已实现并过 Linux race 三轮；统一核心/扩展导入真实链路已验，预共享共享层已有准备表 | 预共享宿主分发、独立 WebRTC 对端互通、跨机与资源验收 |
| 外部节点格式 | HY3原扩展与Fless/Fraw显式Pandora v1单节点导入 | 原HY3及两新协议导入真实TCP/UDP已验；HY3/Fraw另有官方Mihomo v1.19.33独立进程证据，Fless仍待验；平台宿主未验，Xray不支持 |

接入合同见 [integration.md](integration.md)。转正只表示能被投放到报了能力的节点；订阅专属格式、平台客户端与跨机 / 独立对端验收未完成前，不宣称可对外使用。

## 4. 后续修改纪律

- 先写变更的线上字节、默认值、兼容性与测试向量，再改两端；不让两端各自推导。
- 协议类型、配置 schema 版本、线协议版本、编译能力与协商能力分别记录。
- 不改变现有 HY2 行为；不为尚未实现的协议注册空 Adapter。
- 未完成项保留明确缺口，不用“暂时透传全部字段”绕过校验。
