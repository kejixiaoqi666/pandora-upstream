---
globs:
  - "panel/frontend/src/customer/screens/tickets/**"
  - "panel/frontend/src/customer/screens/help/**"
  - "panel/frontend/src/customer/screens/messages/**"
  - "panel/frontend/src/customer/screens/referral/**"
---

# 用户端 · 工单、帮助、消息与邀请返利

外观（10-16 起）按样稿 `dev/prototype/customer-v5.html` 的 `#p-ref` `#p-tickets` `#p-msgs` `#p-help` 用 `customer/kit` 拼；功能与口径照下面各条。

工单：
- 宽屏左列表（300 宽，「＋ 提交新工单」、列表卡）右会话，整块正好占满视口剩下的高度、页面本身不滚（12-05：`index.tsx` 的 `useViewportVars` 量出起点 `--tk-top`，放得下时 `html:has(.tk)` 锁滚动；列表与对话各在框里滚，滚到底只用 `scrollTop`，不用会连页面一起滚的 `scrollIntoView`）；手机列表与会话分两屏（`data-view`）；手机打开某张工单或新建时铺满整屏（微信式，12-04）：按 `visualViewport` 定位（`--vv-top` / `--vv-h`，键盘弹起时输入框贴着键盘），底下页面锁住不滚；顶栏「‹」加单行标题、下一行状态 · 分类（· 关联订单），右侧撤回 / 问题已解决，中间对话自己滚、停在底部的随对话区变矮仍停在底部，输入框贴底，底部导航藏起（会话与新建的 `article` 带 `data-immersive`，外壳 `.app:has([data-immersive])` 藏 tabbar；列表页顺带渲染的第一张、宽屏空列表顺带的新建表单不带）。列表行：状态、`last_reply_at`（今天时分 / 今年月-日，`listTime`）、标题。12-05 按「去掉行不行」删了：帮助中心入口（侧栏已有）、列表行的分类与单号行、会话页头的单号、客服头像、自己消息上的「我」、气泡上的日期（日期分隔线已有，只写时分）、新建页的说明句、订单提示、「最多 10 张」与字数计数（超了有报错）。
- 会话底部二选一：`reply_blocked` 的一句话「等客服回复后可继续发送」；回复框（textarea：Enter 发送、Shift+Enter 换行、组字回车不算；占位「回复客服…」，已解决时「回复客服即重新打开…」）。已解决不再另画结尾条（页头状态标签已说，12-05）。「客服已回复」用 brand 色标签。
- 工单页按「用户端规范 · 最少样式版」收拢（12-05，见 `customer-kit.md`，守卫 `customerStyled` 已登记 `screens/tickets`）：字号只有 `--fs-body`（列表标题、气泡、会话与新建标题，标题加粗）与 `--fs-body-sm`（时间、日期分隔、系统消息、标签、字段名）；字重只用 `--fw-regular` / `--fw-semibold`；灰字只用 `--text-2`；绿色只给能点的（关联订单链接、选中的分类胶囊 `--brand` 实底、「+」与「相册」悬停）。不能点的不用绿：我的气泡是 `--surface-3` 实底、客服气泡白底细边，靠左右区分；列表选中行 `--surface-3` 底加 `--text` 色左竖线；对话区纯 `--surface`，无点阵底纹、无渐变。「添加图片」用 kit `Btn tone="soft" size="sm"`（`FilePick` 的 children 拿到 open 自己画按钮），「+」与「相册 / 拍照」是图标钮与选图格、分类是 radio 胶囊；返回用 kit 的 `chev` 图标水平翻转。
- 后台开了「须等客服回复」时以详情的 `reply_blocked` 为准换掉回复框（不在前端从消息推算）；`auto_closed` 显示「已自动关闭」。
- 按钮可见条件：撤回要未关闭且客服没回复过（与后端一致）；「问题已解决」照设计稿要未关闭且客服回复过（后端未关闭即可关，前端更严，两个按钮互斥）；回复只要未关闭（resolved 仍可回复、会重开）；`closed` 靠 `closed_reason` 分「已撤回」与「已关闭」。
- 新建、回复、关闭幂等（一次意图一把键）；撤回不幂等、请求体必须带 `{}`。撤回与关闭都先 ConfirmModal（关闭不可逆，设计稿没有确认框，按规则补上）。
- 图片（12-03）：新建工单用「添加图片」（手机上系统给相册与拍照）；回复框是微信式：没内容时只有「+」，打字或加图后才出「发送」，点「+」展开一行「相册 / 拍照」（拍照只在 `(pointer: coarse)` 的触屏给，`capture="environment"`），选完、聚焦输入框、再点「+」或 Esc 收起；两处都能粘贴、拖入。选中即上传（建单前走暂存 `v1/support/attachments`，回复走 `…/tickets/:id/attachments`），发送时随 `attachment_ids` 带上；待发图与张数上限复用 `ui/ImageDrafts`。回复带图时正文可以为空，建单正文仍要 ≥ 10 字。加图即在本机压小（12-04，`ui/image-compress.ts`，客户端与后台共用），只为省上传的流量和时间：先走 `ui/image-squoosh.worker.ts`——解码、摆正 EXIF 方向、缩放用浏览器原生（createImageBitmap + OffscreenCanvas 高质量缩放），编码用 Google Squoosh 的 libwebp（jSquash 的 wasm，method 2）出 WebP：照片质量 80、截图 86 加 sharp YUV，一次编到底，超了按体积估算一步缩到位，最多编 3 次。多张排队逐张压，单张 20 s 超时就结束 worker；worker 起不来或超时退回 `ui/image-canvas.ts`（Canvas，PNG 先试 PNG 再改 JPEG），两条都不行就原样传。尺寸与面板同口径（短边 ≤ 2000、长边 ≤ 10000，长截图保住宽度），体积 ≤ 1.5 MB；压完变小才显示 −N%。上传 multipart 只带 `file`。面板不信任浏览器给的字节（12-05 用户定）：`internal/pkg/imagesafe` 照旧解码、摆正、缩放并重新编码（不透明出 JPEG、带透明出 PNG），缩略图也由面板出，只存面板自己编出的字节，用户上传的位流不落库、不下发给后台浏览器；原图上限照旧 10 MB，解码并发闸照旧。页面 CSP 不放宽：wasm 只在 worker 里编译（worker 响应不带 CSP），webapp 给 `.wasm` 回 application/wasm。消息里的图经带令牌的下载接口取回转 `data:` URL（`useTicketImage`），缩略图一排（最窄 72，长截图居中裁剪）、点开 `Sheet` 看原图。
- 客服按 D-F-2 统一显示「客服」不显示姓名；正文按后端要求 ≥ 10 字（报错照设计稿「请填写标题」「至少写 10 个字，客服才好判断」）；页头副标题不承诺「10 分钟内首次响应」（后端 SLA 普通 12 小时）；回车发送时输入法组字的回车不算。

