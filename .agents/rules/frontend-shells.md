---
globs:
  - "panel/frontend/src/admin/*"
  - "panel/frontend/src/customer/*"
---

# 面板前端：后台与用户端的外框

本文件只放两端同口径的（首屏分包、常驻弹窗）。各端外框拆在下面两份，改到那一端的顶层文件时自动加载，也可以直接打开：

| 文件 | 管什么 |
| --- | --- |
| `frontend-shells-admin.md` | 后台外框：写失败处理、权限、侧栏与页头布局、导航徽标、三种外框模式、⌘K、实时事件、站点名、空闲退出、两步验证弹窗 |
| `frontend-shells-customer.md` | 用户端外框：桌面与手机布局、角落提醒、首页与登录入口、外来链接、登录页、两步验证登录、外观、共用查询键 |

## 两端共用

- 首屏分包（后台与用户端同口径）：两边 `App.tsx` 都不静态 import `Shell`，经各自的 `ShellLoader.tsx` 懒加载。它是 `shell/ShellLoader.tsx` 的 `createShellLoader(load, 文案)` 的薄封装：整页边界，分包取不到时提示刷新（`shell/chunk-error.ts` 判定）；`main.tsx` 有登录标志（`tokens.hasSessionHint()`）时调 `preloadShell()` 预取。外框的「改写成规范地址」effect 改写前先核对 `window.location.hash`：这次渲染的地址已过时就不改，免得外框晚挂上时拿旧地址把刚跳的新地址盖掉
  - 登录前就会加载的文件直接 import 具体组件文件（`../ui/Toast`、`../ui/Button`、`./kit/Btn`），不经 `../ui`、`./kit` 汇总出口。页面照旧从汇总出口 import
    - 后台：`main.tsx`、`App.tsx`、`LoginPage.tsx`、`ShellLoader.tsx`、`site-name.ts`。不 import `screens/**` 与 `site.ts`（它带内容页 schema）
    - 用户端：`main.tsx`、`App.tsx`、`AuthPage.tsx`、`MailLinkLogin.tsx`、`PasswordReset.tsx`、`SiteBrand.tsx`、`Captcha.tsx`、`queries.ts`、`appearance.ts`、`entry-links.ts`、`home.ts`
    - 两边共用：`shell/runtime.tsx`、`shell/ShellLoader.tsx`
  - 守卫：`panel/web/app_test.go` 的 `TestEmbeddedEntryFirstScreenBudget`。它对嵌入的真实产物，把 index.html 里 script、modulepreload、stylesheet 引用的文件大小加起来，与 `firstScreenBudget` 比
    - 两边 JS 的大头都是 react-dom、zod、query-core 底座
    - 超预算先查是不是有模块被静态 import 进了登录路径，不要直接调高预算
- 两个常驻弹窗由 `App.tsx` 挂在外框之外，两边入口共用（`shell/`，控制器在 `createAppRuntime` 里建）：`InterceptedDialog` 接住边缘防护（Cloudflare 质询、WAF、nginx 限速）拦下的请求，给刷新、退出、关掉三条路；`ChallengeDialog` 接住防御中心要求的人机验证，通过后 `POST v1/guard/challenge`，api 客户端重放被拦的请求
