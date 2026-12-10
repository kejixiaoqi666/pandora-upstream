import { useMemo, useState } from 'react'
import { isApiError } from '../../../core/api-error'
import { formatDateTime, formatMoney } from '../../../core/format'
import { href, navigate, useHashLocation } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, Empty, FilterTabs, HoldButton, Modal, Pager, QueryView, Table, Tag, TextArea, Toolbar, useToast, type TableColumn } from '../../../ui'
import { useFailure, useIntentKey } from '../../actions'
import { BatchRunModal } from '../../BatchRunModal'
import { createBatchKeys, sumMinor } from '../../batch'
import { BulkAction, BulkBar } from '../../kit'
import { useInvalidateUsers } from '../users/queries'
import { LATE_PAGE, lateAppliedSchema, useInvalidateBilling, useLatePayments, type LateCase } from './queries'
import css from './Billing.module.css'
import {
  ageDays,
  lateFilterOf,
  lateFilterQuery,
  LATE_FILTERS,
  LATE_STATUS_VIEW,
  lateKindLabel,
  lateReason,
  type LateFilter,
} from './arrears'
import { reasonProblem } from './logic'

type LateAction = 'apply' | 'refund'

const LATE_EMPTY_TITLE: Record<LateFilter, string> = {
  all: '没有待处理到账',
  suspense: '没有待处理的到账',
  applied: '还没有转入余额的记录',
  refunded: '还没有渠道已退款的记录',
}

