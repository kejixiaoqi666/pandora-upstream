---
globs:
  - "panel/frontend/src/admin/screens/billing/**"
  - "panel/frontend/src/admin/screens/payment/**"
---

# 后台 · 订单

- 保留规则 6：页签「待处理到账」（代码里仍叫 late / arrears，后端叫挂账 suspense）——订单取消后才到账、续费或变更时订阅已结束、超额扣款，是平台欠用户的钱；「转入余额」是贷记。不要改回「欠费 / 催缴」的语义。界面文案一律写「待处理到账」，不写「挂账」。
  - 默认只看待处理（`lateFilterOf` / `lateFilterQuery`：地址不带 `s` 即待处理，「全部」写 `s=all`）；右上「待处理合计」只用接口的 `pending_amount`（只有人民币，一个数）。设计稿的「N 笔 · 最久 N 天」没有接口，不做。
  - 没有单独的状态列：待处理的行末是「转入余额」「渠道已退款」，处理完的在同一列写原因与时间，状态标签只在「全部」里出现（同提现）。批量条的主操作是「转入余额」。
- 收入调整（`AdjustTab.tsx`）：页头「登记调整」开一个弹窗，填完长按「按住登记」，没有第二个确认框；金额框下随填随写「收入增加 / 减少 ¥x」（`adjustEffect`），用来看出正负号填反。登记后只能冲销。
- 支付渠道列表（`ProvidersTab.tsx`，参考 Airwallex 的支付方式列表：一行一个渠道，状态独立成列）：列为渠道（名称、只标例外的状态标签 `providerTag`〔已完全停用、未配置凭据、缺 Webhook 密钥，至多一个〕、副行 `providerNote`〔类型、与常见值不同的最低付款、手续费、最近回调〕）/ 收款方式（`RouteStatus.tsx`：每种方式一行「方式 状态」，要处理的排前面，至多两行、其余「还有 N 种」；点开看样本、分配权重、最近异常。状态颜色在 `providers.ts` 的 `health`；BTCPay、Coinbase 不分方式，后端给空串，写「全部方式」）/ 今日成交 / 成功率 / 收款角色（规则收在列名旁的 `HelpTip`，页面上不常驻说明）/ 收新单（这一列只有开关）/ 操作（「编辑」与「⋯」：上移、下移、测试连通、复制回调地址、完全停用，`providerRowEntries`，做不了的置灰并在右侧写原因）。手机上只留渠道、开关、「⋯」三列，方式、成交、角色收到渠道格里。
  - 开关只动 `accepting_new`（关 = 结账页不再显示、进行中的回调照常）；「完全停用」才动 `enabled`，都要过确认框（关开关的确认框叫「暂停收新单」，「停用」一词只留给完全停用；正文写明结账页最多 5 分钟内跟上）。系统内置的 `offline` 渠道只读，没有开关、编辑和菜单（`logic.ts` 的 `isOffline` / `toggleBody`）。可编辑的渠道点整行打开编辑；行内控件与它们的浮层包在 `InRow` 里，不触发整行点击。
  - 页头：「新建渠道」与次要按钮「回调地址」（`CallbackBaseDialog.tsx`，唯一配置回调前缀的地方）。
