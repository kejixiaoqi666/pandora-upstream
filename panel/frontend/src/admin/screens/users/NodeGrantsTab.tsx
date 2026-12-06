// 用户详情「独立节点」页签：把某个节点单独授权给这个账号（不看权限组）。一条授权放进他的一份订阅：只出现在那一份里、
// 只放行他；用户买的单独计流量（每月按购买日清零，00183），后台加的不限流量、流量记在那一份上；那一份不能用了节点暂停，
// 等换一份放（不自动换）。可以设到期日、换一份放，也可以随时收回。
import { useState } from 'react'
import { formatDateTime } from '../../../core/format'
import { useApi } from '../../../shell/runtime'
import { Button, Empty, HoldButton, Input, QueryView, Select, Table, Tag, TextArea, useToast } from '../../../ui'
import { useFailure, useIntentKey } from '../../actions'
import { Callout, SectionTitle } from '../../kit'
import { useNodes } from '../nodes/queries'
import type { UserDetail } from './api'
import { subLabel, subName } from './model'
import { ActionModal } from './dialogs'
import { expiryFromDate, GRANT_NOTE_MAX, grantableNodes, grantFormErrors, grantRevokedSchema, grantSchema, grantState, grantTrafficLines, sortGrants, useInvalidateGrants, useUserGrants, type Grant } from './grants'
import css from './Users.module.css'

/** 只写到日（2026-12-01）：表里放不下时分，完整时间在悬停提示里 */
const dayOf = (at: string) => formatDateTime(at).slice(0, 10)

export function NodeGrantsTab({ d, now }: { d: UserDetail; now: Date }) {
  const q = useUserGrants(d.id)
  const [adding, setAdding] = useState(false)
  const [revoking, setRevoking] = useState<Grant | null>(null)
  const [moving, setMoving] = useState<Grant | null>(null)
  const deleted = d.status === 'deleted'
  const hasSub = d.subscriptions.some((s) => s.status === 'active')

  return (
    <section>
      <SectionTitle
        hint="单独授权给这个账号的节点，放进他的一份订阅 · 买的单独计流量，后台加的流量记在那一份上"
        action={
          !deleted && (
            <Button size="sm" variant="primary" onClick={() => setAdding(true)}>
              添加节点
            </Button>
          )
        }
      >
        独立节点
      </SectionTitle>
      {!hasSub && !deleted && <Callout>这个账号目前没有生效的订阅。独立节点要和订阅一起用：订阅生效后才会出现在他的订阅里、才放行。</Callout>}
      <QueryView
        query={q}
        rows={3}
        isEmpty={(p) => p.grants.length === 0}
        empty={<Empty bare title="还没有独立节点" description="点「添加节点」把某个节点单独给这个账号，不用改他的套餐。" />}
      >
        {(page) => (
          <Table
            boxed
            label="独立节点"
            rowKey={(r) => r.id}
            rows={sortGrants(page.grants)}
            // 不随内容乱折行（摘自朋友版 4fe704ba9，朋友版用户 12-01：换行太丑）：这张表在详情右栏旁边只有约 600–800 宽，
            // 收成五列、定宽；节点格是节点名 / 本期流量 / 备注，到期格是到期日 / 授权日，每行单行省略、悬停看全文
            fixedLayout
            columns={[
              {
                key: 'node',
                header: '节点 · 流量',
                render: (r) => {
                  const traffic = grantTrafficLines(r.traffic)
                  return (
                    <span className={css.cellStack}>
                      <strong className={css.cellLine} title={r.node_name}>
                        {r.node_name}
                      </strong>
                      {traffic.map((line) => (
                        <span key={line} className={`${css.cellLine} ${css.small}`} title={r.traffic ? `${traffic[0]} · ${formatDateTime(r.traffic.reset_at)} 清零` : traffic[0]}>
                          {line}
                        </span>
                      ))}
                      {r.note && (
                        <span className={`${css.cellLine} ${css.small}`} title={r.note}>
                          备注：{r.note}
                        </span>
                      )}
                    </span>
                  )
                },
              },
              {
                key: 'state',
                header: '状态',
                width: '92px',
                render: (r) => {
                  const s = grantState(r, now)
                  return (
                    <span className={css.cellActs}>
                      <Tag tone={s.tone}>{s.label}</Tag>
                    </span>
                  )
                },
              },
              {
                key: 'sub',
                header: '放在哪一份',
                // 定宽让出位置给节点格的流量两行；套餐名放不下省略，悬停看全文
                width: '110px',
                hideOnMobile: true,
                render: (r) => {
                  if (r.subscription_id === null) return <Tag tone="warn">还没放</Tag>
                  const sub = d.subscriptions.find((x) => x.id === r.subscription_id)
                  const text = sub ? subLabel(sub) : '已删除的一份'
                  return (
                    <span className={`${css.cellLine} ${css.muted}`} title={text}>
                      {text}
                    </span>
                  )
                },
              },
              {
                key: 'exp',
                header: '到期 · 授权',
                width: '120px',
                render: (r) => (
                  <span className={css.cellStack} title={`到期 ${r.expires_at ? formatDateTime(r.expires_at) : '长期有效'} · 授权于 ${formatDateTime(r.created_at)}`}>
                    <span className={`${css.cellLine} ${css.muted}`}>{r.expires_at ? dayOf(r.expires_at) : '长期有效'}</span>
                    <span className={`${css.cellLine} ${css.small}`}>{dayOf(r.created_at)} 授权</span>
                  </span>
                ),
              },
              {
                key: 'op',
                header: '',
                width: '128px',
                align: 'right',
                render: (r) =>
                  r.effective && !deleted ? (
                    <span className={css.cellActs}>
                      <Button size="sm" variant="text" onClick={() => setMoving(r)}>
                        换一份放
                      </Button>
                      <Button size="sm" variant="text" onClick={() => setRevoking(r)}>
                        收回
                      </Button>
                    </span>
                  ) : null,
              },
            ]}
            footer={<span>共 {page.grants.length} 条</span>}
          />
        )}
      </QueryView>
      <AddGrantDialog d={d} open={adding} grants={q.data?.grants ?? []} now={now} onClose={() => setAdding(false)} />
      <RevokeGrantDialog grant={revoking} onClose={() => setRevoking(null)} />
      <MoveGrantDialog key={moving?.id ?? 'none'} d={d} grant={moving} onClose={() => setMoving(null)} />
    </section>
  )
}