export function ArrearsTab({ now }: { now: Date }) {
  const location = useHashLocation()
  const api = useApi()
  const toast = useToast()
  const invalidate = useInvalidateBilling()
  const invalidateUsers = useInvalidateUsers()
  const filter: LateFilter = lateFilterOf(location.query.get('s'))
  const offset = Math.max(0, Number.parseInt(location.query.get('o') ?? '', 10) || 0)
  const status = LATE_FILTERS.find(([k]) => k === filter)![2]
  const late = useLatePayments(status, offset)
  const [acting, setActing] = useState<{ c: LateCase; mode: LateAction } | null>(null)
  const [picked, setPicked] = useState<ReadonlySet<string>>(new Set())
  const [batch, setBatch] = useState<LateAction | null>(null)
  const [reason, setReason] = useState('')
  // 转入余额、确认退款都有幂等 scope：按到账 id 记一把键，本次会话里断网重试、「重试失败的」都用同一把，后端回放不重复入账
  const applyKeys = useMemo(() => createBatchKeys(), [])
  const refundKeys = useMemo(() => createBatchKeys(), [])
  // 只有「待处理」页签的行可以批量处理（其余页签都是已了结的记录），所以只在这个页签显示勾选
  const selectable = filter === 'suspense'
  const pickedRows = (late.data?.cases ?? []).filter((c) => picked.has(c.id) && c.status === 'suspense')
  const go = (next: { filter?: LateFilter; offset?: number }) => {
    const f = next.filter ?? filter
    const o = next.offset ?? offset
    setPicked(new Set())
    navigate('/billing/arrears', { replace: true, query: { s: lateFilterQuery(f), o: o || undefined } })
  }

  // 批量结束：失败的留在勾选里一键重试；成功的从选择里去掉
  const afterBatch = (result: { processed: boolean; failedIds: string[] }) => {
    if (result.processed) setPicked(new Set(result.failedIds))
    setBatch(null)
    setReason('')
  }
  const keysFor = (mode: LateAction) => (mode === 'apply' ? applyKeys : refundKeys)
  const pathOf = (mode: LateAction) => (mode === 'apply' ? 'apply-to-balance' : 'mark-refunded')

  const columns: TableColumn<LateCase>[] = [
    {
      // 设计稿用户与原因分两列；960 宽放不下两列不换行的邮箱与单号，上下叠成一格
      key: 'who',
      header: '用户 · 原因',
      render: (c) => (
        <span className={css.stack}>
          <a className={css.link} href={href(`/users/list/${encodeURIComponent(c.user_id)}`)}>
            {c.user_email}
          </a>
          <span className={css.sub2}>{lateReason(c)}</span>
          {/* 手机上金额列收起，金额接在原因下面（改前 375 宽金额被挤成 7 行） */}
          <span className={`${css.sub2} m-only`}>{formatMoney(c.amount)}</span>
        </span>
      ),
    },
    { key: 'amount', header: '金额', width: '110px', align: 'right', hideOnMobile: true, render: (c) => <span className="num">{formatMoney(c.amount)}</span> },
    {
      key: 'age',
      header: '账龄',
      hideOnMobile: true,
      width: '72px',
      align: 'right',
      render: (c) => {
        const days = ageDays(c.received_at, now)
        return (
          <span className={c.status === 'suspense' && days > 30 ? css.tone_danger : css.muted} title={`到账于 ${formatDateTime(c.received_at)}`}>
            {days} 天
          </span>
        )
      },
    },
    {
      key: 'status',
      header: '状态',
      hideOnMobile: true,
      width: '100px',
      render: (c) => {
        const v = LATE_STATUS_VIEW[c.status]
        return (
          <span title={c.resolution_reason ? `${c.resolved_at ? formatDateTime(c.resolved_at) : ''} ${c.resolution_reason}` : undefined}>
            <Tag tone={v.tone}>{v.label}</Tag>
          </span>
        )
      },
    },
    {
      key: 'act',
      header: '',
      width: '200px',
      align: 'right',
      render: (c) =>
        c.status === 'suspense' ? (
          <span className={css.rowActions}>
            <Button size="sm" onClick={() => setActing({ c, mode: 'apply' })}>
              转入余额
            </Button>
            <Button size="sm" onClick={() => setActing({ c, mode: 'refund' })}>
              渠道已退款
            </Button>
          </span>
        ) : null,
    },
  ]

  return (
    <div className={css.page}>
      <Toolbar
        end={
          <span className={css.tsum}>
            待处理合计 <b className={css.num}>{late.data ? formatMoney(late.data.pending_amount) : '…'}</b>
          </span>
        }
      >
        <FilterTabs
          label="到账状态"
          items={LATE_FILTERS.map(([value, label]) => ({ value, label }))}
          value={filter}
          onChange={(f) => go({ filter: f, offset: 0 })}
        />
      </Toolbar>

      {selectable && (
        <BulkBar count={pickedRows.length} onClear={() => setPicked(new Set())}>
          <BulkAction onClick={() => setBatch('apply')} disabled={pickedRows.length === 0}>
            批量转入余额
          </BulkAction>
          <BulkAction onClick={() => setBatch('refund')} disabled={pickedRows.length === 0}>
            批量标记已退款
          </BulkAction>
        </BulkBar>
      )}

      <QueryView
        query={late}
        rows={4}
        isEmpty={(d) => d.cases.length === 0}
        empty={
          <Empty
            bare
            title={LATE_EMPTY_TITLE[filter]}
            description="这里空着是好事：只有「钱已经到账、却找不到可以对应的订单」才会出现，例如订单取消后才到账、续费时订阅已结束。出现后点「转入余额」，这笔钱记给用户。"
          />
        }
      >
        {(d) => {
          const total = d.total
          const showCount = total <= LATE_PAGE
          return (
            <Table
              label="待处理到账列表"
              columns={columns}
              rows={d.cases}
              rowKey={(c) => c.id}
              boxed
              selection={selectable ? { selected: picked, onChange: (next) => setPicked(next as Set<string>) } : undefined}
              footer={
                <>
                  {showCount && <span>共 {total} 条</span>}
                  <Pager inline total={total} limit={LATE_PAGE} offset={offset} onChange={(o) => go({ offset: o })} />
                </>
              }
            />
          )
        }}
      </QueryView>
      {acting && <LateDialog key={acting.c.id + acting.mode} c={acting.c} mode={acting.mode} onClose={() => setActing(null)} />}

      {batch !== null && (
        <BatchRunModal<LateCase>
          title={batch === 'refund' ? '批量标记已退款' : '批量转入余额'}
          verb={batch === 'refund' ? '标记已退款' : '转入余额'}
          rows={pickedRows}
          canConfirm={reasonProblem(reason, '处理原因') === null}
          summary={
            batch === 'refund'
              ? `这批 ${pickedRows.length} 笔共 ${formatMoney(sumMinor(pickedRows.map((c) => c.amount)))} 已由支付渠道原路退回用户：只冲销挂账、不进余额。请先在渠道后台确认都已退款。`
              : `这批 ${pickedRows.length} 笔共 ${formatMoney(sumMinor(pickedRows.map((c) => c.amount)))} 将分别记入各用户余额，记录后不能撤销。`
          }
          batch={{
            id: (c) => c.id,
            label: (c) => c.user_email,
            run: async (c) => {
              const body = { reason: reason.trim() }
              // 路径放进变量:两个分支的字面量在单条流程 LateDialog 里已登记,这里避免拼出 .../x/x
              const path = `v1/late-payments/${encodeURIComponent(c.id)}/${pathOf(batch)}`
              await api.post(path, lateAppliedSchema, { body, idempotencyKey: keysFor(batch).keyFor(c.id) })
              keysFor(batch).clear(c.id)
            },
          }}
          onSettled={() => {
            toast(batch === 'refund' ? '已标记为渠道已原路退款' : '已转入余额')
            void invalidate()
            void invalidateUsers()
          }}
          onClose={afterBatch}
        >
          <TextArea label="处理原因（写入审计，整批共用）" rows={3} value={reason} onChange={(e) => setReason(e.target.value)} data-autofocus="" />
        </BatchRunModal>
      )}
    </div>
  )
}

