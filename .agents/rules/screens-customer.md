---
globs:
  - "panel/frontend/src/customer/screens/**"
---

# 用户端页面通用约定

- 页面只改自己目录，不动 `customer/screens/index.ts` 的 `SCREENS` 登记表；内容列、页标题、Logo 由 Shell 按 `customer/pages.ts` 画，页面只管内容区。外观按 `design-spec.md`：重做的页面用新的一套组件，没重做的继续用 `customer/kit`（`customer-kit.md`）。
- 页面列表（`pages.ts` 的 `PAGES`）：我的套餐 `#/subs`、选购 `#/plans`、确认 `#/checkout`、订单 `#/orders`、钱包 `#/wallet`、邀请返利 `#/referral`、分销中心 `#/reseller`（后台开了分销 `reseller.enabled` 才在侧栏与「我的」页给入口，外框按 `queries.ts` 的 `useResellerEntry` 过滤；还不是分销商时是申请，是分销商时是总览、批量开、按链接续费、列表与先预估再长按销毁，另有「礼品卡」标签：开卡、按张取卡密与复制下载、长按退款、开卡记录，规则见 `module-reseller-gift.md`）、工单支持 `#/tickets`、消息 `#/messages`、帮助中心 `#/help`、账号安全 `#/account`、我的 `#/me`（只在手机有：资料卡、订单 / 消息 / 工单三格、邀请横幅、帮助中心、账号安全、外观、退出登录；桌面落回我的套餐）。没有「概览」页（10-16 设计稿删），公告横条与待支付提醒在我的套餐页。
- 走不下去的提示页（「这一份现在不能这样操作」「这单没有付成」「暂时没有可买的时长」这类：用户想办的事在这里断了，又不是接口报错）旁边放 `shell/ReportNotice` 的 `<ReportNotice kind="页面.情形[.细分]" />`：显示时报一次「用户碰壁」，每小时报错分组按天看哪个代号新冒出或变多（prod-ops「用户碰壁」；12-10 续费页把能续的订阅判成不能续，服务端全是 200，只有这条看得见）。代号小写、点分 2～4 段、别处已用的不重名；同一个提示分得出是哪种操作就带上（`checkout.sub_gone.renew`）。接口回 4xx 后显示的提示不用放：访问日志已经按路由与错误码记了。
- 确认页去付款页、去完成页，付款页去完成页都是替换跳转（`navigate(…, { replace: true })`），确认页不留在历史里：返回回到进确认页之前的那页，不会回到能再付一次或被待付单拦下的确认页。外框的「‹ 返回」按每条历史记录 state 上的 `pandoraSteps`（离进应用那一条几步；新记录加一、替换沿用、后退读回）判断上一条还在不在应用里，为 0 才去页面给的落点（守卫 `tests/ui/runtime.spec.ts`「直接打开确认页下单…」）。子页直接打开时外框先按地址给标题与返回（`pages.ts` 的 `subPageHead`），和各页 `usePageHead` 的第一个值保持一致。
- 页面之间的约定地址（改任何一个都要同步两端）：
  - 我的套餐：`#/subs`（每份一张卡）、`#/subs/<一份>/detail`（节点与每天用量）、`#/subs/<一份>/traffic`（流量不够：重置与换更大套餐）、`#/subs/<一份>/change`（换个套餐）、`#/subs/<一份>/rotated?old=<旧尾号>`（换新链接之后）、`#/subs/new[?c=<一份>]`（再买一份；我的套餐「更多」里的入口带上当前选中的那份，「只是自己多一台设备？」说它，没带或它不在用时说第一份在用的，`subs/logic.ts` 的 `deviceTipSub`）
  - 选购：`#/plans`；`?kind=one_time` 一次性标签、`?kind=node` 独立节点标签（缺省按时间；只有一类时不显示标签、忽略它；独立节点只在 `GET v1/me/node-shop` 有商品时才算一类）
  - 确认：`#/checkout?renew=<一份>[&from=plans]`、`?change=<一份>&plan=<套餐>`、`?new=<套餐>`、`?stack=<一份>`（一次性同款叠加）、`?reset=<一份>`（流量重置）、`?node=<独立节点商品>`（买或续独立节点，`checkout/NodeConfirm.tsx`）；`?plan=<套餐>`：没有份时就是新买，有份时先按落点接口选放到哪里（`checkout/Landing.tsx`，不预选，只有一个可选项且没有置灰项才直接跳），`?change-plan=<套餐>` 同 `?plan=`；都可带 `&price=` 预选买多久。没有流量包地址 `?pack=`、`?tab=packs` 与「另买一份」模式 `?mode=new`（10-16 设计稿删）
  - 付款：`#/checkout/pay/<订单>?m=<provider:method>&<完成页上下文>`；完成：`#/checkout/done/<订单>?k=renew|change|new|stack|reset|node&sub=&was=&old=&refund=&waived=&revive=&stack=<叠加的字节>&until=<节点用到哪天>`（收银台回跳也回这里，上下文全在地址里）
  - 钱包：`#/wallet`；兑换卡 `#/wallet/redeem`（钱包页上的两步弹层，关掉回 `#/wallet`）；兑换结果 `#/wallet/redeem/done`（直接打开、没有结果时当作 `#/wallet/redeem`）
  - `#/orders/<订单 id>`：订单页展开该行；`?paid=1` 是订单页与钱包支付弹窗的收银台回跳（`common/PayFlow.tsx` 的 `payReturnUrl`），弹支付确认
  - `#/messages?tab=announcements`：消息页公告标签
  - `#/tickets/new?order=<订单 id>`：新建工单预填关联订单；`#/tickets/<id>`、`#/help/<slug>`
