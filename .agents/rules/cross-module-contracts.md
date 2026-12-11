---
globs:
  - "proto/**"
  - "nodeapi/**"
  - "pdnd/kernel/port_claims*.go"
  - "pdnd/core/device_key*.go"
  - "panel/internal/module/node/protocol/port_l4*.go"
  - "docs/node-certificates.md"
---

# 面板与 pdnd 两端共用的契约

panel 与 pdnd 是两个独立的 Go module。两端之间的契约分两类：经 proto 生成的线格式，和两端各写一份、靠用例对齐的口径。

## 线格式：proto 与 nodeapi

- 节点通道只有一份定义：`proto/pandora/node/v1/*.proto`。生成代码放仓库根的独立 module `nodeapi/`，panel 与 pdnd 的 go.mod 都 `replace` 到 `../nodeapi`，两端用同一份生成代码，不各抄一份结构体。
- 改了 proto 就重新生成并和 proto 一起提交：`cd proto && go run github.com/bufbuild/buf/cmd/buf@v1.75.0 generate`（插件版本钉在 `proto/buf.gen.yaml`）。CI `nodeapi.yml` 查 lint、格式、生成结果无差异、对上一次提交不做破坏性改动（`buf.yaml` 的 breaking 规则 `WIRE_JSON`）。
- 破坏性改动（删字段、改编号、改类型）会被 CI 拦下；确实要改，新开字段编号，旧字段保留到两端都不再读。
- 分流规则集、分流规则审计、出站组健康、连接数上限这几样字段（`Hello.rule_set_sha256 = 11`、`NodeRuntime.outbound_groups = 7`、`SessionRequest.audit_report = 20`、`SessionResponse.rule_sets = 20` / `audit_ack = 21`、`User.conn_limit = 5`）的编号和朋友那边已部署的节点端、面板一致，不能改。新 oneof 只发给声明了对应能力（`rule_sets_v1`、`audit_v1`）的对端；旧对端收到也只当未知字段，守卫 `nodeapi/pandora/node/v1/compat_test.go` 的 `TestRoutingMessagesIgnoredByLegacyPeer`、`TestNewFieldsInExistingMessagesKeepOldFields`。规则集（`Hello.rule_set_sha256`、`SessionResponse.rule_sets`，一条消息只装一份，单份上限两端都是 3 MiB）；分流规则审计（`SessionRequest.audit_report` / `SessionResponse.audit_ack`，一份至多 5000 条，面板收 ≤10000；`AuditHit.node_id` 节点照填，面板不用：命中按（服务器, 订阅, 审计编号）汇总；配置文档 `routes[].audit` 是正整数编号，旧节点端忽略这个键）；`NodeRuntime.outbound_groups`：pdnd 只给已起来的节点报，面板只放会话内存，编号由 `TestOutboundGroupFieldNumbersAreFrozen` 钉住。两端会话层收到不认识的消息都只记日志、照收后面的（pdnd `panel/session_test.go`、面板 `node/grpc/control_unknown_test.go` 的 `TestSessionIgnoresUnknownBody`）。`User.conn_limit`：面板写套餐版本的 `max_conns`（0 = 不限），节点端按它限制每个用户同时打开的上游连接（`pdnd-kernel-conn-quota.md`「按用户的连接数上限」）；不设能力门，旧节点忽略。
- `DefenseRules`：带 `public_key` 时必须带 `key_id`，且等于 `nodeapi/defrules.KeyID(public_key)`，不带或对不上节点都拒收（pdnd `kernel/defense_rules.go`，守卫 `TestRulesPinKeyOnFirstUseAndRejectChanges`）；之后不带公钥的包用钉住的那把验签，`key_id` 可空。面板实现下发时照此填。
- 入口链式的流量计费：`TrafficEntry.chain_code` 是成员编号、`chain_group` 是成员所属的链式组（编号只在组内单调，删组重建后从 1 重来，成员的稳定身份是 (组, 编号)）。pdnd 按 (节点, uid, 组, 编号) 分开计数和上报（`core.UserTraffic.ChainGroup` / `ChainCode`，来源是成员别名凭据的 `core.User.ChainGroup` / `ChainCode`，组即配置文档 chain 段的 `group_id`），面板按 入口倍率 × 成员倍率 扣（`node/service/traffic_ingest.go` 按组读 `ChainMemberFactors`，只认挂在上报节点名下的组；`usage/service/tally.go` 折算）。老节点不填即 0，只按入口倍率；(组, 编号) 查不到（成员或组已删、旧组的迟到上报）按 1。
- 语义改动两端一起改：pdnd 侧的约定见 `pdnd-node-panel.md`，面板侧在 `panel/internal/module/node/grpc/` 与 `panel/internal/module/node/service/session*.go`。

