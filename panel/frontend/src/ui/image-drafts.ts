// 工单图片的纯逻辑（用户端与后台回复框共用）：与 support 的 imagesafe / attachments.go 同口径
//（原图 10 MB、JPG / PNG / WebP、每条消息最多 10 张），前端先拦一道免得白传；张数的真正上限以上传回包的 remaining 与 409 为准。
// 浏览器先压小再传（ui/image-compress），面板照样解码、摆正、缩放并重新编码，只存它自己编出的字节

export const IMAGE_MAX_BYTES = 10 << 20
export const IMAGES_PER_MESSAGE = 10
const IMAGE_ACCEPT = ['image/jpeg', 'image/png', 'image/webp'] as const
export const IMAGE_ACCEPT_ATTR = IMAGE_ACCEPT.join(',')

/** 选中的文件能不能传：不能时回原因 */
export function imageFileProblem(file: Pick<File, 'type' | 'size'>): string | null {
  if (!(IMAGE_ACCEPT as readonly string[]).includes(file.type)) return '只支持 JPG、PNG、WebP 图片'
  if (file.size > IMAGE_MAX_BYTES) return '图片太大，请压缩到 10 MB 以内'
  return null
}

/**
 * 这次最多还能加几张：每条消息的上限减去已在框里的，再不超过服务端最近一次回的 remaining
 *（remaining 是上传那张之后还剩的，框里还在传的不再扣）
 */
export function imageSlots(inBox: number, remaining: number | null, uploading: number): number {
  const perMessage = IMAGES_PER_MESSAGE - inBox
  const server = remaining === null ? Infinity : remaining - uploading
  return Math.max(0, Math.min(perMessage, server))
}

export const imageFiles = (list: FileList | readonly File[] | null | undefined) => [...(list ?? [])].filter((f) => f.type.startsWith('image/'))

/** 剪贴板里的图：先看 files；有的浏览器（Safari、部分截图工具）只在 items 里给，再从 items 取 */
export function clipboardImages(data: Pick<DataTransfer, 'files' | 'items'> | null | undefined): File[] {
  const files = imageFiles(data?.files)
  if (files.length) return files
  return [...(data?.items ?? [])].flatMap((it) => {
    if (it.kind !== 'file' || !it.type.startsWith('image/')) return []
    const f = it.getAsFile()
    return f ? [f] : []
  })
}
