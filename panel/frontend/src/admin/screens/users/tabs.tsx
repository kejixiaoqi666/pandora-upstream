import { useState } from 'react'
import { formatBytes, formatDateTime } from '../../../core/format'
import { href, navigate } from '../../../core/router'
import { useMutation } from '@tanstack/react-query'
import { noContent } from '../../../core/api'
import { useApi } from '../../../shell/runtime'
import { Button, ConfirmModal, Empty, Menu, Money, Table, Tag, useToast, type MenuEntry } from '../../../ui'
import { useFailure } from '../../actions'
import { pausedByText, resumedSchema } from '../subscription/inactivity-model'
import { Row, RowList, SectionTitle } from '../../kit'
import { SUB_DIRECT, subActions, type SubAction, type SubActionKey } from './detail'
import { ADJUST_SHORTCUTS, isAdjustShortcut, type AdjustKey } from './adjust'
import { AdjustDialog } from './AdjustDialog'
import { BalanceEntries } from './BalanceEntries'
import { RevealDialog, RotateDialog, TerminateDialog } from './dialogs'
import { ExtendDialog } from './ExtendDialog'
import { GrantTrafficDialog } from './GrantTrafficDialog'
import { useInvalidateUsers, type SubscriptionRow, type UserDetail } from './queries'
import {
  currentSubscription,
  deviceLimitLabel,
  deviceView,
  planKind,
  SUB_STATUS_VIEW,
  subExpiryView,
  subName,
  quotaTraffic,
  trafficQuota,
} from './logic'
import { ORDER_STATUS_VIEW, orderWhat } from '../billing/order-view'
import { QuotaLimitDialog, ResetTrafficDialog } from './SubEditDialogs'
import css from './Subs.module.css'

// 菜单里能打开对话框的操作（order 直接跳订单页，不落状态）。换套餐、改到期、改每期流量、改限速、改设备上限是「调整」的快捷方式，
// 落成 adjust 并带上要定位的那一项（4.7）
type RowAction = {
  kind: 'adjust' | 'extend' | 'traffic' | 'reset' | 'quota' | 'reveal' | 'rotate' | 'terminate'
  id: string
  focus?: AdjustKey
}

