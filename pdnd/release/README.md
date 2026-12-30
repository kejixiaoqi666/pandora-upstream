# Pandora NativeCore Linux 发布

## Native VLESS UDP

Pandora NativeCore accepts VLESS `command=UDP` on every stream transport that
already carries a VLESS request (TCP, WebSocket, HTTP Upgrade, gRPC, and XHTTP
stream/packet modes).

The request header selects the destination; subsequent datagrams use the native
VLESS two-byte length framing and are routed through the same DataPlane policy
and per-user traffic accounting as TCP.

NativeCore also accepts Trojan UDP ASSOCIATE and forwards each address-bearing
datagram using the Trojan length/CRLF framing, with per-destination DataPlane
routing and traffic accounting.

The native gRPC transport accepts standard gzip-compressed request messages
and exposes the decoded tunnel bytes to the protocol adapter; responses remain
valid identity-encoded gRPC frames for broad client compatibility.

## 能力矩阵探针

节点二进制提供不启动数据面的能力探针，供面板编排和发布前检查使用：

```bash
./pandora-native --capabilities
```

输出是稳定的 JSON，包含 `kernel` 和各协议的网络、加密、特性与明确边界。面板下发组合前应先读取该矩阵；VLESS `REALITY + xhttp-h3` 走 Pandora NativeCore 的 QUIC-native REALITY 握手，不会静默降级为普通 HTTP/3 TLS。

发布或升级后可先运行原生适配器自检；它不会打开监听端口，只检查能力矩阵与默认注册表是否一致：

```bash
./pandora-native --self-check
```

必须得到 `"status": "ok"`。若新增协议却没有同步注册 NativeCore 适配器，自检会失败并阻止继续部署。

仓库还提供独立进程探针 `cmd/pandora-h3-probe`，用于 REALITY-over-H3 的原始 XHTTP 回环或带 VLESS 头的验收。它与节点进程分开运行，适合在目标 Linux 机上做端口级检查；没有第三方客户端时，不应把该探针结果描述为第三方互操作。

外部客户端门禁另有一个显式 `interop` 测试：它启动真实 Xray 客户端，验证普通 TLS + XHTTP/HTTP3 + VLESS 的回环、VLESS 响应和流量统计。该测试只用于验收，不进入默认生产依赖，也不代表 REALITY + XHTTP/HTTP3 已被第三方客户端验证：

```bash
go test -mod=readonly -tags interop -run 'TestExternalXray(VLESSXHTTPRealityH2Interop|VLESSXHTTPH3Interop|XHTTPH3Transport)$' -count=1 ./kernel
```

普通 TLS + XHTTP/HTTP3 以及 REALITY + XHTTP/HTTP2 已有真实 Xray 客户端门禁；REALITY + XHTTP/HTTP3 仍是 NativeCore 自有协议路径。在没有独立第三方客户端成功证据前，REALITY-H3 发布门禁必须保持“未验证”，不能把内部探针结果包装成互操作承诺。

同一 `interop` 标签下还有 AnyTLS 客户端门：用 sing-anytls 客户端验证 TCP 与 UDP-over-TCP。它不进默认 race 套件（该客户端库自带数据竞争），CI 的 `linux-race` job 以非 race 方式跑三遍：

```bash
go test -mod=readonly -tags interop -run 'TestAnyTLSNativeClientTCPAndUOTUDP$' -count=3 ./kernel
```

上面的 Xray 门与这条 AnyTLS 门都由 CI 的 `linux-race` job 执行。

另有 `interop_mihomo` 黑盒门禁，要求显式提供外部 Mihomo 可执行文件及其 SHA-256（未提供二进制则跳过；提供了二进制却缺哈希或哈希不符即失败）。CI 的 `linux-race` job 每次都跑它：下载钉住版本的官方包、按 release 公布的 digest 核对后执行全部 `TestExternalMihomo*`，逐协议那组必须真的通过（不许跳过）。本机手跑：

```bash
MIHOMO_BIN=/path/to/mihomo MIHOMO_SHA256=<64位hex> go test -mod=readonly -tags interop_mihomo -run TestExternalMihomoVLESSXHTTPRealityH3Interop -count=1 -v ./kernel
```

