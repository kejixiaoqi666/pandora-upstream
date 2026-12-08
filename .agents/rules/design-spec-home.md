---
globs:
  - "panel/frontend/src/customer/home*"
  - "panel/frontend/src/customer/index.html"
  - "panel/internal/pkg/webapp/home*"
---

# 设计规范 · SEO 首页例外

两端共用的规则与守卫在 `design-spec.md`。

## SEO 首页例外（xiaobai 12-07 定）

SEO 首页（服务端在入口页 `#root` 前输出的片段，`#ph-home`，模板 `panel/internal/pkg/webapp/home_render.go`，样式 `src/customer/home.css`）是对外的营销页，单独一套写法；本文件第 1–10 节的令牌、字号档、间距刻度不管它。理由：营销页要大字、大留白和动效，套用产品页的密度令牌会显得普通；Shadcnblocks、21st 的区块可以直接搬。规范仍只有这一份，首页不另写规范文档。

- **Tailwind / shadcn 只准用在首页**：类名只写在 `home_render.go` 的模板里，样式只写在 `home.css`（Tailwind 只扫这一个模板，不引全局 preflight，重置只作用在 `#ph-home` 里，主题用 `theme(inline)` 不往 `:root` 写变量）；首页自写的类统一 `ph-` 前缀。依赖只有构建期的 `tailwindcss` 与 `@tailwindcss/vite`，只给用户端构建挂插件，不进运行时依赖。
- **颜色变量只在首页内生效**：shadcn 的 `--background`、`--primary` 等定义在 `#ph-home` 上；品牌色不写死，`--primary`、`--primary-foreground`、`--ring` 与 `bg-brand` 只引用 `--brand`、`--on-brand`、`--brand-mark`（后台主题色经 `appearance.ts` 写进这几个令牌，深浅主题各一组），底色、文字、边框保持 shadcn 的中性灰。品牌名只经模板的 `{{.SiteName}}`（系统设置的站点名），不写任何具体名字。
- **用户端其他页面与后台不许引 Tailwind**：不写 Tailwind 类名（含 `ph-` 首页专用类），CSS 里不写 `@apply`、`@theme` 等指令与 `--tw-*`，不引 `tailwindcss`、`tailwind-merge`、`class-variance-authority`、`@radix-ui/*` 等配套库。理由：`home.css` 随用户端入口全局加载，Tailwind 工具类是全局类且带 `!important`，别处写同名类就会被它改样式；页面照样只用第 1–10 节与 CSS Modules。
- **首页不改用户端的令牌和全局样式**：`home.css` 编译后，除 Tailwind 工具类本身外每条规则都限在 `#ph-home` 或 `ph-` 类上；`#ph-home` 以外只允许声明 `--tw-*`，`@keyframes` 用 `ph-` 前缀。
- 守卫：`tests/home-scope.test.ts`（见 `design-spec.md` 第 11 节）。首页的 CSP、无脚本、显隐规矩见 `panel/frontend/AGENTS.md` 与 `panel-web.md`。
