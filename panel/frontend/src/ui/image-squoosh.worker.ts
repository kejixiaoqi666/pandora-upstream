// 工单图片压缩 worker：编码用 Google Squoosh 的 libwebp（jSquash 移植的 WebAssembly 版），出 WebP 和缩略图。
// 解码、摆正（EXIF 方向）、缩放交给浏览器原生实现（createImageBitmap + OffscreenCanvas 高质量缩放，几十毫秒）；
// 质量一档编到底，超了按体积估算一步缩到位，通常一次编码就完（squoosh.app 也是一次编码）。
// 在 worker 里跑：主线程不卡；入口页 CSP 不必放开 wasm-unsafe-eval（worker 脚本自己的响应不带 CSP）。
import encodeWebp from '@jsquash/webp/encode.js'
import { fitSize, MAX_INPUT_PIXELS, nextScale, ROUNDS, SHRINK_MAX_BYTES, THUMB_QUALITY, thumbSize, webpQuality } from './image-plan'

export interface SquooshRequest {
  id: number
  file: Blob
}
export type SquooshResponse =
  | { id: number; ok: true; data: ArrayBuffer; thumb: ArrayBuffer; width: number; height: number }
  | { id: number; ok: false; error: string }

interface WorkerScope {
  onmessage: ((e: MessageEvent<SquooshRequest>) => void) | null
  postMessage: (message: SquooshResponse, transfer?: Transferable[]) => void
}
const scope = self as unknown as WorkerScope

/** 把原图按 w×h 画出来取像素（浏览器高质量缩放） */
function pixels(src: ImageBitmap, w: number, h: number): ImageData {
  const canvas = new OffscreenCanvas(w, h)
  const ctx = canvas.getContext('2d')
  if (!ctx) throw new Error('no 2d context')
  ctx.imageSmoothingEnabled = true
  ctx.imageSmoothingQuality = 'high'
  ctx.drawImage(src, 0, 0, w, h)
  return ctx.getImageData(0, 0, w, h)
}

async function compress(file: Blob): Promise<{ data: ArrayBuffer; thumb: ArrayBuffer; width: number; height: number }> {
  const src = await createImageBitmap(file, { imageOrientation: 'from-image' })
  try {
    if (src.width * src.height > MAX_INPUT_PIXELS) throw new Error('too many pixels')
    const fromPng = file.type === 'image/png'
    let quality = webpQuality(fromPng)
    let { width, height } = fitSize(src.width, src.height)
    let data: ArrayBuffer | null = null
    for (let round = 0; round < ROUNDS; round++) {
      // method 2：比默认的 4 快约四成，体积只大约 3%（实测 1170×9000 截图 3.7 s → 1.6 s）
      // sharp YUV：截图里红字、细线的色边更干净（Squoosh 的「Sharp RGB→YUV」）；照片用不着，省时间
      data = await encodeWebp(pixels(src, width, height), { quality, method: 2, use_sharp_yuv: fromPng ? 1 : 0 })
      if (data.byteLength <= SHRINK_MAX_BYTES) break
      // 体积约与像素数成正比：按这次的体积一步缩到位，质量顺手降一档
      const k = nextScale(data.byteLength, SHRINK_MAX_BYTES)
      width = Math.max(1, Math.round(width * k))
      height = Math.max(1, Math.round(height * k))
      quality = Math.max(60, quality - 6)
    }
    if (!data || data.byteLength > SHRINK_MAX_BYTES) throw new Error('still too large')
    const t = thumbSize(width, height)
    const thumb = await encodeWebp(pixels(src, t.width, t.height), { quality: THUMB_QUALITY, method: 4 })
    return { data, thumb, width, height }
  } finally {
    src.close()
  }
}

scope.onmessage = (e) => {
  const { id, file } = e.data
  compress(file).then(
    (r) => scope.postMessage({ id, ok: true, ...r }, [r.data, r.thumb]),
    (err: unknown) => scope.postMessage({ id, ok: false, error: err instanceof Error ? err.message : String(err) }),
  )
}