历史实测记录（当时的结论，未随后续 Mihomo 版本复测）：在目标 Debian staging 上使用官方 Mihomo v1.19.29（下载包 SHA-256
`60de76a35a6cbf7b4fa4a20f5c257c24345d1d635ab1aa3877022a1997ef413c`）实测，
客户端在发起连接前明确记录 `xhttp HTTP/3 does not support REALITY`；测试因此以
“已识别的客户端能力限制”跳过，而不是将其误报为成功互操作。该边界必须继续显示为未验证，
直到有支持此组合的独立客户端通过完整回环。

发布脚本会同时产出节点二进制和 `pandora-h3-probe-linux-{amd64,arm64}` 两个诊断客户端，并将四个文件的 SHA-256 写入同一份 manifest；`verify.sh` 会逐项校验，避免只验证文件存在。

协议名单、NativeCore 能力矩阵和面板 serving allowlist 读自同一份数据（`nodeapi/protocols/protocols.json`），面板稳定 Schema 与节点端 DNS 托管商表由各自的 Go 测试对照它，避免新增协议只更新一层。

`build.sh` 生成不依赖 CGO 的 Linux x64 与 ARM64 产物，并写出包含 `runtime:pandora-native`、版本、提交、Go 工具链和 SHA-256 的 `manifest.json`；脚本会拒绝发布物依赖 sing-box。

```bash
cd pdnd
./release/build.sh ./release/dist v0.1.0
./release/verify.sh ./release/dist v0.1.0
```

可在目标 Linux 机器上先执行隔离验收，不会写入系统路径，也不会安装、启用或启动
systemd 服务。脚本会按当前架构选择 x64/ARM64 二进制，运行 `--self-check`、
`--capabilities`，并用 `systemd-analyze verify` 检查替换为 staging 路径后的单元：

```bash
bash ./release/staging-acceptance.sh ./release/dist /var/tmp/pandora-native-staging v0.1.0
```

只有该隔离验收和回滚窗口确认后，才允许人工执行下面「systemd 冷启动」一节的安装命令；此脚本本身不
负责生产切换。

仓库 CI 的 `release-manifest` job 会用 `build.sh` 产出同一份四产物，先执行 `verify.sh`，再执行该 staging
验收脚本；Linux 上 `verify.sh` 还会用 `file` 校验 node ELF 的 x86-64/aarch64 架构。
因此 CI 的绿色结果只代表隔离验收通过，不代表已经修改生产 systemd。

CI 已覆盖的部分：`linux-race` job 在 x64 上跑全量 `go test -race` 与 vet；`linux-arm64-runtime` job
在原生 ARM64 runner 上跑全量 race 与 vet，并实际执行编出的二进制做 `--self-check` / `--capabilities`；
`release-manifest` job 在 staging 验收之后，对同一份 amd64 发布二进制跑下面的 `runtime-acceptance.sh`
（gRPC 接入与会话），日志里有一行 `{"mode_passed":"grpc",...}` 记录面板侧观测。ARM64 二进制的
这项验收 CI 未覆盖。

发布前需在真实 Linux 目标机上补跑的：

