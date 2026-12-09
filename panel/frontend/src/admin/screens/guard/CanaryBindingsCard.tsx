import { useState } from 'react'
import { formatDateTime } from '../../../core/format'
import { Button, Card, ConfirmModal, Input, Pager, QueryView, Segmented, Table, Tag, useToast, type TableColumn } from '../../../ui'
import { CANARY_STATUS_LABEL, canaryAccountId, canaryStatusTone, rollbackReasonProblem } from './behavior-logic'
import { useCanaries, useRollbackCanary } from './behavior-queries'
import type { CanaryBinding } from './behavior-schemas'
import { useFailure, useIntentKey, useInvalidateGuard } from './queries'
import css from './guard.module.css'

const PAGE = 10
type CanaryFilter = '' | 'observing' | 'confirmed_insider' | 'cleared' | 'rolled_back'

export interface CanaryBindingsCardProps {
  onOpenAccount: (userId: string) => void
}

/** 唯一诱饵追踪与误伤一键回滚：展示已人工签发的专属复合诱饵、领走先验、自测过滤与敌意命中 */
export function CanaryBindingsCard({ onOpenAccount }: CanaryBindingsCardProps) {
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateGuard()
  const intent = useIntentKey()
  const [status, setStatus] = useState<CanaryFilter>('')
  const [offset, setOffset] = useState(0)
  const [rollingBack, setRollingBack] = useState<CanaryBinding | null>(null)
  const [reason, setReason] = useState('')
  const [reasonErr, setReasonErr] = useState<string | undefined>()

  const list = useCanaries({ ...(status ? { status } : {}), limit: PAGE, offset })
  const rollback = useRollbackCanary()

  const openRollback = (b: CanaryBinding) => {
    setRollingBack(b)
    setReason('')
    setReasonErr(undefined)
  }

  const submitRollback = async () => {
    if (!rollingBack) return
    const problem = rollbackReasonProblem(reason)
    if (problem) {
      setReasonErr(problem)
      return
    }
    const key = intent.keyFor([rollingBack.binding_id, reason.trim()])
    try {
      await rollback.mutateAsync({
        bindingId: rollingBack.binding_id,
        reason: reason.trim(),
        idempotencyKey: key,
      })
      intent.reset()
      toast('已回滚并作废该诱饵槽位')
      setRollingBack(null)
      void invalidate()
    } catch (e) {
      fail(e, { intent })
    }
  }

  const columns: TableColumn<CanaryBinding>[] = [
    {
      key: 'account',
      header: '账号',
      render: (b) => {
        const uid = canaryAccountId(b)
        const label = b.email || (uid ? uid.slice(0, 8) : b.binding_id.slice(0, 8))
        return (
          <>
            {uid ? (
              <button type="button" className={css.link} onClick={() => onOpenAccount(uid)}>
                {label}
              </button>
            ) : (
              <span>{label}</span>
            )}
            <div className={`${css.mobileOnly} ${css.mono}`}>
              {b.bait_host}:{b.bait_port}
            </div>
          </>
        )
      },
    },
    {
      key: 'status',
      header: '状态',
      width: '116px',
      render: (b) => <Tag tone={canaryStatusTone(b.status)}>{CANARY_STATUS_LABEL[b.status] ?? b.status}</Tag>,
    },
    {
      key: 'bait',
      header: '唯一诱饵凭据（Host / SNI / IP:Port）',
      fill: true,
      hideOnMobile: true,
      render: (b) => (
        <span className={css.mono}>
          {b.bait_host} · {b.bait_sni} · {b.bait_ip}:{b.bait_port}
        </span>
      ),
    },
    {
      key: 'metrics',
      header: '先验领走 / 自测 / 敌意',
      width: '190px',
      hideOnMobile: true,
      render: (b) => (
        <span className="num">
          领走 {b.delivered_pulls} · 自测 {b.self_check_hits} · 敌意 {b.hostile_hits}
        </span>
      ),
    },
    {
      key: 'at',
      header: '签发时间',
      width: '156px',
      hideOnMobile: true,
      hideBelow: 'tight',
      render: (b) => <span className={css.time}>{formatDateTime(b.assigned_at)}</span>,
    },
    {
      key: 'actions',
      header: '',
      width: '96px',
      align: 'right',
      render: (b) =>
        !b.retired && b.status !== 'rolled_back' ? (
          <Button size="sm" onClick={() => openRollback(b)}>
            一键回滚
          </Button>
        ) : (
          <span className={css.muted}>{b.status === 'rolled_back' ? '已回滚' : '已结束'}</span>
        ),
    },
  ]

  return (
    <Card
      title="唯一诱饵追踪"
      subtitle="已签发专属诱饵的领走先验、自测过滤与坐实进度"
      extra={
        <Segmented<CanaryFilter>
          size="sm"
          label="诱饵状态筛选"
          value={status}
          onChange={(next) => {
            setStatus(next)
            setOffset(0)
          }}
          options={[
            { value: '', label: '全部' },
            { value: 'observing', label: '观察中' },
            { value: 'confirmed_insider', label: '已坐实' },
            { value: 'cleared', label: '已清白' },
            { value: 'rolled_back', label: '已回滚' },
          ]}
        />
      }
      flush
    >
      <QueryView
        query={list}
        rows={3}
        isEmpty={(d) => d.canaries.length === 0}
        empty={
          <p className={css.reasonRow}>
            <span className={css.muted}>没有符合条件的唯一诱饵绑定记录。</span>
          </p>
        }
      >
        {(d) => (
          <Table<CanaryBinding>
            label="唯一诱饵追踪"
            columns={columns}
            rows={d.canaries}
            rowKey={(b) => b.binding_id}
            footer={
              d.total > PAGE ? (
                <Pager inline total={d.total} limit={PAGE} offset={offset} onChange={setOffset} />
              ) : (
                <span className={css.footText}>共 {d.total} 条诱饵记录</span>
              )
            }
          />
        )}
      </QueryView>

      <ConfirmModal
        open={rollingBack !== null}
        title="回滚唯一诱饵"
        confirmLabel="确认回滚并作废诱饵"
        onCancel={() => setRollingBack(null)}
        onConfirm={submitRollback}
        body={
          rollingBack ? (
            <div className={css.modalFields}>
              <p className={css.modalLead}>
                将立即作废诱饵槽位 <span className={css.mono}>{rollingBack.bait_ip}:{rollingBack.bait_port}</span>（<span className={css.mono}>{rollingBack.bait_host}</span>）并将账号移出观察组，防止残留探测继续误归因。
              </p>
              <Input
                label="回滚原因"
                hint="必填，最多 200 个字"
                value={reason}
                error={reasonErr}
                onChange={(e) => {
                  setReason(e.target.value)
                  setReasonErr(undefined)
                }}
              />
            </div>
          ) : null
        }
      />
    </Card>
  )
}
