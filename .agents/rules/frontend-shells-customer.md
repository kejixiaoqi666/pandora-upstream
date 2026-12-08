---
globs:
  - "panel/frontend/src/customer/*"
---

# 面板前端外框 · 用户端

两端共用的（首屏分包、常驻弹窗）在 `frontend-shells.md`。

## 用户端（src/customer）

- 外框布局（样稿 v5，`Shell.tsx`；组件套件见 `customer-kit.md`）：
  - 桌面（≥ 960）：左侧固定窄导航 232 宽（Logo = 站点名 + 绿点；三组 `pages.ts` 的 `SIDE_GROUPS`：我的套餐 / 选购 / 钱包 ‖ 订单 / 邀请返利 ‖ 消息 / 工单支持 / 帮助中心 / 账号安全；当前项白底浮起；「订单」计数 = 待支付笔数 `usePendingOrderCount`，「消息」计数 = 未读数）。`<nav aria-label="主导航">` 与前三项的名字是浏览器测试的入口，不要改
  - 侧栏底部账户按钮（头像首字、名字、余额），点开在上方弹出账户菜单（`role="menu"`）：名字 + 当前套餐 chip + 邮箱、外观「浅色 / 深色」（`menuitemradio`）、退出登录（钱包、账号安全侧栏里已有，菜单里不放）；点外面、Esc、Tab、换页收起，方向键在项之间移动
  - 手机（≤ 959）：没有侧栏，内容列顶上只有 Logo；底部悬浮标签栏四项 `TAB_PAGES`（套餐 / 选购 / 钱包 / 我的），订单、邀请、消息、工单、帮助、账号安全都从「我的」页进，这些页上「我的」高亮（`tabOwner`）；「我的」上的小红点 = 有未读消息或待支付订单
  - 内容列 720 宽，`WIDE_PAGES` 1040；页标题 h1 在列里（`HIDDEN_TITLE_PAGES` 只给读屏）；标题行右侧插槽 `PageHeadAside`；换页整列重挂载触发 rise 进场
  - 角落提醒（`Notices.tsx`）：待支付单在前、critical 公告在后，叠成一摞小卡片；桌面在侧栏账户按钮上方，手机浮在标签栏上方右下角（页面底部多留 200）；订单页、确认页与沉浸页不显示。「还有 N 条」展开全部；× 收成「N 条提醒」胶囊（sessionStorage，来了新的一条自动摊开）；公告可单条关（localStorage），待支付单不能单条关
  - `#/me` 只在手机有：`resolvePage(path, { desktop })` 在 `matchMedia('(min-width: 960px)')` 为真时把它落回 `#/subs`（窗口拉宽同样跳回）；`#/overview` 按未知页面落回 `#/subs`
- 首页与登录入口：服务端在入口页 `#root` 前给了首页片段（`home.ts` 的 `hasServerHome`，模板在 `panel/internal/pkg/webapp/home.go`）时，确定未登录（`useSession()` 为 signed-out；恢复中、暂时连不上都不露首页）、地址没有页面（`''` / `#` / `#/`）、不是邀请链接或快捷 / 邮件登录 → `#root` 不渲染、露出首页；`#/login`、`#/register`（`entry-links.ts` 的 `LOGIN_PATH`、`REGISTER_PATH`、`authTabFromPath`）进登录页对应页签（`AuthPage` 按页签做 key 重挂）；其余地址未登录照旧是登录页；退出登录（含令牌失效被清）时地址是空地址才 `navigate('/login')`，停在别的页面地址上不动（重新登录后回到原页）。显隐只经 `<html data-home="off">`（`home.ts` 的 `setHomeHidden`，`core/theme-boot.js` 首帧前先按登录标志 / hash / 邀请码打一次），样式在全局的 `home.css`（Tailwind 只准用在首页，见 `design-spec-home.md`「SEO 首页例外」）。没有片段（vite dev、首页开关关着）时空地址直接是登录页
- 外来链接不能用两段式路径（public 网关根下有订阅通配）
  - 邀请链接用 `/?invite=CODE`，渲染前就取走
  - 快捷登录链接用 `#/quick-login/<token>`，加载时即消费并抹掉
  - 邮件登录链接用 `#/mail-login/<token>`（`entry-links.ts` 的 `mailLoginTokenFromHash`），同样加载即消费并抹掉，失败落到登录页「用邮件里的链接登录」子页并显示原因；带 `?invite=` 打开用户端时上报一次邀请访问（`POST v1/invite/visit`，失败忽略）
  - 登录页读公开的 `v1/signup-config`：`mail_link_login` 为 true 才在登录按钮下给「用邮件里的链接登录」入口；`captcha` 非空时注册第 1 步、找回第 1 步、邮件登录第 1 步渲染人机验证（`Captcha.tsx` 按需加载第三方脚本，不写内联脚本），`email_suffixes` 非空时邮箱框提示可用后缀
  - 生成与识别的格式只写在 `entry-links.ts` 一处
