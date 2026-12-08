---
globs:
  - "panel/frontend/dev/mock-api.ts"
  - "panel/frontend/dev/home-preview.ts"
  - "panel/frontend/tests/mock-api.test.ts"
---

# 假后端：mock-api 的推送、首页与会话

- SSE（`dev/mock-api.ts` 的 `stream`）：后台每 15 秒推一条表变更，载荷照 Go 的 `{ table, op, id }`，由 `admin/events.ts` 的 `pickAdminEvent` 从订单、工单、节点、订阅、套餐的种子里挑真有的行（只发 INSERT / UPDATE）。UPDATE 任挑；INSERT 只挑看起来刚建的行：最新的待支付单、最新生效的订阅、草稿套餐、没人接手（open）的工单（`tickets.ts` 的 `freshTicketIds`），各按时间取前 3。节点模块只导出 id、看不出新旧，只发 UPDATE。后台点事件能打开那一条；弹层按表 + id 调订单、工单、节点（`GET /v1/nodes?id=`）、服务器、套餐的单条读接口显示可读内容，这几个接口的形状照 Go 写。守卫 `tests/mock-admin-events.test.ts`
- `PANDORA_DEV_HOME=1` 时用户端入口页带上 Go 真模板渲染的首页片段（`dev/home-preview.ts` 经 `panel/internal/pkg/webapp/home_preview_test.go` 渲染夹具 `dev/home-preview.json`），没装 Go 或渲染失败照旧出不带片段的入口页；只在 serve 时挂（守卫 `tests/theme-boot.test.ts`）
- 「登录的设备」照 Go 按会话（一次登录 = 一条 refresh 链）列：同链的多枚 access 只算一条，吊销一个会话连它的 refresh 链一起（`dev/mock-api.ts` 的 `otherSessions` / `revokeSession`，守卫 `tests/mock-customer-account.test.ts`）
- 状态都在内存里，vite 重启即复原
  - 每条 access 记着它所属的 refresh 链（`Session.family`，登录与刷新时定）。开启两步验证成功时照 Go `EnableTwoFactor`（P3.2）调 `revokeOtherSessions`：吊销本人其余的 access 与 refresh 链、保留发请求的这条，用户端另外清掉 `customer/account.ts` 种子里的「其他设备」（`dropSeededDevices`）；错码不吊销。守卫 `tests/mock-two-factor.test.ts` 的 enable revokes 那组
  - refresh 照 Go 记每条会话的当前、上一枚 cookie、更早各代（`retired`）与轮换时间（`RefreshFamily`）：上一枚 30 秒宽限内还能换 access，并把当前那一枚原样再发一遍（不改状态）；超过宽限再用上一枚、或用更早的一代判为重放、删整条；对不上或被拒的 401 清 cookie（没带 cookie 的 401 不清）。`POST /__mock/expire-refresh-grace` 把所有会话的轮换时间拨到宽限之外，用来测重放（守卫 `tests/mock-api.test.ts` 的 refresh cookie 那组）
  - 演示账号见 `dev/mock-api.ts` 的 `MOCK_ACCOUNTS`；另有用户端停用账号 `MOCK_DISABLED_ACCOUNT`（`disabled@example.test`，不在用户表里）：口令对登录回 403「账号已停用」、口令错 401，与 Go 一致
