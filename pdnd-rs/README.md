# pdnd-rs：节点端 Rust 版（开发中，与 Go 版并行）

> **状态：实验性、未完成的新版。** 正式发布和生产节点用的仍是 Go 版 `pdnd/`；这里不出发布包、不进升级通道，接口与行为可能还会变。下面「第一阶段进度」是早期记录，之后已补到 Go 版大部分协议与能力，差异清单尚未整理进仓库。
>
> 已知测试状态（macOS 上跑）：`capabilities_tests::hello_fixed_features_match_go_order` 失败——它对照当前 Go 版的特性列表，Go 版已新增 `reality_sid_mark_v1` 并调整顺序，Rust 版还没跟上；`pdnd-kernel` 里需要本机回环收发的端到端测试（fless、connerr、hysteria2 e2e 等）在 macOS 上会挂起不结束，需在 Linux 上跑。其余测试通过。

Go 版 `pdnd/` 照常维护和发布；这里是同一契约的 Rust 实现，只在测试机跑，不上生产节点。

- 契约与 Go 版相同：`proto/pandora/node/v1/node.proto`（构建时用 protox 直接编译，不另抄）、
  `.claude/rules/pdnd-node-panel*.md`、`pdnd-node-config-keys.md`。改契约两版一起改。
- 底座是原 Pandora-Core 的三个 crate（`pandora-protocol` / `pandora-config` / `pandora-core`）。

## 目录

| crate | 作用 |
|---|---|
| `pdnd-panel` | 接入（CA 指纹钉住、接入日志幂等重试）、身份目录（与 Go 版同一套文件，能直接读 Go 版接入的目录）、gRPC 会话（Hello/Welcome、退避重连、Reconnect/Tombstone） |
| `pdnd-node` | 编排层：单主循环，配置台账与回执、名单、流量、在线地址、心跳、落盘缓存（对应 Go 版 `pdnd/node`） |
| `pdnd-kernel` | 数据面内核 `NativeKernel`：shadowsocks 2022 多用户（SIP022 + SIP023 身份头，TCP + UDP 同端口）、vless（裸 TCP / REALITY，flow 空或 Vision，TCP 与 UDP 命令）、直连出站（默认拦私网目标）、流量计数、在线设备、删人踢线、按用户限速、端口冲突原因串（对应 Go 版 `pdnd/kernel`） |
| `pdnd-reality` | REALITY 服务端握手与伪装回落、普通 TLS 服务端（rustls，pdnd 新增）、Vision 填充与直通、TLS 记录层；改自 [shoes](https://github.com/cfal/shoes) 0.3.2（MIT，许可证见该 crate 的 `LICENSE`），只留服务端 |
| `pdnd` | 二进制 `pdnd-rs`：`enroll`、`run` |
| `pandora-*` | 原 Pandora-Core 骨架（能力模型、配置 IR、注册表） |

## 第一阶段进度

1. ✅ 接入 + 会话骨架，对独立验收面板打通（`scripts/accept-local.sh`）。收到的配置如实回 failed（还没有入站）。
2. ✅ 编排（`pdnd-node`）：配置全量与坏版本台账、名单全量/增量与回执、流量合并与 ack 重发、在线 IP、主机指标、落盘缓存（与 Go 版同格式）、证书续期、重新接入 trailer。编排行为由假内核集成测试覆盖。
3. ✅ shadowsocks 2022 入站（`pdnd-kernel`）：与 shadowsocks-rust 客户端 TCP / UDP 互通（aes-128 / aes-256、多用户、大块、空响应、UDP 重放拒收、删人踢线、原地换配置、端口冲突）；本机验收面板下发 ss2022 节点回执 switched、心跳 RUNNING。之后补了按用户限速（同用户 TCP+UDP 上下行与同面板各入站共一个桶，节点 speed_limit_kbps 为上限，UDP 上行最多预支 50ms 否则丢包，口径同 Go 版 core/ratelimit.go）。之后补了设备数（按入站，同设备多条连接占一个名额，IPv6 按 /64）与连接数（按面板作用域，每条 TCP、每个 UDP 会话、每个 mux 子流各一条，与 TCP 共用名额），口径同 Go 版 online_devices.go、conn_quota.go，名单原地更新上限。认证失败排空到对端关闭（同 Go 版，Shadowsocks 没有回落）。
4. ✅ vless 入站（`pdnd-kernel` + `pdnd-reality`）：security none / reality 或普通 TLS（tls: true），tcp 传输；flow 由客户端每条连接自带（空 / xtls-rprx-vision / -udp443），Vision 在 REALITY 与普通 TLS 上收、不收裸 UDP（同 Go 版）。未认证或非 REALITY 客户端原样接到 dest（支持 xver PROXY 头）。与 mihomo 互通：裸 VLESS、REALITY、REALITY + Vision 回显一致，Vision 经代理取真实 HTTPS 页面，普通 TLS 探测拿到 dest 真站响应；UDP 走 mux（XUDP，命令 3，同 Go 版 vless_mux.go），三种入站经 mihomo 按包切换两个目标回显一致。认证失败（版本字节不对、UUID 不在名单）交给回落：配了 fallback（host:port）原样转给回落站点，没配或拨不通回中性 404（同 Go 版 probe_fallback*.go，只是还没有按来源的回落名额）。普通 TLS 同 Go 版 inbound_tls.go：证书 cert_mode file（每 60 秒最多查一次文件，变了就换，加载失败保留旧证书）/ self（面板内联 PEM），acme 与 ECH 暂不支持（明确报错）；宣告 ALPN h2、http/1.1，客户端 ALPN 不重叠时不选 ALPN 照常握手；协商出 h2 时认证失败由本地 HTTP/2 服务接住（配了回落逐请求按 HTTP/1.1 反代，没配回 404）。ws / grpc 等传输后补。
5. ⬜ 测试机与 Go 版同机并行验收。

不做（第一阶段）：分流规则集、嗅探、出站组、审计、防御层、访问留证、在线升级、WebSocket/HTTPS 备用通道、多面板、ECH、acme、其余协议。

## 验证

```bash
cargo fmt --all --check && cargo clippy --all-targets -- -D warnings && cargo test
cargo zigbuild --release -p pdnd --target x86_64-unknown-linux-musl
# vless 与 mihomo 互通（要外网，REALITY dest 缺省 www.microsoft.com:443）
PDND_MIHOMO=<mihomo> cargo test -p pdnd-kernel mihomo -- --ignored --nocapture
# 契约对打：先 go build ./pdnd/release/acceptancepanel
ACCEPT_PANEL=<acceptancepanel> PDND_RS=<pdnd-rs> bash scripts/accept-local.sh
```

已知差异：Rust 版写的私钥 PEM 头是 `PRIVATE KEY`（通用私钥格式），Go 版只读 `EC PRIVATE KEY`；所以 Rust 能接管 Go 接入的身份目录，反过来不行。