帮助中心：
- 宽屏左列（带放大镜的搜索框 + 一张目录卡：置顶一行「节点不对？在 App 里更新」，下面按分类分组，组间只靠留白）右文章卡；手机两屏（`data-view`），目录同一张卡、行尾带 ›，文章顶上「‹ 全部文章」只在手机显示。搜不到或还没有文章时目录卡里给一句话与「提交工单」。文章卡与指南卡各自是页面上唯一的 `<article>`，指南里 h3 只有 App 名（浏览器测试 `customer-links.spec.ts` C8c 靠它）。12-05 xiaobai 定「做减法、少套框、同一件事只说一遍」：目录底部的「没找到答案？直接问客服」、文章上方的分类与更新日期（分类已是目录组名）、指南的「内置指南」小字与开头那段说明都删了，不要加回。
- 知识库只做中文：平台、语言、客户端版本与「这篇文章有帮助吗」10-21 前后端连库删了，列表与正文只带 `kind` / `q`，不要加回。文章与指南文末同一行文字链接「仍未解决？提交工单 ›」（`UpdateGuide.tsx` 的 `StillStuck`）。
- 正文是纯文本 / Markdown 源码，只认「## 」行作小标题、空行分段，全部渲染成文本节点，不用 innerHTML。
- 内置一篇「在 App 里点一次更新」（不是后台文章）：`#/help?update=<ios|android|mac|windows>`，走查询参数不占文章 slug；目录最上面置顶一行「节点不对？在 App 里更新 ›」，链到这台设备（`thisDevice()`）那一篇，指南页里用设备标签切换（手机上折行，四个都露出）；配置名是哪个、找不到按钮怎么办各是一行带图标的小注，App 之间只靠留白分段。内容在 `common/app-update.ts` 的 `APP_UPDATE`，`common/clients.ts` 推荐的每个 App 一段：在哪个页面、点哪个按钮、看到什么算成功，末尾给「删掉再添加一次」的退路；中文界面按钮带禁用词的写英文界面的名字。给 `clients.ts` 加 App 要同时加一段（守卫 `common.test.ts`「clients.ts 推荐的每个 App 都有一段」）
- 搜索交给后端 `q`（要匹配正文，列表拿不到正文）。

