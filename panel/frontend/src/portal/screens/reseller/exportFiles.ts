import { saveFile, toCsv } from '../../../core/download'
import { formatDate } from '../common/traffic'
import { csvRows, exportName, linksText, type ExportItem } from './model'

/** 导出：发卡网用的纯文本（一行一条链接）或自己留底的表格；没有能用的链接时不存、回 false */
export function exportItems(items: readonly ExportItem[], kind: 'txt' | 'csv', now = new Date()): boolean {
  if (kind === 'txt') {
    const text = linksText(items)
    if (!text) return false
    saveFile(new Blob([text], { type: 'text/plain;charset=utf-8' }), exportName(now, '链接.txt'))
    return true
  }
  saveFile(toCsv(csvRows(items, (iso) => formatDate(iso))), exportName(now, '明细.csv'))
  return true
}
