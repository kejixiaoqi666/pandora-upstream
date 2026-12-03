import { useRef, useState } from 'react'
import { isApiError } from '../../../core/api'
import { IMAGE_ACCEPT_ATTR, type ImageDrafts } from '../../../ui'
import { Icon, Sheet, cx } from '../../kit'
import { useTicketImage, type Attachment } from './api'
import css from './Tickets.module.css'

// 消息里的图片：缩略图一排，点开在弹层里看原图。字节经带令牌的下载接口取回再转 data: URL（CSP 只放 img-src 'self' data:）

export function MessageImages({ ticketId, attachments }: { ticketId: string; attachments: readonly Attachment[] }) {
  const [open, setOpen] = useState<Attachment | null>(null)
  if (!attachments.length) return null
  return (
    <>
      <ul className={css.pics} aria-label={`${attachments.length} 张图片`}>
        {attachments.map((a, i) => (
          <li key={a.id}>
            <button type="button" className={css.picBtn} aria-label={`查看第 ${i + 1} 张图片`} onClick={() => setOpen(a)}>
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
  const cls = thumb ? css.pic : css.full
  if (img.data) return <img className={cls} src={img.data} width={w} height={h} alt={thumb ? '' : '工单图片'} />
  return (
    <span className={cls} data-state={img.isError ? 'error' : 'loading'} style={{ aspectRatio: `${w} / ${h}` }}>
      {img.isError ? (isApiError(img.error, 'not_found') ? '图片已删除' : '图片读取失败') : null}
    </span>
  )
}

/** 「图片」：点开系统选图（手机上可选拍照或相册，可多选）；也可以往输入区粘贴或拖入 */
export function ImagePick({ drafts, compact, className }: { drafts: ImageDrafts; compact?: boolean; className?: string }) {
  const input = useRef<HTMLInputElement>(null)
  return (
    <>
      <button
        type="button"
        className={cx(css.pick, compact && css.pickIcon, className)}
        aria-label={compact ? '添加图片' : undefined}
        title="添加图片"
        onClick={() => input.current?.click()}
      >
        <Icon name="image" size={compact ? 22 : 18} />
        {!compact && '添加图片'}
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