- 支付渠道的页面（`ProvidersTab.tsx`、`ProviderDialog.tsx`、`ProviderFields.tsx`、`CallbackBaseDialog.tsx`、`RouteStatus.tsx`、`ProviderCreated.tsx`）在 `screens/payment/`（侧栏「支付」模块），共用本目录的 `queries.ts`、`logic.ts` 与 `Billing.module.css`。
- 新建 / 编辑渠道（`ProviderDialog.tsx`）对易支付、BTCPay Server、CoinPayments 三类在线渠道（`isEditableProvider`、`PROVIDER_ADAPTERS`）：新建时先选类型（`switchAdapter` 换类型保留编码、最低额与手续费），只有易支付有下单 / 查询路径与支付方式；凭据位的标签随类型（`credentialLabels`：商户号与密钥 / Store ID 与 API Key / Client ID 与 Client Secret），BTCPay 另有只写不读的 Webhook 密钥（列表只有 `has_webhook_secret`），CoinPayments 的地址可留空（后端用官方地址）。类型相关的说明在 `ProviderFields.tsx` 的 `CredentialNote`。表单只露名称、编码、地址、凭据；有默认值的（支付类型、手续费、最低付款、通知域名、路径、内网地址）收在「更多设置」里，收起时写一行现状（`moreSummary`），里面有错自动展开（`hasMoreError`）。新建成功后接着走收尾一步（`ProviderCreated.tsx`）：复制回调地址（`callbackSetup` 写明要不要去对方后台填：易支付、CoinPayments 下单时自动带，BTCPay、Coinbase 要填）、测试连通、「开始收款」（同列表开关，直接打开收新单）；「先不收款」关掉也行。code 与类型建后不可改（PUT 请求体不带这两个键）；「最低付款额（元）」写进渠道 config 的 `min_amount`（分，范围 0.01–1000 元，默认 1.00，`parseMinAmount`），低于它的在线支付不发起，线下收款与赠送不受限，列表副行里也写出来；留空 = 请求体不带 `min_amount`（后端：编辑保留原值、新建按 ¥1.00），前端从不发 0，说明文字随新建 / 编辑写「留空按默认」/「留空表示不改」（`minAmountHint`）；密钥与 Webhook 密钥只写不读，编辑留空 = 不改，输入框下写「已设置 · 末 4 位 · 何时由谁修改」（`secretLine`，读 `key_info` / `webhook_secret_info`）；「测试连通」两处：行上（有凭据的可编辑渠道，用已保存的值，结果走提示条）和编辑弹窗左下角（用表单里现在的值、含没保存的，结果写在表单里，改任一字段清掉），文案由 `providerTestText` 出：通了写耗时，没通写原因，渠道原话放后面；新建的渠道是「已启用、暂停收新单」，打开收单才进结账页。后台改动在用户端结账页最多 5 分钟后生效（各网关的渠道缓存），写在保存与启用的提示条里。
  - 编辑时「测试连通」的结果写在表单末尾一直占着的那一行，测完弹窗不变高。守卫：`tests/ui/steady.spec.ts`「弹窗里切换选项、测试连通后不变高」。
