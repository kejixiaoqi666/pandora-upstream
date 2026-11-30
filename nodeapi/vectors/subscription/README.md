# 订阅渲染一致性向量

语言无关的测试数据：给定节点夹具与请求参数，各格式订阅应逐字节输出的内容。面板的 Go 实现
（`panel/internal/module/subscription/render`）用它做回归；以后别的语言的实现（计划中的 Rust 版）
读同一批，输出必须一致。

## 文件

| 文件 | 内容 |
|---|---|
| `nodes.json` | 输入夹具，节点数组。手工维护，不由程序生成 |
| `golden/manifest.json` | 每个用例的输入参数和期望的元数据 |
| `golden/<名>.<扩展名>` | 期望输出，逐字节比对 |

## nodes.json

数组，每项：

- `group`：`form`（后台表单能存进库的形状）、`legacy`（存量里还有、新写入已被拒的形状）、`extra`（重名、保留名、空名等回归用）。
- `name`（可为空，空名是回归用例）、`type`（协议名，取值见 `nodeapi/protocols/protocols.json`）、`host`、`port`、`traffic_rate`。
- `config`：协议配置，**已是内核形状**（扁平的 `network`、`path`、`host`、`server_name` 等），
  不是后台表单形状。表单形状到内核形状的翻译另有向量（面板 `node/protocol` 包的 `kernel_config_parity_test.go`）。

夹具里的 UUID、域名、密钥全部虚构。

## golden/manifest.json

- `proxy_uuid`：订阅所属用户的代理凭据，所有 `renders` 共用。
- `renders[]`：`name`、`format`（`clash`、`clash-premium`、`singbox`、`surge`、`quantumultx`、`uri` 等）、
  `ua`（请求的 User-Agent，决定 sing-box 版本档与客户端族）、`empty`（为真时不传任何节点）、
  `singbox`（sing-box 模板选项：`geosite_url_prefix`、`geoip_url_prefix`、`block_ads`）、
  期望输出 `file`、`content_type`、`count`（实际输出的节点数）。
- `expired[]`：订阅过期时的提示输出（`period_end`、时区、`notice`、`file`、`content_type`）。
- `profiles[]`：订阅文件名与 `Content-Disposition` 的输入输出。
- `formats[]`：由 UA 与显式参数判定格式和客户端族的输入输出。

## 怎么用

实现一个渲染器：对每个 `renders[]`，用全部（`empty` 为真时不用）夹具节点和 `proxy_uuid`、`ua`、`singbox`
渲染，输出须与 `golden/<file>` 逐字节相同，`content_type` 与 `count` 也要对上。

Go 实现里想改输出时：

```bash
cd panel && go test ./internal/module/subscription/render -run Golden -update
```

重写 golden 与 manifest 里的期望值，再用 `git diff` 逐项确认每处变化是有意的。
