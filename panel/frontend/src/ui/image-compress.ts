// 工单图片进输入框就压：先走 Squoosh 编码器（worker + WebAssembly，出 WebP），
// worker 起不来、超时或解不开时退回 Canvas（image-canvas.ts，出 JPEG/PNG）。面板收到后照旧经 imagesafe 解码、重新编码。
import { shrinkImage } from './image-canvas'
import { keepAsIs, preferCompressed } from './image-plan'
import type { SquooshRequest, SquooshResponse } from './image-squoosh.worker'

export interface Compressed {
  file: File
  before: number
  after: number
  /** squoosh：WebP 编码器；canvas：浏览器兜底；original：原样（本来就小，或压了反而更大） */
  via: 'squoosh' | 'canvas' | 'original'
}

/** 单张的超时：一张 4800 万像素的图在中端手机上约 3–6 秒；超了交给 Canvas */
const SQUOOSH_TIMEOUT_MS = 25_000

let worker: Worker | null = null
let broken = false
let seq = 0
const pending = new Map<number, (r: SquooshResponse) => void>()

function getWorker(): Worker | null {
  if (broken || typeof Worker !== 'function' || typeof OffscreenCanvas !== 'function') return null
  if (worker) return worker
  try {
    worker = new Worker(new URL('./image-squoosh.worker.ts', import.meta.url), { type: 'module' })
  } catch {
    broken = true
    return null
  }
  worker.onmessage = (e: MessageEvent<SquooshResponse>) => {
    pending.get(e.data.id)?.(e.data)
    pending.delete(e.data.id)
  }
  // 脚本或 wasm 加载失败：之后都走 Canvas，挂着的请求一并按失败返回
  worker.onerror = () => {
    broken = true
    worker?.terminate()
    worker = null
    for (const [id, done] of pending) done({ id, ok: false, error: 'worker failed' })
    pending.clear()
  }
  return worker
}

/** 超时：worker 可能还卡在那张图上，整个结束掉，下一张起新的（不让后面的图排在它后面） */
function killWorker() {
  worker?.terminate()
  worker = null
  for (const [id, done] of pending) done({ id, ok: false, error: 'timeout' })
  pending.clear()
}

// 一次只交给 worker 一张：几张同时加进来时排队，超时从这张真正开始压算起
let queue: Promise<unknown> = Promise.resolve()

function viaSquoosh(file: File): Promise<Blob | null> {
  const run = queue.then(() => squooshOne(file))
  queue = run.catch(() => undefined)
  return run
}

function squooshOne(file: File): Promise<Blob | null> {
  const w = getWorker()
  if (!w) return Promise.resolve(null)
  const id = ++seq
  return new Promise((resolve) => {
    const timer = setTimeout(() => {
      pending.delete(id)
      killWorker()
      resolve(null)
    }, SQUOOSH_TIMEOUT_MS)
    pending.set(id, (r) => {
      clearTimeout(timer)
      resolve(r.ok ? new Blob([r.data], { type: 'image/webp' }) : null)
    })
    w.postMessage({ id, file } satisfies SquooshRequest)
  })
}

async function dimensions(file: File): Promise<{ width: number; height: number } | null> {
  if (typeof createImageBitmap !== 'function') return null
  try {
    const b = await createImageBitmap(file)
    const d = { width: b.width, height: b.height }
    b.close()
    return d
  } catch {
    return null
  }
}

const rename = (file: File, blob: Blob, ext: string) => new File([blob], file.name.replace(/\.[^.]*$/, '') + ext, { type: blob.type })

/** 压一张图；任何一步失败都不抛，最差原样返回（面板会给出「图片已损坏」之类的原因） */
export async function compressImage(file: File): Promise<Compressed> {
  const before = file.size
  const original: Compressed = { file, before, after: before, via: 'original' }
  if (before <= 64 * 1024) return original // 小图连尺寸都不用读
  const dim = await dimensions(file)
  if (!dim || keepAsIs(dim.width, dim.height, before)) return original

  const webp = await viaSquoosh(file)
  if (webp && preferCompressed(before, webp.size)) return { file: rename(file, webp, '.webp'), before, after: webp.size, via: 'squoosh' }
  if (webp) return original

  const shrunk = await shrinkImage(file)
  if (shrunk !== file && preferCompressed(before, shrunk.size)) return { file: shrunk, before, after: shrunk.size, via: 'canvas' }
  return original
}
