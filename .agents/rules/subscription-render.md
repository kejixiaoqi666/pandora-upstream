---
globs:
  - "panel/internal/module/subscription/render/**"
  - "panel/internal/module/node/protocol/kernel_config*.go"
  - "pdnd/kernel/grpc_*.go"
  - "pdnd/kernel/host_match*.go"
---

# 订阅渲染与节点传输对口

## 先翻译，再渲染
- 库里 `protocol_config` 是 xboard 表单形状；订阅与下发都用内核字段名。node 在 `DeliverableNodes` 里 `protocol.KernelConfig`（`kernel_config.go` / `toKernelConfig`），与节点配置文档同一映射表
- `render` 包只读已翻译的 `Node.Config`，不碰库、不读 `protocol_config` 原始形状（`render/render.go` 包注释）
- 夹具：`nodeapi/vectors/subscription/nodes.json`（金样在同目录 `golden/`）的 form 组是表单形状；legacy 组是翻译后的内核形状。新增跳过必须在 `render/matrix_test.go` 的 `renderMatrix()` 登记

## 格式与 UA
- 拉取路径：`render.DetectFormat(ua, target)` → `render.RenderRequest`（`service/pull.go` 经 `liveRequest` 组 `render.Request`）；sing-box 模板选项来自装配时的 `render.Options`（配置 `subscription.singbox`），渲染包内不读环境变量
- 格式：Clash Meta、Clash Premium、Stash、sing-box、Loon、Surfboard、Surge（整份托管配置，`surge.go`，骨架与 Surfboard 共用）、Quantumult X（一行一个节点、不含分流，`quantumultx.go`）、SIP008、Shadowrocket（URI + 开头 STATUS 行）、URI。Surge 与 Quantumult X 只按各自手册或官方示例写过的组合出节点，没写过的组合跳过（两个文件的头注释）
- 分派顺序（`DetectFormat`）：显式 `target`/`flag` 先认（`clash` 遇 Stash UA 给 Stash）；UA 按 sing-box 家族 → shadowrocket → loon → surfboard → surge → quantumult → stash → shadowsocks（不含 shadowsocksx/shadowsocksr，给 SIP008）→ URI 名单 → clash 家族（`clashFlavor`）→ URI。分支全在 `formats_test.go`
- Clash Premium 与 Meta：`clashFlavor`，拿不准的「clash」给 Premium（`render/render.go`）；Stash 单独一类（`render/stash.go`，在 Meta 形状上按 Stash 文档改，去掉 naive 与 httpupgrade）
- 连不上的组合跳过节点，不让一条坏出站拖垮整份订阅（`render/render.go`）；原因清单在 `matrix_test.go` 的 `renderMatrix()`，新格式的在 `matrix_loon_surfboard_test.go`、`matrix_stash_sip008_test.go`、`matrix_surge_qx_test.go`，form + legacy 夹具每个格式都要有一行
- 前处理（`render/request.go` 的 `prepare`）只改副本：`types`（超过 200 字不过滤）/`filter`（超过 20 字不过滤）参数过滤 → 协议前缀（后台开关；照 Xboard 与名字之间不加空格，如 `[vless]香港 01`）→ 信息节点插最前（后台开关；地址 127.0.0.1:1，Shadowsocks）→ Loon/Surfboard 名字（`lineSafeName`）去掉 `= , " [ ]`、换行与行首注释符 `#`、`;`、`//` → 去重名。一个真实节点都写不出时信息节点也不写，返回的节点数只算真实节点。单测在 `render/request_test.go`
- Loon/Surfboard 一行里其它字段（路径、SNI、密码等）含换行时跳过该节点（`nodeToLoon`/`nodeToSurfboard` 包的一层）；逗号未处理，这些值只由后台填写
- SS 的 udp：Loon `udp=true`、Surfboard `udp-relay=true`，与 Clash 的 `udp: true`、sing-box 不写 `network` 同一口径；ShadowTLS 只承载 TCP，Loon 仍 `udp=false`
- 共享节点缓存不被改：`render/shared_test.go` 覆盖全部 11 种格式与带前处理（前缀、信息节点、types/filter）的 `RenderRequest`，CI 的 race 跑它

