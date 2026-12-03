// 上传前在浏览器里缩图：外层反代限请求体 2 MB，手机原图常常 3–10 MB。只用浏览器原生的 createImageBitmap 与 Canvas，
// 不引 wasm（CSP 不放 wasm-unsafe-eval）。面板收到后照旧经 imagesafe 解码再重新编码，这里只管把体积压进反代的门槛。

/** 尺寸上限与面板 imagesafe 同口径（MaxShortEdge / MaxLongEdge）：手机长截图要保住宽度，不能只按长边缩 */
const MAX_SHORT_EDGE = 2000
const MAX_LONG_EDGE = 10000
/** 体积上限：给 multipart 头留足余量，过得了 2 MB 的反代 */
export const SHRINK_MAX_BYTES = 1.5 * 1024 * 1024

/** 等比缩到短边 ≤ 2000、长边 ≤ 10000 以内的尺寸，不放大 */
export function fitSize(width: number, height: number): { width: number; height: number } {
  const scale = Math.min(1, MAX_SHORT_EDGE / Math.min(width, height), MAX_LONG_EDGE / Math.max(width, height))
  return { width: Math.max(1, Math.round(width * scale)), height: Math.max(1, Math.round(height * scale)) }
}

type OutType = 'image/png' | 'image/jpeg'
/** 把图按给定尺寸编码一次；编码失败回 null */
export type Encode = (width: number, height: number, type: OutType, quality?: number) => Promise<Blob | null>

const JPEG_QUALITIES = [0.9, 0.82, 0.74, 0.66]
/** 最低质量仍超限时每轮再缩的比例与轮数（0.8⁶ ≈ 0.26，够把任何手机照片压进限额） */
const STEP = 0.8
const ROUNDS = 6

/**
 * 选一种编码：回 null 表示原文件原样传。
 * - 尺寸与体积都在限内：原样传（不重新编码，不损画质，EXIF 方向交给面板处理）。
 * - PNG（多是截图）先按 PNG 试，文字边缘清楚；超了改 JPEG。
 * - JPEG 从 0.9 逐档降到 0.66，还超就再缩一轮。
 * - 都压不进时回最小的一次结果（比原文件小才回），交给反代与面板判。
 */
export async function pickEncoding(
  src: { width: number; height: number; type: string; size: number },
  encode: Encode,
  limit = SHRINK_MAX_BYTES,
): Promise<Blob | null> {
  let { width, height } = fitSize(src.width, src.height)
  if (width === src.width && height === src.height && src.size <= limit) return null
  if (src.type === 'image/png') {
    const png = await encode(width, height, 'image/png')
    if (png && png.size <= limit) return png
  }
  let smallest: Blob | null = null
  for (let round = 0; round < ROUNDS; round++) {
    for (const quality of JPEG_QUALITIES) {
      const jpeg = await encode(width, height, 'image/jpeg', quality)
      if (!jpeg) continue
      if (jpeg.size <= limit) return jpeg
      if (!smallest || jpeg.size < smallest.size) smallest = jpeg
    }
    width = Math.max(1, Math.round(width * STEP))
    height = Math.max(1, Math.round(height * STEP))
  }
  return smallest && smallest.size < src.size ? smallest : null
}

/** 缩一张图；浏览器解不开或不支持时原样返回（面板会给出「图片已损坏」之类的原因） */
export async function shrinkImage(file: File): Promise<File> {
  if (typeof createImageBitmap !== 'function') return file
  let bitmap: ImageBitmap
  try {
    // from-image：按 EXIF 方向摆正再画，画出来的字节不再带 EXIF
    bitmap = await createImageBitmap(file, { imageOrientation: 'from-image' })
  } catch {
    return file
  }
  try {
    const canvas = document.createElement('canvas')
    const ctx = canvas.getContext('2d')
    if (!ctx) return file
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
    const out = await pickEncoding({ width: bitmap.width, height: bitmap.height, type: file.type, size: file.size }, encode)
    if (!out) return file
    const ext = out.type === 'image/png' ? '.png' : '.jpg'
    return new File([out], file.name.replace(/\.[^.]*$/, '') + ext, { type: out.type })
  } finally {
    bitmap.close()
  }
}
