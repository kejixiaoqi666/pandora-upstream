import { useMemo, useState, type Key } from 'react'
import { formatMoney } from '../../../core/format'
import { navigate, useHashLocation } from '../../../core/router'
import { looksLikeTxHash, payoutReferenceHint } from '../../../core/withdraw-methods'
import { useApi } from '../../../shell/runtime'
import { Button, Empty, FilterTabs, Input, Money, QueryView, Table, Tag, Time, Toolbar, useToast, type TableColumn } from '../../../ui'
import { BatchRunModal } from '../../BatchRunModal'
import { createBatchKeys, sumMinor } from '../../batch'
import { AccountLink, BulkAction, BulkBar, CopyButton } from '../../kit'
import { useInvalidateMarketing, useWithdrawals, type WithdrawalFilter } from '../marketing/queries'
import { paidResponse, type Withdrawal } from '../marketing/schemas'
import css from './Commission.module.css'
import { payoutParts, sharedReferenceMethod, withdrawalOutcome, withdrawalState } from './commission-model'
import { PayDialog, RejectDialog } from './WithdrawalDialogs'

const FILTERS: ReadonlyArray<{ value: WithdrawalFilter; label: string }> = [
  { value: 'open', label: '待处理' },
  { value: 'done', label: '已处理' },
  { value: 'all', label: '全部' },
]

const EMPTY_TITLE: Record<WithdrawalFilter, string> = {
  open: '没有待处理的提现',
  done: '还没有处理完的提现',
  all: '还没有提现申请',
}

type Act = { kind: 'pay' | 'reject'; withdrawal: Withdrawal }

/** 提现：默认只列待处理的；打款与通过是一步（xiaobai 12-24 定），「记录打款」里核对金额、复制账号、填流水号 */
export function Withdrawals() {
  const loc = useHashLocation()
  const api = useApi()
  const toast = useToast()
  const invalidate = useInvalidateMarketing()
  const raw = loc.query.get('status')
  const filter: WithdrawalFilter = raw === 'done' || raw === 'all' ? raw : 'open'
  const list = useWithdrawals(filter)
  const [act, setAct] = useState<Act | null>(null)
  const [picked, setPicked] = useState<ReadonlySet<Key>>(new Set())
  // 打开批量弹窗时记下这批按哪种方式填流水号；跑完列表刷新、勾选变空，弹窗还要留着报结果
  const [batch, setBatch] = useState<string | null>(null)
  const [payRef, setPayRef] = useState('')
  // 标记打款有幂等 scope：按提现 id 记一把键，本次会话里断网重试、「重试失败的」都用同一把，后端回放不重复出账
  const payKeys = useMemo(() => createBatchKeys(), [])

  // 只有「待处理」能勾：里面每一笔都能打款，表头全选就是全部待处理的
  const rows = filter === 'open' ? (list.data ?? []).filter((w) => picked.has(w.id)) : []

  const refMethod = sharedReferenceMethod(rows)

  const onFilter = (next: WithdrawalFilter) => {
    setPicked(new Set())
    navigate('/payment/withdraw', { query: next === 'open' ? undefined : { status: next }, replace: true })
  }

  // 批量结束：失败的留在勾选里，方便重试；成功的从选择里去掉
  const afterBatch = (result: { processed: boolean; failedIds: string[] }) => {
    if (result.processed) setPicked(new Set(result.failedIds))
    setBatch(null)
    setPayRef('')
  }

  return (
    <div>
      {rows.length > 0 && (
        <BulkBar count={rows.length} onClear={() => setPicked(new Set())} note={refMethod === null && 'USDT 要和其他方式分开勾选'}>
          <BulkAction primary disabled={refMethod === null} onClick={() => setBatch(refMethod)}>
            批量记录打款
          </BulkAction>
        </BulkBar>
      )}
      <Toolbar
        className={css.toolbar}
        end={
          filter === 'open' && list.data && list.data.length > 0 ? (
            <span className={css.summary}>
              {list.data.length} 笔待处理，合计 {formatMoney(sumMinor(list.data.map((w) => w.amount)))}
            </span>
          ) : undefined
        }
      >
        <FilterTabs label="提现状态" items={FILTERS} value={filter} onChange={onFilter} />
      </Toolbar>

      <QueryView query={list} rows={6} empty={<Empty bare title={EMPTY_TITLE[filter]} />}>
        {(data) => (
          <Table
            label="提现申请"
            boxed
            fixedLayout
            rows={data}
            rowKey={(w) => w.id}
            columns={withdrawalColumns(filter, setAct)}
            selection={filter === 'open' ? { selected: picked, onChange: setPicked } : undefined}
          />
        )}
      </QueryView>

      <RejectDialog withdrawal={act?.kind === 'reject' ? act.withdrawal : null} onClose={() => setAct(null)} />
      <PayDialog withdrawal={act?.kind === 'pay' ? act.withdrawal : null} onClose={() => setAct(null)} />

      {batch !== null && (
        <BatchRunModal<Withdrawal>
          title="批量记录打款"
          verb="记录打款"
          rows={rows}
          canConfirm={payRef.trim().length > 0 && looksLikeTxHash(batch, payRef)}
          summary={`这批共用一个流水号，如一次批量代付的回单号。本次 ${rows.length} 笔，合计 ${formatMoney(sumMinor(rows.map((w) => w.amount)))}，记录后从账本扣出、不能撤销。`}
          batch={{
            id: (w) => w.id,
            label: (w) => w.email,
            run: async (w) => {
              const body = { payout_reference: payRef.trim() }
              await api.post(`v1/withdrawals/${w.id}/paid`, paidResponse, { body, idempotencyKey: payKeys.keyFor(w.id) })
              payKeys.clear(w.id)
            },
          }}
          onSettled={() => {
            toast('已记录打款')
            void invalidate()
          }}
          onClose={afterBatch}
        >
          <Input label={payoutReferenceHint(batch)} mono value={payRef} onChange={(e) => setPayRef(e.target.value)} data-autofocus="" />
        </BatchRunModal>
      )}
    </div>
  )
}

