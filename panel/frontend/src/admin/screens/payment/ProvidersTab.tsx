import { copyText } from '../../../core/clipboard'
import { noContent } from '../../../core/api'
import { useMutation } from '@tanstack/react-query'
import { PlusSignIcon } from '@hugeicons-pro/core-stroke-rounded'
import { useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, ConfirmModal, Empty, Menu, QueryView, Segmented, Switch, Table, Tag, useToast, type TableColumn } from '../../../ui'
import { EmptyArt, PageActions, StatusDot } from '../../kit'
import { useFailure } from '../../actions'
import { toggledSchema, useInvalidateBilling, useProviders, useTestProvider, type Provider } from '../billing/queries'
import css from '../billing/Billing.module.css'
import {
  commonMinAmount,
  providerMode,
  providerNote,
  providerRowEntries,
  providerTag,
  providerTestText,
  rateLabel,
  routeView,
  supportsRoutingRole,
  todayLabel,
  moveCode,
  toggleBody,
  type ProviderMode,
  type ProviderRowKey,
} from './providers'
import { isEditableProvider } from './provider-form'
import { isOffline } from '../billing/logic'
import { CallbackBaseCard } from './CallbackBaseCard'
import { ProviderDialog } from './ProviderDialog'

interface Pending {
  p: Provider
  target: ProviderMode
}

export function ProvidersTab({ now }: { now: Date }) {
  const providers = useProviders()
  const move = useMoveProvider()
  const test = useTestRow()
  const copyUrl = useCopyUrl()
  const [pending, setPending] = useState<Pending | null>(null)
  // null = 关；'new' = 新建；Provider = 编辑这一条
  const [form, setForm] = useState<Provider | 'new' | null>(null)

  return (
    <div className={css.page}>
      <PageActions>
        <Button variant="primary" icon={PlusSignIcon} onClick={() => setForm('new')}>
          新建渠道
        </Button>
      </PageActions>
      <QueryView query={providers} isEmpty={(d) => d.length === 0} empty={<Empty icon={<EmptyArt module="payment" />} title="还没有支付渠道" description="点「新建渠道」接入易支付、BTCPay Server 或 CoinPayments。" />}>
        {(rows) => (
          <ProviderTable
            rows={rows}
            now={now}
            onToggle={(target, p) => setPending({ p, target })}
            onEdit={setForm}
            onMove={(p, dir) => void move(rows, p, dir)}
            onTest={(p) => void test(p)}
            onCopyUrl={(p) => void copyUrl(p)}
          />
        )}
      </QueryView>
      {/* 「回调地址」卡是唯一配置回调前缀的地方，设计稿没画但保留在表格下方 */}
      <CallbackBaseCard />
      <ToggleDialog pending={pending} onClose={() => setPending(null)} />
      <ProviderDialog open={form !== null} editing={form === 'new' ? null : form} onClose={() => setForm(null)} />
    </div>
  )
}

const roles = [
  { value: 'primary', label: '优先' },
  { value: 'normal', label: '自动' },
  { value: 'backup', label: '备用' },
] as const

