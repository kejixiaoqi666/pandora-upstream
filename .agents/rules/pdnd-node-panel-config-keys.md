---
globs:
  - "pdnd/node/config_*.go"
  - "pdnd/node/server_config*.go"
  - "pdnd/node/startup.go"
---

# 节点端与面板 · 配置文档里节点端读取的键

通道总述与分层在 `pdnd-node-panel.md`。

## 节点配置文档（NodeConfig.config_json）里节点端读取的键

面板按这张表组装文档；这里没有的键节点端不读。协议由 `NodeConfig.node_type` 决定（文档里的 protocol 不读）。文档整份作为 `core.InboundConfig.Raw` 交给内核；内核的 `rawString` 类帮手对下划线与大小写宽容，面板一律用下划线小写。

通用（`node/config_apply.go`）：

| 键 | 类型 | 说明 |
|---|---|---|
| `server_port` | 整数 1–65535，必填 | 入站端口。 |
| `listen_ip` | 字符串，可选 | 入站监听地址（`node/config_apply.go` 的 `listenIPFrom` 填进 `InboundConfig.Listen`）：IP 字面量，映射地址按 IPv4，拒组播与 zone；没给、空串、0.0.0.0、:: 都是全部地址。不在 `routingKeys` 里，改了重建入站。mieru 经 `SetListenIP` 传给上游，SOCKS 的 UDP ASSOCIATE 关联套接字也绑在它上面。面板只给声明了 `listen_ip_v1` 的服务器下发（module-node-routing「跳过门」）。 |
| `outbounds` | 数组，可选 | 每项 `tag`、`type`（字符串，必填）、`settings`（对象，可选，按出站类型解析）。`type=group` 是出站组、`settings.send_through` 是出站源 IP，见 pdnd-kernel-egress「出站组与出站源 IP」；面板分别要 `outbound_group_v1`、`send_through_v1`。 |
| `routes` | 数组，可选 | 每项 `outbound`（必填，引用 outbounds 的 tag）、`matcher`（对象，可选）、`audit`（正整数，可选：分流规则审计编号，见 `pdnd-node-panel-routing.md`「分流规则审计」；不是正整数整份拒收）。matcher 的键见 `route/rule.go` 的 `compileOne`（`app_protocol` 取 tls / http / quic / bittorrent，节点按需嗅探，见 pdnd-kernel-sniff 规则文件「按需嗅探」）；没有 `geoip` / `geosite`：面板把它们展开成规则集，改写成 `rule_set: [名字…]`（见下一行）。 |
| `rule_sets` | 对象，可选 | 名字 → 规则集摘要（64 位小写 hex），给 `rule_set` 匹配器引用；属分流键，只换它热换分流。规则集内容另走 `RuleSets` 消息（见 `pdnd-node-panel-routing.md`「分流规则集」）。 |
| `final` | 字符串，可选 | 没命中规则时走的出站。outbounds / routes / final 都不给 = 没配分流（直出）；给了空的 = 清空已有规则。 |
| `speed_limit_kbps` | 整数 1–10000000，可选 | 节点级限速：每个用户在这个节点的速度上限（`kernel/limiter_scope.go`），与套餐限速取严。 |
| `bandwidth_limit_mbps` | 整数 1–100000，可选 | 节点总带宽：这个入站全部用户合计的上限，上下行合计（`kernel/node_bandwidth.go`）。面板只给声明了 `bandwidth_limit_v1` 的服务器下发，见 module-node-routing「降级门」。 |
| `cert_mode` | 字符串，可选 | `acme`（节点端自动申请）/ `file`（缺省）。只对带证书的协议有意义（见下「TLS 证书」）。 |
| `cert_identifier` | 字符串，acme 时必填 | 证书名字：SNI，没有就用节点地址（面板 `config_docs.go` 写入，协议配置里夹带的会被删掉）。 |
| `ech_keys` | 数组，可选，≤8 项 | ECH 服务端密钥（迁移 00045）：每项 `config`（base64，单个 ECHConfig，版本 0xfe0d）、`private_key`（base64，32 字节 X25519）、`send_as_retry`（布尔，只有当前钥为 true）。面板只给能用 Go 标准库 TLS 的入站下发（vless/vmess/trojan 普通 TLS、AnyTLS、naive 等，不含 REALITY 与 QUIC 类）；节点端在 `loadInboundTLSConfig` 与 AnyTLS 的 TLS 配置上装 `EncryptedClientHelloKeys`，开了即只收 TLS 1.3（`kernel/inbound_tls_ech.go`）。轮换后旧钥在过渡期内仍下发，供拿着旧订阅的客户端解密。 |

共用块（`kernel/`）：

- `network`：tcp（缺省）/ ws / httpupgrade / grpc / xhttp / xhttp-h3 / mkcp / udp，按协议取值，见 `kernel/capabilities.go` 的能力矩阵。
  - ws、httpupgrade：`ws_path`（没有就读 `path`）、`host`（没有就读 `server_name`）。
  - grpc：`grpc_service_name` 或 `grpc_path`、`host`。
  - xhttp / xhttp-h3：`host`、`path`、`mode`、`sc_max_buffered_posts`、`sc_max_each_post_bytes`、`sc_min_posts_interval_ms`、`sc_stream_up_server_secs`、`server_max_header_bytes`、`uplink_http_method`、`uplink_chunk_size`、`session_placement` / `session_key`、`seq_placement` / `seq_key`、`uplink_data_placement` / `uplink_data_key`；xhttp-h3 不走 REALITY 时要 cert_path、key_path。
  - mkcp：`kcp_settings` 对象（`mtu`、`tti`、`uplink_capacity`、`downlink_capacity`、`congestion`、`read_buffer_size`、`write_buffer_size`、`seed`、`header.type`、`mask` / `mask_password`，或 mask 数组每项的 `type` 与 `settings.password`）。
