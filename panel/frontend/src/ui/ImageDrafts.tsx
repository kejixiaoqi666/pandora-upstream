import { useRef, useState, type ClipboardEvent, type DragEvent } from 'react'
import { isApiError } from '../core/api-error'
import { blobToDataUrl } from '../core/auth-image'
import { compressImage, type Compressed } from './image-compress'
import { clipboardImages, imageFileProblem, imageFiles, imageSlots } from './image-drafts'
import { formatBytes } from '../core/format'
import { IconClose } from './icons'
import css from './ImageDrafts.module.css'

// 工单回复框里待发的图（用户端与后台共用）：选图 / 粘贴 / 拖入，进框即在本机压小（Squoosh 编码器），
// 压完排队上传（回包给 id，发送时随 attachment_ids 带上）

interface Draft {
  key: number
  /** 本地预览（data: URL），读出来之前为 null */
  preview: string | null
  status: 'compressing' | 'uploading' | 'done' | 'failed'
  id?: string
  error?: string
  /** 本机压缩的结果（压完才有）：原图与上传的字节数 */
  shrink?: Pick<Compressed, 'before' | 'after' | 'via'>
}

const pendingStatus = (s: Draft['status']) => s === 'compressing' || s === 'uploading'
/** 压了且确实变小才显示省了多少（本来就很小的图重新编码后可能略大） */
const shrank = (s: Draft['shrink']) => !!s && s.via !== 'original' && s.after < s.before

/** 上传一张压好的图：回服务端给的 id 与这一轮还能传几张 */
export type UploadImage = (file: File) => Promise<{ id: string; remaining: number }>

/** 一个输入框里待发的图；limitHint 是张数到上限时的提示 */
export function useImageDrafts(upload: UploadImage, limitHint = '图片张数已到上限，请等客服回复后再发') {
  const [drafts, setDrafts] = useState<Draft[]>([])
  const [remaining, setRemaining] = useState<number | null>(null)
  const [notice, setNotice] = useState<string | null>(null)
  const seq = useRef(0)
  // 一张一张传：张数上限按回包的 remaining 走，并发传会越过上限
  const queue = useRef<Promise<void>>(Promise.resolve())

  const patch = (key: number, p: Partial<Draft>) => setDrafts((ds) => ds.map((d) => (d.key === key ? { ...d, ...p } : d)))

  function add(files: readonly File[]) {
    if (!files.length) return
    const uploading = drafts.filter((d) => pendingStatus(d.status)).length
    const inBox = drafts.filter((d) => d.status !== 'failed').length
    const allowed = imageSlots(inBox, remaining, uploading)
    let slots = allowed
    let skipped = 0
    const fresh: Draft[] = []
    for (const file of files) {
      const problem = imageFileProblem(file)
      if (problem) {
        fresh.push({ key: ++seq.current, preview: null, status: 'failed', error: problem })
        continue
      }
      if (slots <= 0) {
        skipped++
        continue
      }
      slots--
      const key = ++seq.current
      fresh.push({ key, preview: null, status: 'compressing' })
      blobToDataUrl(file).then(
        (preview) => patch(key, { preview }),
        () => undefined,
      )
      // 进框就开始压（不等前面的图传完）；上传仍一张一张排队
      const compressed = compressImage(file).then((c) => {
        patch(key, { status: 'uploading', shrink: { before: c.before, after: c.after, via: c.via } })
        return c.file
      })
      queue.current = queue.current.then(() =>
        compressed.then(upload).then(
          (u) => {
            setRemaining(u.remaining)
            patch(key, { status: 'done', id: u.id })
          },
          (e: unknown) => {
            if (isApiError(e, 'conflict')) setRemaining(0)
            patch(key, { status: 'failed', error: (e instanceof Error && e.message) || '上传失败，请重试' })
          },
        ),
      )
    }
    setNotice(skipped ? (allowed ? `这次最多还能加 ${allowed} 张，多出的 ${skipped} 张没有加上` : limitHint) : null)
    setDrafts((ds) => [...ds, ...fresh])
  }

  return {
    drafts,
    notice,
    add,
    remove: (key: number) => {
      setDrafts((ds) => ds.filter((d) => d.key !== key))
      setNotice(null)
    },
    /** 发送成功后清空（已发出的图仍算在服务端这一轮的张数里，remaining 不重置） */
    clear: () => {
      setDrafts([])
      setNotice(null)
    },
    ids: drafts.flatMap((d) => (d.status === 'done' && d.id ? [d.id] : [])),
    busy: drafts.some((d) => pendingStatus(d.status)),
  }
}

export type ImageDrafts = ReturnType<typeof useImageDrafts>

/** 给输入区挂上粘贴与拖入：剪贴板或拖进来的有图片时接走，纯文字照常粘贴 */
export function imageDropHandlers(drafts: Pick<ImageDrafts, 'add'>) {
  return {
    onPaste: (e: ClipboardEvent) => {
      const files = clipboardImages(e.clipboardData)
      if (!files.length) return
      e.preventDefault()
      drafts.add(files)
    },
    onDragOver: (e: DragEvent) => {
      if (e.dataTransfer.types.includes('Files')) e.preventDefault()
    },
    onDrop: (e: DragEvent) => {
      const files = imageFiles(e.dataTransfer.files)
      if (!files.length) return
      e.preventDefault()
      drafts.add(files)
    },
  }
}

/** 待发图片一排：上传中、失败（带原因）、可移除 */
export function ImageDraftStrip({ drafts }: { drafts: ImageDrafts }) {
  if (!drafts.drafts.length && !drafts.notice) return null
  const shrunk = drafts.drafts.flatMap((d) => (d.status !== 'failed' && shrank(d.shrink) ? [d.shrink!] : []))
  const before = shrunk.reduce((n, s) => n + s.before, 0)
  const after = shrunk.reduce((n, s) => n + s.after, 0)
  return (
    <div className={css.strip}>
      {drafts.drafts.length > 0 && (
        <ul className={css.drafts} aria-label="待发送的图片">
          {drafts.drafts.map((d, i) => (
            <li key={d.key} className={css.draft} data-status={d.status}>
              {d.preview ? <img src={d.preview} alt="" /> : <span className={css.ph} aria-hidden="true" />}
              {pendingStatus(d.status) && (
                <span className={css.busy}>
                  <i className={css.ring} aria-hidden="true" />
                  {d.status === 'compressing' ? '压缩中' : '上传中'}
                </span>
              )}
              {d.status === 'done' && shrank(d.shrink) && (
                <span className={css.saved} title={`${formatBytes(d.shrink!.before)} → ${formatBytes(d.shrink!.after)}`}>
                  −{Math.max(1, Math.round((1 - d.shrink!.after / d.shrink!.before) * 100))}%
                </span>
              )}
              {d.status === 'failed' && <span className={css.badge}>未上传</span>}
              <button type="button" className={css.remove} aria-label={`移除第 ${i + 1} 张图片`} onClick={() => drafts.remove(d.key)}>
                <IconClose size={14} />
              </button>
            </li>
          ))}
        </ul>
      )}
      {shrunk.length > 0 && (
        <p className={css.sum} aria-live="polite">
          已在本机压缩 {shrunk.length} 张：{formatBytes(before)} → <b>{formatBytes(after)}</b>
        </p>
      )}
      {[...new Set([drafts.notice, ...drafts.drafts.map((d) => d.error)].filter(Boolean))].map((msg) => (
        <p key={msg} className={css.err} role="alert">
          {msg}
        </p>
      ))}
    </div>
  )
}
