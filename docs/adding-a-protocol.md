# 新增一个协议：接入位置与清单

目的（用户 2026-11-05 定）：协议已分模块，新协议接入只加自己的文件和几处登记，不动底层（`kernel/base`、`kernel/transport/*`、防御层、核心转发）。本文是接入清单；新协议写好后按它逐项核对。

## 一、原则

- HY3 / Fless / Fraw 的统一契约、实现状态与定稿缺口先看 [三协议规范入口](protocols/README.md)。外部参数格式可解析不等于第三方内核支持新协议；预留字段不作为已冻结的线协议。

- 协议是**适配器**：一个实现了适配器契约的类型，按名字注册进 `AdapterRegistry`。底层（传输、防御、记账、限速、留证）通过契约和 `AdapterHooks` 给它，不为某个协议改底层。
- 需要底层没有的东西（新的传输、新的钩子）才允许改底层，而且要作为**单独一步**先做完、跑完分层守卫与全量测试，再接协议；不要和协议混在一个提交里。
- 能力描述只有一份：`nodeapi/protocols/protocols.json`。节点能力矩阵、面板的稳定协议名单都读它，不另存。
- 客户端订阅格式是**按需**：没有对应客户端输出的协议，各渲染器会跳过并给出原因（例如 sing-box 回「X 在 sing-box 里没有对应出站」），所以可以先只上节点端，再逐个客户端补。

## 二、节点端（pdnd）必做

| 步 | 位置 | 做什么 |
|---|---|---|
| 1 | `pdnd/kernel/<协议>.go`（需要新传输时在 `kernel/transport/<名>/`） | 实现适配器：`Validate`、`Start`、`AddUsers` / 用户更新、`Close`；连接失败走 `connErr` 上报；用户名单与在线数遵守 `online.enter` / `defer online.leave` 的写法 |
| 2 | `pdnd/kernel/adapter_registry.go` 的 `NewDefaultAdapterRegistry` | 加一行 `r.Register("<名>", new<协议>Adapter)`（别名另加一行） |
| 3 | `nodeapi/protocols/protocols.json` | 加协议描述：`name`、`networks`、`security`、`features`、`boundaries`；`--capabilities` 与 `--self-check` 读它，注册表和矩阵不一致时自检失败，阻止发布 |
| 4 | 防御信号 | 失败路径经 `reportAdapterConnErrorAddr` 漏斗出信号（各场景映射见 `defense_signal.go`）；认证成功要调用「认证来源」标记，免得真用户被降级 |
| 5 | 访问留证（V-71） | 建连处 `meta.UserID` 要填账号号（UserID 为 0 不记），目标域名/IP 进 `Meta`；否则这个协议的用户访问不会进留证 |
| 6 | 测试 | 适配器单测；`connerror_hook_test.go` 里至少一条失败路径真到达 `OnConnError`；在线数接线用例；防御对抗套件里若涉及握手层，加一条真实入站用例；互通测试（带 build tag，用真客户端）|
| 7 | 体积 | `pdnd/release/size-budget.env` 的预算（33,200,000 字节）；超了先说明再调 |

分层守卫 `kernel/layering_test.go` 会拦住：协议文件互相引用、协议反向依赖传输之外的上层。新协议文件只允许依赖底座（`kernel/base`、共用声明）和传输包。

## 三、面板必做

| 步 | 位置 | 做什么 |
|---|---|---|
| 1 | `panel/internal/module/node/protocol/schema.go`、`schema_form.go` | 表单 schema（字段、中文名、提示、取值范围）；协议名必须在 `protocols.json` 里（面板测试检查） |
| 2 | `validate*.go`、`kernel_config.go` | 校验规则；表单到内核配置的翻译（`KernelConfig`）|
| 3 | `port_l4.go` | 这个协议占 TCP、UDP 还是两者（同机端口先到先得的冲突口径） |
| 4 | `panel/internal/module/node/service/routing.go` 等 | 若路由、出站里按协议名分支，补上 |
| 5 | 前端 `panel/frontend/src/admin/screens/nodes/logic.ts` 与假后端 `dev/mock/admin/node-schemas.ts`、`nodes*.ts` | 协议选项、表单元数据（元数据以后端协议定义为准，前端不写死字段）；假后端与 Go 校验同口径 |
| 6 | 测试 | `protocol` 包表驱动、`node` 模块 PG 用例、前端 vitest；`nodeapi/vectors` 的订阅向量要不要加看下一节 |

## 四、订阅输出（可分批，一个客户端一个客户端补）

| 客户端 | 位置 | 备注 |
|---|---|---|
| Clash Meta | `render/clash.go` | 无对应就走默认分支被跳过 |
| sing-box | `render/singbox.go` | 同上，默认分支返回「没有对应出站」|
| Surge / Loon / Quantumult X / Surfboard | `render/surge.go` 等 | 按各客户端文档判断支持与否，不确定就不写 |
| URI / Shadowrocket | `render/uri.go` | 有公开 URI 规范才写 |
| 一致性向量 | `nodeapi/vectors/subscription/nodes.json` 加夹具、`golden/` 加期望输出 | 以后换语言实现读同一批；加了才有跨实现的保证 |

## 五、不要做的

- 不为这个协议改 `kernel/base` 的契约、`kernel/transport/*` 的内部、防御引擎、`core.copyRaw` 等转发热路径；确实需要，先单独提出来并跑性能闸门。
- 不在 `protocols.json` 之外再存一份协议名单。
- 不在日志、审计、错误里输出协议密钥或密码。
- 不留死代码：没接上的占位、注释掉的备用，不进仓库。

## 六、发布

面板按 `STATUS.md`「发布规则」走（只从 main 发布）；节点端走在线升级分波（金丝雀 → 第二波 → 其余）。新协议默认不会被任何已有节点启用，只有在后台新建该协议的节点并上线后才生效，所以先发节点端、再发面板、最后建节点即可。

## 七、预留位置（2026-11-05）

本地正在开发一个新协议，代码尚未并入。预留的是**位置**而不是占位代码：
- 节点端文件：`pdnd/kernel/<协议>.go`（需要新传输时 `pdnd/kernel/transport/<名>/`）。
- 注册：`NewDefaultAdapterRegistry` 末尾一行。
- 描述：`protocols.json` 一项。
- 面板：`protocol/schema.go` 一项，前端选项与假后端一项。
接入前需要用户给：协议名、承载（TCP / UDP / QUIC / 叠在 TLS 或 REALITY 上）、认证方式（单密码 / 多用户 UUID / 其它）、要支持哪些客户端、本地代码在哪。
