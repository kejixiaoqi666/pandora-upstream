import { expect, test, type Browser, type Page } from '@playwright/test'
import { existsSync, mkdirSync, writeFileSync } from 'node:fs'
import { basename, join } from 'node:path'
import { APPS, OUT, acked, type App } from './env.ts'
import { hasRedeem, IMPORT_SCENES, IMPORT_WIDTHS, openApp, openImport, openRedeem, openState, openStates, screenshotVisits, scrollOverlayToEnd, slug, visit, type Visit } from './pages.ts'

// ============================================================================
//  截图对比（两端，只浅色）：拦「改了共用组件（src/ui、src/shell、src/styles），另一端也跟着变了却没人发现」。
//  不提交 PNG：run.sh 先对 base 提交的假后端跑一遍 --update-snapshots=all 把快照写进 UI_SNAPSHOT_DIR，
//  再对 head 的假后端用同一份用例比。比的是每页首屏（整页）与点开以后的状态（pages.ts 的 openStates：弹窗、菜单、下拉、展开）。
//  截图名 <端>-<页面或状态>-<宽度>.png。base 那边没有的（新加的）只记一笔，不算不同；base 能打开、head 打不开的算不同。
//  不同的写进 UI_OUT/changed-<端>-<pages|states>.txt（job summary 用）；UI_ACK 含这一端时只记注释、留着差异图，不判红
// ============================================================================

test.skip(!process.env.UI_SNAPSHOT_DIR, '没设 UI_SNAPSHOT_DIR：只有 run.sh 带 base 提交时才截图对比')

/** 每端两个用例：每页首屏、打开状态。分开是为了各有各的超时，一个状态卡住吃不掉页面的时间；顺序固定（同一个 worker 依次跑） */
const PARTS = { pages: '每页首屏', states: '打开状态' } as const

// 两端各一组、两组分给两个 worker 并行（各有各的假后端，互不影响）；组内照旧按顺序跑，失败也不跳过后一条
test.describe.configure({ mode: 'parallel' })

/** 每端只登录一次，两个用例共用这一页：假后端每登一次就多一台「登录的设备」，再开新页还要整个重新加载一遍 */
const sessions = new Map<App, Promise<Page>>()

/**
 * 登录，并把同一个浏览器之前留在假后端上的用户端会话下线。只登录一次的前提在 worker 换掉时不成立：用例失败后 Playwright 换新 worker，
 * 上面的 sessions 跟着没了，新 worker 只能再登录一次，旧会话还挂着，「登录的设备」就多一台「Chrome · Linux」，
 * 账号页弹层背后的列表跟着变（12-07 设备下线、两步验证三张误报：前面后台那个用例一红就跟着红，像素数每次一样）。
 * 只下线 user_agent 与本浏览器相同的会话，种子里的别的设备不动，列表回到只登录过一次的样子
 */
async function login(browser: Browser, app: App, first: Visit): Promise<Page> {
  const page = await openApp(browser, app, first)
  if (app !== 'customer') return page
  const left = await page.evaluate(async () => {
    const r = await fetch('v1/auth/refresh', { method: 'POST', credentials: 'include' })
    const { access_token: token } = (await r.json()) as { access_token: string }
    const auth = { Authorization: `Bearer ${token}` }
    const { sessions: list } = (await (await fetch('v1/me/sessions', { headers: auth })).json()) as { sessions: { id: string; current: boolean; user_agent: string }[] }
    const mine = list.filter((s) => !s.current && s.user_agent === navigator.userAgent)
    for (const s of mine) await fetch(`v1/me/sessions/${s.id}`, { method: 'DELETE', headers: auth })
    return mine.length
  })
  if (left) await page.reload()
  return page
}

