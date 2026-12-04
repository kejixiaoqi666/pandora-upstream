// 工单图片压缩的参数与判定（纯函数，可单测）。Squoosh 编码器（worker）与 Canvas 兜底共用同一套口径。
import { fitSize, SHRINK_MAX_BYTES } from './image-canvas'

export { fitSize, SHRINK_MAX_BYTES }

/** 不压的门槛：本来就小（≤ 400 KB）且尺寸在限内的图原样传，重新编码省不了几个字节 */
export const KEEP_ORIGINAL_BYTES = 400 * 1024
/** 解码前的像素上限，与面板 imagesafe.MaxInputPixels 同口径；超了交给面板拒收，不在浏览器里硬解 */
export const MAX_INPUT_PIXELS = 40_000_000

/** WebP 质量档：截图（PNG 来源）文字多，起步高一档；照片 80 已看不出差别 */
export function webpQualities(fromPng: boolean): number[] {
  return fromPng ? [86, 78, 70] : [80, 72, 64]
}
/** 最低档仍超限时每轮再缩的比例与轮数（与 Canvas 兜底同口径） */
export const STEP = 0.8

/**
 * 下一轮的边长缩放：体积约与像素数（边长平方）成正比，按 √(目标/实际) 估，再留一成余量；
 * 至少缩到 STEP（避免只差一点时原地打转），最多一次缩到 0.35（避免估过头糊掉）
 */
export function nextScale(size: number, limit: number): number {
  if (size <= 0) return STEP
  return Math.min(STEP, Math.max(0.35, Math.sqrt(limit / size) * 0.9))
}
export const ROUNDS = 6

/** 尺寸在限内且体积够小：不压，原样传 */
export function keepAsIs(width: number, height: number, size: number): boolean {
  const fit = fitSize(width, height)
  return fit.width === width && fit.height === height && size <= KEEP_ORIGINAL_BYTES
}

/**
 * 压出来的结果用不用：比原图小才用；原图本身超过反代门槛时，只要压出来了就用（原图传不上去）。
 */
export function preferCompressed(original: number, compressed: number, limit = SHRINK_MAX_BYTES): boolean {
  return compressed < original || original > limit
}

/** 字节数写成人看的：412 KB、3.2 MB */
export function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`
  if (n < 1024 * 1024) return `${Math.round(n / 1024)} KB`
  return `${(n / 1024 / 1024).toFixed(1)} MB`
}
