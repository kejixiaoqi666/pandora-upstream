---
globs:
  - "panel/frontend/src/admin/screens/marketing/**"
  - "panel/frontend/src/admin/screens/payment/**"
  - "panel/frontend/src/admin/screens/reseller/**"
---

# 后台 · 营销

- 地址：`/marketing/coupons[/<券 id>]?status=active|paused`（详情弹窗）、`/marketing/gifts/<templates|batches|usages>[/<批次 id>]`、`/marketing/signup`。「注册试用与邀请」直接挂 users 模块的 `SignupGrowth`（无 props，样式自带），本模块不改 users/ 下的文件。
- 佣金与提现的页面（`Withdrawals.tsx`、`WithdrawalDialogs.tsx`、`ReviewEntries.tsx`、`Commission*.tsx`）与 `commission-model.ts`、`levels-model.ts` 在 `screens/payment/`（侧栏「支付」模块），共用本目录的 `logic.ts`、`queries.ts`、`schemas.ts`。
- 文件分工：`logic.ts` 放输入换算与优惠券，`gift-model.ts` 放礼品卡，`commission-model.ts` 放提现与复核，`levels-model.ts` 放佣金规则表单与单独设置；各配单测（`marketing.test.ts` / `gifts.test.ts` / `commission-model.test.ts` / `levels-model.test.ts`）。
- 表单报错：改一格只收掉那一格的（`logic.ts` 的 `keepErrors`，拿现在的内容重新校验），不写 `setErrors({})` 全清——其余几处会一起消失，弹窗也跟着变矮。渠道、优惠券、人工开单、佣金规则、套餐都用它。
- 优惠券：列表的列宽撑在格子里（`Coupons.module.css`），换筛选列不移，活动名再长也不把「启用」挤出屏外；表单里「最多减」在减固定金额时灰掉、不拿走，后面几格不换位置。
- 只有人民币：券、礼品卡、佣金、提现都没有币种，`formatMoney` 单参。
- 优惠券：「新建」「批量生成」在页头 `PageActions`，都在弹窗里（`CouponFormModal`）；表单先露码、优惠、结束时间，其余收进「使用限制」折叠（收起时写一行现状 `couponLimitSummary`；里面有错就展开并留着，不跟着 errors 自动收回）；列表是 ui `Table boxed`，只有一页时没有表尾、超过一页是 `<Pager inline>`；手机上适用套餐 / 使用 / 有效期三列 `hideOnMobile`，使用与有效期挪到优惠码下一行（全局类 `m-only`），不可切换的券（已过期、已用完）整行淡显、灰标签（`rowClassName`）；详情（规则 + 最近 200 条兑换）也是弹窗。有开始时间 `valid_from`（空 = 创建即生效）；没有「限定时长」（后端没有 `applicable_intervals`）。批量上限前端 500（`COUPON_BATCH_MAX`），后端 1000，保持现状。
- 礼品卡明文只在两处出现：生码响应里的前 4 张样例（`sample`）与批次的一次性导出 CSV；列表、使用记录、按筛选导出的报表一律掩码。不要在别处展示或拼出明文。
- 「导出当前筛选」走 `GET v1/gift-cards/codes/report`（无幂等），与卡码列表共用 `codeFilterQuery`；确认框写明明文只在批次的一次性导出里。
- 下载文件名优先取 `Content-Disposition`，幂等重放的响应没有这个头，所以兜底按批次 id 前 8 位自拼（`batchFileName` / `codesReportFileName`）。
- 礼品卡模板：逐行列表，没有编辑入口；只能新建（`TemplateModal`，建好直接接 `GenerateModal` 问生成多少张）与行内暂停 / 恢复。暂停恢复是把整份模板原样重发 `POST v1/gift-cards`（`templateStatusBody`，只改 status，别的字段原样带回）。新建只填名称、类型、奖励、仅新用户 / 仅付费用户、每人限兑次数。没有说明、主题色、需邀请、限定套餐、冷却小时（迁移 00066 连库删），不要加回。盲盒建模板时就填奖品（2–50 个）。套餐卡：订阅套餐必须选一档在售周期价，一次性套餐自动取它唯一的在售价；价格后来下架的模板行标「价格已下架」，这时暂停恢复会被后端 422 拒（要重建模板）。
- 后端恒回的字段在 schema 里必填、不写降级分支：`gift-cards/stats` 的 `balance_issued`，模板的 `price_archived`，`commission/overview` 的 `total_earned` / `invited_users` / `scope`（后端缺设置时已兜底 `every_order`）。
- 前端校验的错误键与后端 422 `fields` 同名（各 model 文件的表单构建），改字段名两边一起改。
- 佣金与提现是「支付」模块的三个页签（xiaobai 12-24 同意拆开），页里不再有第二排切换；旧地址 `/payment/commission/…`、`/billing/commission/…`、`/marketing/commission/…` 由 `modules.ts` 的 `LEGACY_TABS` 改写到原来那一块：
  - 「提现」`/payment/withdraw?status=done|all`（`Withdrawals.tsx`）：表格，默认只列待处理的，状态筛选是左侧页签，右端写待处理的笔数与合计；收款账号单独一列带复制（`payoutParts` 去掉重复的方式名）。只有「待处理」能勾选，表头全选就是全部待处理的，勾选后批量条浮在面板底部，筛选条不动。一批共用一个流水号，USDT 不和别的方式、别的链混着批（`sharedReferenceMethod`），混了主操作不可点并说明。
  - 「佣金复核」`/payment/review`（`ReviewEntries.tsx`）：表格，复核原因单独一列；邮箱下第二行写订单号、时间与冻结日期（`freezeShort`），各类的处理办法（`freezeLabel`）只在「通过」确认框里说；「通过」「作废」同一种次按钮，作废的后果在它的确认框里说。
  - 「佣金规则」`/payment/rules`（`CommissionRules.tsx`）：四个统计 + 一张 Card 三段（返佣规则 / 三级分销 / 开放提现）+ 底栏保存 + 单独佣金设置。两个开关选中即存（只发改了的那个，和「保存设置」不同时存）、旁边显示「已保存」，关着时不画下面的输入；开关存完不重挂表单，别处没保存的输入留着。
