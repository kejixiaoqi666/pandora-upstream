import { randomUUID } from 'node:crypto'
import { deflateSync } from 'node:zlib'
import { mockNow } from './clock.ts'

// 工单图片的假后端公共部分（用户端、后台两个进程各有一份内存，互不相通）：
// multipart 取 file 部分、读 PNG / JPEG 尺寸、现画演示用的 PNG、附件表与对外形状。
// 照 Go support 的 attachmentDTO 与 imagesafe 的口径；不真解码、不重新编码，原字节存、原字节回。

export const IMAGE_MAX_BYTES = 10 << 20

export interface StoredImage {
  id: string
  userId: string
  ticketId: string | null
  messageId: string | null
  mime: 'image/jpeg' | 'image/png'
  width: number
  height: number
  bytes: Buffer
  createdAt: number
}

const images = new Map<string, StoredImage>()

/** 对外形状（attachmentDTO）：缩略图按长边 320 等比算 */
export function attachmentView(a: StoredImage) {
  const scale = Math.min(1, 320 / Math.max(a.width, a.height))
  return {
    id: a.id,
    mime: a.mime,
    width: a.width,
    height: a.height,
    size: a.bytes.length,
    thumb_width: Math.max(1, Math.round(a.width * scale)),
    thumb_height: Math.max(1, Math.round(a.height * scale)),
  }
}

export const imageById = (id: string) => images.get(id)

/** 一条消息上的图（按上传先后） */
export function imagesOfMessage(messageId: string) {
  return [...images.values()].filter((a) => a.messageId === messageId).map(attachmentView)
}

export function imagesWhere(pred: (a: StoredImage) => boolean): StoredImage[] {
  return [...images.values()].filter(pred)
}

export function storeImage(init: Omit<StoredImage, 'id' | 'createdAt'>): StoredImage {
  const a: StoredImage = { ...init, id: randomUUID(), createdAt: mockNow() }
  images.set(a.id, a)
  return a
}

// ---------------------------------------------------------------------------
// 上传：multipart 里名为 file 的第一个部分
// ---------------------------------------------------------------------------
export function multipartFile(body: Buffer, contentType: string | undefined): Buffer | null {
  const m = /boundary=(?:"([^"]+)"|([^;]+))/i.exec(contentType ?? '')
  const boundary = m?.[1] ?? m?.[2]
  if (!boundary) return null
  const delim = Buffer.from(`--${boundary}`)
  let at = body.indexOf(delim)
  while (at >= 0) {
    const headStart = at + delim.length + 2
    const headEnd = body.indexOf('\r\n\r\n', headStart)
    if (headEnd < 0) return null
    const next = body.indexOf(delim, headEnd)
    if (next < 0) return null
    const head = body.subarray(headStart, headEnd).toString('utf8')
    if (/name="file"/i.test(head)) return body.subarray(headEnd + 4, next - 2)
    at = next
  }
  return null
}

/** 读格式与尺寸：PNG / JPEG 读头；WebP 不解析，按 800×600 的 JPEG 记（Go 会重新编码成 JPEG） */
export function imageInfo(b: Buffer): { mime: StoredImage['mime']; width: number; height: number } | null {
  if (b.length > 24 && b.subarray(0, 8).equals(Buffer.from('89504e470d0a1a0a', 'hex'))) {
    return { mime: 'image/png', width: b.readUInt32BE(16), height: b.readUInt32BE(20) }
  }
  if (b.length > 4 && b[0] === 0xff && b[1] === 0xd8) {
    let i = 2
    while (i + 9 < b.length) {
      if (b[i] !== 0xff) return { mime: 'image/jpeg', width: 800, height: 600 }
      const marker = b[i + 1]!
      const len = b.readUInt16BE(i + 2)
      if (marker >= 0xc0 && marker <= 0xcf && marker !== 0xc4 && marker !== 0xc8 && marker !== 0xcc) {
        return { mime: 'image/jpeg', height: b.readUInt16BE(i + 5), width: b.readUInt16BE(i + 7) }
      }
      i += 2 + len
    }
    return { mime: 'image/jpeg', width: 800, height: 600 }
  }
  if (b.length > 12 && b.subarray(0, 4).toString('latin1') === 'RIFF' && b.subarray(8, 12).toString('latin1') === 'WEBP') {
    return { mime: 'image/jpeg', width: 800, height: 600 }
  }
  return null
}

// ---------------------------------------------------------------------------
// 演示图：现画一张「App 报错截图」样子的 PNG（灰底、深色标题条、一条红色提示），不带任何真实内容
// ---------------------------------------------------------------------------
const CRC_TABLE = Array.from({ length: 256 }, (_, n) => {
  let c = n
  for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1
  return c >>> 0
})

function crc32(buf: Buffer): number {
  let c = 0xffffffff
  for (const byte of buf) c = CRC_TABLE[(c ^ byte) & 0xff]! ^ (c >>> 8)
  return (c ^ 0xffffffff) >>> 0
}

function chunk(type: string, data: Buffer): Buffer {
  const len = Buffer.alloc(4)
  len.writeUInt32BE(data.length)
  const body = Buffer.concat([Buffer.from(type, 'latin1'), data])
  const crc = Buffer.alloc(4)
  crc.writeUInt32BE(crc32(body))
  return Buffer.concat([len, body, crc])
}

export function demoPng(width = 640, height = 400, accent: [number, number, number] = [217, 72, 72]): Buffer {
  const raw = Buffer.alloc((width * 3 + 1) * height)
  for (let y = 0; y < height; y++) {
    const row = y * (width * 3 + 1)
    raw[row] = 0
    for (let x = 0; x < width; x++) {
      let px: [number, number, number] = [240, 242, 245]
      if (y < 44) px = [38, 44, 56]
      else if (y > 150 && y < 200 && x > 40 && x < width - 40) px = accent
      else if ((y > 90 && y < 106 && x > 40 && x < width * 0.7) || (y > 230 && y < 244 && x > 40 && x < width * 0.55)) px = [190, 196, 204]
      raw.set(px, row + 1 + x * 3)
    }
  }
  return rgbPng(width, height, raw)
}

/** 8 位 RGB 的 PNG：raw 是逐行「过滤字节 0 + 每像素 3 字节」（两步验证的演示二维码也用它） */
export function rgbPng(width: number, height: number, raw: Buffer): Buffer {
  const ihdr = Buffer.alloc(13)
  ihdr.writeUInt32BE(width, 0)
  ihdr.writeUInt32BE(height, 4)
  ihdr[8] = 8
  ihdr[9] = 2
  return Buffer.concat([Buffer.from('89504e470d0a1a0a', 'hex'), chunk('IHDR', ihdr), chunk('IDAT', deflateSync(raw)), chunk('IEND', Buffer.alloc(0))])
}

/** 种子：给一条消息挂一张演示图 */
export function seedImage(userId: string, ticketId: string, messageId: string, accent?: [number, number, number]) {
  const bytes = demoPng(640, 400, accent)
  storeImage({ userId, ticketId, messageId, mime: 'image/png', width: 640, height: 400, bytes })
}