/** 订阅：每份一行，常做的三件事直接是按钮。currentOnly 用在概览：只画当前那一份，多份时给「查看全部」 */
export function SubscriptionsTab({ d, now, currentOnly = false, onViewAll }: { d: UserDetail; now: Date; currentOnly?: boolean; onViewAll?: () => void }) {
  const invalidate = useInvalidateUsers()
  const [action, setAction] = useState<RowAction | null>(null)
  const current = currentSubscription(d.subscriptions)
  const ordered = current ? [current, ...d.subscriptions.filter((s) => s !== current)] : d.subscriptions
  const shown = currentOnly ? ordered.slice(0, 1) : ordered
  const close = () => setAction(null)
  const done = () => void invalidate()
  const notDeleted = d.status !== 'deleted'

  const targetSub = action ? d.subscriptions.find((s) => s.id === action.id) ?? null : null
  const pause = usePauseActions(done)

  const run = (key: SubActionKey, s: SubscriptionRow) => {
    if (key === 'order') {
      navigate('/billing/orders', { query: { new: d.id, sub: s.id } })
      return
    }
    if (isAdjustShortcut(key)) {
      setAction({ kind: 'adjust', id: s.id, focus: ADJUST_SHORTCUTS[key] })
      return
    }
    setAction({ kind: key, id: s.id })
  }

  const item = (a: SubAction, s: SubscriptionRow): MenuEntry => ({
    key: a.key,
    label: a.label,
    disabled: a.reason !== null,
    hint: a.reason ?? undefined,
    danger: a.key === 'terminate',
    onSelect: () => run(a.key, s),
  })
  // 「更多」菜单：续费与调整、改单项、订阅链接（复制、换发、暂停、豁免）、终止，四组之间各一条分隔线；灰着的原因来自 subActions
  const menuEntries = (s: SubscriptionRow, actions: readonly SubAction[]): MenuEntry[] =>
    actions.flatMap((a): MenuEntry[] => [
      ...(a.key === 'terminate' ? pause.entries(s) : []),
      ...(a.key === 'period' || a.key === 'reveal' || a.key === 'terminate' ? [{ kind: 'separator' as const, key: `sep-${a.key}` }] : []),
      item(a, s),
    ])

  // 每份一行：表格里的弹出菜单会被 Table 的横向滚动裁掉，所以用 kit 的 RowList（不裁切）装进带框盒子
  const subRow = (s: SubscriptionRow) => {
    const quota = trafficQuota(s.quotas)
    const oneTime = planKind(s) === 'one_time'
    const exp = subExpiryView(s, now)
    const dv = deviceView(s.online_devices, s.device_limit_override ?? s.plan_max_devices ?? 0)
    const src = deviceLimitLabel(s).source
    const tone = (t: string) => (t === 'warn' ? css.toneWarn : t === 'danger' ? css.toneDanger : undefined)
    const st = SUB_STATUS_VIEW[s.status]
    const actions = subActions(s, d.subscriptions, now)
    const traffic = quota ? quotaTraffic(quota) : null
    return (
      <Row
        key={s.id}
        title={
          <>
            {s.label ?? subName(s)}
            <span className={css.planVer}> · v{s.plan_version}</span>
            {s.is_trial && (
              <Tag tone="outline" className={css.trial}>
                试用
              </Tag>
            )}
            {s.paused_by && (
              <Tag tone="warn" className={css.trial}>
                已暂停 · {pausedByText(s.paused_by)}
              </Tag>
            )}
            {s.inactivity_exempt && (
              <Tag tone="outline" className={css.trial}>
                不活跃豁免
              </Tag>
            )}
          </>
        }
        meta={
          <>
            {s.label ? `${s.plan_name} · ` : ''}
            {oneTime ? '一次性套餐' : '订阅套餐'} · <span className={tone(exp.tone)}>{exp.text}</span>
          </>
        }
        extra={
          <>
          <span className={css.subFacts}>
            {traffic ? (
              <span className={css.subTraffic}>
                {quota?.limit !== null && (
                  <span className={css.bar} aria-hidden="true">
                    <i className={traffic.tone === 'warn' ? css.barWarn : traffic.tone === 'danger' ? css.barDanger : undefined} style={{ width: `${traffic.percent}%` }} />
                  </span>
                )}
                <span className={`${css.num} ${tone(traffic.tone) ?? ''}`}>{traffic.text}</span>
                <span className={css.dim}>{oneTime ? '总量，不清零' : '本期'}{traffic.bonus > 0 && `，含送的 ${formatBytes(traffic.bonus)}`}</span>
              </span>
            ) : (
              <span className={css.dim}>没有流量配额</span>
            )}
            <span title={`在线 ${s.online_devices} 台 · 上限${src === 'override' ? '已单独设置' : src === 'plan' ? '跟套餐' : '未设'}`}>
              <span className={css.dim}>设备 </span>
              <span className={`${css.num} ${tone(dv.tone) ?? ''}`}>{dv.text}</span>
            </span>
          </span>
          {notDeleted && (
            <span className={css.subActs}>
              {actions
                .filter((a) => SUB_DIRECT.has(a.key))
                .map((a) => (
                  <Button key={a.key} size="xs" disabled={a.reason !== null} title={a.reason ?? undefined} onClick={() => run(a.key, s)}>
                    {a.label}
                  </Button>
                ))}
              <Menu
                label={`${subName(s)}的更多操作`}
                triggerLabel={`${subName(s)}的更多操作`}
                triggerClassName={css.menuTrigger}
                trigger="更多 ▾"
                align="start"
                entries={menuEntries(
                  s,
                  actions.filter((a) => !SUB_DIRECT.has(a.key)),
                )}
              />
            </span>
          )}
          </>
        }
        value={<Tag tone={st.tone}>{st.label}</Tag>}
        align="start"
      />
    )
  }

  return (
    <>
      <section>
        {currentOnly && (
          <SectionTitle
            action={
              ordered.length > 1 ? (
                <Button size="xs" variant="text" onClick={onViewAll}>
                  查看全部 {ordered.length} 份
                </Button>
              ) : undefined
            }
          >
            当前套餐
          </SectionTitle>
        )}
        {ordered.length === 0 ? (
          <Empty bare title="还没有订阅" description="用户在用户端下单，或在订单页人工开单后，这里会出现订阅。" />
        ) : (
          <div className={css.subBox}>
            <RowList label="订阅">{shown.map(subRow)}</RowList>
          </div>
        )}
      </section>

      {pause.dialog}
      <RevealDialog
        user={d}
        subscriptionId={action?.kind === 'reveal' ? action.id : null}
        open={action?.kind === 'reveal'}
        onClose={close}
      />
      <RotateDialog
        user={d}
        subscriptionId={action?.kind === 'rotate' ? action.id : null}
        open={action?.kind === 'rotate'}
        onClose={close}
        onDone={done}
      />
      <TerminateDialog
        user={d}
        subscriptionId={action?.kind === 'terminate' ? action.id : null}
        open={action?.kind === 'terminate'}
        onClose={close}
        onDone={done}
      />
      <ExtendDialog
        user={d}
        subscriptionId={action?.kind === 'extend' ? action.id : null}
        open={action?.kind === 'extend'}
        onClose={close}
        onDone={done}
        now={now}
      />
      <GrantTrafficDialog
        user={d}
        subscription={action?.kind === 'traffic' ? targetSub : null}
        onClose={close}
        onDone={done}
      />
      <ResetTrafficDialog
        user={{ id: d.id, email: d.email }}
        subscription={action?.kind === 'reset' ? targetSub : null}
        onClose={close}
        onDone={done}
      />
      <QuotaLimitDialog
        subscription={action?.kind === 'quota' ? targetSub : null}
        open={action?.kind === 'quota'}
        onClose={close}
        onDone={done}
      />
      <AdjustDialog
        subscription={action?.kind === 'adjust' ? targetSub : null}
        note={d.admin_note}
        now={now}
        focus={action?.focus ?? null}
        onClose={close}
        onDone={done}
      />
    </>
  )
}

