---
globs:
  - "panel/internal/module/subscription/service/links*.go"
  - "panel/internal/module/subscription/service/rotate*.go"
  - "panel/internal/module/subscription/service/label*.go"
  - "panel/internal/module/subscription/service/link_notify*.go"
  - "panel/internal/module/subscription/handler/delivery.go"
  - "panel/internal/module/subscription/handler/linked.go"
  - "panel/internal/module/subscription/repo/credential*.go"
---

# 订阅模块：链接、换链、备注

## 链接、换链、备注
- 用户端链接列表：`MyLinks` 列续费窗口没关的订阅（过期可救回仍列，`Expired` 只读），与窗口已关、此刻只靠独立节点授权服务的（`Expired` 同样为真）：`repo.LinksByUser` 取窗口没关的与关窗还绑着有效授权的候选，关窗的候选再经 `grantOnlyServing` 筛（冻住的流量用完的不列；没有关窗候选时不多查，普通用户也不读管理员名单）（`service/links.go`，守卫 `TestClosedGrantOnlyUserRotatesPG`）
- 用户端换链按三种情况：生效中（`StateLive`）照常换；过期还能续费（`StateRevivable`）回 `ErrRotateWhileExpired`（「续费后原链接会自动恢复」）；续费窗口已关（`StateEnded`）的，此刻只靠独立节点服务（名单同一个判断，由 `rotateLocked` 统一判）就能换，升级前关窗时链接已被吊销的靠这个拿回链接，不在服务的回 `ErrRotateWhileEnded`（「这一份已停用，不能换新链接」，关窗后不能续费、不提续费）（`service/rotate.go`，守卫 `TestClosedGrantOnlyUserRotatesPG`）。用户端界面目前对过期、关窗的那份不给换链接按钮
- 已知行为、不另加吊销：关窗时绑着有效授权的那份不吊销链接，之后授权到期、收回或冻住的流量用完时，凭据仍是 `active`，但每次拉取都按名单口径现判（`pullGrantOnly`），所以拉不到；授权续上或改绑回来就又能拉
- `rotateLocked`：吊销凭据、签新凭据、`RotateProxyUUID`、事件 `link_rotated`、审计、`notifyRoster`（`service/rotate.go`）
- 用户端限频：`handler/delivery.go` 的 `rotateRules`（间隔 10 分钟、每份 24h 5 次、账号 24h 20 次）；后台 `AdminRotate` 不限频、要原因进审计；它对生效中与过期还能续费的照常换，续费窗口已关的同样由 `rotateLocked` 判：不在服务的（后台终止过、授权已解绑等）回 `ErrRotateWhileEnded`（12-01 定；守卫 `TestAdminRotateRejectsEndedNotServingPG`，含关窗仍在服务的对照）
- 签凭据的关：凡是签出或恢复凭据的入口（现在是 `rotateLocked`，用户端、后台、分销商换链接都经它），关窗的订阅都要先过「此刻在服务」（`grantOnlyServing`）这一关，不在服务的不签：节点续费改放的 `bindingUsable` 对关窗的那份看链接还算不算数，给不在服务的订阅签出新凭据会让它又算「能用」。以后新加签凭据的入口照这条接
- 后台换链接通知属主（用户 10-21 定）：`AdminRotate` 在同一事务里调 `LinkNotifier.LinkRotatedByAdmin`（`service/link_notify.go`，app 适配到 notify 的 `NotifyLinkRotated`，模板 `subscription.link_rotated`），返回错误时换链接一起回滚；用户端 `MyRotate` 不通知。加时长、加流量、重置流量不通知。`LinkNotifier` 在 `MissingPorts` 里
- 备注名：`NormalizeLabel`（`service/label.go`），配置名 `render.ProfileName`（`render/profile.go`）；路由 `sub_rename` 每分钟 10 次（`handler/handler.go`）
- 订阅导入限时开着时（`subscription.import_guard` 不是 off）：`MyRotate` 回 `ErrRotateImportGuard`（409，「已开启订阅防泄露，不能自助换新链接」），两者冲突（换链接会换节点身份，已导入的全部失效）；后台 `AdminRotate` 不受影响（安全事件用）。`MyLinks` 每条带 `Import`（设置与本份窗口），见 `module-subscription-pull.md`「订阅导入限时」
