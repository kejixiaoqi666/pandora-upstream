---
globs:
  - "panel/frontend/src/customer/**/*.tsx"
  - "panel/frontend/src/customer/**/*.css"
  - "panel/frontend/src/ui/**/*.tsx"
  - "panel/frontend/src/ui/**/*.css"
  - "panel/frontend/src/shell/**/*.tsx"
  - "panel/frontend/src/shell/**/*.css"
  - "panel/frontend/src/styles/**"
---

# 设计系统 · 用户端独有

两端共用的在 `design-spec.md`，章节号沿用那份。

## 9. 用户端独有

- 用户端是手机优先、访问频率低的页面：一屏只让人看一件事（余额、剩余流量、要付多少），主要动作放在拇指够得着的地方。
- **确认**：所有高风险操作长按确认，两端都适用。用户端按 `design-spec.md` 第 7 节判定，下面这些长按（确认框写「按住<动作>」），其余点一下：

| 操作 | 接口 | 为什么算高风险 |
| --- | --- | --- |
| 重置订阅链接 | `POST v1/me/subscriptions/:id/rotate` | 旧链接立即失效，所有设备断开，不可撤销 |
| 移除一台登录设备 | `DELETE v1/me/sessions/:id` | 把那台设备踢下线 |
| 退出其他所有设备 | `POST v1/me/sessions/revoke-others` | 同上，范围更大 |
| 关闭两步验证 | `POST v1/me/two-factor/disable` | 降低账号安全 |
| 重新生成恢复码 | `POST v1/me/two-factor/recovery-codes` | 旧恢复码全部作废，不可撤销 |
| 佣金转入余额 | `POST v1/me/commission/transfer` | 动钱，转了不能转回 |
| 分销：重置某份订阅的链接 | `POST v1/me/reseller/subscriptions/:id/rotate` | 那位用户的所有设备断开，影响他人 |
| 分销：踢下线某份订阅的设备 | `POST v1/me/reseller/subscriptions/:id/sessions/revoke` | 影响他人 |
| 分销：改客户账号的密码 | `POST v1/me/reseller/subscriptions/:id/password` | 客户在所有设备上退出登录，影响他人 |
| 分销：销毁订阅 | `POST v1/me/reseller/subscriptions/:id/destroy` | 不可撤销、动钱（已是 `DangerConfirm` 长按） |

  - 点一下就行的：取消订单、撤回或关闭工单、解绑 Telegram（随时能再绑）、改密码（输旧口令就是确认）、付款与兑换卡（结算页本身就是确认，长按只会拖慢）、提现申请（要后台审核，驳回会退回）、全部已读。
  - 用户端危险确认框不经外框自动换长按：上面每一项在自己的确认里用 `ui/HoldButton` 或 `DangerConfirm`，新加写操作时按 `design-spec.md` 第 7 节判定后补进这张表。
- **动效**（xiaobai 12-24 定：在合适的位置加动效，要让人觉得丝滑、优雅、舒服）：写法与数值见 `design-spec.md` 第 13 节。
  - 加的地方：页签与筛选切换时内容的进出、卡片与列表行进场的错峰、数字变化（价格随时长切换）、选中态的滑块、弹层与提示条的进出、行被移除时收起。
  - 不加的地方：每次打开都要等它播完才能点的进场、纯装饰的循环动画、订阅导入页（单独内联构建）。
  - `prefers-reduced-motion: reduce` 下页面不各自判断：CSS 动效由 `styles/base.css` 的全局降级压掉；用 motion 的由外框 `Shell.tsx` 的 `MotionConfig reducedMotion="user"` 只留淡入淡出（登录页在外框之外，要用 motion 得自己包）。
- **订阅导入页**、**分销分站**与**礼品卡兑换页**：蓝色一套，长相与各自独有的规矩都在 `design-spec-blue.md`。