- 登录页（样稿 v5）：站点名与标语、公告、白卡片；页脚只在注册关着（「注册已关闭」）或要邀请码（「注册需要邀请码」）时出现，开放注册时不显示；卡片里登录 / 注册两个页签（`v1/site-config` 的 `registration_mode` 为 closed 时注册页签整个藏掉，带邀请码打开也落到登录）；邀请码只有 invite_only 必填，open 模式下填了无效码的 403 落在邀请码框；邮件链接登录、快捷登录是登录按钮下的次级入口，找回密码从「忘记密码？」进，三者都是带返回的子页；后台关邮箱验证时注册只有一步
- 快捷登录只收已登录设备在账号安全页生成的链接或令牌（保留规则 1，与设计稿不同）
- 两步验证登录：口令登录与邮件链接登录对开了两步验证的账号只回第二步的凭证（`core/second-factor.ts`），登录页卡片里只画第二步（`SecondFactorForm.tsx`，拿到凭证才懒加载）：动态码或恢复码，`POST v1/auth/login/second-factor`；422 落在输入框，401（凭证 5 分钟过期、试满 5 次、两步之间改了密码）退回并带原因。口令登录退回登录表单（邮箱保留）；邮件链接的 token 在第一步已用掉、凭证只在本页内存里，401 时落到「用邮件里的链接登录」子页提示重新获取，刷新页面同样要重新要链接。`App.tsx` 的 `UrlLoginState` 用 `factor` 阶段把邮件链接换到的凭证交给 `AuthPage` 的 `challenge`
- 外观：生效主题的颜色经 CSSOM 写到 `<html>`，不注入 `<style>`
- 站点名取 `GET v1/appearance` 的顶层 `site_name`（系统设置 `site.name`），不读主题 branding；标语才取生效主题（主题没有 Logo；外框的 Logo 是站点名加绿点）。服务端下发入口页时已把站点名写进 `<title>`，`useAppearanceTheme` 接口回来后照样同步 `document.title`
  - 键的白名单是 `styles/design-tokens.ts` 的 `COLOR_TOKENS`
  - 深色模式的品牌色不存主题、由浅色品牌色现算（`styles/brand-palette.ts`）
- 外框与页面共用同一个查询键的读接口，schema 必须是全字段，各处经 `select` 取自己要的部分
  - 涉及 `queries.ts` 的 `SUBSCRIPTIONS_KEY`、`COMMISSION_KEY`、`PENDING_ORDERS_KEY`（`v1/orders?status=pending_payment`，侧栏订单计数与角落提醒 `Notices.tsx` 共用）、`['customer','me']`、`['customer','balance']`
  - 页面不要另开键，也不要收窄这些 schema
- 多条订阅时，主订阅取 `pickPrimary`：生效订阅里 `current_period_end` 最晚的那条。账户菜单与「我的」页的套餐 chip、选购页都按它
- 未读数没有 SSE 推送，按契约 60 秒轮询一次 `limit=1`
- 用户端外框（`*.module.css`）只用 960 与 640 两个断点；外框的手机布局都在 959 以下