## 两端各写一份的口径（改一边必须改另一边）

- 端口占用的 L4：面板 `panel/internal/module/node/protocol/port_l4.go` 的 `listenL4` 与 pdnd `kernel/port_claims.go` 的 `inboundPortKey` 同一套规则。面板的 `TestListenL4MatchesPdndPortClaims` 直接读 pdnd 的 `TestInboundPortKeyDerivation` 用例表，pdnd 加用例面板自动跟上。
- Shadowsocks UoT：能力名 `ss_uot_v1` 两端各一份常量（面板 `service.FeatureSSUoT`、pdnd `panel.FeatureSSUoT`）；订阅写的 UoT 版本 2 与 pdnd 认的 sing UoT 版本一致。
- 节点总带宽与节点级限速的取值范围：面板 `protocol.BandwidthLimitMax`（100000 Mbps）、`NodeSpeedLimitMaxKbps`（10000000 kbps）与 pdnd `kernel/node_bandwidth.go` 的 `nodeBandwidthMaxMbps`、`limiter_scope.go` 的上限同值；能力名 `bandwidth_limit_v1` 两端各一份常量（面板 `service.FeatureBandwidthLimit`、pdnd `panel.FeatureBandwidthLimit`）。
- 出站组、出站源 IP、监听 IP：能力名 `outbound_group_v1`、`send_through_v1`、`listen_ip_v1` 两端各一份常量（面板 `node/service` 的 `FeatureOutboundGroup` 等、pdnd `panel/types.go`）。组的取值范围（≤16 个成员、检查地址 ≤256 字符且只 http、间隔 5–600 秒、策略 fallback / hash、检查地址的主机不能是非公网 IP 字面量与 localhost / *.localhost）面板 `routing_group.go` 与 pdnd `kernel/outbound_group.go` 同值；send_through 与 listen_ip 的 IP 口径面板 `normalizeSendThrough` / `listenIPProblem`、pdnd `outbound.SendThrough` / `listenIPFrom`、前端 `sendThroughProblem` 各一张用例表，改一处三处一起改（面板另拒 listen_ip 的 0.0.0.0 / ::；面板与前端另拒 IPv6 链路本地，节点端不拒）。
- 设备键：面板 `panel/internal/module/usage/service/online.go` 的 `DeviceKey` 与 pdnd `core.DeviceKey`（IPv4 按地址、IPv6 按 /64）。两边各有一张 `TestDeviceKey` 用例表，不互相读，改口径要两张表一起改。
- 「只连公网」的地址表：面板 `panel/internal/pkg/safehttp` 的 `blockedPrefixes` 加 `CheckDialAddr` 里的 netip 判断，与 pdnd `core/publicdial.go` 的 `nonPublicPrefixes` 加 `IsPublicAddr` 同一套（回环、私网含 ULA、链路本地、组播、未指定，另加 0/8、100.64/10、192.0.0/24、198.18/15、240/4、`::/96`、`fec0::/10`、NAT64 两段、6to4、Teredo）。两边都先去掉 IPv6 zone 再 Unmap 再判（带 zone 的地址前缀匹配与 `IsUnspecified` 都不命中，`[::%lo]` 会连到本机；带 zone 的公网地址照样放行）；面板后台的出站组检查地址 `groupProbeURLOK` 与节点端 `parseProbeURL` 都经各自的 `IsPublicAddr`，口径跟着一致。两边各有用例表（`TestCheckDialAddr`、`TestIsPublicAddr`），不互相读，加网段两张表一起改。节点另拒连到本机的目标（`core.DialPublic`：预检拒本机地址，即网卡地址加 Linux 本地路由表里 local 路由的前缀；连上后本端是回环或等于对端也关掉；面板出网不在节点上，没有这一条），这一条不在地址表里。
- 协议名单：只有一份 `nodeapi/protocols/protocols.json`，pdnd `kernel/capabilities.go`（`protocols.All()`）与面板 `panel/internal/module/node/protocol/schema.go`（`protocols.Names()`）都读它，不再两端各写一份；面板的 schema 与名单逐项对应由 `schema_test.go` 核对（`module-node-protocol.md`）。
- 节点安装器写的 systemd 单元：面板 `TestInstallScriptUnitMatchesPackaged`（`panel/internal/module/fleet/service/pdnd_install_script_test.go`）读 `pdnd/release/pandora-native.service` 逐行比对；防火墙助手的三个单元 `pandora-native-defense.service` / `.path` / `.timer` 由 `pdnd_install_defense_test.go` 的 `TestInstallScriptDefenseUnitsMatchPackaged` 比对；在线升级的两个 root 单元 `pandora-native-upgrade.path` / `.service` 由同文件的 `TestInstallScriptUpgradeUnitsMatchPackaged` 比对，`TestPackagedUpgradeUnitsContract` 钉住监视的路径、`ExecStart`、oneshot 与超时。
- 按需嗅探：分流条件 `app_protocol` 的取值是同一组 tls / http / quic / bittorrent，面板 `appProtocols`（`node/service/routing.go`）、后台 `APP_PROTOCOLS`（`screens/nodes/logic.ts`）与 pdnd `sniff` 包的常量（route 用 `sniff.Known` 校验）各一份，加一种三处一起加；能力名 `sniff_v1`，面板 `FeatureSniff`（`node/service/sniff_gate.go`）与 pdnd `panel.FeatureSniff`（`panel/types.go`，`upgrade_cmd.go` 的 `sessionFeatures` 声明）各一份。
- 在线升级（`docs/architecture.md` 11.6）：能力名 `upgrade_v1`（pdnd 只有 `panel.FeatureUpgrade` 一份，面板侧一份常量）、经通道退回 `revert_v1`（pdnd `panel.FeatureRevert`、面板 `service.FeatureRevertV1`）；退回的 48 小时两端各一份（pdnd `upgrade.RevertWindow`、面板 fleet `RevertWindow`），以节点为准；发布清单 `pdnd-manifest.json` 与 `.sig` 的格式由 pdnd `upgrade/manifest.go`、`release/signmanifest` 与 `panel/deploy/build-release.sh` 写读，面板只读不验签；原因码表（`upgrade/reason.go`）与面板的状态对账、前端中文文案一一对应，加码要两端一起加；结果文件的 phase 字符串是 `FAILED` / `ROLLED_BACK`，只在节点本机用，上线时翻成 proto 的 `UpgradePhase`。

