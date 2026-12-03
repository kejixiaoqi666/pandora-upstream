import { useQuery } from '@tanstack/react-query'
import { saveFile, toCsv } from '../../../core/download'
import { formatMoney } from '../../../core/format'
import { Skeleton, useToast } from '../../../ui'
import { useApi } from '../../../shell/runtime'
import { Btn, Meta, Sheet } from '../../kit'
import { LoadError } from '../common/Blocks'
import { copyText } from '../common/clients'
import { formatDate } from '../common/traffic'
import { fetchResellerItems, type ListFilter } from './api'
import { csvRows, exportName, inOpenOrder, linksText, noLinksText, usableLinks } from './model'
import css from './Reseller.module.css'

/** 导出哪些：刚开的一批（带扣款合计）、列表当前的筛选、逐份勾选的几份、全选当前筛选再排除几份 */
export type ExportSource =
  | { kind: 'batch'; ids: readonly string[]; total: number }
  | { kind: 'filter'; filter: Omit<ListFilter, 'offset'> }
  | { kind: 'picked'; ids: readonly string[] }
  | { kind: 'all'; filter: Omit<ListFilter, 'offset'>; excluded: readonly string[] }

const TITLE: Record<ExportSource['kind'], string> = { batch: '开好了', filter: '导出订阅', picked: '导出选中的订阅', all: '导出选中的订阅' }

async function load(api: ReturnType<typeof useApi>, source: ExportSource) {
  switch (source.kind) {
    case 'filter':
      return fetchResellerItems(api, source.filter)
    case 'all': {
      const out = new Set(source.excluded)
      return (await fetchResellerItems(api, source.filter)).filter((i) => !out.has(i.id))
    }
    case 'batch':
      return inOpenOrder(await fetchResellerItems(api, { state: '', q: '' }, new Set(source.ids)), source.ids)
    case 'picked':
      return fetchResellerItems(api, { state: '', q: '' }, new Set(source.ids))
  }
}

/**
 * 导出弹层：打开时先把要导出的几份连链接取全，按钮再同步地复制、存文件。
 * 不在点按钮之后才去取：iPhone 的 Safari 只认紧跟点击的复制与下载，中间隔一次网络请求会被拦下。
 */
export function ExportSheet({ source, onClose }: { source: ExportSource | null; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const items = useQuery({
    queryKey: ['customer', 'reseller', 'export', source],
    queryFn: () => load(api, source!),
    enabled: source !== null,
    staleTime: 0,
    gcTime: 0,
  })
  const list = items.data ?? []
  const links = usableLinks(list)

  async function copyAll() {
    if (await copyText(links.join('\n'))) toast(`已复制 ${links.length} 条链接`)
    else toast('复制失败，请改用「导出链接」', 'danger')
  }

  function saveLinks() {
    saveFile(new Blob([linksText(list)], { type: 'text/plain;charset=utf-8' }), exportName(new Date(), '链接.txt'))
  }

  function saveTable() {
    saveFile(toCsv(csvRows(list, (iso) => formatDate(iso))), exportName(new Date(), '明细.csv'))
  }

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
      {source?.kind === 'batch' && (
        <Meta>
          开了 <b>{source.ids.length}</b> 份，从余额扣了 <b>{formatMoney(source.total)}</b>。每一份都是「待激活」，客户第一次在 App 里用时才开始算到期；你自己在 App 里试用也会开始算。
        </Meta>
      )}
      {items.isError ? (
        <LoadError error={items.error} what="要导出的订阅" onRetry={() => void items.refetch()} />
      ) : items.isPending ? (
        <Skeleton height={120} />
      ) : (
        <div className={css.form}>
          {source?.kind !== 'batch' && (
            <Meta>
              共 <b>{list.length}</b> 份，其中 <b>{links.length}</b> 份有链接{links.length < list.length ? '（已停用的没有链接，不进链接文件）' : ''}。
            </Meta>
          )}
          {links.length === 0 && (
            <p className={css.warn} role="status">
              {noLinksText(list)}
            </p>
          )}
          <Btn tone="hot" full disabled={links.length === 0} onClick={() => void copyAll()}>
            复制全部链接{links.length > 0 ? `（${links.length} 条）` : ''}
          </Btn>
          <div className={css.exportBtns}>
            <Btn tone="soft" grow disabled={links.length === 0} onClick={saveLinks}>
              导出链接 txt
            </Btn>
            <Btn tone="soft" grow disabled={list.length === 0} onClick={saveTable}>
              导出表格 csv
            </Btn>
          </div>
          <Meta size="sm">
            「导出链接」是一行一条的纯文本，可以直接在发卡网批量添加卡密；「导出表格」带备注、到期与流量，留着自己对账。手机上用「复制全部链接」最方便；iPhone 存下的文件在「文件」App 的「下载」里。
          </Meta>
        </div>
      )}
    </Sheet>
  )
}