- 冷启动、SIGTERM 收尾、端口释放和重复启动（CI 只在 amd64 runner 上跑过；ARM64 与目标机环境需补跑）：
  用 `release/runtime-acceptance.sh`。它在本机回环上起一个模拟 gRPC 面板（Go，`release/acceptancepanel`，
  自带 CA）和指定的节点二进制：
  - 先用一个不对的 CA 指纹跑 `pandora-native enroll`：必须失败，且面板侧一次接入都没看到（令牌没发出去）；
  - 再用面板的真实指纹正式 `enroll`：身份目录里要有 `ca.pem cert.pem key.pem server_id`，`key.pem` 为 0600，
    接入日志 `enroll.json` 已删；
  - 冷启动两次：第一次要看到带 `metrics` 的心跳、`health_passed` 配置回执与 ok 的名单回执，且没有证书不对的会话、
    没有缺 `x-request-id` 的流；第二次节点先用落盘缓存装好入站，要看到 Hello 报出已应用的版本、面板不再重发。

  两次冷启动之后把配置里的 gRPC 地址指向一个没人听的端口（模拟 9443 被封）、`channels` 依次给 `ws=` 与
  `https=`（模拟面板同时起了 WebSocket / HTTPS 通道监听），各冷启动一次：节点必须在退避两轮后经该通道接上，
  面板侧 `transports` 里对应通道的 Hello 数增加、gRPC 的不变，心跳照常；然后停掉模拟面板，再冷启动一次：
  节点必须用落盘缓存（`cache_dir/nodes/` 下 0600 的 `config.json`
  与 `users.json`，读回时按摘要核对）把入站起来，同样查 SIGTERM 与端口释放。

  每次都等端口就绪、面板侧看到上述上报后发 SIGTERM，确认进程退出且端口已释放；通过后输出一行
  `{"mode_passed":"grpc",...}` 与 `{"status":"ok",...}`；不写系统路径、不碰 systemd，需要 `python3` 和 `go`（用来编模拟面板）。验收机
  没有 Go 时，在别处交叉编好再传进去：

  ```bash
  bash ./release/runtime-acceptance.sh ./release/dist/pandora-native-linux-amd64 /var/tmp/pandora-native-runtime
  ```

  ```bash
  GOOS=linux GOARCH=amd64 go build -o ./acceptancepanel ./release/acceptancepanel
  ```

  ```bash
  ACCEPTANCE_PANEL=./acceptancepanel bash ./release/runtime-acceptance.sh ./release/dist/pandora-native-linux-amd64 /var/tmp/pandora-native-runtime
  ```

  模拟面板的 CA 指纹、证书签发与会话规则按面板契约独立实现；`go test ./release/acceptancepanel` 用节点自己的
  接入与会话客户端与它对打，协议任一侧改了而另一侧没跟上，全量测试就会变红。

- x64/ARM64 目标机上的协议互操作与回滚

Windows 交叉构建只能证明 `CGO_ENABLED=0` 编译产物可生成，不能替代 Linux race 或生产部署验收。

## 旧安装启用热升级

首次安装支持热升级的二进制仍由旧助手重启，会断开连接。下次在线升级验签、核摘要后，
新助手检查运行中的服务。对于 `af7e253c` 发布包或默认安装器的原版主单元，助手经系统 D-Bus
请求 systemd 跑一次隔离任务，排他创建 `pandora-native.service.d/50-pandora-reload.conf`，
执行 `daemon-reload` 后再核对生效配置。原单元、属主、权限和助手的 `ProtectSystem=strict` 不变。

如自动迁移失败，先用 `sudo systemctl cat pandora-native` 检查自定义单元、已有 drop-in 和路径。
不要给助手开放 `/etc`。检查 `systemctl status dbus`、`systemd-run --version`；若机器不支持瞬态服务，
或有自定义配置，用 `sudo systemctl edit pandora-native` 手工合并本版 `[Service]` 的 `NotifyAccess`、
`ExecReload` 和 `ExecStop`（检查已有命令，避免重复），再执行 `sudo systemctl daemon-reload`。
用 `systemctl show pandora-native -p NotifyAccess,CanReload,ExecReload,ExecStop` 确认 `main`、`yes` 和实际命令。
若 `/var/lib/pandora-native/reload.sock` 仍不存在，在维护窗口重启主服务后再发升级。
主进程开着入口时一直持有旁边 `reload.sock.lock` 的 flock：入口有进程占着时，第二个进程不删它的文件，
以标准状态目录启动的第二个进程直接退出。入口文件被人删掉后主进程不会自己重建，同样要重启主服务；
重启前先看状态目录里有没有 root 属主的文件（`process/state.json`、`nodes/`），有就改回 `pandora`。

## systemd 冷启动

正式安装走面板生成的节点安装脚本：它建 `pandora` 系统用户、写配置，执行
`pandora-native enroll --panel <host:port> --ca-sha256 <指纹> --token-file <文件>` 写身份目录（缺省
`/var/lib/pandora-native/identity/`，须属 `pandora` 用户：会话里续期要原地换证书；unit 的 `StateDirectory` 启动时
也会把 `/var/lib/pandora-native` 改给它），再生成 unit。节点自报的版本与二进制摘要随 Hello 上报，面板只提示不拒绝。
下面是不经安装器的手工安装，执行前需先自行建好 `pandora` 系统用户与组，并照上面执行一次 `enroll`。

