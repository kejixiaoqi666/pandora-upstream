// 工单发图前在浏览器里压缩：用 squoosh 的 WebP 编码器（@jsquash/webp，wasm）。
// 为什么必须压：前面的反代常把请求体限在 2 MB 左右，Mac / 手机截图常常超过，传上去直接 413；压到 1.8 MB 以内留出表单开销。
// 尺寸口径跟服务端 imagesafe 一致（短边 ≤ 2000、长边 ≤ 10000：长截图要保住宽度，不能按长边缩），
// 服务端反正还会再缩一遍，这里缩到同样大小不丢东西。
// 解码交给浏览器（createImageBitmap）：Safari 能解 HEIC，解得开就转成 WebP；解不开原样返回，交给 imageFileProblem 提示格式。

import encodeWebp, { init as initWebp } from '@jsquash/webp/encode'
import plainWasm from '@jsquash/webp/codec/enc/webp_enc.wasm?url'
import simdWasm from '@jsquash/webp/codec/enc/webp_enc_simd.wasm?url'

/** 上传请求体留出 multipart 头的余量后，单张不超过这个 */
export const UPLOAD_TARGET_BYTES = 1_800_000
/** 本来就能直接传、又不大的图不动（截图原样最清楚） */
const KEEP_BELOW_BYTES = 900_000
const MAX_SHORT_EDGE = 2000
const MAX_LONG_EDGE = 10000
const DIRECT_TYPES = new Set(['image/jpeg', 'image/png', 'image/webp'])

/** 编码器只加载一次；wasm 地址显式交给 emscripten（预打包后它自己按 import.meta.url 找不到） */
let encoderReady: Promise<unknown> | null = null
function loadEncoder() {
  encoderReady ??= initWebp({ locateFile: (path: string) => (path.includes('simd') ? simdWasm : plainWasm) }).catch((e: unknown) => {
    encoderReady = null
    throw e
  })
  return encoderReady
}

/** 按服务端口径算输出尺寸：先压短边，再压长边 */
export function fitSize(width: number, height: number, scale = 1): { width: number; height: number } {
  const short = Math.min(width, height)
  const long = Math.max(width, height)
  const k = Math.min(1, MAX_SHORT_EDGE / short, MAX_LONG_EDGE / long) * scale
  return { width: Math.max(1, Math.round(width * k)), height: Math.max(1, Math.round(height * k)) }
}

/** 文件名换成 .webp（没有扩展名就补上） */
export function webpName(name: string): string {
  const base = name.replace(/\.[^./\\]+$/, '') || 'image'
  return `${base}.webp`
}

/** 这张要不要压：不是能直接传的格式，或者太大 */
export const needsCompress = (file: Pick<File, 'type' | 'size'>) => !DIRECT_TYPES.has(file.type) || file.size > KEEP_BELOW_BYTES

function draw(bitmap: ImageBitmap, scale: number): ImageData {
  const { width, height } = fitSize(bitmap.width, bitmap.height, scale)
  const canvas = document.createElement('canvas')
  canvas.width = width
  canvas.height = height
  const ctx = canvas.getContext('2d')
  if (!ctx) throw new Error('canvas 不可用')
  ctx.drawImage(bitmap, 0, 0, width, height)
  return ctx.getImageData(0, 0, width, height)
}

async function encode(bitmap: ImageBitmap, scale: number, quality: number): Promise<Blob> {
  const data = draw(bitmap, scale)
  try {
    await loadEncoder()
    return new Blob([await encodeWebp(data, { quality })], { type: 'image/webp' })
  } catch {
    // wasm 起不来（老浏览器、被拦）时退回浏览器自带的 JPEG 编码，图照样能发
    const canvas = document.createElement('canvas')
    canvas.width = data.width
    canvas.height = data.height
    canvas.getContext('2d')!.putImageData(data, 0, 0)
    const blob = await new Promise<Blob | null>((resolve) => canvas.toBlob(resolve, 'image/jpeg', quality / 100))
    if (!blob) throw new Error('图片压缩失败')
    return blob
  }
}

/**
 * 压一张图。小且格式对的原样返回；解不开的原样返回（由上传前的检查提示格式）。
 * 先 q80 原尺寸；还超就 q65、再缩到 0.75 倍。
 */
export async function compressImage(file: File): Promise<File> {
  if (!needsCompress(file)) return file
  let bitmap: ImageBitmap
  try {
    bitmap = await createImageBitmap(file)
  } catch {
    return file
  }
  try {
    let blob: Blob | null = null
    for (const [scale, quality] of [
      [1, 80],
      [1, 65],
      [0.75, 65],
      [0.5, 60],
    ] as const) {
      blob = await encode(bitmap, scale, quality)
      if (blob.size <= UPLOAD_TARGET_BYTES) break
    }
    if (!blob) return file
    // 压完反而更大（少见：本来就是小 JPEG），且原图能直接传，就用原图
    if (blob.size >= file.size && DIRECT_TYPES.has(file.type)) return file
    const name = blob.type === 'image/webp' ? webpName(file.name) : webpName(file.name).replace(/\.webp$/, '.jpg')
    return new File([blob], name, { type: blob.type, lastModified: file.lastModified })
  } catch {
    return file
  } finally {
    bitmap.close()
  }
}