- 用户手续费（00042）：每个在线渠道「固定（元）+ 比例（%）」，请求体 `fee_fixed` 是分、`fee_percent` 是字符串（`parseFeeFixed` / `parseFeePercent`），两项都 0 = 不收；列表副行写「加收 x% + ¥y」（`feeLabel`）。订单详情的支付记录在金额后写「含手续费 ¥x」（`surcharge_amount`）。
- 回调地址：渠道行「⋯ › 复制回调地址」复制该渠道的 `notify_url`；页头「回调地址」弹窗（`CallbackBaseDialog.tsx`，`GET/PUT v1/payment-settings`，PUT 不带幂等键）读写前缀，留空用站点地址。
- 订单详情右栏的「取消原因」：系统写的代码经 `cancelReasonLabel` 翻成中文（`account_deleted` =「账号已注销」，注销账号时一并取消的待付单；`user_cancelled` =「用户自己取消」；超时不写取消原因）；管理员取消时填的原因原样显示。后端加了新的系统原因代码，这里同步加。
- 订单状态的颜色与叫法只在 `order-view.ts`：`orderStatusView(o, now)` 给订单页用，刚下的「待支付」蓝，过了 `STALE_ORDER_SECONDS`（1800 秒，与侧栏徽标、「超时未支付」筛选同一阈值）写「超时未支付」橙，已支付绿，已取消、超时取消灰。支付记录的状态在 `logic.ts`（`INTENT_VIEW` / `PAYMENT_VIEW`），同一套颜色。
- 订单列表：页头经 kit `PageActions` 放「人工开单」与「更多」（菜单里是购买限制、客户端识别、迁移前订单）；类型是文字不是标签，人工单接「· 人工」，一行里只有状态带颜色；表尾左「共 N 条」、右 `<Pager inline>`；手机（≤639）只留订单号（下面带「用户 · 内容」）与金额（下面带状态标签）两列。待处理到账手机收起账龄、行末两个按钮上下叠，收入调整收起生效日（挪到登记人后面）。
- 订单详情是整页（`OrderPage.tsx`，kit `DetailPage`，参考 Shopify 的订单详情；地址 `/billing/orders/<id>`，外框 `DETAIL_ROUTES` 登记了 `billing:orders`；返回「订单」带回列表原来的查询串 `s`/`q`/`o`/`user_id`；工单里点关联订单时放进抽屉，不给 `back`、单栏）。页头：订单号 + 复制、状态标签、副行 `orderMeta`（来源 · 多久前），右侧「取消订单」与「标记已支付」。主栏：金额（`orderAmountFacts`：买了什么 + 金额打头，优惠、余额抵扣、实收大于 0 才写，应付压在最后、最大）、支付记录（`RowList`，没到账时下面有「向渠道查单」）。右栏：`orderBasicFacts`（用户链接、类型、渠道、来源、开单原因、取消原因）与 `orderTimeFacts`（下单、支付截止〔`deadlineLeft`「还剩 N 分钟」〕、支付、开通、取消、过期；最后更新与前面相同就不写）。
- 订单的两个写操作都在 `OrderActions.tsx`，列表行末「⋯」与详情页头共用，各一个弹窗、长按确认：「取消订单」（`CancelDialog`）不填原因（后台只放必填的原因框），用户订单详情写「已由管理员取消」；「标记已支付」（`MarkPaidDialog`）凭证号与收款说明填在同一个框里，正文 `markPaidEffect` 写收了多少、会发生什么，没填好时长按不提交、标出哪项。订单列表、详情、动作三个文件用 `Orders.module.css`，不 import `Billing.module.css`。
- 渠道列写到具体支付方式：后端列表行与详情给 `method`（成功那笔收款的方式，没有为 null），支付尝试也给 `method`；`channelLabel` / `payChannel` 写成「渠道名 · 方式中文名」（`methodLabel`：alipay 支付宝、wxpay 微信支付、offline 线下收款，不认识的原样显示；线下与没有方式时只写渠道名）。
- 「独立节点」页签（用户 12-01 定：订单页签列所有订单，独立节点分栏单独看）：`billing` 模块第二个页签 `nodes`，同一个 `OrdersTab`（`tab="nodes"`）固定按 `kind=node` 查、地址不写 `k`、「筛选」里没有类型、不画页头按钮（人工开单、更多），套餐列表头改「节点商品」；详情地址 `/billing/nodes/<id>`（`DETAIL_ROUTES` 登记了 `billing:nodes`），返回「独立节点订单」。「订单」页签照旧列全部订单（含节点购买单）。假后端 `KINDS` 与 Go `FilterKinds` 一致（含 `node`），种子有一张节点购买单。
- 订单列表页头「更多 › 购买限制」开 `PurchaseLimitsDialog.tsx`（读写 `v1/settings/purchase`，两个键整份提交，0 = 不限、0–50；前端校验 `logic.ts` 的 `purchaseLimitErrors` 与后端同文案；查询键挂在 `['admin','billing']` 前缀下）。弹窗里写明只管用户端自助下单，人工开单与礼品卡兑换不受限。
- 人工开单不提供「从余额扣除」（D-C-3），结算方式是分段单选（`ui` 的 `Segmented`，三项都看得见，不是下拉框），下面只写选中那种的后果（`manual-order.ts` 的 `SETTLEMENTS`）；选「线下已收款」时凭证号和「开单原因」排成一行，弹窗不变高（设计规范第 16 节）。
- 人工开单的落点由管理员选：选好用户、套餐、价格后调 `POST v1/orders/manual/preview`（只读，不带幂等键），服务端按 `purchase.Options` 给出选项与默认值，页面（`PlacementPicker.tsx`、`placement.ts`）只负责把每项的结果写成人话，不重算规则、不算钱。
  - 选项：续一期（订阅同款，生效中的按到期从早到晚，再接过期 30 天内的）、叠加（`stack`，一次性套餐同款，默认就是它：总流量加上、天数顺延）、恢复并改成 P、新开一份、换掉某份改成 P。每项写明到期日变化、剩余价值去向与链接是否变化。服务端给 `unavailable_reason` 的项灰着不能选，写出原因；唯一选项不可用时按钮写「这单开不了」。
  - 有入口上下文（从用户详情某份订阅点「给这份开单」，地址带 `&sub=<订阅 id>`）时预选入口那份；没有默认值时一个都不选，提交按钮灰着写「先选落点」；只有一个选项时不让选，直接写出结果。换掉生效中的订阅永远不是默认（服务端保证，页面不另行兜底）。
  - 提交带 `target: {kind, subscription_id?}`；换了用户、套餐或价格，点过的落点作废；409 或带 `fields.target` 的 422（落点已失效或没选）后重新取一遍选项。
  - preview 的 422 落到表单项上（`previewFailure`）：`fields.price_id` 落到「套餐与周期」，按钮写「先换一个价格」；`fields.entry_subscription_id` 时去掉入口重取、不预选，落点区写明原因。其余失败整块提示并给重试。
  - 待支付单低于站点最低付款额时服务端回 422 带 `fields.settlement`（billing.errManualBelowMinimum），随通用的 `useFailure` 落到「结算方式」上，并重取一次 preview。提交前的拦截全用 preview 给的数：顶层 `min_payment`（与报价、建单同一个 minPayment），每个落点的 `due`（按待用户支付开时的应付，换套餐已先抵）与 `below_minimum`（与建单同一个判定）；`manualBelowMinimum` 只把它写成「这单应付 ¥x，低于…¥y」，给「改用赠送」「改用线下已收款」两个按钮，提交按钮灰着写「低于最低付款额」。不读渠道列表自己算
  - 响应多 `proration_credit` / `balance_refund` 时即落成了换套餐，`manualCreatedToast` 按落点（`kind`）报续费、叠加、换套餐或新开，换套餐时带退回余额的金额。
  - 后端不替管理员挑落点，页面不写「自动续同款、自动换别的套餐」。
