import { expect, test } from '@playwright/test'
import { existsSync, mkdirSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { APPS, OUT, acked } from './env.ts'
import { openApp, screenshotVisits, slug, visit } from './pages.ts'

// ============================================================================
//  截图对比（两端，只浅色）：拦「改了共用组件（src/ui、src/shell、src/styles），另一端也跟着变了却没人发现」。
//  不提交 PNG：run.sh 先对 base 提交的假后端跑一遍 --update-snapshots=all 把快照写进 UI_SNAPSHOT_DIR，
//  再对 head 的假后端用同一份用例比。base 那边没有的页面（新加的）只记一笔，不算不同。
//  不同的页面写进 UI_OUT/changed-<端>.txt（job summary 用）；UI_ACK 含这一端时只记注释、留着差异图，不判红
// ============================================================================

test.skip(!process.env.UI_SNAPSHOT_DIR, '没设 UI_SNAPSHOT_DIR：只有 run.sh 带 base 提交时才截图对比')

for (const app of APPS) {
  test(`${app}：截图与 base 一致`, async ({ browser }, testInfo) => {
    const visits = screenshotVisits(app)
    const page = await openApp(browser, app, visits[0]!)
    const changed: string[] = []
    const reasons: string[] = []
    const fresh: string[] = []
    // base 那一遍（--update-snapshots=all）只写快照
    const writing = testInfo.config.updateSnapshots === 'all'
    for (const v of visits) {
      const ready = await visit(page, v)
      const name = `${app}-${slug(v.path)}-${v.width}.png`
      const label = `${v.path}（${v.width} 宽）`
      if (!ready)
        testInfo.annotations.push({
          type: 'warning',
          description: `${label} 15 秒内没就绪，照截`,
        })
      if (!writing && !existsSync(testInfo.snapshotPath(name, { kind: 'screenshot' }))) {
        fresh.push(label)
        continue
      }
      try {
        await expect(page).toHaveScreenshot(name, { fullPage: true })
      } catch (e) {
        // 差异图（expected / actual / diff）已由 toHaveScreenshot 挂在报告里
        // 取「N pixels … are different」「Expected an image 1280px by 900px, received …」那一句，没有就取第一行
        const lines = String(e).split('\n').map((l) => l.trim())
        const why = lines.find((l) => /pixels|received|Timeout/.test(l) && !l.startsWith('Error:')) ?? lines[0]
        changed.push(label)
        reasons.push(`${label}：${why}`)
        testInfo.annotations.push({
          type: 'changed',
          description: `${label}：${why}`,
        })
      }
    }
    if (writing) return
    mkdirSync(OUT, { recursive: true })
    writeFileSync(join(OUT, `changed-${app}.txt`), changed.map((l) => `${l}\n`).join(''))
    for (const l of fresh)
      testInfo.annotations.push({
        type: 'new',
        description: `${l}：base 上没有这一页的截图，不比`,
      })
    if (changed.length && acked(app)) {
      testInfo.annotations.push({
        type: 'acknowledged',
        description: `${app} 的改动已由提交尾注 UI-Changed 声明：${changed.length} 页不同，不判红`,
      })
      return
    }
    expect(changed, `${app} 有 ${changed.length} 页和 base 截图不同（差异图在报告里）。是有意的改动就在提交说明里加一行 \`UI-Changed: ${app}\`：\n${reasons.join('\n')}`).toEqual(
      [],
    )
  })
}