export function OrdersTab({
  d,
  onBalanceOpen,
}: {
  d: UserDetail
  /** 打开调整余额弹窗（挂在详情页上，与页头、行菜单同一个） */
  onBalanceOpen: () => void
}) {
  const notDeleted = d.status !== 'deleted'

  return (
    <>
      <section>
        <div className={css.ordersTop}>
          <div className={css.balanceBlock}>
            <span className={css.balanceLabel}>账户余额</span>
            <Money minor={d.balance} className={css.balanceAmount} />
          </div>
          {/* 已注销的账号只留「调整余额」（只能扣减）：彻底删除前要把余额清零 */}
          {(notDeleted || d.balance > 0) && (
            <div className={css.topActions}>
              <Button size="sm" onClick={onBalanceOpen}>
                调整余额
              </Button>
              {notDeleted && (
                <Button size="sm" onClick={() => navigate('/billing/orders', { query: { new: d.id } })}>
                  新开订单
                </Button>
              )}
            </div>
          )}
        </div>
      </section>

      {/* 按用户 id 作 key：换用户时翻页回到第一页 */}
      <BalanceEntries key={d.id} d={d} />

      <section>
        <SectionTitle hint="最近 20 单">订单</SectionTitle>
        <Table
          boxed
          label="订单"
          columns={[
            {
              key: 'no',
              header: '订单号',
              mono: true,
              render: (o) => (
                <span className={css.oid}>
                  {o.order_no}
                  {o.manual && <Tag tone="outline">人工</Tag>}
                </span>
              ),
            },
            { key: 'what', header: '内容', hideOnMobile: true, render: (o) => <span className={css.dim}>{orderWhat(o)}</span> },
            {
              key: 'time',
              hideOnMobile: true,
              header: '时间',
              width: '136px',
              render: (o) => <span className={css.dim}>{formatDateTime(o.created_at)}</span>,
            },
            {
              key: 'amount',
              header: '金额',
              width: '96px',
              align: 'right',
              render: (o) => <Money minor={o.paid_amount || o.payable_amount} />,
            },
            {
              key: 'status',
              header: '状态',
              width: '80px',
              align: 'right',
              render: (o) => {
                const st = ORDER_STATUS_VIEW[o.status]
                return <Tag tone={st.tone}>{st.label}</Tag>
              },
            },
          ]}
          rows={d.recent_orders}
          rowKey={(o) => o.id}
          onRowClick={(o) => navigate(`/billing/orders/${encodeURIComponent(o.id)}`)}
          empty={
            <Empty bare title="还没有订单" description="用户在用户端下单，或在订单页人工开单后，这里会列出最近 20 单。" />
          }
        />
        {d.recent_orders.length > 0 && (
          <a className={css.allOrdersLink} href={href('/billing/orders', { user_id: d.id })}>
            在订单页查看全部 {d.stats.order_count} 单 →
          </a>
        )}
      </section>
    </>
  )
}

