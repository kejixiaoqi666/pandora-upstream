import { describe, expect, it } from 'vitest'
import { applyScale, autoScale, parseScalePref, resolveScale, SCALE_CHOICES, sidebarBoost } from './scale'

describe('界面大小', () => {
  it('主内容：1K 及以下不放大，2K 放大 1.2，4K 放大 1.5（系统缩放 100% 时）', () => {
    expect(autoScale(1366, 1)).toBe(1)
    expect(autoScale(1536, 1)).toBe(1)
    expect(autoScale(1440, 1)).toBe(1)
    expect(autoScale(1920, 1)).toBe(1)
    expect(autoScale(2560, 1)).toBe(1.2)
    expect(autoScale(3840, 1)).toBe(1.5)
  })

  it('4K 屏不管系统缩放设多少，实际字大小都差不多：系统放大了多少就少放大多少', () => {
    // 4K = 3840×2160 物理像素：CSS 宽度 = 3840 / 缩放比例
    expect(autoScale(3840 / 1, 1)).toBe(1.5)
    expect(autoScale(3840 / 1.25, 1.25)).toBe(1.2)
    // 最常见的 4K + Windows 150%：CSS 宽度 2560。用户要主内容停在 1 倍（1.15、1.35 都嫌大），所以不放大
    expect(autoScale(3840 / 1.5, 1.5)).toBe(1)
    expect(autoScale(3840 / 2, 2)).toBe(1)
  })

  it('2K 与 1K 屏设了系统缩放时同样扣掉系统放大的部分', () => {
    expect(autoScale(2560 / 1.25, 1.25)).toBe(1)
    expect(autoScale(2560 / 1.5, 1.5)).toBe(1)
    // 1080p 笔记本常设 125%、150%：系统已经比 1.1 大，不再放大
    expect(autoScale(1920 / 1.25, 1.25)).toBe(1)
    expect(autoScale(1920 / 1.5, 1.5)).toBe(1)
  })

  it('不会给出怪倍数：结果是 1 或 0.05 的整数倍，且不小于 1', () => {
    for (const width of [1280, 1366, 1600, 1920, 2048, 2304, 2560, 3000, 3440, 3840, 5120]) {
      for (const dpr of [1, 1.1, 1.25, 1.5, 1.75, 2, 3]) {
        const z = autoScale(width, dpr)
        expect(z).toBeGreaterThanOrEqual(1)
        expect(Math.abs(z * 20 - Math.round(z * 20))).toBeLessThan(1e-9)
      }
    }
  })

  it('取不到缩放比例时按 1 算', () => {
    expect(autoScale(2560, 0)).toBe(1.2)
    expect(autoScale(2560, Number.NaN)).toBe(1.2)
  })

  it('标准按屏幕自动定倍数；大在标准上再放大 1.25（取 0.05 的整数倍）', () => {
    expect(resolveScale('standard', 1366, 1)).toBe(1)
    expect(resolveScale('standard', 2560, 1)).toBe(1.2)
    expect(resolveScale('large', 1366, 1)).toBe(1.25)
    // 2K 屏：1.2 × 1.25 = 1.5；4K：1.5 × 1.25 = 1.875 → 1.9
    expect(resolveScale('large', 2560, 1)).toBe(1.5)
    expect(resolveScale('large', 3840, 1)).toBe(1.9)
  })

  it('只有标准和大两档；六档时代的旧值：放大过的归大，自动与 1× 归标准；别的一律标准', () => {
    expect(SCALE_CHOICES.map((c) => c.label)).toEqual(['标准', '大'])
    for (const c of SCALE_CHOICES) expect(parseScalePref(c.value)).toBe(c.value)
    for (const old of ['1.25', '1.5', '1.75', '2']) expect(parseScalePref(old)).toBe('large')
    for (const old of ['auto', '1']) expect(parseScalePref(old)).toBe('standard')
    expect(parseScalePref(null)).toBe('standard')
    expect(parseScalePref('')).toBe('standard')
    expect(parseScalePref('9')).toBe('standard')
    expect(parseScalePref('<script>')).toBe('standard')
  })

  it('侧栏在大屏（物理宽 ≥ 1800）上比主内容多放大 1.15，笔记本小屏不放大', () => {
    expect(sidebarBoost(1366, 1000, 1)).toBe(1)
    expect(sidebarBoost(1536, 1000, 1)).toBe(1)
    expect(sidebarBoost(1920, 1000, 1)).toBe(1.15)
    expect(sidebarBoost(2560, 1000, 1.5)).toBe(1.15)
    // 1080p 笔记本设 125%：CSS 宽 1536、物理 1920，也算大屏
    expect(sidebarBoost(1536, 1000, 1.25)).toBe(1.15)
    expect(sidebarBoost(2560, 1000, 0)).toBe(1.15)
  })

  it('窗口不够高时侧栏不放大：放大后导航放不下，「设置」「安全」会被挤出视野', () => {
    // Retina 笔记本 1280 宽、浏览器里 800 高：物理宽 2560 够，高度不够
    expect(sidebarBoost(1280, 800, 2)).toBe(1)
    expect(sidebarBoost(1280, 959, 2)).toBe(1)
    expect(sidebarBoost(1280, 960, 2)).toBe(1.15)
  })

  it('applyScale 写 zoom、--ui-zoom 与 --side-zoom，等于 1 的都清掉', () => {
    const props = new Map<string, string>()
    const root = {
      style: {
        setProperty: (k: string, v: string) => props.set(k, v),
        removeProperty: (k: string) => props.delete(k),
        getPropertyValue: (k: string) => props.get(k) ?? '',
      },
    } as unknown as HTMLElement
    applyScale(1.2, 1.15, root)
    expect(root.style.getPropertyValue('zoom')).toBe('1.2')
    expect(root.style.getPropertyValue('--ui-zoom')).toBe('1.2')
    expect(root.style.getPropertyValue('--side-zoom')).toBe('1.15')
    // 主内容 1 倍、侧栏仍多放大：只留 --side-zoom
    applyScale(1, 1.15, root)
    expect(root.style.getPropertyValue('zoom')).toBe('')
    expect(root.style.getPropertyValue('--ui-zoom')).toBe('')
    expect(root.style.getPropertyValue('--side-zoom')).toBe('1.15')
    applyScale(1, 1, root)
    expect(root.style.getPropertyValue('--side-zoom')).toBe('')
  })
})
