# 面板前端

接口形状与后端行为以 Go 代码为准（`panel/internal/module/*/handler` 的路由与 DTO），前端只经 `src/core/api.ts` 发请求。入口、CSP 例外、依赖清单的细节在 `.agents/rules/frontend-build.md`，改到那几个文件时自动加载。

## CSP：违反了上线白屏

入口页 CSP 是 `script-src 'self'`、`style-src 'self'`（没有 unsafe-inline、unsafe-eval），取值是 `panel/internal/pkg/webapp/webapp.go` 的 `indexCSP`：

- `index.html` 不写内联 `<script>`、`<style>`、`style=""`（守卫 `tests/entries.test.ts`、`panel/web/app_test.go`）。
- 不用 CSS-in-JS、不在运行时注入 `<style>`；样式只写 `.css` 或 CSS Modules。运行时改样式走 CSSOM（`element.style`、React 的 `style` 属性），先例 `src/customer/appearance.ts`。
- 不引入要 `eval` / `new Function` 的库；zod 保持 `z.config({ jitless: true })`（`src/core/api.ts`）。
- 资源不内联成 `data:`（`assetsInlineLimit: 0`），字体随包自带，样式不引外部来源。
- 不引入 UI 组件库，加运行时依赖要用户同意（清单在 `frontend-build.md`）。

## 地址一律相对

后台挂在反向代理的高熵前缀后面：Vite `base` 保持 `'./'`；请求路径只写 `v1/...`（`resolveApiUrl` 拒绝别的写法）；页面地址只用 hash 路由（用户端根下的订阅通配 `/:prefix/:token` 会撞上两段式路径）。

## 机器守的规矩

- 只在开发期存在的东西不进产物：showcase 的 mode 在 build 时被拒，`dev/` 假后端只在 serve 时挂上（守卫 `tests/theme-boot.test.ts`）。
- 死代码由 knip 守（`npm run lint`，配置 `knip.jsonc`）。新入口（vite mode、node 直接跑的脚本、被 spawn 的文件）要加进 `entry`；误报写进忽略项并注明理由。
- `tests/layout.test.ts` 守文件大小（`src/` 500 行，测试、story、`dev/` 800 行）、命名与摆放，规矩见 `docs/style/frontend.md` 第 1、3 节；已经不合的登记在 `tests/layout-pending.json`，只许变少（改好后用 `LAYOUT_UPDATE_PENDING=1 npx vitest run tests/layout.test.ts` 重写）。
- `eslint.config.js` 的 `no-restricted-imports` 守依赖方向：core → ui → shell → 两端，两端互不 import，页面只经 `kit/index.ts` 引套件。

## UI 改动怎么做

命令在 run-pandora skill「假后端」一节。

- **小改**（间距、文案、样式、单个组件）：直接改，开假后端（`amp orb services ensure`）把预览地址发给用户，用户可以用页面上的浮动批注提意见。改完用 `ui-shots.sh` 截受影响的状态；改共享组件、令牌、全局样式的，再用冻结时钟（`PANDORA_MOCK_NOW`）跑改前改后的 `ui-diff.sh` 查波及哪些页面。
- **大改**（布局、交互流程、重做页面）：先截现状，按现有令牌与组件做 2–3 个可交互 HTML 原型放在 `dev/prototype/`，经 `.amp/services.yaml` 的 `prototype` 服务发预览地址（不发 artifact 的 visual，它不随文件更新），附截图让用户比方向。拍板后用真实组件落地，最后走 flow-walk、ux-review 与前端检查（verify skill）。
- 验证：`make frontend-check` 跑 lint、typecheck、vitest 和两次构建；`make frontend-embed` 把产物同步进 `panel/web/{admin,customer}`，由 `panel/web/app_test.go` 对真实产物裁决。