/** 订阅链接暂停 / 恢复与不活跃豁免（12-08）：在菜单的订阅链接那一组；暂停、恢复先确认，豁免直接切换 */
function usePauseActions(done: () => void) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const [confirm, setConfirm] = useState<{ s: SubscriptionRow; kind: 'pause' | 'resume' } | null>(null)
  const pauseM = useMutation({ mutationFn: (id: string) => api.post(`v1/subscriptions/${encodeURIComponent(id)}/pause`, noContent) })
  const resumeM = useMutation({
    mutationFn: (id: string) => api.post('v1/subscription-inactivity/resume', resumedSchema, { body: { ids: [id] } }),
  })
  const exemptM = useMutation({
    mutationFn: (v: { id: string; exempt: boolean }) =>
      api.request(`v1/subscriptions/${encodeURIComponent(v.id)}/inactivity-exempt`, noContent, { method: 'PUT', body: { exempt: v.exempt } }),
  })

  const entries = (s: SubscriptionRow): MenuEntry[] => {
    const live = s.status === 'active'
    return [
      s.paused_by
        ? { kind: 'item', key: 'resume', label: '恢复订阅链接', onSelect: () => setConfirm({ s, kind: 'resume' }) }
        : {
            kind: 'item',
            key: 'pause',
            label: '暂停订阅链接',
            disabled: !live,
            hint: live ? undefined : '不在生效中',
            onSelect: () => setConfirm({ s, kind: 'pause' }),
          },
      {
        kind: 'item',
        key: 'exempt',
        label: s.inactivity_exempt ? '取消不活跃豁免' : '设为不活跃豁免',
        onSelect: () =>
          exemptM.mutate(
            { id: s.id, exempt: !s.inactivity_exempt },
            {
              onSuccess: () => {
                toast(s.inactivity_exempt ? '已取消豁免' : '已设为豁免：长期不用也不会被暂停')
                done()
              },
              onError: (e) => fail(e),
            },
          ),
      },
    ]
  }

  const run = async () => {
    if (!confirm) return
    try {
      if (confirm.kind === 'pause') {
        await pauseM.mutateAsync(confirm.s.id)
        toast('已暂停：这份订阅的链接不再更新')
      } else {
        await resumeM.mutateAsync(confirm.s.id)
        toast('已恢复')
      }
      done()
    } catch (e) {
      fail(e)
    } finally {
      setConfirm(null)
    }
  }

  const dialog = (
    <ConfirmModal
      open={confirm !== null}
      title={confirm ? `${confirm.kind === 'pause' ? '暂停' : '恢复'}「${confirm.s.label ?? subName(confirm.s)}」的订阅链接？` : ''}
      body={
        confirm?.kind === 'pause'
          ? '用户 App 更新订阅只会拿到一条「已暂停」提示，到期日不变；这类暂停只有后台能恢复。'
          : '链接立即恢复更新，不活跃判定从现在重新计时。'
      }
      confirmLabel={confirm?.kind === 'pause' ? '暂停' : '恢复'}
      onConfirm={run}
      onCancel={() => setConfirm(null)}
    />
  )
  return { entries, dialog }
}
