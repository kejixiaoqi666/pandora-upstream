import type { ApiClient } from './api'
import { ApiError } from './api'

// 带登录令牌取图片：<img src> 带不上 Bearer，入口页 CSP 只放 img-src 'self' data:（没有 blob:），
// 所以经 requestRaw 取回字节、核对是图片，再转成 data: URL 交给 <img>。缓存与释放交给调用方的 react-query。

/** 能显示的图片类型（面板只回 JPEG / PNG；本地预览还认用户选的 WebP） */
const IMAGE_TYPES = new Set(['image/jpeg', 'image/png', 'image/webp'])

export const isImageType = (type: string) => IMAGE_TYPES.has(type.split(';')[0]!.trim().toLowerCase())

/** Blob → data: URL（不用 FileReader：测试在 node 里跑）。类型不是图片时抛错，不生成别的 data: URL */
export async function blobToDataUrl(blob: Blob, type = blob.type): Promise<string> {
  const mime = type.split(';')[0]!.trim().toLowerCase()
  if (!IMAGE_TYPES.has(mime)) throw new Error(`不是图片：${mime || '未知类型'}`)
  const bytes = new Uint8Array(await blob.arrayBuffer())
  let bin = ''
  for (let i = 0; i < bytes.length; i += 0x8000) bin += String.fromCharCode(...bytes.subarray(i, i + 0x8000))
  return `data:${mime};base64,${btoa(bin)}`
}

/** 取一张需要登录的图片，返回 data: URL；响应不是图片时按「数据与约定不符」抛 */
export async function fetchImageDataUrl(
  api: Pick<ApiClient, 'requestRaw'>,
  path: string,
  opts: { query?: Record<string, string>; signal?: AbortSignal } = {},
): Promise<string> {
  const res = await api.requestRaw(path, { accept: 'image/webp, image/jpeg, image/png', query: opts.query, signal: opts.signal })
  const type = res.headers.get('Content-Type') ?? ''
  if (!isImageType(type)) throw new ApiError({ status: res.status, code: 'invalid_response', message: '图片读取失败' })
  return blobToDataUrl(await res.blob(), type)
}
