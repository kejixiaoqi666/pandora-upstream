// Squoosh worker 用不了时的兜底：只用浏览器原生的 createImageBitmap 与 Canvas 出 JPEG/PNG 和缩略图（不引 wasm）。
// 面板不解码、不重编码，只核对，所以这里总是重新画一遍：摆正 EXIF 方向、去掉元数据，体积压进限额。
import { fitSize, SHRINK_MAX_BYTES, THUMB_QUALITY, thumbSize } from './image-plan'

type OutType = 'image/png' | 'image/jpeg'
/** 把图按给定尺寸编码一次；编码失败回 null */
export type Encode = (width: number, height: number, type: OutType, quality?: number) => Promise<Blob | null>

const JPEG_QUALITIES = [0.9, 0.82, 0.74, 0.66]
/** 最低质量仍超限时每轮再缩的比例与轮数（0.8⁶ ≈ 0.26，够把任何手机照片压进限额） */
const STEP = 0.8
const ROUNDS = 6

/**
 * 选一种编码（总要重新编码一次）；都压不进或都编码失败回 null。
 * - PNG（多是截图）先按 PNG 试，文字边缘清楚；超了改 JPEG。
 * - JPEG 从 0.9 逐档降到 0.66，还超就再缩一轮。
 */
export async function pickEncoding(src: { width: number; height: number; type: string }, encode: Encode, limit = SHRINK_MAX_BYTES): Promise<Blob | null> {
  let { width, height } = fitSize(src.width, src.height)
  if (src.type === 'image/png') {
    const png = await encode(width, height, 'image/png')
    if (png && png.size <= limit) return png
  }
  for (let round = 0; round < ROUNDS; round++) {
    for (const quality of JPEG_QUALITIES) {
      const jpeg = await encode(width, height, 'image/jpeg', quality)
      if (jpeg && jpeg.size <= limit) return jpeg
    }
    width = Math.max(1, Math.round(width * STEP))
    height = Math.max(1, Math.round(height * STEP))
  }
  return null
}

/** 缩一张图并出缩略图（JPEG）；浏览器解不开、不支持或压不进时回 null */
export async function shrinkImage(file: File): Promise<{ file: File; thumb: Blob | null } | null> {
  if (typeof createImageBitmap !== 'function') return null
  let bitmap: ImageBitmap
  try {
    // from-image：按 EXIF 方向摆正再画，画出来的字节不再带 EXIF
    bitmap = await createImageBitmap(file, { imageOrientation: 'from-image' })
  } catch {
    return null
  }
  try {
    const canvas = document.createElement('canvas')
    const ctx = canvas.getContext('2d')
    if (!ctx) return null
    let drawn = ''
    const encode: Encode = (width, height, type, quality) => {
      // 同一尺寸、同一底色只画一次，逐档降质量时只重新编码
      const key = `${width}x${height}:${type}`
      if (key !== drawn) {
        canvas.width = width
        canvas.height = height
        // JPEG 没有透明：透明的 PNG 垫白底，免得变黑
        if (type === 'image/jpeg') {
          ctx.fillStyle = '#fff'
          ctx.fillRect(0, 0, width, height)
        }
        ctx.imageSmoothingQuality = 'high'
        ctx.drawImage(bitmap, 0, 0, width, height)
        drawn = key
      }
      return new Promise((resolve) => canvas.toBlob(resolve, type, quality))
    }
    const out = await pickEncoding({ width: bitmap.width, height: bitmap.height, type: file.type }, encode)
    if (!out) return null
    const t = thumbSize(bitmap.width, bitmap.height)
    const thumb = await encode(t.width, t.height, 'image/jpeg', THUMB_QUALITY / 100)
    const ext = out.type === 'image/png' ? '.png' : '.jpg'
    return { file: new File([out], file.name.replace(/\.[^.]*$/, '') + ext, { type: out.type }), thumb }
  } finally {
    bitmap.close()
  }
}
