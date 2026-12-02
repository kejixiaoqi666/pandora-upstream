import { describe, expect, it } from 'vitest'
import { clipboardImages, IMAGE_MAX_BYTES, imageFileProblem, imageSlots } from './image-drafts'

describe('图片（与 support 的 imagesafe 同口径）', () => {
  it('只收 JPG / PNG / WebP、10 MB 以内', () => {
    expect(imageFileProblem({ type: 'image/png', size: 1 })).toBeNull()
    expect(imageFileProblem({ type: 'image/webp', size: IMAGE_MAX_BYTES })).toBeNull()
    expect(imageFileProblem({ type: 'image/gif', size: 1 })).toBe('只支持 JPG、PNG、WebP 图片')
    expect(imageFileProblem({ type: 'image/svg+xml', size: 1 })).toBe('只支持 JPG、PNG、WebP 图片')
    expect(imageFileProblem({ type: 'image/jpeg', size: IMAGE_MAX_BYTES + 1 })).toBe('图片太大，请压缩到 10 MB 以内')
  })

  it('张数：每条消息 10 张，不超过服务端回的 remaining（还在传的再扣掉）', () => {
    expect(imageSlots(0, null, 0)).toBe(10)
    expect(imageSlots(7, null, 0)).toBe(3)
    expect(imageSlots(10, null, 0)).toBe(0)
    expect(imageSlots(2, 4, 0)).toBe(4)
    expect(imageSlots(2, 4, 3)).toBe(1)
    expect(imageSlots(2, 0, 0)).toBe(0)
    expect(imageSlots(2, 1, 5)).toBe(0)
  })
})

describe('clipboardImages', () => {
  const png = new File(['x'], 'image.png', { type: 'image/png' })
  const item = (kind: string, type: string, file: File | null) => ({ kind, type, getAsFile: () => file }) as unknown as DataTransferItem
  const data = (files: File[], items: DataTransferItem[]) =>
    ({ files: files as unknown as FileList, items: items as unknown as DataTransferItemList }) as Pick<DataTransfer, 'files' | 'items'>

  it('files 里有图就用 files', () => {
    expect(clipboardImages(data([png, new File(['t'], 'a.txt', { type: 'text/plain' })], []))).toEqual([png])
  })
  it('files 为空时从 items 取图，跳过文字与非图片', () => {
    const items = [item('string', 'text/plain', null), item('file', 'text/plain', png), item('file', 'image/png', png), item('file', 'image/jpeg', null)]
    expect(clipboardImages(data([], items))).toEqual([png])
  })
  it('纯文字或没有剪贴板时返回空', () => {
    expect(clipboardImages(data([], [item('string', 'text/plain', null)]))).toEqual([])
    expect(clipboardImages(null)).toEqual([])
  })
})
