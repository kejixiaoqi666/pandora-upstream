import { useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { saveFile, toCsv } from '../../../core/download'
import { Segmented } from '@/components/ui/segmented'
import { formatDate } from '../../../core/format'
import { Skeleton, useToast } from '../../../ui'
import { useApi } from '../../../shell/runtime'
import { Btn, Sheet } from '../../kit'
import { useSiteTimeZone } from '../../queries'
import { LoadError } from '../common/Blocks'
import { copyText } from '../../../core/clipboard'
import { Fold } from './Fold'
import { fetchResellerItems, type ListFilter } from './queries'
import { csvRows, exportName, exportTxt, inOpenOrder, noLinksText, TXT_CONTENTS, TXT_SEPARATORS, type TxtContent } from './logic'

/** 从列表导出哪些：当前的筛选、逐份勾选的几份、全选当前筛选再排除几份 */
export type ExportSource =
  | { kind: 'filter'; filter: Omit<ListFilter, 'offset'> }
  | { kind: 'picked'; ids: readonly string[] }
  | { kind: 'all'; filter: Omit<ListFilter, 'offset'>; excluded: readonly string[] }

/** 刚开的一批，在开订阅的弹层里导出 */
type BatchSource = { kind: 'batch'; ids: readonly string[] }

const TITLE: Record<ExportSource['kind'], string> = { filter: '导出订阅', picked: '导出选中的订阅', all: '导出选中的订阅' }

async function load(api: ReturnType<typeof useApi>, source: ExportSource | BatchSource) {
  switch (source.kind) {
    case 'filter':
      return fetchResellerItems(api, source.filter)
    case 'all': {
      const out = new Set(source.excluded)
      return (await fetchResellerItems(api, source.filter)).filter((i) => !out.has(i.id))
    }
    case 'batch':
      return inOpenOrder(await fetchResellerItems(api, { state: '', q: '', sort: 'new', quick: '' }, new Set(source.ids)), source.ids)
    case 'picked':
      return fetchResellerItems(api, { state: '', q: '', sort: 'new', quick: '' }, new Set(source.ids))
  }
}

export function ExportSheet({ source, onClose }: { source: ExportSource | null; onClose: () => void }) {
  return (
    <Sheet
      open={source !== null}
      onClose={onClose}
      title={source ? TITLE[source.kind] : ''}
      size={480}
      actions={
        <Btn tone="soft" onClick={onClose}>
          完成
        </Btn>
      }
    >
      {source && <ExportPanel source={source} />}
    </Sheet>
  )
}

/**
 * 导出的内容：打开时先把要导出的几份连账号、密码、链接取全，按钮再同步地复制、存文件。
 * 不在点按钮之后才去取：iPhone 的 Safari 只认紧跟点击的复制与下载，中间隔一次网络请求会被拦下。
 * txt 给发卡网（独角鲸、异次元等）批量添加卡密：一张卡一行，内容与分隔符自选；csv 是全部字段，自己对账。
 */
export function ExportPanel({ source }: { source: ExportSource | BatchSource }) {
  const api = useApi()
  const toast = useToast()
  const [content, setContent] = useState<TxtContent>('both')
  const [sep, setSep] = useState('----')
  const tz = useSiteTimeZone()
  const items = useQuery({
    queryKey: ['customer', 'reseller', 'export', source],
    queryFn: () => load(api, source),
    staleTime: 0,
    gcTime: 0,
  })
  if (items.isError) return <LoadError error={items.error} what="要导出的订阅" onRetry={() => void items.refetch()} />
  if (items.isPending) return <Skeleton height={361} />
  const list = items.data
  const txt = exportTxt(list, content, sep)

  async function copyAll() {
    if (await copyText(txt.text.trimEnd())) toast(`已复制 ${txt.lines} 行`)
    else toast('复制失败，请改用「存成 txt」', 'danger')
  }

  function saveTxt() {
    saveFile(new Blob([txt.text], { type: 'text/plain;charset=utf-8' }), exportName(new Date(), '卡密.txt'))
  }

  function saveTable() {
    saveFile(toCsv(csvRows(list, (iso) => formatDate(iso, tz))), exportName(new Date(), '明细.csv'))
  }

  return (
    <div data-slot="reseller-export" className="flex min-w-0 flex-col gap-3 text-label text-foreground">
      <Segmented label="每行内容" value={content} onChange={setContent} options={TXT_CONTENTS} className="flex" />
      {/* 预览与说明固定高度：换内容、换分隔符时，下面的按钮不跟着上下跳；长行横着划 */}
      {txt.lines > 0 ? (
        <pre key={content} className="h-[calc(4lh+1.5rem)] animate-enter overflow-x-auto rounded-xl bg-sunken px-4 py-3 font-mono" aria-label="前几行预览">
          {txt.text.split('\n').slice(0, 3).join('\n')}
          {txt.lines > 3 ? '\n…' : ''}
        </pre>
      ) : (
        <p key={content} className="min-h-[calc(4lh+1.5rem)] animate-enter rounded-xl bg-warn-soft px-4 py-3 text-warn" role="status">
          {content === 'link' ? noLinksText(list) : '没有能导出的账号：客户已自己改过密码的，分销商拿不到密码。'}
        </p>
      )}
      <p className="min-h-[1lh] text-muted-foreground">
        {txt.lines > 0 && (txt.skipped > 0 ? `跳过 ${txt.skipped} 份：${content === 'link' ? '已停用的没有链接' : '没有账号、已改密或已停用'}` : `${txt.lines} 份都能导出`)}
      </p>
      <Btn tone="hot" full disabled={txt.lines === 0} onClick={() => void copyAll()}>
        复制全部{txt.lines > 0 ? `（${txt.lines} 行）` : ''}
      </Btn>
      <div className="flex gap-2">
        <Btn tone="soft" grow disabled={txt.lines === 0} onClick={saveTxt}>
          存成 txt
        </Btn>
        <Btn tone="soft" grow disabled={list.length === 0} onClick={saveTable}>
          存成 csv
        </Btn>
      </div>
      <Fold title="分隔符与文件说明" hint={content === 'link' ? undefined : `用 ${TXT_SEPARATORS.find((s) => s.value === sep)?.label} 分隔`}>
        {content !== 'link' && <Segmented label="分隔符" value={sep} onChange={setSep} options={TXT_SEPARATORS} className="flex sm:self-start" />}
        <p>txt 一行一份，可以直接导进独角鲸、异次元等发卡网。</p>
        <p>csv 有全部字段，留着自己对账。</p>
        <p>iPhone 存下的文件在「文件」App 的「下载」里。</p>
      </Fold>
    </div>
  )
}