`pandora-native.service` 假定二进制安装到 `/usr/local/bin/pandora-native`，配置文件为
`/etc/pandora-native/config.json`，并以无特权 `pandora` 用户运行。安装后应执行：

节点端缺省的数据面是 NativeCore，未验证的协议组合直接报错，不回落到任何第三方内核。另有可选的 V6 外部内核，只在显式指定 `-v6-bin` 或 `PANDORA_V6_BIN` 时启用，见 `pdnd/AGENTS.md`。

手工安装不经安装器的系统参数段（面板安装模板 `panel/internal/module/fleet/service/pdnd_install.sh.tmpl` 的 `pandora_tune_sysctl`：conntrack、监听队列、端口范围、收发缓冲），至少要补上
UDP 收发缓冲上限：Debian 13 缺省 `rmem_max` / `wmem_max` 是 212992，Hysteria2 / TUIC 的 quic-go 要 8MB
拿不到，单连接大流量丢包，pdnd 启动时每个 QUIC 入站告警一次。pdnd 以无特权用户运行，不要为此给 unit 加
`CAP_NET_ADMIN`（SO_RCVBUFFORCE），改 sysctl 上限即可，要在启动 pdnd 之前生效：

```bash
printf 'net.core.rmem_max = 16777216\nnet.core.wmem_max = 16777216\n' > /etc/sysctl.d/90-pandora-native.conf
sysctl -p /etc/sysctl.d/90-pandora-native.conf
```

安装器同一段结束后会调用节点端的 `pandora-native net-tune` 补网络质量参数：只有机器还没有 BBR（拥塞控制还是缺省的 cubic / reno）才调，已经有 BBR
或别的拥塞控制设置、或读不到（容器）就整段不动。调的内容：拥塞控制换成 BBR（会先 `modprobe tcp_bbr`），默认队列 pfifo_fast /
fq_codel 等换成 `fq`，`tcp_slow_start_after_idle=0`，`tcp_mtu_probing` 至少 1，`tcp_fastopen` 至少 3，收发缓冲上限按内存分档（≥4GB 64MB、≥1GB 16MB）
只调大不调小，监听与网卡队列只调大。只写 `net.*`，旧值存 `/var/lib/pandora-native/net-backup.json`，`pandora-native net-restore` 原样还原；
`pandora-native net-tune --check` 只看不改，`--force` 已开 BBR 也重写。BBR 与 `fq` 只对本机发出的 TCP 有效（下行给客户端的方向），丢包线路上收益最明显。

```bash
install -d -o pandora -g pandora -m 0750 /etc/pandora-native /var/lib/pandora-native /var/log/pandora-native
install -o root -g root -m 0755 pandora-native-linux-amd64 /usr/local/bin/pandora-native
install -o root -g root -m 0644 pandora-native.service /etc/systemd/system/pandora-native.service
systemctl daemon-reload
systemctl enable --now pandora-native
systemctl show pandora-native -p ActiveState -p SubState
```

## 多面板（一台机器接多个机场）

一个 `pandora-native` 进程可以同时接多个面板，各面板的流量与在线人数独立、精确记账，互不串。主面板仍是安装器写的
`config.json` 里的 `panel` 段；再接一个面板用 `add-panel`（以 root 运行，令牌只从文件或标准输入读）：

```bash
pandora-native add-panel --name airport-b --panel panel-b.example.com:9443 \
  --ca-sha256 sha256:<指纹> --token-file /root/token-b
systemctl restart pandora-native
```

它用一次性令牌接入出这个面板的身份（缺省放 `/var/lib/pandora-native/panels/<名>/identity`，属 `pandora` 用户），并在
`/etc/pandora-native/panels.d/<名>.json` 写一份抽屉文件；也可以直接在 `config.json` 里写 `"panels": [{"name","address","identity_dir"}]`。
接入顺序是主面板、`panels` 数组、抽屉文件（按文件名），同机端口先到先得，顺序决定冲突时谁占端口。不同面板各用各的端口；
两个面板碰巧用了同一个节点 id 或用户 id 也不会串账。只有主面板声明在线升级（一个进程只有一个二进制可换）。

