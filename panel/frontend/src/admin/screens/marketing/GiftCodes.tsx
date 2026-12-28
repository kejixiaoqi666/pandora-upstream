// 礼品卡批次里的卡码列表与每张卡的操作（从 Gifts.tsx 拆出）

import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import { failureText } from '../../../core/error-ref'
import { formatCount } from '../../../core/format'
import { useApi } from '../../../shell/runtime'
import { Button, Card, Empty, EmptyValue, Pager, QueryView, Select, Table, Tag, type TableColumn, useToast } from '../../../ui'
import { BulkAction, BulkBar } from '../../kit'
import { runBulk } from '../users/row-actions'
import { useCodesReport } from './GenerateCodes'
import local from './Gifts.module.css'
import {
  CODE_BULK_LABEL,
  CODE_STATUS,
  codeBulkPlan,
  type CodeBulkKind,
  batchLabel,
  codeFilterQuery,
  type CodeStatusFilter,
} from './gift-model'
import css from './marketing.module.css'
import { useFailure, useGiftCodes, useInvalidateMarketing } from './queries'
import { toggleResponse, type Batch, type GiftCode } from './schemas'

const CODE_PAGE = 50

const STATUS_OPTIONS: ReadonlyArray<{ value: CodeStatusFilter; label: string }> = [
  { value: '', label: '全部状态' },
  ...(['unused', 'used', 'disabled', 'expired'] as const).map((v) => ({ value: v, label: CODE_STATUS[v]!.label })),
]

export function BatchCodes({ batch, onExport }: { batch: Batch; onExport: () => void }) {
  const [offset, setOffset] = useState(0)
  const [status, setStatus] = useState<CodeStatusFilter>('')
  const [picked, setPicked] = useState<ReadonlySet<string>>(new Set())
  const [busy, setBusy] = useState(false)
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateMarketing()
  const filter = codeFilterQuery(batch.id, status)
  const codes = useGiftCodes({ ...filter, limit: CODE_PAGE, offset })
  // 掩码报表不含明文，直接导出不再确认（第 3 批轻量化）
  const report = useCodesReport()
  const pickedRows = (codes.data?.codes ?? []).filter((c) => picked.has(c.id))
  // 批量条只给一个主按钮：排在前面、对选中的卡能做的那个
  const primaryKind = (['disable', 'restore'] as const).find((k) => codeBulkPlan(pickedRows, k).todo.length > 0)

  const bulk = async (kind: CodeBulkKind) => {
    const plan = codeBulkPlan(pickedRows, kind)
    if (plan.todo.length === 0) return
    setBusy(true)
    try {
      const outcome = await runBulk(
        plan.todo,
        async (c) => {
          await api.post(`v1/gift-cards/codes/${c.id}/toggle`, toggleResponse, { body: { disabled: kind === 'disable' } })
        },
        (c) => c.code_masked,
        (e) => failureText(e, '失败'),
      )
      const parts = [`${CODE_BULK_LABEL[kind]}成功 ${outcome.done} 张`]
      if (plan.skipped.length > 0) parts.push(`跳过 ${plan.skipped.length} 张（状态不符）`)
      if (outcome.failed.length > 0) parts.push(`失败 ${outcome.failed.length} 张（${outcome.failed[0]!.message}）`)
      toast(parts.join('，'), outcome.failed.length > 0 ? 'danger' : 'ok')
      setPicked(new Set())
      void invalidate()
    } catch (e) {
      fail(e)
    } finally {
      setBusy(false)
    }
  }

  const total = codes.data?.total ?? 0
  const scope = `批次 ${batchLabel(batch)}${status ? ` · ${CODE_STATUS[status]!.label}` : ''}${codes.data?.total !== undefined ? ` · 共 ${formatCount(codes.data.total)} 张` : ''}`

  const codeFooter =
    total > CODE_PAGE ? <Pager inline total={total} limit={CODE_PAGE} offset={offset} onChange={(o) => { setOffset(o); setPicked(new Set()) }} /> : undefined

  const codeColumns: readonly TableColumn<GiftCode>[] = [
    {
      key: 'code',
      header: '卡码',
      mono: true,
      render: (c) => c.code_masked,
    },
    {
      key: 'status',
      header: '状态',
      render: (c) => {
        const st = CODE_STATUS[c.status] ?? { label: c.status, tone: 'neutral' as const }
        return <Tag tone={st.tone}>{st.label}</Tag>
      },
    },
    {
      key: 'user',
      header: '兑换人',
      hideOnMobile: true,
      render: (c) => <span className={css.muted}>{c.used_email || <EmptyValue />}</span>,
    },
    {
      key: 'action',
      header: '',
      align: 'right',
      render: (c) => <CodeActionCell code={c} />,
    },
  ]

  return (
    <Card
      flush
      title={<><span className={css.mono}>{batchLabel(batch)}</span> · {batch.template_name}</>}
      extra={
        <>
          <Select
            aria-label="按状态筛选卡码"
            size="sm"
            value={status}
            onChange={(e) => {
              setStatus(e.target.value as CodeStatusFilter)
              setOffset(0)
              setPicked(new Set())
            }}
            options={STATUS_OPTIONS}
          />
          <Button
            size="sm"
            disabled={total === 0}
            busy={report.isPending}
            title={`按当前筛选（${scope}）导出对账用 CSV：卡码只有掩码`}
            onClick={() => report.mutate(filter)}
          >
            导出当前筛选
          </Button>
          {batch.exported_at === null && (
            <Button size="sm" variant="primary" onClick={onExport}>
              一次性导出
            </Button>
          )}
        </>
      }
    >
      {picked.size > 0 && (
        <BulkBar count={picked.size} onClear={() => setPicked(new Set())}>
          {(['disable', 'restore'] as const).map((k) => (
            <BulkAction key={k} primary={k === primaryKind} busy={busy} onClick={() => void bulk(k)} disabled={codeBulkPlan(pickedRows, k).todo.length === 0}>
              批量{CODE_BULK_LABEL[k]}
            </BulkAction>
          ))}
        </BulkBar>
      )}
      <QueryView
        query={codes}
        isEmpty={(d) => d.codes.length === 0}
        empty={<Empty bare title="没有这个状态的码" />}
      >
        {(data) => (
          <Table<GiftCode>
            label={`${batchLabel(batch)} 的卡码`}
            columns={codeColumns}
            rows={data.codes}
            rowKey={(c) => c.id}
            selection={{ selected: picked, onChange: (next) => setPicked(next as Set<string>) }}
            footer={codeFooter}
          />
        )}
      </QueryView>

    </Card>
  )
}

function CodeActionCell({ code: c }: { code: GiftCode }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateMarketing()
  const toggle = useMutation({
    mutationFn: (disabled: boolean) => api.post(`v1/gift-cards/codes/${c.id}/toggle`, toggleResponse, { body: { disabled } }),
    onSuccess: ({ disabled }) => {
      toast(disabled ? '卡码已停用' : '卡码已恢复')
      void invalidate()
    },
    onError: (error) => {
      fail(error)
      void invalidate()
    },
  })
  const action = c.status === 'unused' ? '停用' : c.status === 'disabled' ? '恢复' : null
  if (!action) return null

  return (
    <button
      type="button"
      className={action === '停用' ? local.linkD : local.linkB}
      disabled={toggle.isPending}
      onClick={() => toggle.mutate(c.status === 'unused')}
    >
      {action}
    </button>
  )
}
