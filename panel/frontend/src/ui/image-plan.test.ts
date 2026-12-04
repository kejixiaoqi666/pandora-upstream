import { describe, expect, it } from 'vitest'
import { fitSize, formatBytes, nextScale, SHRINK_MAX_BYTES, THUMB_EDGE, thumbSize, webpQuality } from './image-plan'

describe('image-plan', () => {
  it('截图起步质量比照片高，都不低于 60', () => {
    expect(webpQuality(true)).toBeGreaterThan(webpQuality(false))
    expect(webpQuality(false)).toBeGreaterThanOrEqual(60)
  })

  it('缩略图长边 400，不放大，面板上限 800 以内', () => {
    expect(thumbSize(4000, 3000)).toEqual({ width: 400, height: 300 })
    expect(thumbSize(1170, 8000)).toEqual({ width: 59, height: 400 })
    expect(thumbSize(200, 100)).toEqual({ width: 200, height: 100 })
    expect(THUMB_EDGE).toBeLessThanOrEqual(800)
  })

  it('尺寸上限与面板同口径：短边 2000、长边 10000', () => {
    expect(fitSize(4000, 3000)).toEqual({ width: 2667, height: 2000 })
    expect(fitSize(1170, 12000)).toEqual({ width: 975, height: 10000 })
  })

  it('字节数写成人看的', () => {
    expect(formatBytes(512)).toBe('512 B')
    expect(formatBytes(412 * 1024)).toBe('412 KB')
    expect(formatBytes(3.2 * 1024 * 1024)).toBe('3.2 MB')
  })

  it('下一轮缩放按体积估算，夹在 0.35–0.8', () => {
    expect(nextScale(SHRINK_MAX_BYTES * 4, SHRINK_MAX_BYTES)).toBeCloseTo(0.45, 2)
    expect(nextScale(SHRINK_MAX_BYTES * 1.1, SHRINK_MAX_BYTES)).toBe(0.8)
    expect(nextScale(SHRINK_MAX_BYTES * 100, SHRINK_MAX_BYTES)).toBe(0.35)
    expect(nextScale(0, SHRINK_MAX_BYTES)).toBe(0.8)
  })
})