## 内置模板与占位替换
- 没有后台自定义模板（表 `subscription_templates` 已随迁移 00068 删）；订阅一律用内置模板，URI、Shadowrocket、SIP008 本来就没有模板
- 内置模板：`defaultClashTemplate`（Clash 系三种共用）、`defaultSurfboardTemplate`、`defaultLoonTemplate`；sing-box 不走文本模板，直接 `singboxFrame` 出 JSON（见下一节）
- 占位是纯文本替换（`fillTemplate`，`render/request.go`）：Clash 系与 Surfboard 的 `{{proxies}}`、`{{proxy_groups}}`，Surfboard 的 `{{subscribe_url}}`（订阅链接为空时 `dropLinesWith` 去掉那行），Loon 只有 `{{proxies}}`
- 内置 Clash 模板必须与 golden 逐字节一致（`defaultClashTemplate`）
- Clash Meta 模板 A（redir-host，缺省）的 dns 显式写 `nameserver`（`clashMetaDoH`：阿里、腾讯的公共 DoH，`#DIRECT`）：不写时部分安卓客户端自己补明文的境外 DNS，国内 App 解析出错或超时；仍不写 `nameserver-policy`（只有模板 B 用）。sniffer 的 `skip-domain` 带美团、大众点评、三快（被嗅探改写目标后连不上）；模板 B 的 `fake-ip-filter` 另带 STUN、B 站 MCDN、美团系与腾讯系（拿到假地址的长连接容易出错）。STUN 两条写成 `+.stun.*.*`、`+.stun.*.*.*`：`*` 只代一级，所以只覆盖名为 `stun` 的那一级在倒数第三或第四级的域名（如 stun.l.google.com、stun.qq.com 及其子域），stun1.l.google.com 这类名字不是正好 `stun` 的照样拿假地址，是已知范围。规则尾部的 `DOMAIN-SUFFIX,x,DIRECT` 同时是模板 B 的 `nameserver-policy`（`clashMetaDirectSuffixes`），加直连域名两处一起生效。直连列表只收国内 App 的公开域名（只靠 `GEOIP,CN` 时，境外 CDN 或经代理解析出的地址会让它们绕道节点），不收站点自己的域名；每条都要按规则顺序第一条就命中 DIRECT，不能被前面的 AI、流媒体、分流组规则（如 Antigravity 的 `DOMAIN-REGEX`）先抢走，守卫 `TestClashMetaDomesticAppsDirectByDomain`（`clashFirstDomainRule` 按渲染出的顺序逐条匹配）。直连列表只在 Clash Meta 里补全过，Premium 与文本格式的没跟。守卫 `clash_meta_template_test.go`、`clash_meta_fakeip_test.go`
- 苹果推送直连（xiaobai 12-30 收到「iPhone 上 Telegram 挂后台收不到通知」的反馈后加，`render/apple_push.go`）：推送服务器在 17.0.0.0/8，GEOIP,CN 不命中，原来整条推送长连接走节点，节点重启、换节点或空闲回收后系统很久才重连。所有带规则的格式都在国内直连之前写 `push.apple.com` 与推送服务器的几段 IP（带 `no-resolve`；系统常直接拿 IP 连 5223 端口，嗅探看不到域名）：Clash Meta 只写 IP 段（apple.com 已直连），Premium、Stash、Surge、Surfboard 写域名加 IP 段，sing-box 一条 `domain_suffix` + `ip_cidr` 的 direct 规则紧跟私网直连；模板 B 的 `fake-ip-filter` 带 `+.push.apple.com`。Loon、Quantumult X、Shadowrocket 只出节点，规则在用户自己的配置里。社区规则里的 akadns.net、apple.com.edgekey.net 是 CNAME 目标，按请求域名匹配不到，不加
- Clash Meta 自定义 dns 段（xiaobai 12-19 接受外部 PR #283 的功能，自己重做）：settings 的 `subscription.clash_meta_dns` 非空时经 `Request.ClashMetaDNS` 整段替换 `{{dns_core}}`，A/B 开关对 Clash Meta 不再起作用；`enable`、`ipv6` 与 `proxy-server-nameserver-policy` 仍由模板和面板写，其余格式不受影响，ETag 摘要包含它。渲染只是逐行缩进两格（`indentClashMetaDNS`），所以 settings 保存时必须先解析、校验，再重新编码成顶层块式映射存下（`normalizeClashMetaDNS`），不存原文：顶格的流式映射 `{nameserver: [...]}` 是合法的独立 YAML，原样缩进后整份订阅解析失败。必填 `nameserver` 与 `proxy-server-nameserver`：面板给有伪装域名的用户写 `proxy-server-nameserver-policy`，mihomo 见到它而 `proxy-server-nameserver` 为空时拒收整份配置（v1.19.34 实测）。守卫 `settings/service/subscription_clash_dns_test.go` 的 `TestNormalizeClashMetaDNSEmbedsIntoTemplate`（每种能保存的写法拼进模板后仍解析得通、值不变）与 `render/clash_meta_custom_dns_test.go`（整份渲染结果按 YAML 解析）

