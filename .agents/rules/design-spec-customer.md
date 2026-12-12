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

# 设计规范 · 用户端独有

两端共用的规则与守卫在 `design-spec.md`，章节号沿用那份。

## 9. 用户端独有（每条写理由）

- **大数字**：余额、流量用 `BigNumber`（`DISPLAY_NUMBER_PX`）。理由：用户打开页面就是来看这一个数，后台没有这种「一屏一个数」的页面。
- **字号三档**（不用 `--fs-h2`、`--fs-h3`）。理由：单列 720 宽、一页一层分区，多一档标题只会让层次变乱；后台见 `design-spec-admin.md` 第 10 节。
- **危险按钮是红色实心**。理由：用户端的危险操作少，每个都单独在弹层里，手机上要一眼看出后果。
- **按钮都是 semibold，弹窗按钮平分整行**（`--button-weight`、`--dialog-action-flex`）。理由：按钮少而大，手指点；后台见 `design-spec-admin.md` 第 10 节。
- **框**：只有一组同类行（`Rows`）、每页一张主卡（`Hero`）、整块可点的卡才用白底框。要处理的事放角落的堆叠提醒卡（`customer/Notices.tsx`）。理由：页面底就是背景，没有后台那块内容面板，白卡就是那一层容器。
- **确认**：所有高风险操作长按确认，两端都适用（xiaobai 12-06 定）。用户端按 `design-spec.md` 第 7 节判定，下面这些长按（确认框写「按住<动作>」），其余点一下：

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
- **动效**：密度令牌全开（进场、回弹），减少动态效果时在令牌层降级。理由：用户端访问频率低，动效帮人看清变化。
- **退出动效**（12-07 定）：东西离开页面时先播完再卸载，只用在三处：弹层（`Modal` / `Sheet` 关闭，沿进场方向退回并淡出）、列表行被移除（设备下线：淡出并收起高度，下面的行顺着补上）、提示条收起（淡出）。时长 `--motion-dur-exit`（用户端 180ms，曲线 `--motion-ease-in`；后台与减少动态效果时为 0，等于直接消失）。理由：直接消失、行一下跳上来，看不出少了哪一个；退出比进场短，不拖慢下一步。
  - 实现只借 Motion（`motion` 包）的存在感知：`ui/presence.ts` 的 `AnimatePresence` 与 `useExitAnimation`（约 4 KB br）。动画本身仍写在 CSS Modules 里、只读令牌，不用 `motion.div`、不在 JS 里写时长与曲线；退出期间元素 inert，不能再点。不引入 Motion 的整套组件（入口约 17 KB br、全部约 57 KB br）。
  - 只动 `transform` 与 `opacity` 的唯一例外：列表行被移除时收起 `height`（从 `--exit-h` 到 0，`--motion-dur-exit`，等弹层退完再收，即延后一个 `--motion-dur-exit`）。理由：只淡出的话下面的行仍一下跳上来，看不出少了哪一行；只在移除的那一行上、180ms，减少动态效果与后台为 0。现在只有「登录的设备」一处（`customer/screens/account/Account.module.css` 的 `.devItem[data-exit]`），别处要用先补进这条。
  - 不加的：进场（已有 CSS 关键帧）、页签与筛选切换（已是 CSS 过渡）、布局动画（会重新带来页头、内容列的位移）、订阅导入页（单独内联构建，不引任何前端包）。
- 空状态可以配插图。
- **订阅导入页**（xiaobai 12-08 逐条批注定）：用量（套餐名、用量大字 `--fs-h1` 加「/ 总量」、到期日、进度条）是一张白卡；设备分段拉满整行、选项按文字宽分，和下面的 App 卡左右对齐（本页唯一的「切换类不拉满」例外）；每个设备的 App 全部列出、不折叠；按钮写「导入」、分区标题写「一键导入」（叫法例外见 `screens-customer.md`）。主题色固定为蓝（`import/main.tsx` 的 `IMPORT_BRAND`，只覆盖品牌令牌，深色组用 `brand-palette.ts` 派生；浅色底 `--bg` 同时换成偏蓝的灰 `#f3f4f7`），不跟后台主题；进度条也用这个蓝（本页是「数据条不用品牌色」的例外），用到 80% 起仍是 `--warn`。用量行右边只放短状态（日期、长期有效、已到期），长说明（续费后恢复、分销待激活）放在进度条下面一行、右对齐。理由：这一页只做一件事，用户从订阅链接点进来，要一眼看到全部 App、照着点。
