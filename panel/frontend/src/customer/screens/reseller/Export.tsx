import { useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { saveFile, toCsv } from '../../../core/download'
import { formatMoney } from '../../../core/format'
import { Segmented, Skeleton, useToast } from '../../../ui'
import { useApi } from '../../../shell/runtime'
import { Btn, Meta, Sheet } from '../../kit'
import { LoadError } from '../common/Blocks'
import { copyText } from '../../../core/clipboard'
import { formatDate } from '../common/traffic'
import { fetchResellerItems, type ListFilter } from './queries'
import { csvRows, exportName, exportTxt, inOpenOrder, noLinksText, TXT_CONTENTS, TXT_SEPARATORS, type TxtContent } from './logic'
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
      return inOpenOrder(await fetchResellerItems(api, { state: '', q: '', sort: 'new', quick: '' }, new Set(source.ids)), source.ids)
    case 'picked':
      return fetchResellerItems(api, { state: '', q: '', sort: 'new', quick: '' }, new Set(source.ids))
  }
}

/**
 * 导出弹层：打开时先把要导出的几份连账号、密码、链接取全，按钮再同步地复制、存文件。
 * 不在点按钮之后才去取：iPhone 的 Safari 只认紧跟点击的复制与下载，中间隔一次网络请求会被拦下。
 * txt 给发卡网（独角鲸、异次元等）批量添加卡密：一张卡一行，内容与分隔符自选；csv 是全部字段，自己对账。
 */
export function ExportSheet({ source, onClose }: { source: ExportSource | null; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const [content, setContent] = useState<TxtContent>('both')
  const [sep, setSep] = useState('----')
  const items = useQuery({
    queryKey: ['customer', 'reseller', 'export', source],
    queryFn: () => load(api, source!),
    enabled: source !== null,
    staleTime: 0,
    gcTime: 0,
  })
  const list = items.data ?? []
  const txt = exportTxt(list, content, sep)

  async function copyAll() {
    if (await copyText(txt.text.trimEnd())) toast(`已复制 ${txt.lines} 行`)
    else toast('复制失败，请改用「导出 txt」', 'danger')
  }

  function saveTxt() {
    saveFile(new Blob([txt.text], { type: 'text/plain;charset=utf-8' }), exportName(new Date(), '卡密.txt'))
  }

  function saveTable() {
    saveFile(toCsv(csvRows(list, (iso) => formatDate(iso))), exportName(new Date(), '明细.csv'))
  }

  return (
    <Sheet
      open={source !== null}
      onClose={onClose}
      title={source ? TITLE[source.kind] : ''}
      size={520}
      actions={
        <Btn tone="soft" onClick={onClose}>
          完成
        </Btn>
      }
    >
      {source?.kind === 'batch' && (
        <Meta>
          开了 <b>{source.ids.length}</b> 份，从余额扣了 <b>{formatMoney(source.total)}</b>。每一份都是「待激活」，客户第一次用、产生流量时才开始算到期；你自己在 App 里试用也会开始算。
        </Meta>
      )}
      {items.isError ? (
        <LoadError error={items.error} what="要导出的订阅" onRetry={() => void items.refetch()} />
      ) : items.isPending ? (
        <Skeleton height={160} />
      ) : (
        <div className={css.form}>
          <div className={css.exportOpts}>
            <div className={css.exportOpt}>
              <span>每行内容</span>
              <Segmented size="sm" label="每行内容" value={content} onChange={setContent} options={TXT_CONTENTS} />
            </div>
            {content !== 'link' && (
              <div className={css.exportOpt}>
                <span>分隔符</span>
                <Segmented size="sm" label="分隔符" value={sep} onChange={setSep} options={TXT_SEPARATORS} />
              </div>
            )}
          </div>
          <Meta size="sm">
            共 <b>{list.length}</b> 份，能导出 <b>{txt.lines}</b> 行
            {txt.skipped > 0 ? `；跳过 ${txt.skipped} 份（${content === 'link' ? '已停用的没有链接' : '没有账号、客户已自己改密或已停用的'}）` : ''}。
          </Meta>
          {txt.lines > 0 ? (
            <pre className={css.exportPreview} aria-label="前几行预览">
              {txt.text.split('\n').slice(0, 3).join('\n')}
              {txt.lines > 3 ? '\n…' : ''}
            </pre>
          ) : (
            <p className={css.warn} role="status">
              {content === 'link' ? noLinksText(list) : '没有能导出的账号：客户已自己改过密码的，分销商拿不到密码。'}
            </p>
          )}
          <Btn tone="hot" full disabled={txt.lines === 0} onClick={() => void copyAll()}>
            复制全部{txt.lines > 0 ? `（${txt.lines} 行）` : ''}
          </Btn>
          <div className={css.exportBtns}>
            <Btn tone="soft" grow disabled={txt.lines === 0} onClick={saveTxt}>
              导出 txt
            </Btn>
            <Btn tone="soft" grow disabled={list.length === 0} onClick={saveTable}>
              导出 csv（全部字段）
            </Btn>
          </div>
          <Meta size="sm">
            txt 一张卡一行，可以直接在独角鲸、异次元等发卡网批量添加卡密；csv 带备注、订阅 ID、账号、密码、链接、到期与流量，留着自己对账。iPhone 存下的文件在「文件」App 的「下载」里。
          </Meta>
        </div>
      )}
    </Sheet>
  )
}