**面板之间互信，不做隔离（用户 2026-11-30 定）。** 记账隔开了，权限没有隔开：每个面板的会话都声明防御与证书能力，
加进来的面板和主面板一样可以

- 下发防御设置与规则包。进程内防御层与内核层 nft 表（`inet pandora_defense`）整机只有一份，它的开关和规则作用于
  这台机器上所有面板的用户与连接；
- 让本机按它下发的节点配置申请入站证书（`cert_mode: acme`：HTTP-01 用本机 80 端口，DNS-01 用它给的托管商凭据）。

不按面板分开规则表与开关。只用 `add-panel` 接入你信任的面板（`add-panel --help` 里有同一段提醒）。

## 构建信息

`pandora-native --build-info` 打印 `{"version","dns_providers":[...]}`，可以确认手里二进制的版本和能用的 DNS-01 托管商（16 家；
带云 SDK 的 Route 53、Azure DNS、Google Cloud DNS、华为云、Linode 已于 2026-11-03 去掉，二进制因此比以前小约 14 MB）。只有这一种构建。

## External XHTTP/REALITY boundary

The NativeCore implementation includes a native REALITY-over-H3 path and its own
loopback probe. That probe is not a third-party interoperability result.

The `interop_external` suite also contains independent sing-box (VLESS + TLS +
Vision), Juicity and Naive client gates. Each gate requires an explicitly pinned
external binary and a matching SHA-256 value; a missing binary is skipped and a
missing or mismatched digest fails the test, so neither can be reported as an
interoperability pass.

The external interop gate therefore reports TLS + XHTTP/H3 and REALITY +
XHTTP/H2 separately. Until an independent client completes a REALITY + XHTTP/H3
round trip, the capability matrix must continue to expose
`external-reality-xhttp-h3-unverified`. There is no fallback kernel: pdnd ships
NativeCore only, so the combination is served natively and simply marked unverified.

The current pinned Xray dependency (`github.com/xtls/xray-core`) provides an
auditable reason for this boundary: its XHTTP dialer selects HTTP/2 whenever a
REALITY configuration is present, while its HTTP/3 branch is selected only for
ordinary TLS with a single `h3` ALPN.

Consequently, the checked-in Xray gates prove REALITY + XHTTP/H2 and TLS +
XHTTP/H3 as separate combinations; they do not prove REALITY + XHTTP/H3. This is
an explicit interop limitation of the reference client, not a NativeCore
fallback.

The legacy REALITY `Show` field survives only in the forked `internal/reality`
config struct; the panel-delivered node config does not decode it, so it cannot
be switched on from the panel.

Native production handshakes do not write per-flight debug traces or derived
authentication material to stdout, so even that fork field cannot create an
unbounded log stream or disclose client ShortIDs.

用 `pandora-native --version` 验证发布版本；用 `systemctl stop pandora-native` 后检查端口释放，再执行回滚。

## 排查：节点不上报心跳

心跳经控制会话上报：节点与面板之间一条 gRPC 双向流（mTLS，面板节点通道端口缺省 9443）。订阅
下发会跳过从未上报过心跳的节点。所以「没有心跳」的后果不是告警，是这个节点
被静默排除在订阅之外——内核照常转发，两边都不报错。

没有心跳先看 `journalctl -u pandora-native`：会话断开与重连、证书过期或被吊销（Tombstone）、
「还没接入面板」之类的日志都在这里。

2026-08-22 在一台 1 核 2G 的共享节点机上排查过一次，根因是两处部署漂移，两个都值得先查：

**一、二进制比源码旧。** 心跳在 2026-10 换成 gRPC 会话，早于此的二进制走的是已删除的 HTTP 通道，
连不上新面板。

```bash
ls -la /usr/local/bin/pandora-native          # 看编译日期
journalctl -u pandora-native -n 50 --no-pager # 有会话相关日志吗
```

