---
globs:
  - "panel/internal/module/access/**"
---

# 访问留证模块（access）

- 总开关是降级开关 `security.access_evidence`（`service/switch.go`）：迁移 00180 新装种为关，升级时近 35 天有节点上报过的种为开。`Enabled` 返回 `(bool, error)`，没接开关读取端按关。
- 读开关出错不猜：`IngestAccess` 返回错误（会话不回 ack，节点稍后重发）；`EvaluateHealth`、`CurrentIssues` 返回错误；只有 node 建流协商（`AccessEnabled`）按「声明 access_v1」处理并记 Warn，因为每一份上报进来时还会再判一次。
- 开关关着：`IngestAccess` 收到就丢、照样回 ack（日志 Debug）；健康告警与系统状态都不评（节点本就不报，「很久没上报」不是故障）；已入库的行照常按保留期清理、照常能查。
- 开关切换生效靠 node 重连：settings 的 `SetSwitch` 在值真的变了时提交后通知 `SwitchChangeListener`（app 的 `accessSwitchListener`），node 的 `RenegotiateAccess` 让声明结果对不上的会话错开重连。重连只断控制流，节点内核照常服务用户。