function StateTag({ status }: { status: string }) {
  const state = withdrawalState(status)
  return <Tag tone={state.tone}>{state.label}</Tag>
}

function withdrawalColumns(filter: WithdrawalFilter, onAct: (act: Act) => void): TableColumn<Withdrawal>[] {
  const actions = (w: Withdrawal) => {
    const state = withdrawalState(w.status)
    if (!state.canPay && !state.canReject) return null
    return (
      <span className={css.acts}>
        {state.canReject && (
          <Button size="sm" onClick={() => onAct({ kind: 'reject', withdrawal: w })}>
            驳回
          </Button>
        )}
        {state.canPay && (
          <Button size="sm" onClick={() => onAct({ kind: 'pay', withdrawal: w })}>
            记录打款
          </Button>
        )}
      </span>
    )
  }
  return [
    {
      key: 'user',
      header: '用户 / 申请时间',
      render: (w) => (
        <>
          <span className={css.wrap}>
            <AccountLink email={w.email} />
          </span>
          <span className={css.time}>
            <Time at={w.requested_at} variant="absolute" />
          </span>
          <div className={`${css.sub} m-only`}>
            <PayoutAccount withdrawal={w} />
            <span>{withdrawalOutcome(w)}</span>
            {actions(w)}
          </div>
        </>
      ),
    },
    {
      key: 'amount',
      header: '金额',
      width: '112px',
      align: 'right',
      render: (w) => (
        <>
          <span className={css.amount} title={`累计获得 ${formatMoney(w.earned_total)}`}>
            <Money minor={w.amount} />
          </span>
          <div className={`${css.sub} m-only`}>
            <StateTag status={w.status} />
          </div>
        </>
      ),
    },
    { key: 'account', header: '收款账号', width: '34%', hideOnMobile: true, render: (w) => <PayoutAccount withdrawal={w} /> },
    { key: 'status', header: '状态', width: '84px', hideOnMobile: true, render: (w) => <StateTag status={w.status} /> },
    // 处理过的没有按钮，按钮那一列就写结果（流水号、实付数量、驳回理由），不另占一列
    filter === 'open'
      ? { key: 'acts', header: '', width: '200px', align: 'right', hideOnMobile: true, render: actions }
      : { key: 'outcome', header: '处理结果', width: '200px', hideOnMobile: true, render: (w) => actions(w) ?? <span className={css.wrap}>{withdrawalOutcome(w)}</span> },
  ]
}

/** 收款方式 + 账号 + 复制：打款时要粘到别处，不用框选 */
function PayoutAccount({ withdrawal }: { withdrawal: Withdrawal }) {
  const { method, account } = payoutParts(withdrawal)
  return (
    <span className={css.account}>
      <span className={css.method}>{method}</span>
      {account ? (
        <span className={css.accountLine}>
          <span className={css.accountText}>{account}</span>
          <CopyButton value={account} label="复制收款账号" />
        </span>
      ) : (
        <span>未填收款信息</span>
      )}
    </span>
  )
}
