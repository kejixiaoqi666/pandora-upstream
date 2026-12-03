import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { Flag, Region } from './index'

describe('Flag / Region', () => {
  // 用户 11-30 定：台湾不放旗，组件对 TW 只留同宽空位（雪碧图那一半在 tests/flag-sprite.test.ts）
  it('renders a blank slot for TW instead of a flag image', () => {
    const flag = renderToStaticMarkup(<Flag code="tw" />)
    expect(flag).not.toContain('<use')
    expect(flag).not.toContain('<svg')
    expect(flag).toContain('data-flag="none"')
    const region = renderToStaticMarkup(<Region code="TW" />)
    expect(region).not.toContain('<use')
    expect(region).toContain('TW')
    expect(region).toContain('台湾')
  })

  it('points an ordinary code at its symbol in the sprite', () => {
    expect(renderToStaticMarkup(<Flag code="my" />)).toMatch(/<use href="[^"]*#MY"/)
    expect(renderToStaticMarkup(<Region code="HK" />)).toMatch(/<use href="[^"]*#HK"/)
  })

  it('shows the empty mark and no flag when the code is not a region', () => {
    const out = renderToStaticMarkup(<Region code="Malaysia Kuala Lumpur" />)
    expect(out).not.toContain('<svg')
    expect(out).toContain('—')
  })
})