消息：
- 通知（12-05 为「好找」改版）：上方一排筛选（`ui/FilterTabs`，不画框）：「全部」（不带数）「未读 N」恒在，类别按 code 前缀分 订单 / 工单 / 套餐（`subscription.` `quota.` `traffic.`）/ 安全 / 其他，只列有通知的、只有一类时不列（`noticeFilters`、`noticeKind`）；按浏览器本地日历日分「今天 / 昨天 / 近 7 天 / 更早」（`groupByDay`，`sent_at` 为 null 归更早）；先列 20 条，其余点「再看 N 条」。时间写「N 分钟前 / N 小时前 / N 天前」，一周以外月-日（`noticeTime`）；图标按 code（`notificationIcon`，不认识的用铃铛）。正文只留一行（完整内容在悬停提示里）。未读：底色、粗标题、圆点。已读且没有去处的一条不可点。「全部已读」是文字按钮；「通知」标签上不再标未读数（侧栏与「未读」筛选已有）。空状态只有一句标题。
- 公告：置顶 brandSolid 标签在前，等级 critical 重要 / warning 注意 / notice 提示 / info 无标签（后台叫「普通」，两边叫法一致）；置顶与等级只靠标签说一次，不叠左侧色条与底色（12-05）；正文完整显示（pre-line，不截断）。
- 新站内信没有 SSE：外框铃铛 60 秒轮询 `['customer','notifications','unread']`（limit=1），消息页用 `['customer','notifications','list']`，写操作失效整个 `['customer','notifications']` 前缀让角标同步。

邀请返利：
- 页面自上而下：邀请卡（站点名 · 邀请、大号比例 + 一句话、三步、链接与两个复制按钮、用量说明、三格统计）、佣金卡（可用佣金大号数字、冻结说明、「转入余额」「申请提现」）、我的邀请码、佣金记录 / 邀请记录切换（Segmented，邀请记录带 `summary.invitees` 计数）。
- 「转入余额」与「申请提现」都开弹层：转入余额是大号金额 + 「转入后不能再提现」+ 再想想 / 转入余额，失败留在弹层里报错；申请提现是金额（带「全部 ¥x」）、最低额说明、收到哪里（多于一种方式才给单选）、收款账号、按钮写明金额。提现锁住（在途、不足最低额、没有开放方式）时「申请提现」禁用，原因写在佣金卡上；提现关闭时不画「申请提现」，佣金卡上写 `withdrawClosedHint`。
- 邀请链接是 `/?invite=<code>`，不能用 `/r/`（会撞 public 网关根下的订阅通配）。
- 邀请页列出全部个人邀请码（`InviteCodes.tsx`：状态、注册人数、访问量，active 在前），在后台设的上限内可再生成（`POST v1/me/invite/codes`，满了 409）；`invite` 仍是最早的有效码，邀请卡照旧用它。访问量按 IP 去重，只是参考。
- 可用佣金以账本为准（账本余额 − 在途提现），「转入余额」与「申请提现」用同一个数；后端同一时间只许一笔在途提现，`summary.withdrawing > 0` 或可用不足最低额时提现表单换成一句说明。
- 邀请卡标题按佣金概况的 `summary.direct_rate_bp`（直接邀请实得的万分比，多级分销时已乘第一级份额）与 `summary.scope` 写：照样稿大号「N%」加一句「好友每次付款，你都拿这么多佣金」，first_order 写「好友首单付款，你拿这么多佣金」，费率 0 只写「邀请好友注册」（`headlineParts`）（佣金按订单总额计）；邀请码有上限时写「这个邀请码已有 X 人注册，还能再邀请 Y 人。」；`risk_flag` 不展示给邀请人；不承诺「1–3 个工作日」，写「审核通过后打款」。
- 提现方式只从 `summary.withdraw_methods` 里选（目录与文案在 `src/core/withdraw-methods.ts`），USDT 地址前端只看形状、校验和以后端为准；只有人民币（10-16），页面不读 `currency` / `site_currency`：`withdraw_enabled` 为 false 时整段提现换成 `withdrawClosedHint` 的说明（解冻后自动转余额；关闭前已可提现的部分要自己点「转入余额」）。
- 佣金记录照设计稿：佣金条目标题「好友付款返佣」+ 灰色订单号，日期后附好友打码邮箱；`level` > 1 是下级好友的单，标题「第 N 级好友付款返佣」、不带邮箱（后端不给上级看下线邮箱，`from` 为空）；状态 可用 / 冻结至某日 / 已结算 / 已冲销 / 已驳回 / 已作废；转入余额「已完成」；提现标题「提现」+ 方式。设计稿里条目后的「套餐名 + 时长」后端没有，不显示。「付费好友」`paid_invitees` 只算第 1 级，和「邀请注册」同口径；`orders` 是条目数，含第 2、3 级。
