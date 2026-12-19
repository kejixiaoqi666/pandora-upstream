---
globs:
  - "pdnd/panel/**"
  - "pdnd/release/acceptancepanel/**"
  - "pdnd/main.go"
  - "proto/pandora/node/**"
  - "panel/internal/module/fleet/service/pdnd_install.sh.tmpl"
---

# 节点端与面板 · 接入、身份与会话

通道总述与分层在 `pdnd-node-panel.md`。

## 接入与身份

- `pandora-native enroll --panel <host:port> --ca-sha256 sha256:<hex> --token-file <文件>`（或 `--token-stdin`）；不接受命令行明文令牌。CA 指纹是 `sha256:` + 小写 hex(SHA-256(CA 证书 SPKI DER))。
- 接入时 TLS 只信指纹匹配的那张 CA（`verifyPinnedChain`：链里找 IsCA 且指纹相等的证书，再只用它验叶子的主机名与 serverAuth）；不过就中止握手，令牌不发出（`TestEnrollRejectsWrongFingerprint`、`TestEnrollRejectsWrongHost`）。
- 备用通道（`enroll --channel` 的 HTTPS、WebSocket）只在连不上时依次试：拨号或 TLS 失败、超时、面板答 Unavailable（`enrollUnreachable`）。面板明确回答了（令牌无效、请求不合法、限频、内部错误）就此结束，不换通道再发一遍令牌（`TestEnrollFallsBackOnlyWhenUnreachable`）。面板通道的 HTTP 客户端（接入与会话的 WebSocket、HTTPS 长轮询）不跟随跳转，3xx 当失败（`TestPanelHTTPClientsDoNotFollowRedirects`）。
- 私钥本地生成（P-256），不出机器。接入日志 `enroll.json`（request_id + 私钥 + 令牌哈希）在发请求之前落盘，崩溃或回包丢失后同令牌重跑沿用同一 request_id（`TestEnrollRetryReusesRequestID`）。
- 身份目录（缺省 `/var/lib/pandora-native/identity/`）：`ca.pem cert.pem key.pem server_id`，文件 0600、目录 0700。整套替换走 `next/` + `ready` 标记再逐个 rename（`stageAndPromote`），`LoadIdentity` 先补完或丢弃半截的 `next/`。不要另开写这几个文件的路径。目录须属运行用户（systemd 的 StateDirectory 会把 `/var/lib/pandora-native` 整个改给 `pandora`）。
- 证书剩余不到 10 天在会话里续期（RenewRequest → Certificate）：新私钥在内存里等证书到了再一起落盘；每条新流新建 ClientConn，下一条流就用新证书。

## 会话

- 第一条发 Hello（agent_version、二进制摘要、features、HostInfo、各节点已应用的配置摘要与名单版本），第一条收必须是 Welcome（Welcome 之前收到 Tombstone 也认）；Welcome 之前 `Send*` 一律返回 false。
- Hello 的 `process`（`ProcessHealth`，xiaobai 12-12 定补代码监控）：`pdnd/process_health.go` 在 `<cache_dir>/process/` 留「运行中」标记（`state.json`），正常退出（`run` 返回 nil）清掉，带错误返回记 `exit_error`；下次启动标记还在就是非正常退出，`debug.SetCrashOutput` 写的 `crash.txt` 有内容是 `panic`（上报的说明只有类别与校验过的函数名，panic 消息、错误原文留在节点本地；只读 crash.txt 前 256 KiB），否则 `killed`；进程跑着时主机重启过的不算。热升级交接出来的进程（带 `PANDORA_LISTENERS` 启动）启动时旧进程还活着、交接完以 `errRetired` 退出不清标记，所以不记 killed（crash.txt 有内容照记 panic：那是上一次交接失败的新进程），并清掉上一次退出（旧进程的 Hello 已报过；24 小时次数照留），12-14 生产曾因此把整轮热升级误报成 killed。交接失败、旧进程接着服务时 `Rearm` 重新记上自己在跑（新进程带错误退出会清掉标记）。只留 24 小时。面板 `session_store.go` 的 `logProcessExit` 在节点端进程起来 1 小时内的 Hello 里见到上一次退出时记 error「节点端非正常退出」（code 是原因），报错分组照日志归类。旧节点不带，面板什么都不记。
- 每条流带 metadata `x-request-id`（新 UUID）。发送队列有界，满了就断流重连，不阻塞主循环。
- 断线全抖动退避 1s–30s，拿到过 Welcome 的流结束后复位。热交接出来的新进程拿到第一个 Welcome 之前例外（`HandoverWithin`，见 `pdnd-node-panel-upgrade.md`）。`Command.reconnect` 按 in_ms + [0, jitter_ms) 重连；Tombstone（或建流被拒并带重新接入 trailer）后 `Run` 返回 `ErrTombstoned`、不再重连；`Server.stopAllForTombstone` 立刻停掉全部入站并删掉落盘缓存，重启也不靠缓存恢复（用户 10-13 定）。
- UsersFull 分块在 `panel/` 里收齐（`usersAssembler`），不全就回 `UsersAck{ok:false, reason:incomplete_chunks}`。
