import { useRef, useState } from 'react'
import { isApiError } from '../../../core/api'
import { IMAGE_ACCEPT_ATTR, useImageDrafts, type ImageDrafts } from '../../../ui'
import { Icon, Sheet } from '../../kit'
import { useTicketImage, useUploadImage, type Attachment } from './api'
import css from './Attachments.module.css'

// 工单图片：回复框与新建工单里选图 / 粘贴 / 拖入（待发一排与上传队列在 ui 的 ImageDrafts，后台共用）；
// 会话里的图经带令牌的下载接口取回，转成 data: URL 显示（CSP 只放 img-src 'self' data:）

/** 一个输入框里待发的图。ticketId 为空是建单前暂存 */
export function useTicketImageDrafts(ticketId: string | undefined) {
  const upload = useUploadImage(ticketId)
  return useImageDrafts(upload.mutateAsync)
}

/** 「添加图片」按钮：点开系统选图（可多选） */
export function ImagePickButton({ drafts, disabled, label = '添加图片' }: { drafts: ImageDrafts; disabled?: boolean; label?: string }) {
  const input = useRef<HTMLInputElement>(null)
  return (
    <>
      <button type="button" className={css.pick} aria-label={label} title={label} disabled={disabled} onClick={() => input.current?.click()}>
        <Icon name="image" size={20} />
      </button>
      <input
        ref={input}
        type="file"
        accept={IMAGE_ACCEPT_ATTR}
        multiple
        hidden
        tabIndex={-1}
        onChange={(e) => {
          drafts.add([...(e.target.files ?? [])])
          e.target.value = ''
        }}
      />
    </>
  )
}

/** 会话里一条消息的图：缩略图一排，点开看大图 */
export function MessageImages({ ticketId, attachments }: { ticketId: string; attachments: readonly Attachment[] }) {
  const [open, setOpen] = useState<Attachment | null>(null)
  if (!attachments.length) return null
  return (
    <>
      <ul className={css.grid} aria-label={`${attachments.length} 张图片`}>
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
