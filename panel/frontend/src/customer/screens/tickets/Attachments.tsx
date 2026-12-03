import { useEffect, useRef, useState, type ReactNode } from 'react'
import { isApiError } from '../../../core/api'
import { ImageDraftStrip, imageDropHandlers, useImageDrafts } from '../../../ui'
import { Icon, Sheet } from '../../kit'
import { useTicketImage, useUploadImage, type Attachment } from './api'
import { compressImage } from './compress'
import css from './Attachments.module.css'

// 用户端工单的图片：发（微信式「+」面板：相册 / 拍照，另可粘贴、拖入）与看（消息里的缩略图，点开看原图）。
// 选中先在浏览器里压缩（squoosh WebP），再交给共用的 useImageDrafts 上传。

/** 一个输入框的待发图片：先压缩再上传；压缩中也算忙（不许发送） */
export function useTicketImageDrafts(ticketId?: string) {
  const upload = useUploadImage(ticketId)
  const drafts = useImageDrafts((file) => upload.mutateAsync(file))
  const [compressing, setCompressing] = useState(0)
  // 压完再加：用最新一次渲染的 add（张数上限按那时框里的图算）
  const latest = useRef(drafts)
  useEffect(() => {
    latest.current = drafts
  })

  async function add(files: readonly File[]) {
    if (!files.length) return
    setCompressing((n) => n + files.length)
    try {
      const ready = await Promise.all(files.map(compressImage))
      latest.current.add(ready)
    } finally {
      setCompressing((n) => n - files.length)
    }
  }

  return { ...drafts, add: (files: readonly File[]) => void add(files), compressing: compressing > 0, busy: drafts.busy || compressing > 0 }
}

export type TicketImageDrafts = ReturnType<typeof useTicketImageDrafts>

/** 粘贴截图、拖入图片：挂在输入区外层 */
export const ticketImageDrop = (drafts: Pick<TicketImageDrafts, 'add'>) => imageDropHandlers(drafts)

// 触屏设备才给「拍照」：桌面浏览器忽略 capture，点了只是又一个选文件
const coarsePointer = () => typeof matchMedia === 'function' && matchMedia('(pointer: coarse)').matches

/** 「+」展开的面板（微信的更多功能区）：相册、拍照 */
export function MorePanel({ drafts, onPicked }: { drafts: Pick<TicketImageDrafts, 'add'>; onPicked: () => void }) {
  const album = useRef<HTMLInputElement>(null)
  const camera = useRef<HTMLInputElement>(null)
  const pick = (input: HTMLInputElement) => {
    drafts.add([...(input.files ?? [])])
    input.value = ''
    onPicked()
  }
  return (
    <div className={css.more} role="group" aria-label="发送图片">
      <button type="button" className={css.tile} onClick={() => album.current?.click()}>
        <span className={css.tileIcon}>
          <Icon name="album" size={26} />
        </span>
        相册
      </button>
      {coarsePointer() && (
        <button type="button" className={css.tile} onClick={() => camera.current?.click()}>
          <span className={css.tileIcon}>
            <Icon name="camera" size={26} />
          </span>
          拍照
        </button>
      )}
      <p className={css.tip}>电脑上可直接粘贴截图（Ctrl / ⌘ + V）或把图片拖进来</p>
      {/* image/*：Mac / iPhone 的 HEIC 也能选，浏览器解得开就转成 WebP */}
      <input ref={album} type="file" accept="image/*" multiple hidden onChange={(e) => pick(e.currentTarget)} />
      <input ref={camera} type="file" accept="image/*" capture="environment" hidden onChange={(e) => pick(e.currentTarget)} />
    </div>
  )
}

/** 新建工单的描述框外层：可粘贴 / 拖入截图，下面一排待发图片与「添加图片」 */
export function DescribeWithImages({ drafts, children }: { drafts: TicketImageDrafts; children: ReactNode }) {
  const input = useRef<HTMLInputElement>(null)
  return (
    <div className={css.images} {...imageDropHandlers(drafts)}>
      <div className={css.field}>{children}</div>
      <ImageDraftStrip drafts={drafts} />
      {drafts.compressing && <p className={css.note}>正在压缩图片…</p>}
      <button type="button" className={css.addBtn} onClick={() => input.current?.click()}>
        <Icon name="album" size={18} />
        添加图片（可直接粘贴截图）
      </button>
      <input
        ref={input}
        type="file"
        accept="image/*"
        multiple
        hidden
        onChange={(e) => {
          drafts.add([...(e.currentTarget.files ?? [])])
          e.currentTarget.value = ''
        }}
      />
    </div>
  )
}

/** 消息里的图片：缩略图，点开看原图 */
export function MessageImages({ ticketId, attachments, mine }: { ticketId: string; attachments: readonly Attachment[]; mine: boolean }) {
  const [open, setOpen] = useState<Attachment | null>(null)
  if (!attachments.length) return null
  return (
    <>
      <ul className={css.grid} data-mine={mine || undefined} aria-label={`${attachments.length} 张图片`}>
        {attachments.map((a, i) => (
          <li key={a.id}>
            <button type="button" className={css.thumbBtn} aria-label={`查看第 ${i + 1} 张图片`} onClick={() => setOpen(a)}>
              <Picture ticketId={ticketId} a={a} thumb />
            </button>
          </li>
        ))}
      </ul>
      <Sheet open={open !== null} onClose={() => setOpen(null)} title="查看图片" size={760} bodyClassName={css.viewer}>
        {open && <Picture ticketId={ticketId} a={open} thumb={false} />}
      </Sheet>
    </>
  )
}

function Picture({ ticketId, a, thumb }: { ticketId: string; a: Attachment; thumb: boolean }) {
  const img = useTicketImage(ticketId, a.id, thumb)
  const [w, h] = thumb ? [a.thumb_width, a.thumb_height] : [a.width, a.height]
  const cls = thumb ? css.thumb : css.full
  if (img.data) return <img className={cls} src={img.data} width={w} height={h} alt={thumb ? '' : '工单图片'} />
  return (
    <span className={cls} data-state={img.isError ? 'error' : 'loading'} style={{ aspectRatio: `${w} / ${h}` }}>
      {img.isError ? (isApiError(img.error, 'not_found') ? '图片已删除' : '图片读取失败') : null}
    </span>
  )
}