## 节点选择
- 所有格式都不写自动测速组：没有 url-test「自动选择」、fallback「故障转移」、sing-box urltest，「节点选择」只能手选。客户端默认选组里第一个，所以顺序是真实节点在前，信息节点在后；Clash Meta 里通用节点在前、专属协议节点在后，其后是「专属协议」组、信息节点与 DIRECT（`clash_meta.go` 的 `clashMetaGroups`）
- 「自动选择」「故障转移」仍是保留名（`uniqueNodeNames`、`ReservedGroupNames`）：老客户端记着选中的是这两个组，同名的节点或分流组会被悄悄选上，而不是回到第一个真实节点
- 守卫：`clash_meta_template_test.go` 的 `TestClashMetaGroups`、`pandora_test.go`、`info_nodes_test.go`、`surge_qx_test.go`、`loon_surfboard_test.go`，以及 golden

## 分流组
- Claude、Antigravity 等是后台可开关、可编辑的分流组：`Request.RuleGroups`（`render/rule_groups.go`）只放开着的组，空就不写任何分流组与规则（关着的组在任何格式里都不出现）。组配置存在 settings 的 `subscription.rule_groups`，经拉取快照换成 `render.RuleGroup` 传进来，渲染包不读设置
- 每组：组名、规则（「类型,值」，类型 DOMAIN / DOMAIN-SUFFIX / DOMAIN-KEYWORD / IP-CIDR / IP-CIDR6 / IP-ASN；IP 类带 `no-resolve`，IP-ASN 只写进 Clash Meta 与 Surge，sing-box 按字段分条、不写 ASN）、排除的落地国家（按 `Node.CountryCode`；信息节点永不进组）。一个候选都没有时不写组、规则改指 `REJECT`（sing-box `reject`）。只有 Clash 系、sing-box、Surge、Surfboard 写分流
- 预置组的特殊规则改不了，由 `RuleGroup.Preset` 带出：Claude（`claude_rules.go`）前置 downloads.claude.ai 与浏览器例外（Surge、Clash Meta 的进程名交集；sing-box 的 `process_path_regex`）；另有只写进 Clash Meta 的进程兜底 `PROCESS-NAME-REGEX,(?i)^claude( helper.*)?$,Claude`（`clashMetaTrailingRules`），排在 `GEOIP,CN` 之后、`MATCH` 之前：Claude Code CLI 与桌面 App 访问组规则没列到的第三方域名（遥测、npm、GitHub raw、对象存储等）也走 Claude 组，这些第三方域名不进组的域名规则，免得其他应用的同域名流量被收进组；排在国内直连之后，经国内中转用 Claude Code 的照旧直连；组没有候选时不写（不让 Claude 进程的其余流量被 REJECT）。守卫 `TestClaudeProcessFallback`；Antigravity（`antigravity_rules.go`）后置兜底：Surge 写 `DOMAIN-WILDCARD,*cloudcode*.googleapis.com`，Clash Meta 写 `DOMAIN-REGEX`，sing-box 写 `domain_regex`，后两者用同一个正则 `antigravityDomainRegex`（三种写法同一个范围：googleapis.com 下名字带 cloudcode 的域名）。Clash Meta 不写 DOMAIN-WILDCARD（Clash Verge Rev 等内核不认，整份报 unsupported rule type），也不写 `DOMAIN-KEYWORD,cloudcode`（太宽：排在国内直连之前，cloudcode.cn 之类会进组，组里没节点时被 REJECT；守卫 `TestAntigravityClashFallbackStaysOnGoogleapis`）；mihomo v1.19.11、v1.19.34 都加载得了这条正则（实测），sing-box 里关键字一条排在最前
- Clash 系与各文本格式不写 `GEOSITE` 与外部规则集：没有离线 GeoSite 包的客户端（如 iOS 的 Nextin）遇到它内核起不来。守卫 `claude_rules_test.go` 的 `TestClaudeNoGeosite`。sing-box 不在此列：它的附带模板本来就引用远程规则集 `geosite-cn.srs` 等（见下面「sing-box 附带模板」一节）
- `IP-ASN`（Claude 预置组的缺省规则里有，只写进 Clash Meta 与 Surge）要客户端有 ASN 库：mihomo 离线、没有 `ASN.mmdb` 时整份配置加载失败（实测）。目前没有客户端因此起不来的报告，先留着（协调线程 12-01 定）；以后有客户端因此起不来，就照 GEOSITE 的办法在 Clash 系里去掉
- 组名进 `uniqueNodeNames` 的保留名（节点叫组名时加后缀）；保留组名表 `ReservedGroupNames` 与 settings 的 `SubscriptionRuleGroupReservedNames` 同一张（`subscription/service` 的 `TestRuleGroupContractMatchesRender` 对照）。库里坏组（撞保留名、重名、没名字）渲染时丢掉、认不出类型的规则跳过
- 等价守卫：golden 按两组预置开着、内容没改（测试里的 `PresetRuleGroups()`，`shared_test.go` 的 `renderPlain`）渲染，与 golden 逐字节相同；settings 的缺省内容开着渲染也与 golden 相同（`subscription/service` 的 `TestRuleGroupDefaultsMatchGolden`，tools/clashrulesgen 重新生成 claudeRuleData 后这里红，照着改 settings 的缺省）。都关着的输出在 `rule_groups_test.go`；没有组时 Clash Premium / Stash / Surge / Surfboard 去掉 `{{rules}}` 那一行（`dropLinesWith`），Clash Meta 的通用 AI 规则紧接前置规则