- 枚举只收库里的取值（`schemas.ts`）：订单 5 态（不做退款，没有退款态，支付记录也没有 refunds 与失败原因）、类型 8 种 new / renewal / upgrade / topup / traffic_reset / stack / node / boost（与 Go `FilterKinds` 一致；换套餐不论补差退差都是 upgrade；`traffic_reset` 是用户端买的流量重置；`node` 是独立节点的购买与续费；没有流量包 addon）、支付意图 requires_action / succeeded / cancelled / expired、收款只有 succeeded、挂账 suspense / applied；后端不回的键（organization_id、tax_amount、行的 product_id）不写进 schema。
- 取消订单、标记已支付的失败文案（凭证号重复、订阅已结束款项进挂账都回 409）是后端中文原文，经 `useFailure` 原样 Toast，不要按状态码改写。
- 会改用户余额或订阅的写（标记已支付、向渠道查单补记、人工开单、转入余额）成功后，除了 `useInvalidateBilling` 还要调 `users/queries.ts` 的 `useInvalidateUsers`。
- 「向渠道查单」只对发起过支付的待支付订单出现（`canQueryChannel`：`provider_code` 非空且非 offline）。
- 用户详情的「为其开单」（`users/tabs.tsx`）跳 `#/billing/orders?new=<用户 id>`，某份订阅的「给这份开单」再带 `&sub=<订阅 id>`；订单页靠 `?new=` 打开人工开单弹窗并预选用户。改这个参数要同步 `users/tabs.tsx`。
- 人工开单（落点、最低付款额、赠送 / 线下已收款）的页面文字或结构改了，同改 `panel/frontend/tests/browser/admin.spec.ts`（按角色与可见文字选元素、按页面文字断言，见 `frontend-browser-e2e.md`），否则要等 CI 的浏览器步骤红了才发现。
- 只有人民币：schema、页面、假后端都没有 `currency` / `currencies`，`formatMoney` 只传一个参数；收入调整不按币种筛。
- 订单详情的 `discount_amount` 是全部减免（券与赠送），没有会员折扣。
- 下单来源（`source` / `source_detail`，只作记录）：列表多一列「来源」（`orderSourceName` 短名，悬停 `orderSourceText` 全称，窄屏收起），「筛选」浮层里的 `ORDER_SOURCE_FILTERS` 写进地址 `so`（「全部来源」不带；类型同在浮层里，地址 `k`；从用户详情带来的 `user_id` 也是一枚已选标签「只看 …」）；详情右栏「来源」由 `sourceLabel` 出：人工单「人工开单 · 开单人」，分销单「分销 · 明细」，其余「用户端下单 · 网页 / 客户端 / 接口 · 明细」，记来源之前的旧单只写「用户端下单」。页头「更多 › 客户端识别」开 `ClientUARulesDialog.tsx`（`v1/settings/order-source`）：一行一条「名称=关键字」，前端校验 `parseClientUARules` 与后端同文案、按原文行号报，后端 422 按「第 N 条」报（`clientUARuleServerError`）。

