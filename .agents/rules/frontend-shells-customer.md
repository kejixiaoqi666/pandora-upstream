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
  - 内容列所有页面统一 960 宽（xiaobai 12-25 定：换页时左右边缘不动），页面不再给整页内容另设更窄的宽度；页标题 h1 在列里（`HIDDEN_TITLE_PAGES` 只给读屏）；标题行右侧插槽 `PageHeadAside`；换页整列重挂载触发 rise 进场
  - 角落提醒（`Notices.tsx`）：待支付单在前、critical 公告在后，叠成一摞小卡片；桌面在侧栏账户按钮上方，手机是标签栏上方、和它同宽的一条 44px 单行细条（细则见 screens-customer-support.md「提醒」；页面底部多留 170）；订单页、确认页与沉浸页不显示。「还有 N 条」展开全部；× 收成「N 条提醒」胶囊（sessionStorage，来了新的一条自动摊开）；公告可单条关（localStorage），待支付单不能单条关
  - 《安全使用协议》（`TermsGate.tsx`，条文写在文件里）：`GET v1/me` 的 `terms_accepted_at` 为 null 时，`Shell` 不挂外框、整页换成协议页，点「我已阅读并同意」调 `POST v1/me/terms`（服务端记 `users.terms_accepted_at`，已有的不覆盖）后进外框；「不同意，退出登录」退出。新注册的和迁移前的老账号都是 null，各同意一次。`App.tsx` 登录后就取 `v1/me`，外框分包到了多半已经知道要不要挡；`v1/me` 还没回来时照常挂外框，已同意的人不多等。守卫：浏览器用例 S3 与 `purchase.ts` 的 `registerBuyer`（页面注册后先同意再进外框、刷新后不再出现），identity `TestPGAcceptTerms`
  - `#/me` 只在手机有：`resolvePage(path, { desktop })` 在 `matchMedia('(min-width: 960px)')` 为真时把它落回 `#/subs`（窗口拉宽同样跳回）；`#/overview` 按未知页面落回 `#/subs`
- 首页与登录入口：服务端在入口页 `#root` 前给了首页片段（`home.ts` 的 `hasServerHome`，模板在 `panel/internal/pkg/webapp/home.go`）时，确定未登录（`useSession()` 为 signed-out；恢复中、暂时连不上都不露首页）、地址没有页面（`''` / `#` / `#/`）、不是邀请链接或快捷 / 邮件登录 → `#root` 不渲染、露出首页；`#/login`、`#/register`（`entry-links.ts` 的 `LOGIN_PATH`、`REGISTER_PATH`、`authTabFromPath`）进登录页对应页签（`AuthPage` 按页签做 key 重挂）；其余地址未登录照旧是登录页；退出登录（含令牌失效被清）时地址是空地址才 `navigate('/login')`，停在别的页面地址上不动（重新登录后回到原页）。显隐只经 `<html data-home="off">`（`home.ts` 的 `setHomeHidden`，`core/theme-boot.js` 首帧前先按登录标志 / hash / 邀请码打一次），样式在全局的 `home.css`。没有片段（vite dev、首页开关关着）时空地址直接是登录页
- 外来链接不能用两段式路径（public 网关根下有订阅通配）
  - 邀请链接用 `/?invite=CODE`，渲染前就取走
  - 快捷登录链接用 `#/quick-login/<token>`，加载时即消费并抹掉
  - 邮件登录链接用 `#/mail-login/<token>`（`entry-links.ts` 的 `mailLoginTokenFromHash`），同样加载即消费并抹掉，失败落到登录页「用邮件链接登录」子页并显示原因；带 `?invite=` 打开用户端时上报一次邀请访问（`POST v1/invite/visit`，失败忽略）
  - 登录页读公开的 `v1/signup-config`：`mail_link_login` 为 true 才在登录按钮下给「用邮件链接登录」入口；`captcha` 非空时注册第 1 步、找回第 1 步、邮件登录第 1 步渲染人机验证（`Captcha.tsx` 按需加载第三方脚本，不写内联脚本），`email_suffixes` 非空时注册的邮箱框不列名单，只在输入 @ 后补全（至多五条）、输完说支不支持，名单点「看看支持哪些」才在浮层里给（xiaobai 12-24 点名改的，不要改回常驻列出；判断在 `email-suffix.ts`，与后端 `checkEmailPolicy` 同口径）
  - 生成与识别的格式只写在 `entry-links.ts` 一处
