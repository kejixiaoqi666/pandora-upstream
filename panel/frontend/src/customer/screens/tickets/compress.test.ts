import { describe, expect, it } from 'vitest'
import { compressImage, fitSize, needsCompress, webpName } from './compress'

describe('工单发图压缩', () => {
  it('尺寸跟服务端一致：短边 ≤ 2000、长边 ≤ 10000，长截图保住宽度', () => {
    expect(fitSize(1200, 800)).toEqual({ width: 1200, height: 800 })
    // Mac Retina 截图
    expect(fitSize(3456, 2234)).toEqual({ width: 3094, height: 2000 })
    // 手机长截图：按短边缩，长边不超 10000
    expect(fitSize(1290, 12000)).toEqual({ width: 1075, height: 10000 })
    expect(fitSize(4000, 3000, 0.5)).toEqual({ width: 1333, height: 1000 })
  })

  it('小的 JPG / PNG / WebP 不动；大的或别的格式要压', () => {
    expect(needsCompress({ type: 'image/png', size: 300_000 })).toBe(false)
    expect(needsCompress({ type: 'image/png', size: 4_000_000 })).toBe(true)
    expect(needsCompress({ type: 'image/heic', size: 300_000 })).toBe(true)
  })

  it('文件名换成 .webp', () => {
    expect(webpName('截屏2026-12-03 10.21.33.png')).toBe('截屏2026-12-03 10.21.33.webp')
    expect(webpName('IMG_0001.HEIC')).toBe('IMG_0001.webp')
    expect(webpName('noext')).toBe('noext.webp')
    expect(webpName('.png')).toBe('image.webp')
  })

  it('小图原样返回，不碰编码器', async () => {
    const f = new File([new Uint8Array(10)], 'a.png', { type: 'image/png' })
    expect(await compressImage(f)).toBe(f)
  })
})
