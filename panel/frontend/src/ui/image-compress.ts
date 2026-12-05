// 工单图片进输入框就压小：先走 Squoosh 编码器（worker + WebAssembly，出 WebP），
// worker 起不来、超时或解不开时退回 Canvas（image-canvas.ts，出 JPEG/PNG）。
// 这里只为省上传的流量和时间：面板照样解码、摆正、缩放并重新编码（imagesafe），缩略图也由面板出，不信任这里给的字节。
import { shrinkImage } from './image-canvas'
import type { SquooshRequest, SquooshResponse } from './image-squoosh.worker'

export interface Compressed {
  file: File
  before: number
  after: number
  /** squoosh：WebP 编码器；canvas：浏览器兜底；original：两条都走不通，原样上传 */
  via: 'squoosh' | 'canvas' | 'original'
}

/** 单张的超时：正常一两秒；超了交给 Canvas */
const SQUOOSH_TIMEOUT_MS = 20_000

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

const rename = (file: File, blob: Blob, ext: string) => new File([blob], file.name.replace(/\.[^.]*$/, '') + ext, { type: blob.type })

/** 压小一张图；任何一步失败都不抛，最差原样返回（面板照样收 10 MB 以内的原图并自己缩） */
export async function compressImage(file: File): Promise<Compressed> {
  const before = file.size
  const webp = await viaSquoosh(file)
  if (webp) return { file: rename(file, webp, '.webp'), before, after: webp.size, via: 'squoosh' }
  const shrunk = await shrinkImage(file)
  if (shrunk) return { file: shrunk, before, after: shrunk.size, via: 'canvas' }
  return { file, before, after: before, via: 'original' }
}
