---
globs:
  - "panel/frontend/src/*/index.html"
  - "panel/frontend/vite.config.ts"
  - "panel/frontend/package.json"
  - "panel/frontend/src/core/theme-boot.js"
  - "panel/frontend/src/core/boot-guard.js"
  - "panel/frontend/src/ui/Captcha.tsx"
  - "panel/frontend/src/ui/image-squoosh.worker.ts"
  - "panel/frontend/src/customer/home.ts"
  - "panel/frontend/src/customer/home.css"
  - "panel/frontend/src/customer/screens/subs/probe.ts"
  - "panel/frontend/src/customer/import/**"
  - "panel/frontend/src/customer/redeem/**"
  - "panel/frontend/src/customer/shop/**"
  - "panel/frontend/dev/import-page.ts"
  - "panel/internal/pkg/webapp/**"
  - "panel/internal/app/customer_csp.go"
---

# 面板前端：入口、CSP 例外与依赖清单

基本约束（不内联、不 eval、不内联成 `data:`）在 `panel/frontend/AGENTS.md`，这里是只和入口、构建、几个例外文件有关的细节。

## 入口与首帧脚本

- 首帧前必须执行的脚本只能做成外链经典脚本，照 `src/core/theme-boot.js` 加 `vite.config.ts` 的 `bootScripts` 插件；要老浏览器也能解析的（启动哨兵 `src/core/boot-guard.js`）只写 ES5，插件构建时用 acorn 按 ES5 解析、不压缩。
- 产物要带新的资源类型时，`panel/internal/pkg/webapp/webapp.go` 的 `contentTypes` 与 `indexCSP` 一起改。wasm 只许在 Web Worker 里编译（worker 响应不带 CSP），入口页 CSP 不加 `'wasm-unsafe-eval'`，只登记 `.wasm` 的 MIME；现有唯一一处是 `src/ui/image-squoosh.worker.ts`。

## 用户端首页片段

服务端在入口页 `#root` 前输出的 HTML（`panel/internal/pkg/webapp/home.go`），同样不许内联脚本、样式和事件属性（守卫 `home_test.go`）。样式只写在 `src/customer/home.css`（服务端拿不到 CSS Modules 的类名，片段里用 Tailwind 工具类和自写的 `ph-` 前缀类）。显隐只经 `<html data-home="off">`：`theme-boot.js` 首帧前按登录标志（`pandora-customer-session`）、hash 与邀请码先打，`customer/App.tsx` 挂载后按 `customer/home.ts` 再定。调样式用 `PANDORA_DEV_HOME=1` 的假后端，不起真面板。

## CSP 的两个例外

- **人机验证**是唯一的第三方来源（`src/ui/Captcha.tsx` 按需加外链脚本）。后台开了人机验证时，只给用户端入口页按所选那一家追加固定来源（reCAPTCHA 只到 `/recaptcha/` 路径，Turnstile 是 `https://challenges.cloudflare.com`），来源表和出处在 `panel/internal/app/customer_csp.go`；没开时只比 `indexCSP` 多 `frame-src 'self'`，后台入口页永远不追加。前端不改 CSP、不引别的第三方来源。
- **订阅域名探测**在面板下发的同源探测页（`/v1/sub-probe/frame`）里做，用户端只开隐藏 iframe（`src/customer/screens/subs/probe.ts`），所以用户端入口页 frame-src 固定带 `'self'`。订阅域名只进探测页按请求生成的 CSP，不进入口页 CSP（会对匿名访客公开），也不为探测加 connect-src。

## 订阅导入页（第三个构建）

`src/customer/import/` 用 `vite build --mode import` 单独构建，开发期在用户端 vite 的 `/import/import.html?s=<场景>` 看（夹具 `dev/import-page.ts`）。它在订阅域名上下发、引不到 `/assets/`，所以脚本和样式内联（带 `__NONCE__` 占位，面板按请求换成 nonce）、图标内联成 data:，入口 CSP 那几条不适用。只直接引组件文件（`ui/Segmented`、`kit/Btn` 等），`ui/index.ts` 会连带出 worker 让构建失败。界面守卫带着它，场景在 `tests/ui/pages.ts` 的 `IMPORT_SCENES`。

分销礼品卡兑换页 `src/customer/redeem/` 是第四个构建，同一套做法（`vite build --mode redeem`，vite.config.ts 的 `singlePageConfig` 与 `inlineSinglePage` 两页共用），开发期看 `/redeem/redeem.html`，没有数据占位；界面守卫经 `openRedeem` 带着它的首屏；配色和长相见 `design-spec-blue.md`。分销商分站页 `src/customer/shop/` 是第五个，同一套（`vite build --mode shop`，产物 `shop.html`），开发期看 `/shop/shop.html?s=k3f9q2xa`；配色和长相见 `design-spec-blue.md`。

## 依赖清单

加依赖不用问，条件在 `panel/frontend/AGENTS.md`「CSP」。现有的几类：数据（react、react-dom、@tanstack/react-query、zod）；设计系统（`tailwindcss` 与 `@tailwindcss/vite` 全站启用，`@base-ui/react`、`class-variance-authority`、`clsx`、`tailwind-merge`、`tw-animate-css`，见 `design-spec.md` 第 2 节）；动效 `motion`（整套可用）；图标 Hugeicons Pro（`@hugeicons/react`、`@hugeicons-pro/core-stroke-rounded`，构建时打进产物）；`@jsquash/webp`（工单图片压缩，只在 worker 里用）。

- Pro 包走私有源 `npm.collectui.pro`，令牌 `HUGEICONS_NPM_TOKEN`：CI 只在装依赖那一步经 `NODE_AUTH_TOKEN` 传；orb 里是同名项目 secret，`~/.npmrc` 只写变量引用。
- 版本全部精确锁定，不写 `^` 或 `~`；装依赖只走 `npm ci`。
- typescript 停在 6.0.x（typescript-eslint 8 的 peer 要求 `<6.1.0`）。