/** POST v1/late-payments/{id}/apply-to-balance（转入余额）与 /mark-refunded（渠道已原路退款，只冲销挂账、不动余额）：同一个确认框，都要必填的处理原因 */
function LateDialog({ c, mode, onClose }: { c: LateCase; mode: LateAction; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateBilling()
  const invalidateUsers = useInvalidateUsers()
  const [reason, setReason] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const submit = async () => {
    const problem = reasonProblem(reason, '处理原因')
    if (problem) {
      setError(problem)
      throw new Error(problem)
    }
    const body = { reason: reason.trim() }
    setBusy(true)
    try {
      await api.post(`v1/late-payments/${encodeURIComponent(c.id)}/${mode === 'apply' ? 'apply-to-balance' : 'mark-refunded'}`, lateAppliedSchema, { body, idempotencyKey: intent.keyFor([c.id, body]) })
      intent.reset()
      toast(mode === 'apply' ? `已转入 ${c.user_email} 的余额` : '已标记为渠道已原路退款')
      onClose()
    } catch (e) {
      fail(e, { fields: (f) => setError(f.reason ?? Object.values(f).join('；')), intent })
      // 409「已经处理过了」：关框，列表按最新状态重画；断网与 5xx 留着框，用同一把键重试
      if (isApiError(e, 'conflict')) onClose()
      // 抛出让长按键复原，可以改了再按（HoldButton：resolve 才算完成）
      throw e
    } finally {
      setBusy(false)
      void invalidate()
      void invalidateUsers()
    }
  }
  return (
    <Modal
      open
      onClose={onClose}
      dismissible={!busy}
      title={mode === 'apply' ? '转入余额？' : '标记为渠道已原路退款？'}
      actions={
        <>
          <Button size="dialog" onClick={onClose} disabled={busy}>
            取消
          </Button>
          {/* 动钱、撤不回：长按确认（xiaobai 12-06 定） */}
          <HoldButton size="dialog" variant="primary" busy={busy} onConfirm={() => submit()}>
            {mode === 'apply' ? '按住转入余额' : '按住确认已退款'}
          </HoldButton>
        </>
      }
    >
      <div className={css.dialogBody}>
        <p className={css.dialogText}>
          {mode === 'apply'
            ? `${c.user_email} 的余额将增加 ${formatMoney(c.amount)}，这笔待处理到账关闭。（${lateKindLabel(c.case_kind)}）`
            : `这笔 ${formatMoney(c.amount)} 已由支付渠道原路退回给用户：冲销挂账分录并关闭，不会进 ${c.user_email} 的余额。请先在渠道后台确认确实已退款。`}
        </p>
        <TextArea
          label="处理原因（写入审计）"
          rows={3}
          value={reason}
          onChange={(e) => {
            setReason(e.target.value)
            setError('')
          }}
          error={error}
          data-autofocus=""
        />
      </div>
    </Modal>
  )
}