**二、装上去的 unit 和仓库里的不是同一份。** 当时机器上是一份手写 unit：
以 root 运行、没有 `StateDirectory`、也没把 `/var/lib/pandora-native` 放进
`ReadWritePaths`。配合 `CapabilityBoundingSet=CAP_NET_BIND_SERVICE`（丢掉了
`CAP_DAC_OVERRIDE`），root 反而读不进属主为 `pandora` 的状态目录（身份目录就在里面）。

升级前先比一次，漂移了就用仓库这份覆盖：

```bash
diff /etc/systemd/system/pandora-native.service pandora-native.service
```

本目录的 `pandora-native.service` 是唯一正确的那份：`User=pandora`、
`StateDirectory=pandora-native`、`ReadWritePaths` 一样不缺。面板安装器内联生成的是等价 unit（仅二进制与配置路径可变），
`panel/internal/module/fleet/service/pdnd_install_script_test.go` 的 `TestInstallScriptUnitMatchesPackaged` 守住两者逐行一致。配套的权限要求：

```bash
chown root:pandora /etc/pandora-native/config.json && chmod 0640 /etc/pandora-native/config.json
chown -R pandora:pandora /var/lib/pandora-native  && chmod 0700 /var/lib/pandora-native
```

会话要身份目录（配置里的 `panel.identity_dir`，缺省 `/var/lib/pandora-native/identity/`：
`ca.pem cert.pem key.pem server_id`），由 `pandora-native enroll` 写入。缺了进程直接退出并提示先 enroll；若报的是
`permission denied`，那是上面第二个问题，不是没接入。

## 升级影响：fless 内部链只连公网地址

fless 内部链的入口节点拨 owner 时只连公网地址（DNS 解析后检查，回环、私网、IPv6 的 ULA `fc00::/7`、链路本地、CGNAT 共享地址、NAT64 与 6to4 等嵌着 IPv4 的段都拒，入口本机的地址也拒，含网卡上的地址与本地路由表里 local 路由接下的地址段），防止面板配置把节点当成探测本机与内网端口的跳板。入口和 owner 不支持部署在同一台机器上；同一台机器要多开入口，用 owner 的 `additional_listeners`。

入口和 owner 之间走内网（例如同一 VPC）是有意不再支持的（2026-11-30 定，等 fless 正式放开时再看），也不提供内网白名单。原来走内网的部署，升级后入口拨不通 owner，要做两件事：

- 把内部链配置里的 owner 地址改成 owner 的公网地址；owner 监听在哪个地址不受限，但这个端口必须从公网可达。
- 在 owner 的防火墙里，这个端口只放行各入口节点的出口 IP。owner 端口在准入之前按来源限名额（同源满了踢最老的；mTLS 握完之前按对端地址，握完之后按入口转来的原始来源），准入之后才计入 512 条的总数，不带凭据的人、经入口转来不发票据的空连接都挤不掉已准入的会话，但没必要让它对全网开放。

## 升级影响：REALITY 的 dest 只连公网地址

REALITY 每次握手都要连 `dest`，认证不过的连接还会被原样转发给它。`dest` 来自面板配置，指到回环或内网就等于给所有人开了一条通往节点本机与内网的 TCP 转发，所以节点现在拨 `dest` 只连公网地址（DNS 解析后、建连前检查，拒的段同上一节），也不连本机地址：`dest` 不能指向节点自己（节点的公网 IP 或解析到它的域名，以及本机 local 路由接下的地址段，如给代理配的 IPv6 地址池），连过去就是本机，只听 `0.0.0.0`、只靠云安全组挡外网的服务都连得到。

- 现象：`dest` 配在回环（如 `127.0.0.1:8443`、本机反代）、私网、CGNAT 地址上，或域名解析到这些地址的 REALITY 入站，升级后所有握手都失败，用这个入站的客户端全部连不上；节点的连接失败记录（TLS 握手阶段）里是 `REALITY: failed to dial dest: … 拨号目标不是公网地址`；`dest` 指向节点自己时是 `… 拨号目标是本机地址`。
- 改法：在面板里把这个入站的 `dest` 改成一个公网站点（支持 TLS 1.3 的公网域名，面板本来就这样要求），下发后即恢复，不用重装节点。
- 回落站点（`fallback`）和 ShadowTLS 的握手站点同样收紧，但仍允许本机回环：配在内网地址上的同样要改成公网站点或本机回环。

