# rustls 服务端 ECH 补丁（Pandora）

基于 crates.io 上的 rustls **0.23.46**（许可 Apache-2.0 / MIT / ISC，见本目录 LICENSE-*）。
上游 rustls 只有客户端 ECH，这里补上服务端：解密外层 ClientHello、按内层握手、写接受确认值、拒绝时发 retry_configs（RFC 9849）。
工作区 `Cargo.toml` 用 `[patch.crates-io] rustls = { path = "vendor/rustls" }` 让全部依赖都用这一份。

## 改了哪些文件

完整差异见同目录 `PANDORA-PATCH.diff`（对 registry 原版 `src/` 的 `diff -ruN`）。

| 文件 | 改动 |
|---|---|
| `src/server/ech.rs`（新增） | `EchServerKey` / `EchServerConfig`（解析 ECHConfig、选 HPKE 套件、retry 列表）；`open()`：按 config_id 试解外层 CH、重建内层 CH（补 session_id、展开 `ech_outer_extensions`、校验填充和 Inner 标记）；HRR 后第二个 CH 复用同一 HPKE 上下文 |
| `src/lib.rs` | `server` 模块挂 `ech`，导出 `EchServerConfig`、`EchServerKey` |
| `src/server/server_conn.rs` | `ServerConfig` 加 `pub ech: Option<Arc<EchServerConfig>>` |
| `src/server/builder.rs` | 构造时 `ech: None` |
| `src/server/hs.rs` | `ExpectClientHello` 带 ECH 状态；`handle()` 和 Acceptor 路径（`with_certified_key`）先解 ECH，接受则对内层重新处理；接受 ECH 但协商出非 TLS 1.3 时 illegal_parameter |
| `src/server/tls13.rs` | ServerHello 末 8 字节写接受确认值；HRR 带 `encrypted_client_hello` 确认值；拒绝时 EE 带 `retry_configs` |
| `src/tls13/key_schedule.rs` | 新增 `server_ech_sh_confirmation_secret` |

另外删掉了 crates.io 包里的 benches、examples、Cargo.toml 的 `[[example]]`/`[[bench]]` 和 dev-dependencies（vendor 自带测试不跑）。

## 升级 rustls 时怎么重打

1. `cargo update -p rustls --precise <新版本>` 前，先把 `[patch.crates-io]` 注释掉，让 registry 拉下新版源码。
2. 把新版 `rustls-<版本>/` 复制成 `vendor/rustls`，同样删 benches/examples/dev-dependencies。
3. `patch -p1 -d vendor/rustls < PANDORA-PATCH.diff`（旧 diff 先另存）；冲突处按上表语义手工合，常见冲突点是 `hs.rs` 的 `with_certified_key` 和 `tls13.rs` 的 `emit_server_hello` / `emit_hello_retry_request` 参数表。
4. 恢复 `[patch.crates-io]`，重新导出 `PANDORA-PATCH.diff`，更新本文件的版本号。
5. 跑 `cargo test -p pdnd-kernel --lib tls`（含 `tls_ech::tests` 6 个用例：接受、HRR 后接受、拒绝发 retry、普通客户端、TLS 1.2 拒绝、VLESS 端到端）。

## 集成后要回归的场景

- 没配 `ech_keys` 的入站：普通 TLS 1.2/1.3 握手、ALPN（h2/http1.1）选择、自签/文件证书热重载。
- REALITY（`pdnd-reality` 也用这份 rustls）：握手、偷证书回落。
- anytls、trojan、vmess/vless over TLS、ws/h2/grpc/xhttp 的 TLS 版、ShadowTLS、hy2 / xhttp-h3（QUIC 侧只校验 `ech_keys`，不挂 ECH）。
- 配了 `ech_keys`：ECH 客户端（如 mihomo/sing-box）接受、HRR 后接受、密钥不匹配时客户端拿到 retry_configs 后重连。