function ProviderTable({
  rows,
  now,
  onToggle,
  onEdit,
  onMove,
  onTest,
  onCopyUrl,
}: {
  rows: Provider[]
  now: Date
  onToggle: (target: ProviderMode, p: Provider) => void
  onEdit: (p: Provider) => void
  onMove: (p: Provider, dir: -1 | 1) => void
  onTest: (p: Provider) => void
  onCopyUrl: (p: Provider) => void
}) {
  const api = useApi()
  const fail = useFailure()
  const invalidate = useInvalidateBilling()
  const role = useMutation({
    mutationFn: ({ code, routing_role }: Pick<Provider, 'code' | 'routing_role'>) =>
      api.put(`v1/payment-providers/${encodeURIComponent(code)}/routing-role`, noContent, { body: { routing_role } }),
    onError: (error) => fail(error),
    // 更换优先渠道时，原渠道会转为自动，等整表刷新完再允许下一次切换。
    onSettled: () => invalidate(),
  })
  const run = (p: Provider, key: ProviderRowKey) => {
    if (key === 'up') onMove(p, -1)
    else if (key === 'down') onMove(p, 1)
    else if (key === 'test') onTest(p)
    else if (key === 'copyUrl') onCopyUrl(p)
    else onToggle('off', p)
  }
  const commonMin = commonMinAmount(rows)
  const columns: TableColumn<Provider>[] = [
    {
      key: 'name',
      header: '渠道',
      // 方式健康跟在渠道说明下，和渠道本身的收新单开关分开。
      render: (p) => {
        const note = providerNote(p, now, commonMin)
        const tag = providerTag(p)
        return (
          <span className={css.stack}>
            {/* 标签固定在名称格右端，各行对齐 */}
            <span className={`tag-end ${css.providerName}`}>
              <b title={isOffline(p) ? '线下收款与「标记已支付」记在这里，结账页不显示' : undefined}>{p.display_name}</b>
              <span>{tag && <Tag tone={tag.tone}>{tag.label}</Tag>}</span>
            </span>
            <div className={css.providerLines}>
              <span className={note.tone === 'danger' ? css.tone_danger : undefined}>{note.text}</span>
              <span className="m-only">
                今日成交 {todayLabel(p.today)} · 成功率 {rateLabel(p.success_rate_24h)}
              </span>
            </div>
            {p.routes?.map((route) => {
              const view = routeView(route)
              return (
                <span key={route.method} className={css.providerLines}>
                  <span className={css.routeStats}>
                    <span>{view.method} <StatusDot tone={view.tone}>{view.label}</StatusDot></span>
                    <span title="每位用户只计一次，单纯未支付不计入样本">{view.sample}</span>
                    <span>相对权重 {route.weight}</span>
                  </span>
                  {view.issue && <span>{view.issue}</span>}
                </span>
              )
            })}
          </span>
        )
      },
    },
    { key: 'today', header: '今日成交', width: '110px', align: 'right', hideOnMobile: true, render: (p) => <span className="num">{todayLabel(p.today)}</span> },
    {
      key: 'rate',
      header: (
        <span title="近 24 小时进入终态的支付尝试里成功的比例">成功率</span>
      ),
      width: '90px',
      align: 'right',
      hideOnMobile: true,
      render: (p) => <span className="num">{rateLabel(p.success_rate_24h)}</span>,
    },
    {
      key: 'routing_role',
      header: '收款角色',
      width: '190px',
      render: (p) => supportsRoutingRole(p) && (
        <div aria-busy={role.isPending} onClick={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()}>
          <Segmented
            label={`${p.display_name} 收款角色`}
            size="sm"
            options={roles}
            value={p.routing_role}
            onChange={(routing_role) => {
              if (!role.isPending && routing_role !== p.routing_role) role.mutate({ code: p.code, routing_role })
            }}
          />
        </div>
      ),
    },
    {
      key: 'act',
      header: '收新单',
      width: '180px',
      align: 'right',
      render: (p) => {
        if (isOffline(p)) return null
        return (
          // 行内控件不触发整行的「打开编辑」
          <span className={css.rowActions} onClick={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()}>
            <Switch aria-label={`${p.display_name} 收新单`} checked={providerMode(p) === 'on'} onChange={(e) => onToggle(e.target.checked ? 'on' : 'paused', p)} />
            {isEditableProvider(p) && (
              <Button variant="text" size="xs" onClick={() => onEdit(p)}>
                编辑
              </Button>
            )}
            <Menu
              label={`${p.display_name} 的操作`}
              triggerLabel={`${p.display_name} 的操作`}
              triggerClassName={css.menuTrigger}
              trigger={<span aria-hidden="true">⋯</span>}
              align="end"
              entries={providerRowEntries(p, rows).map((e) => ({ kind: 'item' as const, key: e.key, label: e.label, danger: e.danger, disabled: e.reason !== null, hint: e.reason ?? undefined, onSelect: () => run(p, e.key) }))}
            />
          </span>
        )
      },
    },
  ]
  return (
    <div>
      {rows.some(supportsRoutingRole) && <p className={css.routingHelp}>仅适用于微信支付和支付宝。最多可选一个优先渠道，不指定时由系统自动分配。其他渠道都不可用时才启用备用渠道。</p>}
      <Table label="支付渠道列表" columns={columns} rows={rows} rowKey={(p) => p.id} onRowClick={(p) => isEditableProvider(p) && onEdit(p)} />
    </div>
  )
}