- 提现筛选「待处理 / 已处理 / 全部」：待处理 = `requested,approved`，已处理 = `paid,rejected`，全部不带 status（`queries.ts` 的 `WITHDRAWAL_FILTER_STATUS`，后端 status 收逗号分隔多状态）。提现只有这四态（`withdrawalState`，待审核、待打款橙，已打款绿，已驳回灰）。
- **通过与打款是一步**（xiaobai 12-24 定）：页面没有单独的「通过」，待审核的直接「记录打款」——弹窗里核对金额、复制账号、填流水号，长按提交（弹窗里按回车不提交），只发一次 `POST v1/withdrawals/:id/paid`，后端在一个事务里通过、记账、改成已打款。「待打款」只剩以前分两步批过的，只能打款、不能驳回。驳回必填理由（用户可见），也是长按。提现被拒两端都叫「已驳回」（按钮「驳回」、理由「驳回理由」），与注销时「驳回提现」同一说法。
- 佣金规则合成一张表单（`CommissionSettings.tsx`，`levels-model.ts` 的 `settingsToForm` / `buildSettingsConfig`）：返佣比例、冻结期、计佣范围、三级分销开关与三级比例、开放提现开关、最低提现、提现方式，一次 `POST v1/commission/config` 发全部 10 个字段。三级之和与开启全 0 的错误都挂 `distribution_l1`；提现方式开关两种状态都至少选一种（关着时留着的方式在重新开放时直接生效）。关闭提现 = 佣金解冻即自动转入余额。文件名 `levels-model.ts` 不要和组件文件只差大小写。
- 单独佣金设置（`CommissionOverrides.tsx`，放在规则设置页签表单下面）：按邮箱设，比例或范围留空 = 跟全局，再保存整行覆盖；增删都不带幂等键。
- 打 USDT 提现的款：流水号填链上交易哈希（前端只看形状），实付 USDT 数量可选、十进制字符串；面板不发起链上转账，文案不要暗示会自动打款。
- 设计稿没画、但不在删除清单里的现有能力保留：单独佣金设置、提现方式、「导出当前筛选」、使用记录按模板筛选。
- 礼品卡（av4）：页头「新建」（模板）在三个子视图都显示；模板是 `RowList`（面额块 + 名称与类型标签 + 一行说明 + 生成卡码 / 暂停恢复）；批次、卡码、使用记录都是 ui `Table`，批次第二行写建批时间与建批人邮箱（`created_by_email`）；批次列表与某一批的卡码分两屏（`batches/<批次 id>`，有「全部批次」返回），未导出的在两屏都能一次性导出；批次与卡码表尾同优惠券（一页「共 N 批 / 张」，多页 `<Pager inline>`）；照样稿 `.h-m` 把次要列设 `hideOnMobile`。
- 分销（`screens/reseller/`，侧栏「分销」）：
  - 「分销商」：列为分销商（品牌名接在邮箱下一行）、卖出、收益、折扣、每天上限、后台备注；卖出与收益都是累计在上、本月在下（`memberSold` / `memberIncome`：份数 = 开通 + 续费，收益 = 付款 − 销毁退回，没卖过的写「—」），点整行的弹窗（`ResellerDetail.tsx`）先看销售：收益大数字（近 7 天 / 本月 / 累计）、开通与续费的占比条、近 30 天每天付款的柱图（两端共用 `components/ui/day-bars.tsx`），店铺资料折在最后（xiaobai 12-27：一行行的数字没有让人看下去的欲望）；折扣与上限都是值在上、来源在下（`memberDiscount` / `memberDailyLimit`：「专属」「统一」），专属比统一更优惠的来源写「专属，比统一更优惠」，不另上颜色。TG 群、自定义线路、简介、介绍在弹窗的「店铺资料」里看，没填的不列。
  - 折扣比统一更优惠时的再次确认（用户 12-01 定）：提醒占折扣框下面固定的两行、标题换成问句，弹窗不变高；「确认」和「保存」在同一个位置，所以双击的第二下不算（`e.detail < 2`）。通过申请的弹窗同样。查订阅编号的结果浮在搜索框下面，不推表格。
  - 「申请审核」：默认只列待审核；状态标签只在「全部」里写，与「通过」「驳回」同一列。点整行看申请全文（`ApplicationDetail`），待审核的在弹窗里也能直接通过或驳回。
  - 行里的链接、按钮、菜单要拦住冒泡，不触发整行的详情。