## 认证前名额与内存

还没认证的连接（握手中、等票据或挑战的）按来源占名额，满了踢最老的或拒新。这些名额**按入站算**，每个入站各一份，不设全进程的总预算。一个入站的名额全被占满时，节点上多出的内存大约是（独立审查估算）：

| 入站 | 占满时 |
| --- | --- |
| fless 用户入口（认证前 1024 条，每条约 27KB） | 约 28MB |
| fless 内部链的转交入口（每条约 70KB） | 约 70MB |
| fless 内部链 owner 端口，mTLS 握完之前（`ownerPreauth`，1024 条，同源 256） | 未实测 |
| fless 内部链 owner 端口，握完之后到准入之前（`ownerPending`，1024 条，同源 64） | 未实测 |
| fraw 信令、预共享各一份（认证前 1024 条） | 2 × 约 43MB |
| HY3 tcp-fallback（认证前 1024 条） | 约 100MB |

一台机器装几个这样的入站就乘几倍，给节点留内存时按装了的入站加起来算。

## 内核层防御（可选，需要 nft）

节点的内核层防御（端口扫描判定与 L4/L5 丢弃规则落在内核 nft 表 `inet pandora_defense`，设计见 `docs/node-defense/ADR-001-port-scan-detection.md`）默认不装。安装器带 `--kernel-defense` 才装：

```
curl --proto '=https' -fsSL '<面板>/pdnd/install.sh' | sudo bash -s -- --panel '<host:port>' --ca-sha256 '<sha256:…>' --token '<令牌>' --kernel-defense
```

- 管什么：L4/L5 丢弃规则只丢打到节点自己服务端口的新连接（本机的 ssh 等别的服务、经本机转发的流量不受影响），合计覆盖面有上限（IPv4 16 个 /8、IPv6 512 个 /16，超出的部分只在进程内生效、节点记一条日志）。端口扫描判定只标记、不丢：判定只看 SYN 的源地址，能伪造源地址的人可以把任意来源标成扫描器；标记交给进程内的来源守卫，只限未认证的连接。
- 装什么：三个 systemd 单元（`pandora-native-defense.{path,timer,service}`，与本目录同名文件逐行一致，面板测试钉住）、规则目录 `/var/lib/pandora-native/defense`（pandora:pandora 0750）、`/etc/pandora-native/defense.json` 里的 `"kernel_fw":{"enabled":true}`。助手是 `pandora-native` 自己的 `defense-apply` 子命令，不另装二进制。没有 `nft` 时在接入面板（消耗令牌）之前就拒绝。
- 重装：已经装过的机器重跑安装命令（不带参数也行）会刷新助手单元并保持原状；不碰 `defense.json`。管理员手写过 `kernel_fw` 的，安装器只提示不改。
- 卸载：`--uninstall-kernel-defense`（不需要面板参数）：把 `kernel_fw` 关掉，等节点（最多 30 秒）把规则文件改成 `enabled:false` 让助手拆表，再停并删单元、兜底删表、清状态目录；节点服务不动。可重复执行。
- 面板里的防御总开关与各级状态仍然优先：L4 / L5 是 off 时内核层不工作；monitor 时只标记不丢。
- 防御层缺省是关：`defense.json` 没写 `mode`、面板也没下发过设置时，节点不拦、不降级、不拖延任何连接，内核层也不工作。只写 `kernel_fw` 不会把它打开；在 `defense.json` 里写 `"mode":"enforce"` 是在这台机器上自己打开，不等面板。
- 发布物：`build.sh` 把三个模板复制进发布目录，manifest 的 `templates` 记哈希（不放进 `artifacts`），`verify.sh` 校验：三个都列才校验，一个都没列（旧版本）只提示，只列一部分算残缺。
- 真 systemd 演练：`docs/node-defense/lab/installer-defense-e2e.sh`（一次性 Linux 机，root）。
