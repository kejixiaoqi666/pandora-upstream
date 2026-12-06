import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative } from 'node:path'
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
})