## sing-box 附带模板（用户 10-07 定）
- 只有 `FormatSingbox` 走 `singbox_template.go`：TUN、DNS 分流、`strategy: ipv4_only` + `default_domain_resolver` 的 `prefer_ipv4`、远程 rule-set
- 规则集下载出口固定是第一个真实节点的出站，不跟「节点选择」、不另建 urltest（12-21 取消自动测速组后定，理由在 `singbox_template.go` 文件头）；写法按 `singboxDialectFor(ua)`：认得出 sing-box ≥1.14 用 `http_clients` + `default_http_client`，否则 `download_detour`。守卫 `template_test.go` 的 `singboxRuleSetExit`
- 引用必须可解析；无节点时出站退回 `direct`（`template_test.go` 的 `assertSingboxReferencesResolve`）

## ShadowTLS / 协议写法
- Shadowsocks 节点同端口 TCP、UDP 都听（用户 10-14 定）：Clash 系 `udp: true`，sing-box 不写 `network`，URI（SIP002）无 UDP 开关（矩阵 `ss-aes128`、`ss-chacha`）
- Shadowsocks 的 UDP over TCP（客户端参数 `client_udp_over_tcp`）：Clash Meta 写 `udp-over-tcp: true` 与 `udp-over-tcp-version: 2`，sing-box 写 `udp_over_tcp: {enabled: true, version: 2}`；Premium、Stash 与文本格式不写，客户端照常走原生 UDP。开了多路复用时一律不写（`ssUDPOverTCP`）：sing-box（v1.13 的 Shadowsocks 出站源码）开了 UoT 就不建 multiplex，两项同写时多路复用被静默忽略，不报错；两项同开没有意义，保存时拒绝（422）。节点端不支持时 node 在线路里就把这个键去掉了（module-node-delivery「订阅线路的能力门」）。守卫 `render/ss_uot_test.go`；subscription-e2e 的额外夹具 `ss-uot` 只核对配置能被客户端接受、TCP 照通，E2E 不测 UDP，UoT 的实收实转由 pdnd `kernel/ss_uot_test.go` 用 sing 的 UoT 客户端测
- sing-box：外层 `shadowtls` + 内层 ss `detour`；握手端口在 `kernel_config.go` 的 shadowtls 分支折进 `server`（监听 `server_port` 占住）；ShadowTLS 只承载 TCP，Clash 仍 `udp: false`、sing-box 内层仍 `network: tcp`
- Shadowsocks 2022（SIP022 + SIP023 多用户，与 pdnd 的共用约定）：node 在 `DeliverableNodes` 里给 2022 节点的 `Node.Config` 注入 `password` = base64(服务端身份密钥 iPSK)（与节点配置文档同键同值，`node/service/ss2022.go`；中转浅拷贝父节点 Config，用父节点那把）。render 的 `ssPassword`（`render/opts.go`）拼客户端密码 `base64(iPSK):base64(uPSK)`，uPSK = SHA-256("pandora/ss2022/user-psk/v1" || 0x00 || 小写代理 UUID) 取前 keyLen 字节，与 pdnd 各自实现，向量钉在 `render/ss2022_test.go`；iPSK 缺失或长度不符跳过节点
  - 格式：Clash Meta、sing-box、Shadowrocket/URI、SIP008 写冒号密码；Clash Premium 跳过（不认 2022）；Surfboard 跳过（文档要求 2022 密码是单个定长 base64）；Loon、Stash 暂时跳过（官方文档的 2022 只有单个 password，没提 SIP023 冒号多密钥写法；真机确认能连后再放开，放开时记下客户端版本与证据，同步改 `ss2022CipherHint`）；`2022-blake3-chacha20-poly1305` 一律跳过（SIP023 身份头用 AES，chacha20 版做不了多用户，面板 schema 也不开放）。
  - URI（SIP002）：2022 的 userinfo 不做 base64，`url.QueryEscape(method) + ":" + url.QueryEscape(password)`；经典 AEAD 仍是 base64url
  - 夹具：nodes.json 的 form 组 `ss2022-aes128`/`ss2022-aes256` 的 config 带 `password`（低熵虚构值，免得 gitleaks 误报；KernelConfig 不产出，`kernel_config_parity_test.go` 对照时剥掉），legacy 组 `ss2022-chacha` 钉住跳过