- 登录页（12-24 重做，Tailwind，共用小件在 `auth-ui.tsx`）：站点名与标语、白卡片、公告（公告晚到，所以在卡片下面，来了不推表单）；页脚只在注册关着时写「注册已关闭」；卡片里登录 / 注册两个页签（`v1/site-config` 的 `registration_mode` 为 closed 时注册页签整个藏掉、原处换成标题「登录」，带邀请码打开也落到登录）；邀请码只有 invite_only 必填，open 模式下收成「有邀请码？」、点了才出输入框，带着邀请码来的直接显示（12-24 重做时协调线程放行，不是 xiaobai 本人定的），填了无效码的 403 落在邀请码框（只认第 1 步 start 回的 403；不要邮箱验证时一步注册的 complete 回 403，不论邮箱注册过没有都写同一句「没能注册。用这个邮箱注册过的话请直接登录…」，不透露邮箱是否注册过）；「用邮件链接登录」「用其他设备登录」是登录按钮下两个安静的入口，找回密码从「忘记密码？」进，三者都是带返回的子页，登录框里输过的邮箱带过去；后台关邮箱验证时注册只有一步
  - 首屏只带登录表单与邮件登录；注册、找回、其他设备登录、两步验证都是 `AuthPage.tsx` 里按需加载的分包（注册与找回挂好后就预取）。Base UI 的 Autocomplete、OTPField 只在这些分包里，别静态引进 `AuthPage.tsx`（首屏上限 `panel/web/app_test.go`）
  - 报错不挪表单（xiaobai 12-24 交代排查的）：每个字段下面固定占一行（`auth-ui.tsx` 的 `LINE`），报错、提示都写在这一行里；不属于某个字段的错误写在主按钮下面。守卫在 `tests/ui/steady.spec.ts`
  - 六位验证码用 `CodeField.tsx`（一格一位，粘贴自动分格）：注册与找回填满后光标到密码框，两步验证填满就提交，错了清空重输。新密码用 `PasswordRules.tsx` 边输边勾，规则只来自 `core/password.ts`
  - 找回密码重设成功后在这台设备上直接登录，不用再输一遍：前端拿新密码走一次 `v1/auth/login`（与注册后自动登录共用 `auth-requests.ts` 的 `signInAfterSet`），不让重设接口发会话，所以失败次数、人机验证、两步验证都照常；其他设备照旧全部登出。没登上时回登录页，写「密码已重设，……」和要做什么
  - 注册第 2 步没有幂等键：账号建好、回包丢了时，再提交只会回 403「注册已过期」，重新获取也收不到验证码（已注册的邮箱不发）。所以 `RegisterForm.tsx` 记下没等到答复的邮箱，之后同一邮箱的 403 改用手上的密码登录一次；没登上就回登录页说「可能已经注册成功」。守卫 `tests/browser/customer-session.spec.ts` 的 S3
  - 注册、找回后的自动登录还没回来，用户就换页签、返回或后退：取消这次登录（`auth-ui.tsx` 的 `useLeaveSignal`），否则他转头登录另一个账号后，晚到的响应会把令牌和 cookie 换回前一个账号。守卫同文件的 S4
  - 用邮件链接、快捷登录链接打开时，接口回来前画外框剪影（`BootSkeleton`），不留白
- 快捷登录只收已登录设备在账号安全页生成的链接或令牌（保留规则 1，与设计稿不同）
- 站内行为记录（`track/`，规则 `module-behavior.md`）：`main.tsx` 落地时按需加载 `track/start.ts`，它自己听地址与登录状态记页面访问，页面与外框不用调它。改了页面地址的约定（`pages.ts`、`App.tsx` 的登录前分支、确认页 `logic.ts`）要同步 `track/page.ts`
- 两步验证登录：口令登录与邮件链接登录对开了两步验证的账号只回第二步的凭证（`core/second-factor.ts`），登录页卡片里只画第二步（`SecondFactorForm.tsx`，拿到凭证才懒加载）：动态码或恢复码，`POST v1/auth/login/second-factor`；422 落在输入框，401（凭证 5 分钟过期、试满 5 次、两步之间改了密码）退回并带原因。口令登录退回登录表单（邮箱保留）；邮件链接的 token 在第一步已用掉、凭证只在本页内存里，401 时落到「用邮件链接登录」子页提示重新获取，刷新页面同样要重新要链接。`App.tsx` 的 `UrlLoginState` 用 `factor` 阶段把邮件链接换到的凭证交给 `AuthPage` 的 `challenge`
- 外观：生效主题的颜色经 CSSOM 写到 `<html>`，不注入 `<style>`
- 站点名取 `GET v1/appearance` 的顶层 `site_name`（系统设置 `site.name`），不读主题 branding；标语才取生效主题（主题没有 Logo；外框的 Logo 是站点名加绿点）。服务端下发入口页时已把站点名写进 `<title>`，`useAppearanceTheme` 接口回来后照样同步 `document.title`
  - 键的白名单是 `styles/design-tokens.ts` 的 `COLOR_TOKENS`
  - 深色模式的品牌色不存主题、由浅色品牌色现算（`styles/brand-palette.ts`）
- 外框与页面共用同一个查询键的读接口，schema 必须是全字段，各处经 `select` 取自己要的部分
  - 涉及 `queries.ts` 的 `SUBSCRIPTIONS_KEY`、`COMMISSION_KEY`、`PENDING_ORDERS_KEY`（`v1/orders?status=pending_payment`，侧栏订单计数与角落提醒 `Notices.tsx` 共用）、`['customer','me']`、`['customer','balance']`
  - 页面不要另开键，也不要收窄这些 schema
- 多条订阅时，主订阅取 `pickPrimary`：生效订阅里 `current_period_end` 最晚的那条。账户菜单与「我的」页的套餐 chip、选购页都按它
- 未读数没有 SSE 推送，按契约 60 秒轮询一次 `limit=1`
- 用户端外框的手机布局都在 959 以下（`*.module.css` 里现有 960 与 640 两个断点）
