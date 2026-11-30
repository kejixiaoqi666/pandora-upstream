import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import { buildFlagSprite, spritePath } from './flag-sprite'

const sprite = readFileSync(spritePath, 'utf8')

describe('flag sprite', () => {
  it('matches what the generator builds from country-flag-icons (rerun: node tests/flag-sprite.ts --write)', () => {
    expect(sprite).toBe(buildFlagSprite())
  })

  // 浏览器按 XML 解析外链雪碧图，一处不合法（如注释里有 --）整份作废、所有旗都是空框
  it('is well-formed XML', () => {
    const comments = [...sprite.matchAll(/<!--([\s\S]*?)-->/g)].map((m) => m[1]!)
    for (const c of comments) expect(c, 'XML comments must not contain --').not.toContain('--')
    expect(sprite.match(/<symbol\b/g)?.length).toBe(sprite.match(/<\/symbol>/g)?.length)
  })

  it('carries the Hong Kong and Macau regional flags', () => {
    expect(sprite).toContain('<symbol id="HK"')
    expect(sprite).toContain('<symbol id="MO"')
  })

  // 用户 11-30 定：台湾不放旗。雪碧图里不收这一面（组件那一半在 src/ui/Region.test.tsx）
  it('has no Taiwan flag', () => {
    expect(sprite).not.toMatch(/id="TW"/)
  })
})