## 节点入站证书

- 两种来源，协议配置的 `cert_mode`：`acme`（节点端向 Let's Encrypt 自动申请，新建默认）/ `file`（节点机上的 certbot / acme.sh 放进约定目录，缺省）。用户文档 `docs/node-certificates.md`。
- 面板不签发、不下发证书，私钥不离开节点机。面板只做三件事：
  - 校验（`node/protocol/cert.go`、`validate_kernel.go`）；
  - 在配置文档里写 `cert_identifier`（`node/service/config_docs.go`，SNI 否则节点地址）；
  - 收心跳里的 `NodeRuntime.cert` 落 `nodes.cert_*`（迁移 00061，node 模块属主），给后台列表、详情与仪表盘「证书异常」（report 经 node 的 `CertAttentionNodes` 读）。
- 标识符规整两端各一份、必须一致：面板 `protocol.NormalizeCertIdentifier` 与 pdnd `core.NormalizeCertIdentifier`。
- 中转：父节点 acme 时，渲染补 `server_name = 父节点标识符`（IP 也补），SNI 覆盖必须等于它（`relays_sni.go`、`node_source_relay.go`）。
- file 模式的约定目录两端各一份：面板 `node/protocol/validate_policy.go` 的 `nodeCertificateDir`，与文档第 2 节。
- proto 里的 `Certificate` 消息是节点 mTLS 客户端证书的续期结果，不是入站证书，别混用；入站证书状态是 `CertStatus`。
