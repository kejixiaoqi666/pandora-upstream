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
- **订阅导入页**（xiaobai 12-08 逐条批注定）：第一张白卡是套餐与用量：左上套餐名、底下一行到期（平时日期，7 天内「还剩 N 天」，已到期「已到期，续费后链接自动恢复」，后两种 `--warn`；待激活、长期有效照写），右上「去续费」（能续才有：分销商填了续费链接，或零售已到期），下面用量大字 `--fs-figure` 加「/ 总量」与进度条，用量是这一页唯一最大的字；第二张白卡是订阅链接一行加「加群」浅底按钮（`--brand-soft`，没填群就没有）。一屏只有一个实心按钮：7 天内或已到期且能续时是「去续费」，否则是第一个「导入」（已到期时没有）。xiaobai 12-25 看过设计稿定；店名 `--fs-h3`，和简介、分区标题左边对齐（缩进 4）；店家说明也是一张白卡，放在 App 列表下面（12-25 定：最多 500 字，放上面会把「导入」推出屏幕）；每个 App 一行，名字下面一行灰色小字是带箭头的「下载」（Mac 的 Intel 版、「仅 M 系列芯片」这类说明也在这一行），行尾只有一个胶囊按钮「导入」，第一个实心、其余浅灰底主题色字（12-25 定：两个动作并排抢眼、不好看）（App 行是 `import/AppRow.tsx`，用户端「添加到 App」也用它；下载地址与 App Store ID 在 `screens/common/apps.ts` 的 `APPS`）；行尾按钮等宽，「复制」变「已复制」时不变宽（xiaobai 12-24：保留白蓝，只规范排版）；设备分段拉满整行、选项按文字宽分，和下面的 App 卡左右对齐（本页唯一的「切换类不拉满」例外）；每个设备的 App 全部列出、不折叠；按钮写「导入」、分区标题写「一键导入」（叫法例外见 `screens-customer.md`）。主题色固定为蓝（`customer/blue-theme.ts`，只覆盖品牌令牌，深色组用 `brand-palette.ts` 派生；浅色底 `--bg` 同时换成偏蓝的灰 `#f3f4f7`；跟随系统深浅色），不跟后台主题；进度条也用这个蓝（本页是「数据条不用品牌色」的例外），用到 80% 起仍是 `--warn`。暂停的长说明放在进度条下面一行。分销客户点「去续费」开两步弹层（`import/RenewSheet.tsx`：去店家付款、把订阅链接发给店家），店铺是 http 时「打开店铺」上面用 `--warn` 写一句没有加密，页面不知道付没付，点过「打开店铺」就把「复制订阅链接」变成主按钮。理由：这一页只做一件事，用户从订阅链接点进来，要一眼看到全部 App、照着点。
- **分销分站**（`customer/shop/`）：和订阅导入页同一套蓝（同一份 `blue-theme.ts`）、同一个样子：灰底白卡（圆角 20、`--lift`、无描边）、店名 `--fs-h3` 加灰色简介左对齐、加群是同款浅蓝按钮、页签是 `ui/Segmented` 缺省样子、套餐与「我的订单」是 kit 的 `Rows` / `Row`、买多久与付款方式是长得同 kit 行的单选卡、店家说明是最下面一张白卡；跟随系统深浅色。