- TLS 证书：`cert_mode` 为 `acme` 时要 `cert_identifier`（面板算好的证书名字，域名或 IP，已规整），不许带 `cert_path` / `key_path`；否则（`file` 或缺省）`tls`（布尔）为真时要 `cert_path`、`key_path`（节点机上的文件路径）。file 证书在握手时每 60 秒最多查一次两个文件的修改时间与大小，和当前证书加载时的不一样就重新加载；加载失败保留旧证书，且不把这版记成已看过，每个间隔再试到成功为止（修权限只改 ctime，记成已看过就永远换不上）；新的一对已过期而当前的还有效时保留当前的，当前的也过期才换；告警带 `cert_path`，同一版文件的同一种问题只记一次（`kernel/inbound_cert_reload.go`，守卫 `TestFileCertificateReload`、`TestFileCertificateReloadConcurrent`、`TestFileCertificateRetriesAfterLoadFailure`、`TestFileCertificateKeepsValidOverExpired`、`TestFileCertificateReloadOverTLS`）；入站不重建。「保留还有效的旧证书」只在同一个入站的生命周期内有效：面板推配置重建入站、新配置装不上时回滚恢复旧入站（`restoreInbound`）或 pdnd 重启时，直接装上文件里那一对，哪怕已过期。各入站用到的手填证书经 `AdapterHooks.FileCerts`（`base.FileCertSet`）登记在 `nativeInbound.certs`（回滚恢复的那一代同样登记，守卫 `TestRollbackKeepsCertRegistered`），`NativeCore.InboundCertNotAfter` 读它；加载时保证 `Leaf` 有值（`loadKeyPair`，`GODEBUG=x509keypairleaf=0` 时标准库不填，守卫 `TestFileCertLeafWithoutStdlibLeaf`）。检查与取证书在 `kernel/inbound_cert.go`，规整口径`core.NormalizeCertIdentifier` 与面板 `protocol.NormalizeCertIdentifier` 必须一致。vless / vmess 的 acme 由面板不开放（普通 TLS 未开放，xhttp-h3 只手填）；内核 `checkInboundCertificate` 本身接受，口径以面板 schema 为准。
- `security`：vless 是 none / reality（TLS 用 `tls` 键）；trojan 是 tls / reality；vmess 里是加密方式。
- REALITY（`security: reality`）：`dest`、`server_names`、`private_key`、`short_ids`、`max_time_diff`、`xver`。
- 探测回落 `fallback`：`"host:port"` 字符串（trojan、anytls、naive）。

按协议：

| 协议 | 读的键 |
|---|---|
| vless | network、security、tls / cert_path / key_path、REALITY 块、传输块 |
| vmess | network、security（加密方式）、tls / cert_path / key_path、`alterId`（只接受 0）、传输块 |
| trojan | network（tcp / ws / httpupgrade / grpc / mkcp）、security、tls / cert_path / key_path、REALITY 块、fallback、传输块 |
| shadowsocks | `method`（经典 AEAD 五种；2022 只认 `2022-blake3-aes-128-gcm` / `2022-blake3-aes-256-gcm`，`2022-blake3-chacha20-poly1305` 没有 SIP023 身份头，按「不支持的加密方式」拒绝启动入站）、`password`（只 2022 方法有：标准 base64 的服务端身份密钥 iPSK，解出长度必须等于方法的密钥长度，否则入站不启动；用户的 uPSK 由 UUID 算，见 pdnd-kernel-shadowsocks 规则文件）；同端口总是 TCP+UDP，带 `network` 键即拒绝；`plugin` 非空即拒绝 |
| hysteria2 | network（只 udp）、cert_path、key_path（必填）、`obfs`（对象：`type: salamander`、`password`）、`up_mbps`、`down_mbps`、`udp_timeout`、`udp_queue_size` |
| tuic | network（只 udp）、cert_path、key_path（必填）、`congestion_control`（cubic / new_reno / bbr）、`alpn`、`zero_rtt`、`auth_timeout`、`heartbeat`、`udp_timeout`；出现 `udp_over_stream` 即拒绝 |
| anytls | network（只 tcp）、cert_path、key_path、`tls`、`padding_scheme`、fallback |
| juicity | network（只 udp）、cert_path、key_path（必填）、`congestion_control` |
| naive | network（只 tcp）、security、tls / cert_path / key_path、fallback |
| socks、http | network（tcp；socks 另可 udp）、security、tls / cert_path / key_path |
| shadowtls | network（只 tcp）、`password`、`version`（缺省 3）、`strict`、`server` 或 `handshake_server`（必须写成 host:port：配置文档摊平后 `server_port` 永远是入站端口）、`wildcard_sni`、`method`（内层 shadowsocks 方法） |
| mieru | `transport`（tcp / udp） |

数字一律经 `internal/confnum` 解析（JSON 数字与数字串都认）：gRPC 下发与冷启动读落盘缓存（`node/startup.go` 经 `installNodeConfig`）都按 UseNumber 解码，数字是 `json.Number`；回滚重装的 `activeConfig` 快照（`cloneConfigMap` 普通解码）是 float64，只认 float64 的 type switch 线上永远读不到（守卫 `TestNodeSpeedCapKbps`、`TestNodeCapEnforcedEndToEnd`）。两个限速键（`kernel/limiter_scope.go` 的 `envelopeLimit`）例外地不认字符串，写错的配置当不限；时长类键（udp_timeout、auth_timeout、heartbeat、max_time_diff）接受秒数或 Go 时长串。改内核读的键要同步这张表与面板的配置组装。
