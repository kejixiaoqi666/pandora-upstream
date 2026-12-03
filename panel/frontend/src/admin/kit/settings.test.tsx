import { Shield01Icon } from '@hugeicons-pro/core-stroke-rounded'
import type { ReactElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { nextRadioIndex, RadioCards, SettingRow } from './Settings'

const html = (node: ReactElement) => renderToStaticMarkup(node)
const noop = () => {}

const threeEnabled = [false, false, false] as const

describe('nextRadioIndex', () => {
  it('moves with arrow keys and wraps', () => {
    expect(nextRadioIndex(0, 'ArrowRight', threeEnabled)).toBe(1)
    expect(nextRadioIndex(2, 'ArrowRight', threeEnabled)).toBe(0)
    expect(nextRadioIndex(0, 'ArrowLeft', threeEnabled)).toBe(2)
  })

  it('jumps to ends with Home and End', () => {
    expect(nextRadioIndex(0, 'End', threeEnabled)).toBe(2)
    expect(nextRadioIndex(1, 'Home', threeEnabled)).toBe(0)
  })

  it('skips disabled options', () => {
    expect(nextRadioIndex(0, 'ArrowRight', [false, true, false])).toBe(2)
  })

  it('returns -1 for unrelated keys or all disabled', () => {
    expect(nextRadioIndex(0, 'a', threeEnabled)).toBe(-1)
    expect(nextRadioIndex(0, 'ArrowRight', [true, true, true])).toBe(-1)
  })
})

describe('SettingRow', () => {
  it('omits children when off and renders them when on', () => {
    const off = html(
      <SettingRow icon={Shield01Icon} title="标题" checked={false} onChange={noop}>
        <p>配置</p>
      </SettingRow>,
    )
    expect(off).not.toContain('配置')

    const on = html(
      <SettingRow icon={Shield01Icon} title="标题" checked onChange={noop}>
        <p>配置</p>
      </SettingRow>,
    )
    expect(on).toContain('配置')
    expect(on).toContain('role="switch"')
    expect(on).toContain('aria-labelledby')
  })
})

describe('RadioCards', () => {
  it('renders radiogroup with checked card focused', () => {
    const out = html(
      <RadioCards
        label="验证服务"
        value="b"
        onChange={noop}
        options={[
          { value: 'a', title: 'A' },
          { value: 'b', title: 'B' },
        ]}
      />,
    )
    expect(out).toContain('role="radiogroup"')
    expect(out).toContain('aria-checked="true"')
    expect(out).toContain('tabindex="0"')
    expect(out).toContain('tabindex="-1"')
  })
})

