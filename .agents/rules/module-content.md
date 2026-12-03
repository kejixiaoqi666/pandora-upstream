---
globs:
  - "panel/internal/module/content/**"
---

# 知识库内容模块（content）

- 正文只当纯文本 / Markdown 源存储与下发，后端与用户端都不渲染成可信 HTML，所以这里不是 XSS 边界；不要引入服务端 HTML 渲染或放行 HTML。
- 用户端可见性（状态、可见范围、限定套餐）只在 `panel/internal/module/content/service/customer.go` 的 `visible` 一处判定，列表与详情共用。知识库只做中文：平台、语言、客户端版本与「这篇有帮助吗」反馈 10-21 前后端连库删了（迁移 00062），不要加回。
- 占位变量与「有效订阅可见」区块只在用户端读单篇（`GetVisible`）时按当前用户在服务端渲染（`render.go` 的 `RenderBody`），库里存的是原文，后台与列表看到的也是原文：
  - 变量照 Xboard 名字（`{{siteUrl}}` 取 settings 的 `SiteURL`，即主域名，经 `Site` 端口，没有渲染缓存），白名单只有 `{{siteName}}`、`{{siteUrl}}`、`{{subscribeUrl}}`、`{{urlEncodeSubscribeUrl}}`、`{{safeBase64SubscribeUrl}}`，别的 `{{…}}` 原样保留；订阅链接经 `SubscribeLinks` 端口（app 适配 subscription 的 `MyLinks`，多份生效订阅取凭据最新那份），正文里没有订阅变量时不去取。
  - `<!--access start-->…<!--access end-->` 区块：没有生效订阅时整块换成 `AccessDeniedNotice`；起始标记没闭合时到文末都算区块（宁可多藏）。
  - 列表搜索：SQL 先按原文粗筛；没有在用套餐的用户再取正文、用 `SearchHit` 剔掉区块（连内容，切分与渲染同一个 `processAccessBlocks`）复核，搜不到区块里的字；列表照旧不返回正文。
- 每次保存是一个新版本（同一 slug 版本号递增，乐观锁 `ExpectedLatestVersion`）；发布时只归档「同一受众」（限定套餐与可见性都相同）里已发布的旧版本，受众不同的旧版本照常可见。
- 删内容页（C2，`service/delete.go`，`DELETE /content-pages/:id`、预检 `GET /content-pages/:id/delete-preview`，id 是这篇任一版本的 id）：没有表引用内容页，同一 slug 的全部版本一起物理删除，删后用户端帮助中心立刻没有、slug 可以重新用；预检只读，返回 slug、最新标题、版本数与其中已发布的数；真删时回包与审计的版本数取 DELETE 实际删掉的行数（锁住之后才插进来的新版本也算上）。删了没有「已删除」列表，删除人与时间以审计 `content.deleted` 为准。