/** ⋯ 里「复制回调地址」：回调地址原来每行常驻一行长网址，只有去渠道后台填的那一刻才要用 */
function useCopyUrl() {
  const toast = useToast()
  return async (p: Provider) => {
    if (await copyText(p.notify_url)) toast(`已复制 ${p.display_name} 的回调地址`)
    else toast(`复制失败，回调地址：${p.notify_url}`, 'danger')
  }
}

/** 行上「测试连通」：用已保存的配置测一次，结果用提示条说 */
function useTestRow() {
  const test = useTestProvider()
  const toast = useToast()
  const fail = useFailure()
  return async (p: Provider) => {
    try {
      const r = providerTestText(await test(p.code))
      toast(`${p.display_name}：${r.text}`, r.tone === 'ok' ? 'ok' : 'danger')
    } catch (e) {
      fail(e)
    }
  }
}

/** 上移 / 下移一位：POST v1/payment-providers/order，按新顺序传全部渠道代码；顺序同时决定用户端结账页的先后 */
function useMoveProvider() {
  const api = useApi()
  const fail = useFailure()
  const invalidate = useInvalidateBilling()
  return async (rows: Provider[], p: Provider, dir: -1 | 1) => {
    const codes = moveCode(rows, p.code, dir)
    if (!codes) return
    try {
      await api.post('v1/payment-providers/order', toggledSchema, { body: { codes } })
    } catch (e) {
      fail(e)
    } finally {
      void invalidate()
    }
  }
}

const COPY: Record<ProviderMode, { title: (n: string) => string; body: string; confirm: string; danger: boolean }> = {
  on: { title: (n) => `启用 ${n}？`, body: '用户端结账页最多 5 分钟内出现这个渠道。', confirm: '启用', danger: false },
  paused: { title: (n) => `${n} 暂停收新单？`, body: '用户端结账页最多 5 分钟内不再显示这个渠道，进行中的支付仍会回调。', confirm: '暂停收新单', danger: true },
  off: {
    title: (n) => `完全停用 ${n}？`,
    body: '结账页不再显示，渠道回调也不再处理：进行中的支付即使到账也不会自动入账，需要人工核对后「标记已支付」。一般暂停收新单就够了。',
    confirm: '完全停用',
    danger: true,
  },
}

/** POST v1/payment-providers/{code}/toggle：两个布尔都要传（漏传按 false） */
function ToggleDialog({ pending, onClose }: { pending: Pending | null; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateBilling()
  const copy = pending ? COPY[pending.target] : COPY.on
  const confirm = async () => {
    if (!pending) return
    try {
      await api.post(`v1/payment-providers/${encodeURIComponent(pending.p.code)}/toggle`, toggledSchema, { body: toggleBody(pending.target) })
      toast(pending.target === 'on' ? `${pending.p.display_name} 已启用` : pending.target === 'paused' ? `${pending.p.display_name} 已停止收新单` : `${pending.p.display_name} 已完全停用`)
      onClose()
    } catch (e) {
      fail(e)
    } finally {
      void invalidate()
    }
  }
  const noCreds = pending?.target === 'on' && !pending.p.has_credentials
  return (
    <ConfirmModal
      open={pending !== null}
      title={copy.title(pending?.p.display_name ?? '')}
      body={noCreds ? `${copy.body}注意：这个渠道还没有配置凭据，用户选了也付不了款。` : copy.body}
      confirmLabel={copy.confirm}
      tone={copy.danger ? 'danger' : 'primary'}
      onCancel={onClose}
      onConfirm={confirm}
    />
  )
}
