import { useState, type ReactNode } from 'react'
import { isApiError } from '../../../core/api-error'
import { IMAGE_ACCEPT_ATTR, type ImageDrafts } from '../../../ui'
import { Btn, Icon, Sheet } from '../../kit'
import { useTicketImage, type Attachment } from './queries'
import css from './Tickets.module.css'
import imagesCss from './Images.module.css'

// 消息里的图片：缩略图一排，点开在弹层里看原图。字节经带令牌的下载接口取回再转 data: URL（CSP 只放 img-src 'self' data:）

export function MessageImages({ ticketId, attachments }: { ticketId: string; attachments: readonly Attachment[] }) {
  const [open, setOpen] = useState<Attachment | null>(null)
  if (!attachments.length) return null
  return (
    <>
      <ul className={css.pics} aria-label={`${attachments.length} 张图片`}>
        {attachments.map((a, i) => (
          <li key={a.id}>
            <button type="button" className={imagesCss.picBtn} aria-label={`查看第 ${i + 1} 张图片`} onClick={() => setOpen(a)}>
              <Picture ticketId={ticketId} a={a} thumb />
            </button>
          </li>
        ))}
      </ul>
      <Sheet open={open !== null} onClose={() => setOpen(null)} title="查看图片" size={760} bodyClassName={imagesCss.viewer}>
        {open && <Picture ticketId={ticketId} a={open} thumb={false} />}
      </Sheet>
    </>
  )
}

function Picture({ ticketId, a, thumb }: { ticketId: string; a: Attachment; thumb: boolean }) {
  const img = useTicketImage(ticketId, a.id, thumb)
  const [w, h] = thumb ? [a.thumb_width, a.thumb_height] : [a.width, a.height]
  const cls = thumb ? imagesCss.pic : imagesCss.full
  if (img.data) return <img className={cls} src={img.data} width={w} height={h} alt={thumb ? '' : '工单图片'} />
  return (
    <span className={cls} data-state={img.isError ? 'error' : 'loading'} style={{ aspectRatio: `${w} / ${h}` }}>
      {img.isError ? (isApiError(img.error, 'not_found') ? '图片已删除' : '图片读取失败') : null}
    </span>
  )
}

/** 隐藏的选图框；children 拿到 open 画点开它的按钮。capture 时直接调后置摄像头（桌面浏览器会忽略它，所以拍照只在触屏给） */
function FilePick({ drafts, capture, onPicked, children }: { drafts: ImageDrafts; capture?: boolean; onPicked?: () => void; children: (open: () => void) => ReactNode }) {
  const [input, setInput] = useState<HTMLInputElement | null>(null)
  return (
    <>
      {children(() => input?.click())}
      <input
        ref={setInput}
        type="file"
        // 拍照框用 image/*：部分安卓浏览器只在这个写法下直接开相机；拍出来的是 JPEG，类型照样由 useImageDrafts 把关
        accept={capture ? 'image/*' : IMAGE_ACCEPT_ATTR}
        capture={capture ? 'environment' : undefined}
        multiple={!capture}
        hidden
        tabIndex={-1}
        onChange={(e) => {
          drafts.add([...(e.target.files ?? [])])
          e.target.value = ''
          onPicked?.()
        }}
      />
    </>
  )
}

/** 新建工单：「添加图片」（手机上系统会给相册与拍照）；也可以往表单里粘贴或拖入 */
export function ImagePick({ drafts }: { drafts: ImageDrafts }) {
  return (
    <FilePick drafts={drafts}>
      {(open) => (
        <Btn tone="soft" size="sm" className={imagesCss.pick} onClick={open}>
          <Icon name="image" size={18} />
          添加图片
        </Btn>
      )}
    </FilePick>
  )
}

const touchScreen = () => typeof matchMedia === 'function' && matchMedia('(pointer: coarse)').matches

/** 回复框「+」展开的一行：相册、拍照（只在触屏），选完即收起 */
export function MorePanel({ id, drafts, onClose }: { id: string; drafts: ImageDrafts; onClose: () => void }) {
  return (
    <div id={id} className={css.more}>
      <FilePick drafts={drafts} onPicked={onClose}>
        {(open) => (
          <button type="button" className={imagesCss.tile} onClick={open}>
            <span className={imagesCss.tileIcon}>
              <Icon name="image" size={24} />
            </span>
            相册
          </button>
        )}
      </FilePick>
      {touchScreen() && (
        <FilePick drafts={drafts} capture onPicked={onClose}>
          {(open) => (
            <button type="button" className={imagesCss.tile} onClick={open}>
              <span className={imagesCss.tileIcon}>
                <Icon name="camera" size={24} />
              </span>
              拍照
            </button>
          )}
        </FilePick>
      )}
    </div>
  )
}