- 页头只有标题，没有副标题（10-16 设计稿）：标题默认取 `pages.ts` 的 `PAGES`（页面键 → 标题字符串）；子页经 `customer/head.tsx` 的 `usePageHead(标题, 返回落点)` 覆盖标题并给「‹ 返回」（应用内有上一页就退回，直接打开的地址退到落点）
- 叫法：店里卖的叫「套餐」，买下的叫「订阅」，「一份」只作量词；地址叫「链接」或「订阅链接」，客户端叫「App」，导入叫「添加」，周期说「买多久」。分销中心用「重置链接」。禁词和例外范围以 `panel/frontend/tests/mock-customer-wording.test.ts` 为准；引用第三方 App 含禁词的按钮名时，每篇第一次出现补半句我们的叫法。
- 页面数据只经 `common/` 与外框 `customer/queries.ts` 的查询取，同一接口同一查询键；外框 schema 不够用时在 `queries.ts` 里写全，外框经 `select` 取自己的部分（订阅列表、佣金概况即如此），不另起查询键。
- `common/` 只放多个用户端页面共用的东西；只有一个页面用的放回该页面目录，后台也要用的提升到 `core/` 或 `ui/`，不让后台引用 `customer/screens/common`。
- schema 按 Go 实际编码写严：无 omitempty 的字段必填（指针 / 可空列 nullable），只有 omitempty 的字段可选；页面对缺席做降级，而不是放宽 schema。实时失效只靠查询的 `meta.topics`。
- 邀请返利页：`GET v1/me/invite` 的 `single_use` 为真（后台「邀请码永不失效」关闭，个人码用一次就失效、后端随即补一个新码）时，邀请链接下面写「每个邀请码只能邀请 1 人…」（`referral/logic.ts` 的 `inviteUsage`），邀请码区多一行说明；站点关闭注册时那句优先。
- 邀请返利页的佣金记录（`referral/logic.ts` 的 `commissionRecords`）：状态集合与 Go 一致——条目 `pending` / `available` / `voided`，提现 `requested` / `approved` / `rejected` / `paid`（`queries.ts` 的 `commissionSchema` 收窄，假后端同步）。待复核的条目（`under_review`）写「审核中」，不写已过的冻结日期；普通冻结条目冻结期已过、每小时的解冻任务还没跑到时写「即将解冻」；提现被拒写「已驳回」（与后台同一说法）。USDT 提现已打款时 `tx_hash` 非空：记录行显示缩写哈希、复制按钮，形状对时再给公开区块浏览器链接（Tronscan / Etherscan / BscScan，只是 `<a href>`，不加 CSP 来源）；非 USDT 不显示流水号。复制失败时页面上只有缩写，提示引导去区块浏览器看完整哈希。
- 各页面的 schema 被 `panel/frontend/tests/mock-customer*.test.ts` 与 `tests/smoke/` 引用核对，改 schema 要一起跑、一起改。
- 购买路径（我的套餐、选购、确认与付款、完成页、订单、钱包与兑换卡）的页面文字或结构改了，同改 `panel/frontend/tests/browser`（按角色与可见文字选元素、按页面文字断言，见 `frontend-browser-e2e.md`），否则要等 CI 的浏览器步骤红了才发现。
- 日期显示统一按站点时区（`core/format.ts` 的 `formatDate` 第二个参数），与用量柱同一口径；拿不到时才退回浏览器本地时区。时区从 `customer/queries.ts` 的 `useSiteTimeZone()` 取（`v1/site-config` 的 `timezone`，没有订阅的分销商、挂靠客户也有）；已经拿着按日用量的组件用它回的 `timezone`，两个值相同。
- 幂等键从 `common/intent.ts` 取（转出 `core/intent`）：一次用户意图一把、按请求指纹复用，成功或 4xx 业务拒绝后丢弃，断网与 5xx 保留；没挂幂等中间件的接口不带键。
- 整个系统只有人民币：金额一律 `formatMoney(minor)` 单参，页面不读任何 `currency` 字段；支付方式：余额、易支付，以及按站点币种建发票的 BTCPay Server、CoinPayments（用户在渠道收银台里选币付款，用户 10-14 定做加密货币支付；面板不直接收 USDT 转账）。易支付也可接 GMPay 这类链上 USDT 网关（方式代号 `usdt.<链>`）：发起支付回 GET 跳转到网关收银台，另带 Go 的 `display`（页内付款信息，omitempty），用户端不读它（11-30 定不在页内显示），整页跳到网关收银台付：付款面板不给我们的二维码（钱包扫收银台网址没用），只有「打开收银台」，按钮上方一直写着「付多少 USDT 以收银台上的为准」和到账数量的提醒（`PayPanel.tsx` 的 `isOnChainMethod`）。