- httpupgrade 在 Clash 里常写 `ws` + `v2ray-http-upgrade`；URI 里 mKCP 用 `type=kcp`（矩阵 `vless-mkcp`）
- naive + `allow_insecure`：sing-box / URI 跳过（`naive-insecure`）；TLS+gRPC 且 SNI≠Host：Clash/sing-box 跳过，URI 可用 `authority`（`trojan-tls-grpc-sni`）

## pdnd 与订阅同一口径
- gRPC 传输是 gun 帧（`pdnd/kernel/transport/httpstream/grpc.go`）；不要当裸流读写。REALITY+gRPC 时客户端 `:authority` 是 REALITY server name
- `RequestHostMatches`（`pdnd/kernel/base/host_match.go`）：Host / `:authority` 不比端口、IPv6 去括号、大小写不敏感；没配 host 不检查
- 改 gun 或 Host 匹配后跑 subscription-e2e 实连（见 `.agents/rules/pdnd-kernel.md` 互操作一节）

## ECH 与中转（迁移 00045）
- `Node.ECHConfigList` 非空才写 ECH：Clash Meta `ech-opts {enable: true, config: base64(ECHConfigList)}`，sing-box `tls.ech {enabled: true, config: PEM 行数组}`（与 Xboard `ManageController` 生成的同格式）；只给 vless/vmess/trojan 的普通 TLS（非 REALITY）、AnyTLS、naive（sing-box），Clash Premium 与 Stash 不写（`render/clash.go`、`singbox.go`、`stash.go`，单测 `render/ech_test.go`）。node 侧只在 `protocol.ECHCapable` 时填它，渲染侧再按协议挡一次。
- 中转线路在 node 侧由父节点派生（`relayRenderNode`），渲染层看到的就是普通 `Node`。节点标签只在后台用，`render.Node` 不带标签，订阅文件与用户端预览都不出。

## 与 subscription 模块的边界
- 配置名：`render.ProfileName` + `render.ContentDisposition`（`render/profile.go`，调用处 `service/pull.go`、`service/customer.go`）；用户端 `client_name` 同口径。改名不 `notifyRoster`
- 主人账号非 active：拉取 `ErrPullDenied`（伪装 404），不给过期提示（`service/pull.go`）
