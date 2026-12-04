// 工单图片压缩 worker：用 Google Squoosh 的编码器（jSquash 移植的 WebAssembly 版）。
// 解码与摆正交给浏览器（createImageBitmap，按 EXIF 方向），缩放用 Squoosh 的 Lanczos3（预乘透明、线性光），编码用 libwebp。
// 在 worker 里跑：主线程不卡；入口页 CSP 不必放开 wasm-unsafe-eval（worker 脚本自己的响应不带 CSP）。
import encodeWebp from '@jsquash/webp/encode.js'
import initResize, { resize } from '@jsquash/resize/lib/resize/pkg/squoosh_resize.js'
import { fitSize, MAX_INPUT_PIXELS, nextScale, ROUNDS, SHRINK_MAX_BYTES, webpQualities } from './image-plan'

export interface SquooshRequest {
  id: number
  file: Blob
}
export type SquooshResponse = { id: number; ok: true; data: ArrayBuffer; width: number; height: number } | { id: number; ok: false; error: string }

const LANCZOS3 = 3

interface WorkerScope {
  onmessage: ((e: MessageEvent<SquooshRequest>) => void) | null
  postMessage: (message: SquooshResponse, transfer?: Transferable[]) => void
}
const scope = self as unknown as WorkerScope

let resizeReady: Promise<unknown> | null = null

async function compress(file: Blob): Promise<{ data: ArrayBuffer; width: number; height: number }> {
  const bitmap = await createImageBitmap(file, { imageOrientation: 'from-image' })
  const w0 = bitmap.width
  const h0 = bitmap.height
  if (w0 * h0 > MAX_INPUT_PIXELS) {
    bitmap.close()
    throw new Error('too many pixels')
  }
  const canvas = new OffscreenCanvas(w0, h0)
  const ctx = canvas.getContext('2d')
  if (!ctx) throw new Error('no 2d context')
  ctx.drawImage(bitmap, 0, 0)
  bitmap.close()
  const src = ctx.getImageData(0, 0, w0, h0)
  canvas.width = canvas.height = 1 // 放掉画布内存，像素已在 src 里

  resizeReady ??= initResize()
  await resizeReady
  const qualities = webpQualities(file.type === 'image/png')
  let { width, height } = fitSize(w0, h0)
  let best: { data: ArrayBuffer; width: number; height: number } | null = null
  for (let round = 0; round < ROUNDS; round++) {
    // 每轮都从原图缩，不在上一轮结果上叠加缩放
    const img =
      width === w0 && height === h0
        ? src
        : new ImageData(new Uint8ClampedArray(resize(new Uint8Array(src.data.buffer), w0, h0, width, height, LANCZOS3, true, true).buffer as ArrayBuffer), width, height)
    let first = 0
    for (const [i, quality] of qualities.entries()) {
      // sharp YUV：红字、细线这类截图内容的色边更干净（Squoosh 的「Sharp RGB→YUV」）
      const data = await encodeWebp(img, { quality, method: 4, use_sharp_yuv: 1 })
      if (!best || data.byteLength < best.data.byteLength) best = { data, width, height }
      if (data.byteLength <= SHRINK_MAX_BYTES) return { data, width, height }
      if (i === 0) first = data.byteLength
      // 高质量档就超了一倍多：降质量也救不回来，别白编，直接按体积估算缩一步
      if (first > SHRINK_MAX_BYTES * 2) break
    }
    // 按这轮最高质量的体积估算下一轮尺寸（体积约与像素数成正比），一步缩到位，不再每轮固定 0.8
    const k = nextScale(first, SHRINK_MAX_BYTES)
    width = Math.max(1, Math.round(width * k))
    height = Math.max(1, Math.round(height * k))
  }
  if (!best) throw new Error('encode failed')
  return best
}

scope.onmessage = (e) => {
  const { id, file } = e.data
  compress(file).then(
    (r) => scope.postMessage({ id, ok: true, ...r }, [r.data]),
    (err: unknown) => scope.postMessage({ id, ok: false, error: err instanceof Error ? err.message : String(err) }),
  )
}
