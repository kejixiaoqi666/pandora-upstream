import { describe, expect, it } from 'vitest'
import { formatBytes, nextScale, keepAsIs, KEEP_ORIGINAL_BYTES, preferCompressed, SHRINK_MAX_BYTES, webpQualities } from './image-plan'

describe('image-plan', () => {
  it('小而尺寸合规的图原样传，尺寸超限或体积大的都要压', () => {
    expect(keepAsIs(1200, 900, KEEP_ORIGINAL_BYTES)).toBe(true)
    expect(keepAsIs(1200, 900, KEEP_ORIGINAL_BYTES + 1)).toBe(false)
    // 短边 3000 超过 2000：再小也要缩
    expect(keepAsIs(4000, 3000, 200 * 1024)).toBe(false)
    // 手机长截图：短边 1170 在限内，长边 8000 也在限内
    expect(keepAsIs(1170, 8000, 300 * 1024)).toBe(true)
  })

  it('压完比原图小才用；原图超过反代门槛时压出来就用', () => {
    expect(preferCompressed(900_000, 300_000)).toBe(true)
    expect(preferCompressed(500_000, 600_000)).toBe(false)
    expect(preferCompressed(SHRINK_MAX_BYTES + 10, SHRINK_MAX_BYTES + 20)).toBe(true)
  })

  it('截图起步质量比照片高', () => {
    expect(webpQualities(true)[0]).toBeGreaterThan(webpQualities(false)[0]!)
    for (const q of [...webpQualities(true), ...webpQualities(false)]) expect(q).toBeGreaterThanOrEqual(60)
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
