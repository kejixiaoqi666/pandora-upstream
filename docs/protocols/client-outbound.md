# 客户端协议出站：HY3 / Fless / Fraw

状态：2026-11-16。客户端只经 Pandora 内核（mihomo 分支，仓库说明见其 `PANDORA.md`）使用三协议；协议线格式见 [HY3 基线](hy3.md)、[Fless](fless.md)、[Fraw](fraw.md)。

## 架构

```text
订阅里的 Pandora 扩展节点（Mihomo YAML）
  -> mihomo 分支 adapter/outbound/pandora.go
  -> clientinput（严格导入，见 导入契约）
  -> outbound（注册表与 TCP/UDP 生命周期）-> HY3 / Fless / Fraw 共享协议层
  -> hostnet（宿主 socket 控制：桌面网卡绑定、Android VpnService.protect）-> NativeCore 服务端
```

- `outbound.Types` 是出站注册表，与服务端入站、面板 stable 清单分开；能注册不代表某平台已验收。
- 早期的独立命令 `cmd/pandora-core` 与回环认证 SOCKS5 中转 `clientcore`（11-14 至 11-15）已在 11-16 删除：两端客户端都改用内核分支，没有调用方。历史设计与验收记录在 Git 历史和账本归档里。
- 单节点导入见 [导入契约](client-input.md)。

## 协议能力

- HY3 只支持 turbo、可选 FEC/obfs2、TCP 回落；拒绝 masque/auto、portpool、MP、adaptive-cc 和 salamander 等尚未接入的能力。
- Fless 支持 standard/asymmetric、direct/ftps/webdav 及可选 fragment，完整参数见 [Fless](fless.md)。
- Fraw 接动态 HTTPS/WSS 的 DataChannel 与媒体模式（mode=media）、TCP/UoT，完整参数见 [Fraw](fraw.md)；媒体模式不许预共享信令。宿主缺少 `FrawNetworkProvider` 必须拒绝，不在协议层回退裸 socket。
- 首个请求才共享握手。HY3/Fraw 失败后 1 秒内不重复拨号，下一请求可再试；Fless 沿用 AnyTLS 会话池。没有自主改选节点或协议回落循环。
- TCP/UDP 请求复用各协议节点的会话（HY3 为 QUIC，Fless 为 AnyTLS，Fraw 为 WebRTC）；不同节点不共用身份和 session。

## HY3 settings

| 字段 | 规则 |
|---|---|
| server/server_port | 必填节点主机、1–65535 整数端口 |
| password | 远端用户口令，保留空白字节 |
| server_name | 缺省按 server 验证 TLS 名字 |
| certificate_sha256 | 可选证书 DER SHA-256 钉扎，不能填 ClientHello 指纹名字 |
| insecure | 缺省 false；若有钉扎，true 也不绕过钉扎 |
| mode | 缺席或 turbo；其它值拒绝 |
| obfs/obfs_password | 同时设置 `obfs2` 与非空密码；其它混淆拒绝 |
| caps | 只允许已接入的 fec/obfs2/tcp-fallback。含 tcp-fallback 而没写 tcp_fallback 时自动回落：先走 UDP，4 秒内建不成（运营商封 UDP）再改走同端口 TCP（回落承载不叠 obfs2） |
| fec_group | 仅在 caps 包含 fec 时设置 2–32，0 为线协议缺省 |
| tcp_fallback | 强制只走 TCP 包承载（逐包套 TLS，吞吐约为 UDP 的一半、服务端 CPU 约三倍），不与 obfs 同用；面板订阅不写，只供手工排障 |

## 资源与关闭行为

- 远端共享握手 15 秒；出站 Close 打断未完成握手与流。
- HY3 每客户端 UDP 关联上限 1024，接收队列 256；重组最多 8 槽，每组累计至多 4096 字节，5 秒过期在后续分片到达时清理。
- `net.PacketConn` 支持更新/清除读截止并唤醒已等待读者；非零写截止明确返回不支持，不假装底层 QUIC DATAGRAM 写可以独立取消。
- 每条 QUIC 路径有一个发送任务与 64 项本地队列，入队等待受关联关闭/上下文取消约束；尚未进入底层发送的已取消包跳过。WriteTo 成功只表示进入本地队列，UDP 不承诺送达。整体关闭先关闭 QUIC 再等待发送任务。
- `DialTCP` 等服务端确认目标后才返回（最长 15 秒或请求更短期限）。
- 支持 FIN 半关闭（`CloseWrite` 只发 FIN、保留下行读取）；完整 Close 中止读写。守卫 `kernel/hy3_halfclose_test.go`。
- 远端主动关闭帧可唤醒 UDP 读者；静默断网仍依 QUIC 存活/空闲检测。
- 当前 UDP 用 connected net.Conn 薄封装提供 PacketConn，会失去裸 UDP 的部分批量能力；性能对照见 `docs/perf/2026-11-16-client-protocol-comparison.md`。

## 测试

- `clientinput`：等价输入与拒绝矩阵。`hostnet`：socket Control 套到节点 TCP/UDP 与 Fraw ICE。
- `kernel`：`hy3_tcpfallback_test.go`（显式 TCP 回落的 TCP/UDP）、`hy3_autofallback_test.go`（自动回落）、`hy3_halfclose_test.go`；`fless_integration_test.go` / `fraw_integration_test.go` 的 `import-*` 用例先经 clientinput 导入再走真实出站 → NativeCore。
- 内核分支自己的测试与真进程、真机验收见其 `PANDORA.md`。这些都不代替四品牌客户端的升级路径验收。