for (const app of APPS) {
  test.describe(app, () => {
    test.describe.configure({ mode: 'default' })
    for (const part of ['pages', 'states'] as const) {
      test(`${app}：${PARTS[part]}与 base 一致`, async ({ browser }, testInfo) => {
        const visits = screenshotVisits(app)
        if (!sessions.has(app)) sessions.set(app, login(browser, app, visits[0]!))
        const page = await sessions.get(app)!
        const changed: string[] = []
        const reasons: string[] = []
        const fresh: string[] = []
        /**
         * 每张的结论，写进 UI_OUT/shots-<端>-<部分>.tsv 给 compare.sh 整理画廊：快照文件名（Playwright 把名字里的 _ 等换成 -）、
         * 相同 / 不同 / 新 / 没打开、不同时 test-results 里的 actual 与 diff 路径（没有写 -；名字长时 Playwright 会截短，只能从附件里拿）
         */
        const shots: string[] = []
        const file = (name: string) => basename(testInfo.snapshotPath(name, { kind: 'screenshot' }))
        // base 那一遍（--update-snapshots=all）只写快照
        const writing = testInfo.config.updateSnapshots === 'all'
        const known = (name: string) => existsSync(testInfo.snapshotPath(name, { kind: 'screenshot' }))
        const differ = (name: string, label: string, why: string, verdict = '不同', images: string[] = []) => {
          shots.push([file(name), verdict, ...images].join('\t'))
          changed.push(label)
          reasons.push(`${label}：${why}`)
          testInfo.annotations.push({ type: 'changed', description: `${label}：${why}` })
        }

        /** 截一张和 base 比；base 上没有的（新加的页面或状态）只记一笔，截图另存进 UI_OUT/new/ 供 compare.sh 收 */
        async function shot(name: string, label: string, fullPage: boolean, on: Page = page) {
          if (!writing && !known(name)) {
            fresh.push(label)
            shots.push(`${file(name)}\t新`)
            mkdirSync(join(OUT, 'new'), { recursive: true })
            writeFileSync(join(OUT, 'new', file(name)), await on.screenshot({ fullPage, animations: 'disabled', caret: 'hide', scale: 'css' }))
            return
          }
          const attached = testInfo.attachments.length
          try {
            await expect(on).toHaveScreenshot(name, { fullPage })
            shots.push(`${file(name)}\t相同`)
          } catch (e) {
            const image = (kind: string) => testInfo.attachments.slice(attached).find((a) => a.path?.endsWith(`-${kind}.png`))?.path ?? '-'
            // 差异图（expected / actual / diff）已由 toHaveScreenshot 挂在报告里
            // 取「N pixels … are different」「Expected an image 1280px by 900px, received …」那一句，没有就取第一行
            const lines = String(e).split('\n').map((l) => l.trim())
            differ(name, label, lines.find((l) => /pixels|received|Timeout/.test(l) && !l.startsWith('Error:')) ?? lines[0]!, '不同', [image('actual'), image('diff')])
          }
        }

        if (part === 'pages') {
          for (const v of visits) {
            const label = `${v.path}（${v.width} 宽）`
            await test.step(label, async () => {
              if (!(await visit(page, v)))
                testInfo.annotations.push({
                  type: 'warning',
                  description: `${label} 15 秒内没就绪，照截`,
                })
              await shot(`${app}-${slug(v.path)}-${v.width}.png`, label, true)
            })
          }
          // 订阅导入页：另开一页（不登录、不在 hash 路由里），免得之后点开状态时 reload 落在它上面
          if (app === 'customer') {
            const other = await page.context().newPage()
            for (const width of IMPORT_WIDTHS)
              for (const scene of IMPORT_SCENES) {
                const label = `订阅导入页 ${scene}（${width} 宽）`
                await test.step(label, async () => {
                  await openImport(other, scene, width)
                  await shot(`${app}-import-${scene}-${width}.png`, label, true, other)
                })
              }
            for (const width of (await hasRedeem(other)) ? IMPORT_WIDTHS : []) {
              const label = `礼品卡兑换页（${width} 宽）`
              await test.step(label, async () => {
                await openRedeem(other, width)
                await shot(`${app}-redeem-${width}.png`, label, true, other)
              })
            }
            await other.close()
          }
        } else {
          // 同一宽度的挨着做；浮层只截视口，浮层自己能滚的再滚到底截一张 -end
          const opens = openStates(app)
            .flatMap((s) => s.widths.map((width) => ({ s, width })))
            .sort((a, b) => a.width - b.width)
          for (const { s, width } of opens) {
            const name = `${app}-${s.name}-${width}.png`
            const label = `${s.name}（${s.path} 点开，${width} 宽）`
            await test.step(label, async () => {
              let target
              try {
                target = await openState(page, s, width)
              } catch (e) {
                const why = `没打开：${String(e).split('\n')[0]}`
                if (writing) testInfo.annotations.push({ type: 'warning', description: `${label} ${why}` })
                else if (known(name)) differ(name, label, why, '没打开')
                else fresh.push(label)
                return
              }
              await shot(name, label, s.inline ?? false)
              if (!s.inline && (await scrollOverlayToEnd(target))) await shot(`${app}-${s.name}-end-${width}.png`, `${label} 滚到底`, false)
            })
          }
        }
        if (writing) return
        mkdirSync(OUT, { recursive: true })
        writeFileSync(join(OUT, `changed-${app}-${part}.txt`), changed.map((l) => `${l}\n`).join(''))
        writeFileSync(join(OUT, `shots-${app}-${part}.tsv`), shots.map((l) => `${l}\n`).join(''))
        for (const l of fresh)
          testInfo.annotations.push({
            type: 'new',
            description: `${l}：base 上没有这张截图，不比`,
          })
        if (changed.length && acked(app)) {
          testInfo.annotations.push({
            type: 'acknowledged',
            description: `${app} 的改动已由提交尾注 UI-Changed 声明：${changed.length} 处不同，不判红`,
          })
          return
        }
        expect(changed, `${app} 有 ${changed.length} 处和 base 截图不同（差异图在报告里）。是有意的改动就在提交说明里加一行 \`UI-Changed: ${app}\`：\n${reasons.join('\n')}`).toEqual([])
      })
    }
  })
}