function AddGrantDialog({ d, open, grants, now, onClose }: { d: UserDetail; open: boolean; grants: readonly Grant[]; now: Date; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateGrants()
  const nodes = useNodes()
  const [nodeId, setNodeId] = useState('')
  const [subId, setSubId] = useState('')
  const [expiry, setExpiry] = useState('')
  const [note, setNote] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)
  const choices = grantableNodes(nodes.data?.nodes ?? [], grants)

  const close = () => {
    setNodeId('')
    setSubId('')
    setExpiry('')
    setNote('')
    setErrors({})
    intent.reset()
    onClose()
  }
  const submit = async () => {
    const local = grantFormErrors({ nodeId, expiry, note }, now)
    if (Object.keys(local).length) return setErrors(local)
    const body = { node_id: nodeId, expires_at: expiryFromDate(expiry), note: note.trim(), ...(subId ? { subscription_id: subId } : {}) }
    setBusy(true)
    try {
      const r = await api.post(`v1/users/${encodeURIComponent(d.id)}/node-grants`, grantSchema, { body, idempotencyKey: intent.keyFor([d.id, body]) })
      intent.reset()
      toast(`已把「${r.node_name}」授权给 ${r.user_email}`)
      void invalidate()
      close()
    } catch (e) {
      fail(e, { fields: setErrors, intent })
    } finally {
      setBusy(false)
    }
  }
  return (
    <ActionModal open={open} title="添加独立节点" busy={busy} confirm="确认授权" disabled={choices.length === 0} onCancel={close} onConfirm={() => void submit()}>
      <p className={css.dialogText}>授权后这个节点放进他的一份订阅：只出现在那一份的订阅里、放行他连接，流量记在那一份上。那一份到期或流量用完时节点暂停，等他自己或你换一份放。</p>
      <Select
        label="节点"
        value={nodeId}
        onChange={(e) => {
          setNodeId(e.target.value)
          setErrors((f) => ({ ...f, node_id: '' }))
        }}
        options={[{ value: '', label: choices.length ? '请选择…' : '没有可授权的节点' }, ...choices.map((n) => ({ value: n.id, label: n.display_name || n.name }))]}
        error={errors.node_id || undefined}
      />
      <Select
        label="放进哪一份"
        value={subId}
        onChange={(e) => {
          setSubId(e.target.value)
          setErrors((f) => ({ ...f, subscription_id: '' }))
        }}
        options={[{ value: '', label: '自动：他正在用、到期最晚的那份' }, ...d.subscriptions.map((s) => ({ value: s.id, label: subLabel(s) }))]}
        error={errors.subscription_id || undefined}
        hint="自动时他一份能用的都没有就先不放，节点暂停，等他买了再放"
      />
      <Input
        label="到期日"
        type="date"
        value={expiry}
        onChange={(e) => {
          setExpiry(e.target.value)
          setErrors((f) => ({ ...f, expires_at: '' }))
        }}
        error={errors.expires_at || undefined}
        hint="留空为长期有效；到期当天结束后自动收回"
      />
      <TextArea
        label="备注"
        rows={2}
        value={note}
        onChange={(e) => {
          setNote(e.target.value)
          setErrors((f) => ({ ...f, note: '' }))
        }}
        error={errors.note || undefined}
        hint={`选填，最多 ${GRANT_NOTE_MAX} 字`}
      />
    </ActionModal>
  )
}

