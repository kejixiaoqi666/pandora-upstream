import { useState } from 'react'
import { isApiError } from '../../../core/api-error'
import { Modal } from '../../../ui'
import { useTicketImage, type Attachment } from './queries'
import css from './AttachmentView.module.css'

// 消息里的图片：缩略图一排，点开在对话框里看原图。字节经带令牌的下载接口取回再转 data: URL（CSP 只放 img-src 'self' data:）

export function AttachmentView({ ticketId, attachments }: { ticketId: string; attachments: readonly Attachment[] }) {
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
      <Modal
        open={open !== null}
        onClose={() => setOpen(null)}
        title="查看图片"
        subtitle={open ? `${open.width} × ${open.height} · ${formatSize(open.size)}` : undefined}
        size={760}
        bodyClassName={css.viewer}
      >
        {open && <Picture ticketId={ticketId} a={open} thumb={false} />}
      </Modal>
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

function formatSize(bytes: number): string {
  return bytes >= 1 << 20 ? `${(bytes / (1 << 20)).toFixed(1)} MB` : `${Math.max(1, Math.round(bytes / 1024))} KB`
}
