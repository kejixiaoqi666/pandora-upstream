import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative } from 'node:path'
import { describe, expect, it } from 'vitest'

// ---------------------------------------------------------------------------
// 管理端规范（12-06 定稿，.agents/rules/screens-admin.md「管理端规范」）在页面 TSX 上的守卫；
// CSS 的那一半在 tests/tokens.test.ts 的 adminStyled。
//   1. 按钮只有四个 variant：primary、secondary、text、danger；旧名 ghost、link、outline（写在 JSX 属性或三元表达式里的字面量都算）只许变少。
//   2. 行内样式不写字号、字重（只能走 CSS 里的令牌）。
// LEGACY_VARIANT_DEBT 是改前页面里旧 variant（ghost、link、outline）的处数，只许变小；页面收拢完清成 0。
// ---------------------------------------------------------------------------

const ADMIN = new URL('../src/admin/', import.meta.url).pathname

function walk(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const p = join(dir, name)
    if (statSync(p).isDirectory()) return walk(p)
    return name.endsWith('.tsx') && !/\.(test|stories)\.tsx$/.test(name) ? [p] : []
  })
}

const files = walk(ADMIN).map((p) => [relative(ADMIN, p), readFileSync(p, 'utf8')] as const)

const LEGACY = new Set(['ghost', 'link', 'outline'])
const LEGACY_VARIANT_DEBT = 104

/** 每个 variant 字面量：variant="x"，以及 variant={…} 里引号中的词 */
function variants(source: string): string[] {
  const out: string[] = []
  for (const m of source.matchAll(/\bvariant="(\w+)"/g)) out.push(m[1]!)
  for (const m of source.matchAll(/\bvariant=\{([^{}]*)\}/g)) for (const q of m[1]!.matchAll(/'(\w+)'/g)) out.push(q[1]!)
  return out
}

describe('admin pages follow the admin style spec', () => {
  it('buttons use only primary, secondary, text and danger', () => {
    // 拼错的名字由 ButtonVariant 类型拦；这里数旧名（类型里暂留作过渡），只许变少
    const legacy = files.flatMap(([file, source]) => variants(source).filter((v) => LEGACY.has(v)).map((v) => `${file}: ${v}`))
    expect(legacy.length, legacy.slice(0, 10).join('\n')).toBeLessThanOrEqual(LEGACY_VARIANT_DEBT)
  })

  it('inline styles set no font size or weight', () => {
    const hits = files.flatMap(([file, source]) => (/\bfont(Size|Weight)\s*:/.test(source) ? [file] : []))
    expect(hits).toEqual([])
  })
})