/** 换一份放：PATCH v1/node-grants/:id {subscription_id}（只要重新认证、没挂幂等）。管理员可以放进他名下任一份没彻底停用的订阅，后端拦停用的与别人的 */
function MoveGrantDialog({ d, grant, onClose }: { d: UserDetail; grant: Grant | null; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateGrants()
  const [subId, setSubId] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)
  const options = d.subscriptions.filter((s) => s.id !== grant?.subscription_id)
  const submit = async () => {
    if (!grant) return
    if (!subId) return setErrors({ subscription_id: '请选一份' })
    setBusy(true)
    try {
      await api.request(`v1/node-grants/${encodeURIComponent(grant.id)}`, grantSchema, { method: 'PATCH', body: { subscription_id: subId } })
      const to = d.subscriptions.find((s) => s.id === subId)
      toast(`已把「${grant.node_name}」换到${to ? subName(to) : '这一份'}`)
      void invalidate()
      onClose()
    } catch (e) {
      fail(e, { fields: setErrors })
    } finally {
      setBusy(false)
    }
  }
  return (
    <ActionModal open={grant !== null} title="换一份放" busy={busy} confirm="换过去" disabled={options.length === 0} onCancel={onClose} onConfirm={() => void submit()}>
      <p className={css.dialogText}>
        「{grant?.node_name}」换到另一份以后，只出现在那一份的订阅里，{grant?.traffic ? '流量照旧单独计' : '流量也记在那一份上'}；原来那一份更新后就没有它了。这次操作会写进审计。
      </p>
      <Select
        label="放进哪一份"
        value={subId}
        onChange={(e) => {
          setSubId(e.target.value)
          setErrors({})
        }}
        options={[{ value: '', label: options.length ? '请选择…' : '他没有别的订阅' }, ...options.map((s) => ({ value: s.id, label: subLabel(s) }))]}
        error={errors.subscription_id || undefined}
      />
    </ActionModal>
  )
}

function RevokeGrantDialog({ grant, onClose }: { grant: Grant | null; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateGrants()
  const [busy, setBusy] = useState(false)
  const submit = async () => {
    if (!grant) return
    setBusy(true)
    try {
      await api.delete(`v1/node-grants/${encodeURIComponent(grant.id)}`, grantRevokedSchema, { idempotencyKey: intent.keyFor([grant.id]) })
      intent.reset()
      toast(`已收回「${grant.node_name}」`)
      void invalidate()
      onClose()
    } catch (e) {
      fail(e, { intent })
    } finally {
      setBusy(false)
    }
  }
  return (
    <ActionModal open={grant !== null} title="收回独立节点" busy={busy} confirm="收回" tone="danger" holdButton={<HoldButton busy={busy} onConfirm={() => void submit()}>按住收回</HoldButton>} onCancel={onClose} onConfirm={() => void submit()}>
      <p className={css.dialogText}>
        收回后「{grant?.node_name}」立刻从 {grant?.user_email} 的订阅里消失，也不再放行他连接。需要的话可以重新授权。
      </p>
    </ActionModal>
  )
}
