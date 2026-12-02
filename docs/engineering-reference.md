# 工程与维护参考

本文按需阅读，不作为常驻指令。当前强约束见根 `CLAUDE.md`，模块约束见 `.claude/rules/`。

## 技术栈

- 面板：gin、GORM、PostgreSQL、Redis（go-redis）、asynq、viper、zap + lumberjack。
- 鉴权：短期 JWT + Redis 可吊销会话。节点控制面：protobuf + mTLS，传输能力以当前代码为准。
- 金额：shopspring/decimal、数据库 NUMERIC；不用浮点数。
- 迁移：goose SQL，具有 Down；不可逆部分说明数据影响。
- 已移除的旧栈不恢复：chi、pgx 手写业务 SQL、自研令牌、UniProxy、Valkey。

## 验证与本机环境

- 本机为 Windows + Git Bash + WSL；不能套用旧 Mac/Homebrew 限制。软件是否可用以实际检测为准。
- Go 使用模块要求的工具链，与发布/CI一致；输出实际 Go 版本。PG 测试用独立一次性库，显式设置测试 DSN 和 `TZ=UTC`；缺库跳过不算通过。
- `go build/test/vet` 不与 `npm ci` 并发，避免依赖目录中的 Go 文件干扰。
- 按改动执行 fmt、build、vet、受影响包测试；前端 typecheck、eslint、相关 vitest。全量、race、e2e 按验证技能和风险执行。
- 每条流水线保留真实退出码（shell 使用 `set -euo pipefail`）；测试、lint、构建、业务验收分别记录，不能互相代替。
- 私有发布入口是主目录 `ops-local/release/README.md`；不要复制历史 build/go/lint/fe 脚本形成新入口。
- 性能优化沿用 `panel/tests/perf/gate/`：同机 A/B、先量噪声、记录改前改后。性能机一次只跑一个闸门；机器边界和私有参数从资产库及 `ops-local` 取。
- 长命令后台执行；每阶段或约三分钟报告进度。远端后台任务断开 stdin，按远端实际支持的方式脱离 SSH；进程匹配用锚定模式，限时故障注入自带撤销。
- SSH agent 签名失败先检查权限/连接和解锁，不擅自切换 HTTPS 或改变登录方案。

## 仓库与秘密

- panel 与 pdnd 是独立 Go module；路径和模块名以 go.mod 为准。
- LF；PowerShell 文件按 `.gitattributes` 使用 CRLF。
- 单个 Go 文件不超过800行；仅既有上游 fork 目录豁免，不能擅自扩豁免表。
- `.githooks/pre-commit` 必须生效；公开和维护者私有 gitleaks 规则均须通过。扫描命中先处理，不绕过。
- 私有扫描规则由 `ops-local/gitleaks/gen-private.sh` 从维护者资产生成，worktree回主仓库查找。秘密不进报告、命令行参数或公开仓库。
- `ops-local/**/secrets/` 不读取。真实部署值只放受控本机/服务器位置。
- 仅删除注释的全仓提交登记 `.git-blame-ignore-revs`，以便 blame 忽略；这不是普通文档改动必须登记的要求。
- 不重装或改变测试机套餐；只删除用户点名授权的机器，先列清单与账单，按测试机技能撤登记。

## 入口与技能

- 架构背景：`docs/architecture.md`；按路径规则：`.claude/rules/`。编辑/审查目录前用 Read 读取对应文件或规则，不只依赖 shell diff。
- 项目技能：`.agents/skills/`（`.claude/skills` 是链接）；只调用当前存在且适用的技能。性能用 perf-gate，敏感改动用 pre-merge-review 清单自查；缺失技能不假装已执行。
- 浏览器使用 ego-browser；不能连接就报告阻断，不改用另一浏览器绕过。
- 新增后台设置、修生产数据、发布等，优先现有专项技能和脚本，不另造第二套流程。
- 本地数据基座参考 `panel/dev/docker-compose.yml` 与其环境模板；不要把模板端口当作当前运行实例的事实。

## 历史信息

2026-10 的里程碑、旧机器环境与旧角色分工不代表当前状态。旧版本全文可从 Git 历史取回；当前部署事实只读 `STATUS.md`，不按提交标题或账本文字推断二进制内容。
