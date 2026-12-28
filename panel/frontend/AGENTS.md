# 面板前端

接口形状与后端行为以 Go 代码为准（`panel/internal/module/*/handler` 的路由与 DTO），前端只经 `src/core/api.ts` 发请求。入口、CSP 例外、依赖清单的细节在 `.agents/rules/frontend-build.md`，改到那几个文件时自动加载。

## CSP：违反了上线白屏

入口页 CSP 是 `script-src 'self'`、`style-src 'self'`（没有 unsafe-inline、unsafe-eval），取值是 `panel/internal/pkg/webapp/webapp.go` 的 `indexCSP`：

- `index.html` 不写内联 `<script>`、`<style>`、`style=""`（守卫 `tests/entries.test.ts`、`panel/web/app_test.go`）。
- 不用 CSS-in-JS、不在运行时注入 `<style>`；样式只写 `.css` 或 CSS Modules。运行时改样式走 CSSOM（`element.style`、React 的 `style` 属性），先例 `src/customer/appearance.ts`。
- 不引入要 `eval` / `new Function` 的库；zod 保持 `z.config({ jitless: true })`（`src/core/api.ts`）。
- 资源不内联成 `data:`（`assetsInlineLimit: 0`），字体随包自带，样式不引外部来源。
- 加依赖不用问（xiaobai 12-24 定：UI 原语、动效、图表、shadcn 区块都可以装），版本精确锁定；过不了上面几条的不装。Base UI 的组件要在 `CSPProvider disableStyleElements` 里（两端的根上已包）；新装的库第一次用时，对真实产物跑 `panel/web/app_test.go` 并在浏览器控制台确认没有 CSP 报错。

## 地址一律相对

后台挂在反向代理的高熵前缀后面：Vite `base` 保持 `'./'`；请求路径只写 `v1/...`（`resolveApiUrl` 拒绝别的写法）；页面地址只用 hash 路由（用户端根下的订阅通配 `/:prefix/:token` 会撞上两段式路径）。

## 机器守的规矩

- 只在开发期存在的东西不进产物：`dev/` 假后端只在 serve 时挂上，认不得的 mode 直接报错（守卫 `tests/theme-boot.test.ts`）。
- 死代码由 knip 守（`npm run lint`，配置 `knip.jsonc`）。新入口（vite mode、node 直接跑的脚本、被 spawn 的文件）要加进 `entry`；误报写进忽略项并注明理由。
- `tests/layout.test.ts` 守文件大小（`src/` 500 行，测试、story、`dev/` 800 行）、命名与摆放，规矩见 `docs/style/frontend.md` 第 1、3 节；已经不合的登记在 `tests/layout-pending.json`，只许变少（改好后用 `LAYOUT_UPDATE_PENDING=1 npx vitest run tests/layout.test.ts` 重写）。
- `eslint.config.js` 的 `no-restricted-imports` 守依赖方向：core → ui → shell → 两端，两端互不 import，页面只经 `kit/index.ts` 引套件。

## UI 改动怎么做

命令在 run-pandora skill「假后端」一节。

设计系统（技术栈、怎么装现成设计、颜色、新旧两套写法、动效）在 `.agents/rules/design-spec.md`，改页面前读它。

- 先截现状，再照 finding-design-resources skill 找参考、装进来改；直接用真实组件做，不必先做 HTML 原型。开假后端（`amp orb services ensure`）把点开就登录好、直达那一页的预览链接（run-pandora skill「给用户一条登录好的预览链接」）和改前改后截图发给用户，用户可以用页面上的浮动批注提意见。方向拿不准时做两个版本让用户挑。
- 改完用 `ui-shots.sh` 截受影响的状态（浅色、深色、375 与 1280）自己看过；改共享组件、令牌、全局样式的，再用冻结时钟（`PANDORA_MOCK_NOW`）跑改前改后的 `ui-diff.sh` 查波及哪些页面。
- 重做页面或流程的，最后走 flow-walk、ux-review 与前端检查（verify skill）。
- 交付：改到本目录 `*.md` 以外文件的提交，先在草稿 PR 上过 CI 再推 `dev`（verify skill「从工作分支到 dev」）。
- 验证：`make frontend-check` 跑 lint、typecheck、vitest 和两次构建；`make frontend-embed` 把产物同步进 `panel/web/{admin,customer}`，由 `panel/web/app_test.go` 对真实产物裁决。
