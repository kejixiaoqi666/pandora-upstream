import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative } from 'node:path'
import ts from 'typescript'
import { describe, expect, it } from 'vitest'

// ---------------------------------------------------------------------------
// 管理端规范（12-06 定稿，.agents/rules/screens-admin.md「管理端规范」）在页面 TSX 上的守卫；
// CSS 的那一半在 tests/tokens.test.ts 的 adminStyled，按钮只有四个 variant 由 ButtonVariant 类型钉住。
// 行内样式不写字号、字重：只能走 CSS 里的令牌，免得绕过 CSS 守卫。
// ---------------------------------------------------------------------------

const ADMIN = new URL('../src/admin/', import.meta.url).pathname

function walk(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const p = join(dir, name)
    if (statSync(p).isDirectory()) return walk(p)
    return name.endsWith('.tsx') && !/\.(test|stories)\.tsx$/.test(name) ? [p] : []
  })
}

describe('admin pages follow the admin style spec', () => {
  it('inline styles set no font size or weight', () => {
    const hits = walk(ADMIN).flatMap((p) => (/\bfont(Size|Weight)\s*:/.test(readFileSync(p, 'utf8')) ? [relative(ADMIN, p)] : []))
    expect(hits).toEqual([])
  })

  // 同一种东西全站一种样式（12-06，screens-admin.md「同一种东西全站一种样式」）
  it('delete, disable, remove and revoke buttons always use the danger style', () => {
    const DANGER = /^(删除|停用|移除|吊销)…?$/
    const hits = walk(ADMIN).flatMap((p) => {
      const src = ts.createSourceFile(p, readFileSync(p, 'utf8'), ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)
      const out: string[] = []
      const visit = (n: ts.Node) => {
        if (ts.isJsxElement(n) && n.openingElement.tagName.getText(src) === 'Button') {
          const label = n.children.map((c) => (ts.isJsxText(c) ? c.text : '')).join('').trim()
          const variant = n.openingElement.attributes.properties.find((a) => ts.isJsxAttribute(a) && a.name.getText(src) === 'variant')
          if (DANGER.test(label) && !(variant && ts.isJsxAttribute(variant) && variant.initializer?.getText(src) === '"danger"')) {
            out.push(`${relative(ADMIN, p)}:${src.getLineAndCharacterOfPosition(n.getStart(src)).line + 1} ${label}`)
          }
        }
        ts.forEachChild(n, visit)
      }
      visit(src)
      return out
    })
    expect(hits).toEqual([])
  })

  it('the empty value is only「—」, never「–」alone', () => {
    const hits = walk(ADMIN).flatMap((p) => (/['"`>]–['"`<]/.test(readFileSync(p, 'utf8')) ? [relative(ADMIN, p)] : []))
    expect(hits).toEqual([])
  })

  it('tables are drawn with ui/Table only', () => {
    // 例外各写一句理由：调余额弹窗里的改前改后对照、Webhook 投递记录的弹窗内明细，都是两三行的小对照表，不是列表
    const ALLOWED = new Set(['screens/users/AdjustDialog.tsx', 'screens/system/HooksTab.tsx'])
    const hits = walk(ADMIN).flatMap((p) => (/<table\b/.test(readFileSync(p, 'utf8')) && !ALLOWED.has(relative(ADMIN, p)) ? [relative(ADMIN, p)] : []))
    expect(hits).toEqual([])
  })
})
