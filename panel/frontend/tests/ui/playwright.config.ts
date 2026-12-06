import { defineConfig } from '@playwright/test'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { OUT, PORTS, baseURL, type App } from './env.ts'

// ============================================================================
//  界面守卫（两端都跑）：对假后端（vite --mode customer / admin，不要数据库）跑两件事：
//  - runtime：运行时检查，浏览器算出的间距、字号、字重在 .agents/rules/design-spec.md 的清单上；已知没收完的在 pending.json
//  - screens：截图对比，base 提交的服务先写一遍快照（--update-snapshots=all），head 的服务再比
//  两件事都覆盖每页首屏与 pages.ts 的打开状态（弹窗、菜单、下拉、展开）。
//  编排见同目录 run.sh；不判红、只出改前改后对照图（before / after / diff 加 index.md）的是 compare.sh。环境变量：
//    UI_ROOT          起 vite 的前端目录（缺省本目录上两级，即当前检出；截 base 时指向 base 的 worktree）
//    UI_OUT           报告、test-results 与改动清单的目录（缺省 /tmp/pandora-ui）
//    UI_SNAPSHOT_DIR  快照目录；不设时 screens 整个跳过
//    UI_ACK           含 customer / admin 时，该端的截图不同只记下、不判红（来自提交尾注 UI-Changed:）
//    UI_CUSTOMER_PORT / UI_ADMIN_PORT  两个假后端的端口（缺省 5291 / 5292，避开 orb 里常驻的 5181 / 5182）
// ============================================================================

const here = dirname(fileURLToPath(import.meta.url))
const root = resolve(process.env.UI_ROOT || join(here, '..', '..'))
const out = resolve(OUT)

/**
 * 假后端：冻结时钟，日志不进仓库的 .amp/in/dev.log；PANDORA_API 清掉，免得被代理到真面板。
 * --bypass-lock：vite 8 发现同一工程已有 dev 进程（orb 里常驻的 5181 / 5182，或 base 的 worktree 借用同一份 node_modules）就拒绝启动
 */
const server = (app: App) => ({
  command: `node_modules/.bin/vite --mode ${app} --host 127.0.0.1 --port ${PORTS[app]} --strictPort --bypass-lock`,
  cwd: root,
  url: baseURL(app),
  reuseExistingServer: false,
  timeout: 120_000,
  stdout: 'ignore' as const,
  stderr: 'pipe' as const,
  env: {
    PANDORA_MOCK_NOW: '2026-12-04T06:00:00Z',
    PANDORA_DEV_LOG: join(out, `dev-${app}.log`),
    PANDORA_API: '',
    PANDORA_DEV_HOME: '',
  },
})

export default defineConfig({
  testDir: '.',
  outputDir: join(out, 'test-results'),
  // 每端一个用例：同一端只登录一次（假后端每登一次就多一台「登录的设备」，截图会不一样）
  fullyParallel: false,
  workers: Number(process.env.UI_WORKERS || 2),
  retries: 0,
  forbidOnly: Boolean(process.env.CI),
  // 每端一个用例要走完全部页面与打开状态（每个状态重新载入一次），2 核机器上要几分钟
  timeout: 900_000,
  reporter: [['list'], ['html', { outputFolder: join(out, 'html'), open: 'never' }]],
  snapshotPathTemplate: join(resolve(process.env.UI_SNAPSHOT_DIR || join(out, 'snapshots')), '{arg}{ext}'),
  expect: {
    timeout: 10_000,
    toHaveScreenshot: {
      animations: 'disabled',
      caret: 'hide',
      scale: 'css',
      maxDiffPixels: 0,
    },
  },
  use: {
    browserName: 'chromium',
    trace: 'off',
    actionTimeout: 15_000,
    navigationTimeout: 30_000,
  },
  projects: [
    { name: 'runtime', testMatch: 'runtime.spec.ts' },
    { name: 'screens', testMatch: 'screens.spec.ts' },
  ],
  webServer: [server('customer'), server('admin')],
})
