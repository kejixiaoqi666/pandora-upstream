// 工单图片压缩的参数与判定（纯函数，可单测）。Squoosh 编码器（worker）与 Canvas 兜底共用同一套口径；
// 尺寸、体积、缩略图上限与面板 imagesafe 同口径（面板只核对、不再缩放重编码，超了直接拒）。

/** 尺寸上限与面板 imagesafe 同口径（MaxShortEdge / MaxLongEdge）：手机长截图要保住宽度，不能只按长边缩 */
const MAX_SHORT_EDGE = 2000
const MAX_LONG_EDGE = 10000
/** 体积上限：面板收 3 MB；外层反代限请求体 2 MB，给缩略图与 multipart 头留足余量 */
export const SHRINK_MAX_BYTES = 1.5 * 1024 * 1024

/** 等比缩到短边 ≤ 2000、长边 ≤ 10000 以内的尺寸，不放大 */
export function fitSize(width: number, height: number): { width: number; height: number } {
  const scale = Math.min(1, MAX_SHORT_EDGE / Math.min(width, height), MAX_LONG_EDGE / Math.max(width, height))
  return { width: Math.max(1, Math.round(width * scale)), height: Math.max(1, Math.round(height * scale)) }
}

/** 解码前的像素上限：超了不在浏览器里硬解 */
export const MAX_INPUT_PIXELS = 40_000_000

/** WebP 起步质量：截图（PNG 来源）文字多，高一档；照片 80 已看不出差别 */
export function webpQuality(fromPng: boolean): number {
  return fromPng ? 86 : 80
}
/** 最多编几次：第一次超了按体积估算缩一步，通常第二次就进限 */
export const ROUNDS = 3
/** 每次最少缩到的比例 */
export const STEP = 0.8

/**
 * 下一次的边长缩放：体积约与像素数（边长平方）成正比，按 √(目标/实际) 估，再留一成余量；
 * 至少缩到 STEP（避免只差一点时原地打转），最多一次缩到 0.35（避免估过头糊掉）
 */
export function nextScale(size: number, limit: number): number {
  if (size <= 0) return STEP
  return Math.min(STEP, Math.max(0.35, Math.sqrt(limit / size) * 0.9))
}

/** 缩略图：长边 400（面板上限 800），质量 70 */
export const THUMB_EDGE = 400
export const THUMB_QUALITY = 70

export function thumbSize(width: number, height: number): { width: number; height: number } {
  const s = Math.min(1, THUMB_EDGE / Math.max(width, height))
  return { width: Math.max(1, Math.round(width * s)), height: Math.max(1, Math.round(height * s)) }
}

/** 字节数写成人看的：412 KB、3.2 MB */
export function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`
  if (n < 1024 * 1024) return `${Math.round(n / 1024)} KB`
  return `${(n / 1024 / 1024).toFixed(1)} MB`
}
