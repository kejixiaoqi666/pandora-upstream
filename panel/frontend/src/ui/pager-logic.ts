// 分页的纯函数：页数、当前页、页码与偏移互转、页码输入的解析。组件 Pager 只管摆放与事件。

/** 总页数：至少 1 页（空列表也算第 1 页） */
export function pageCount(total: number, limit: number): number {
  return Math.max(1, Math.ceil(total / limit))
}

/** 从 1 起的当前页 */
export function pageOf(offset: number, limit: number): number {
  return Math.floor(offset / limit) + 1
}

/** 第 page 页（从 1 起）的偏移 */
export function offsetOfPage(page: number, limit: number): number {
  return (Math.max(1, page) - 1) * limit
}

/**
 * 页码输入框的解析：只收正整数文本，超过总页数收到末页，0 收到第 1 页；
 * 空、带符号、小数、字母、过长的数字（防溢出）都不收，返回 null。
 */
export function parsePage(text: string, pages: number): number | null {
  const t = text.trim()
  if (!/^\d{1,9}$/.test(t)) return null
  const n = Number.parseInt(t, 10)
  return Math.min(Math.max(n, 1), pages)
}

/** 改每页条数后的偏移：落在含原来第一行的那一页的起点，翻页时不跳到别处 */
export function offsetAfterLimitChange(offset: number, newLimit: number): number {
  return Math.floor(offset / newLimit) * newLimit
}
