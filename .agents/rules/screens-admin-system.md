---
globs:
  - "panel/frontend/src/admin/screens/system/**"
---

# 后台 · 设置

- **保存方式只有一种**（xiaobai 12-24 放行，见 `components/ui/save-scope.tsx`）：整页包 `SaveScopeProvider`，各块表单用 `useSaveForm`（要确认、整份提交的用 `useSaveSection`，确认框经 `components/ui/use-save-confirm.ts`：等着的时候表单被重建也有答复，保存条不会卡在「保存中」），改了就在底部浮出「有 N 处没保存 · 放弃 · 保存」，带着改动换页或关页面会先问；提交不叫「保存」的页面给 Provider 传 `wording`（动词、按钮字、成功提示），条上和离开提醒一起换叫法。列表里单独的启停（Webhook 开关）仍拨了就生效；弹窗里的表单挂在 Provider 外面，自己带「取消 / 保存」。设置行用 `components/ui/setting-line.tsx`（开关给 `toggle`，靠右）。
- 邮件设置的 SMTP 六字段每次整体覆盖：「注册与验证」卡保存时必须带「已保存」的 SMTP 字段（不是 SMTP 卡里没保存的输入），密码不带。
- Webhook 钩子行「⋯」里的「发送测试」（`hook-actions.ts` 的 `useTestHook`）：`POST v1/plugin-hooks/:code/test` 发一条 `panel.test` 事件，不进投递记录、写一条审计；停用的钩子也能测。结果用提示条说对方的 HTTP 状态与用时，失败交 `useFailure`（safehttp 的错误不带解析后的地址）。
- Webhook 钩子按 code upsert、省略的字段写成零值：新建时生成避开现有 code 的 code（撞上会静默覆盖），编辑与启停都从现有行回填全字段（`logic.ts` 的请求体构建）。
- 钩子超时（500–30000 毫秒）与重试次数（1–10）后端只有 DB CHECK，越界变 500，前端先拦。
- 三个测试发送用的都是已保存的配置：弹窗里有没保存的修改时禁用测试按钮；存完弹窗不关，接着就能测。
- Telegram 扩展设置（`/v1/settings/telegram/extras`）与 Telegram 主设置是两个接口：主设置的保存会改启用开关与 webhook，扩展每次整份提交 7 个键。扩展的 5 个键在 Telegram 卡弹窗（`TelegramCard.tsx` 的 `TelegramDialog`）的「机器人与群组」一节，弹窗保存时按各自是否改动分别提交；三个管理员提醒开关（收款、工单、日报）在页面「管理员提醒」一节，进保存条（`adminAlertsFrom`，其余键照已保存值）。管理员群组 chat id 是测试消息的默认目标，也是收款、工单提醒的去处。管理员群组与用户群的 chat id 只收负数（`parseGroupChatId`）；测试消息的目标可以是私聊（正数，`parseChatId`）。
- 产品取舍：设计稿里的「重置密码」「礼品卡兑换成功」模板后端没有，按后端现有模板显示；钩子事件只用后端返回的目录，不提供 `ticket.replied` / `node.offline` / `node.online`。
- 通知渠道页是「发送渠道」三张卡（站内信始终开启、不可配置；邮件；Telegram）+「管理员提醒」，配置都在弹窗里（「注册与验证」卡在「用户 › 注册与邀请」，组件是 `users/RegistrationCard.tsx`）；弹窗里有没保存的修改时 Esc 与点遮罩关不掉，要点「取消」（丢掉修改）或「保存」。渠道行的标签说实际能不能发：能发（绿）/ 停发中（黄，降级开关停了邮件投递）/ 已停用 / 未配置。
- 邮件模板是渠道筛选 + 表格（模板 / 主题 / 状态，状态只标和默认不一样的），点行开 720 宽弹窗；没有「放弃修改」。设计稿非邮件渠道不显示主题，但后端所有渠道都要求主题 1–200 字，所以主题对所有渠道都显示。
- 钩子用弹窗新建，投递记录有表头（时间 / 事件 / 响应 / 耗时 / 次数）；页面不提供测试投递（后端接口仍在），不显示成功率与排队数；行内健康字样按 `hookHealth`（近 7 天失败数）。
- 注册卡的状态还读降级开关（`ChannelsTab.tsx` 的 `signupSwitches`、`users/RegistrationCard.tsx` 的 `registrationSummary`，借 `security/queries` 的 `useSwitches`）：「新用户注册」关着（`auth.registration` 停用或没有这一行，同 Go `RegistrationPolicy`）时写「新用户注册已关闭（降级开关）· 设置为…」、灰色；「邮件投递」关着、要验证邮箱且注册没关时追加「邮件投递关着，新用户暂时注册不了」、警示色。卡下说明照这两个开关的中文名写。
- av4（样稿 admin-v4）：通知渠道三节 `SectionTitle variant="group"`；发送渠道是 `Card flush` + `RowList`，右侧「配置」按钮打开弹窗（行本身不可点）；注册卡写全「…注册 · 需验证邮箱 / 不验证邮箱」。管理员提醒是 `SettingLine`。邮件模板表 `Table boxed`；「新建钩子」在页头 `PageActions`，钩子列表 `RowList`（名字旁健康标签：正常绿、有失败红、停用灰；端点 mono、事件；右边「投递记录」、开关，编辑 / 发送测试 / 删除收进「⋯」），投递记录展开在行下方（`role="listitem"` 的块，与 Row 同级）；编辑弹窗与删除确认框挂在列表外（`HooksTab` 持有状态），`RowList` 里只放 listitem。
- 数据保留（`RetentionTab.tsx`，页签 `retention`，纯函数 `retention.ts` 有单测）：`GET/POST v1/settings/retention` 整份写（每项都必填，键名照后端 `RetentionItems` 的 `field`，上下限与缺省由接口给，页面不另写），每周全量备份开关和天数一起从保存条提交。调短任何一项先过长按确认框（`shortenedItems` 列出「从 → 到」），调长不确认。前端校验 `retentionErrors` 与后端 `ValidateRetention` 同键（`days.<字段>`）同文案，另拦非整数。名字与说明在 `RETENTION_LABELS`，与后端清单同序；后端多一项时页面退回字段名，`tests/mock-admin-system.test.ts` 核对两边的项一致。各项右侧的占用（条长按最大的一类算）来自 report 的 `GET v1/system/table-sizes`（只查系统目录），按 `tables` 求和；不单独占表的项（按小时那档、登录登出）显示「—」。保存后下一次每天的清理就按新天数（各模块现查设置，不缓存）。
- 「AI 运维」页（`AiTab.tsx`）管 AI 运维令牌（只读、可写、客服三种）：开关 `release.admin.mcp` 关着时只显示说明与「去打开」；明文只在建好后的弹窗里出现一次（附 Claude Code 命令与 MCP 配置），之后列表只有前缀；吊销是危险确认框。
