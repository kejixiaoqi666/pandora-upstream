import { useState, type FormEvent } from 'react'
import { useApi } from '../../../shell/runtime'
import { formatCount, formatDateTime, relativeTime } from '../../../core/format'
import { Button, Card, Input, Modal, QueryView, Select, StatStrip, Table, Tag, useToast, type TableColumn } from '../../../ui'
import { Callout } from '../../kit'
import { ProfileDrawer, type ProfileTarget } from '../guard/ProfileDrawer'
import {
  EXPIRY_OPTIONS,
  NOTE_MAX,
  buildExemptionBody,
  buildOwnBody,
  buildWriteReason,
  emptyExemptionForm,
  exemptTitle,
  expiryText,
  gateSummary,
  observedText,
  prefixOfSource,
  riskView,
  sourceTag,
  type ExemptionForm,
} from './exempt'
import { asnLine, classTitle, confidenceText } from './logic'
import { useExemptions, useFailure, useIntentKey, useInvalidateDefense, useReplay } from './queries'
import { exemptionCreatedSchema, ownSourceSchema, type Exemption, type ExemptionHost, type ExemptionList, type OwnSource, type ReplayReport, type ReplaySource } from './schemas'
import { noContent } from '../../../core/api'
import css from './defense.module.css'

/** 新增弹窗：豁免或标成自己的机器，prefix 是预填的网段（空串 = 手填） */
type Adding = { kind: 'exempt' | 'own'; prefix: string } | null

/** 删除弹窗：删豁免或取消「自己的机器」标记 */
type Removal = { kind: 'exempt' | 'own'; id: string; label: string } | null

export function ExemptTab() {
  const replay = useReplay()
  const list = useExemptions()
  const [adding, setAdding] = useState<Adding>(null)
  const [removing, setRemoving] = useState<Removal>(null)
  const [profile, setProfile] = useState<ProfileTarget | null>(null)
  return (
    <div className={css.stack}>
      <Callout>
        “封国内机房”开启前先看这里：已通过认证的真用户如果来自机房网段（公司出口、云桌面、合作机房），封这个网段就会误伤他们。门禁没过也能手动开，但要按风险等级确认。豁免永远优先于自动生成的封禁规则；“自己的机器”只是标记、不是豁免，照样会被封，防别人借我们的机器干坏事。
      </Callout>
      <QueryView query={replay} rows={5} isEmpty={() => false} empty={null}>
        {(r) => (
          <ReplayCard
            r={r}
            onProfile={(source) => setProfile({ kind: 'ip', key: source.replace(/\/\d+$/, '') })}
            onExempt={(source) => setAdding({ kind: 'exempt', prefix: prefixOfSource(source) })}
            onMark={(source) => setAdding({ kind: 'own', prefix: prefixOfSource(source) })}
            onUnmark={(s) => s.own_id !== null && setRemoving({ kind: 'own', id: s.own_id, label: s.source })}
          />
        )}
      </QueryView>
      <QueryView query={list} rows={4} isEmpty={() => false} empty={null}>
        {(l) => (
          <ExemptionCard
            l={l}
            onAdd={() => setAdding({ kind: 'exempt', prefix: '' })}
            onRemove={(e) => setRemoving({ kind: 'exempt', id: e.id, label: e.prefix })}
            onRemoveHost={(h) => setRemoving({ kind: 'exempt', id: h.id, label: h.hostname })}
            onMark={() => setAdding({ kind: 'own', prefix: '' })}
            onUnmark={(o) => setRemoving({ kind: 'own', id: o.id, label: o.prefix })}
          />
        )}
      </QueryView>
      {adding?.kind === 'exempt' && <AddModal key={adding.prefix} initialPrefix={adding.prefix} onClose={() => setAdding(null)} />}
      {adding?.kind === 'own' && <OwnModal key={adding.prefix} initialPrefix={adding.prefix} onClose={() => setAdding(null)} />}
      <RemoveModal target={removing} onClose={() => setRemoving(null)} />
      <ProfileDrawer start={profile} onClose={() => setProfile(null)} />
    </div>
  )
}

function ReplayCard({
  r,
  onProfile,
  onExempt,
  onMark,
  onUnmark,
}: {
  r: ReplayReport
  onProfile: (source: string) => void
  onExempt: (source: string) => void
  onMark: (source: string) => void
  onUnmark: (s: ReplaySource) => void
}) {
  const gate = gateSummary(r)
  const view = riskView(r.risk_level)
  return (
    <>
      <StatStrip
        label="误判回放"
        count={4}
        items={[
          { label: '观察进度', value: observedText(r) },
          { label: '认证成功的国内机房来源', value: formatCount(r.domestic_total) },
          { label: `还没登记豁免（${r.high_uncovered} 个会被封）`, value: formatCount(r.uncovered) },
          { label: '境外机房来源（参考）', value: formatCount(r.overseas_datacenter) },
        ]}
      />
      <Card
        flush
        title="封国内机房的开启风险"
        subtitle="最近 30 天认证成功过、却落在国内机房网段里的来源"
        extra={<Tag tone={gate.tone}>{gate.label}</Tag>}
        footer={
          <div className={css.riskFoot}>
            <span className={r.risk_level >= 3 ? css.noteWarn : css.noteQuiet}>
              {view.body}
              {r.own_marked > 0 && ` 另有 ${formatCount(r.own_marked)} 个来源标成了自己的机器：不算还没登记，但照样会封。`}
            </span>
            {r.gate_reasons.length > 0 && (
              <ul className={css.reasons}>
                {r.gate_reasons.map((t) => (
                  <li key={t}>{t}</li>
                ))}
              </ul>
            )}
          </div>
        }
      >
        <ReplayTable rows={r.sources} onProfile={onProfile} onExempt={onExempt} onMark={onMark} onUnmark={onUnmark} />
      </Card>
    </>
  )
}

function ReplayTable({
  rows,
  onProfile,
  onExempt,
  onMark,
  onUnmark,
}: {
  rows: ReplaySource[]
  onProfile: (source: string) => void
  onExempt: (source: string) => void
  onMark: (source: string) => void
  onUnmark: (s: ReplaySource) => void
}) {
  const columns: TableColumn<ReplaySource>[] = [
    {
      key: 'source',
      header: '来源',
      mono: true,
      render: (s) => {
        const tag = sourceTag(s)
        return (
          <>
            <button type="button" className={css.link} title="查看这个来源的账号与拉取" onClick={() => onProfile(s.source)}>
              {s.source}
            </button>
            <span className={css.mobileKind}>
              <Tag tone={tag.tone}>{tag.label}</Tag>
            </span>
          </>
        )
      },
    },
    {
      key: 'net',
      header: '网络',
      hideOnMobile: true,
      render: (s) => (
        <span className={css.net} title={classTitle(s.class)}>
          <span>{asnLine(s.class)}</span>
          <span className={css.netAsn}>{confidenceText(s.class)}</span>
        </span>
      ),
    },
    { key: 'hits', header: '认证次数', align: 'right', mono: true, hideOnMobile: true, render: (s) => formatCount(s.hits) },
    { key: 'last', header: '最近', render: (s) => <span title={relativeTime(s.last_seen)}>{formatDateTime(s.last_seen)}</span> },
    {
      key: 'state',
      header: '状态',
      hideOnMobile: true,
      render: (s) => {
        const tag = sourceTag(s)
        return (
          <Tag tone={tag.tone} title={exemptTitle(s)}>
            {tag.label}
          </Tag>
        )
      },
    },
    {
      key: 'act',
      header: '',
      align: 'right',
      render: (s) =>
        s.own_id !== null ? (
          <Button size="sm" variant="outline" onClick={() => onUnmark(s)}>
            取消标记
          </Button>
        ) : s.exemption === 'manual' || s.exemption === 'infra' ? null : (
          <span className={css.acts}>
            <Button size="sm" variant="outline" onClick={() => onExempt(s.source)}>
              豁免
            </Button>
            <Button size="sm" variant="ghost" onClick={() => onMark(s.source)} title="只是标记、不是豁免：照样会封">
              自己的机器
            </Button>
          </span>
        ),
    },
  ]
  return <Table columns={columns} rows={rows} rowKey={(s) => s.source} label="认证成功的国内机房来源" empty="最近 30 天没有认证成功的用户来自国内机房网段" />
}

function ExemptionCard({
  l,
  onAdd,
  onRemove,
  onRemoveHost,
  onMark,
  onUnmark,
}: {
  l: ExemptionList
  onAdd: () => void
  onRemove: (e: Exemption) => void
  onRemoveHost: (h: ExemptionHost) => void
  onMark: () => void
  onUnmark: (o: OwnSource) => void
}) {
  const columns: TableColumn<Exemption>[] = [
    {
      key: 'prefix',
      header: '网段',
      mono: true,
      render: (e) => (
        <>
          <span className={css.nowrap}>{e.prefix}</span>
          {e.note && <span className={css.mobileKind}>{e.note}</span>}
        </>
      ),
    },
    { key: 'note', header: '备注', hideOnMobile: true, render: (e) => e.note || '—' },
    { key: 'exp', header: '有效期', render: (e) => <span className={e.active ? undefined : css.faint}>{expiryText(e, formatDateTime)}</span> },
    {
      key: 'act',
      header: '',
      align: 'right',
      render: (e) => (
        <Button size="sm" variant="outline" onClick={() => onRemove(e)}>
          删除
        </Button>
      ),
    },
  ]
  const hostColumns: TableColumn<ExemptionHost>[] = [
    {
      key: 'host',
      header: '域名',
      mono: true,
      render: (h) => (
        <>
          <span className={css.nowrap}>{h.hostname}</span>
          {h.note && <span className={css.mobileKind}>{h.note}</span>}
        </>
      ),
    },
    {
      key: 'addrs',
      header: '当前地址',
      mono: true,
      render: (h) => (
        <>
          <span className={css.nowrap}>{h.addrs.length > 0 ? h.addrs.join('、') : '还没解析到'}</span>
          {h.resolve_error ? (
            <span className={css.mobileKind}>最近一次解析失败：{h.resolve_error}（沿用上面的地址）</span>
          ) : (
            h.resolved_at && <span className={css.mobileKind}>{relativeTime(h.resolved_at)}解析</span>
          )}
        </>
      ),
    },
    { key: 'note', header: '备注', hideOnMobile: true, render: (h) => h.note || '—' },
    { key: 'exp', header: '有效期', render: (h) => <span className={h.active ? undefined : css.faint}>{expiryText(h, formatDateTime)}</span> },
    {
      key: 'act',
      header: '',
      align: 'right',
      render: (h) => (
        <Button size="sm" variant="outline" onClick={() => onRemoveHost(h)}>
          删除
        </Button>
      ),
    },
  ]
  const ownColumns: TableColumn<OwnSource>[] = [
    {
      key: 'prefix',
      header: '网段',
      mono: true,
      render: (o) => (
        <>
          <span className={css.nowrap}>{o.prefix}</span>
          {o.note && <span className={css.mobileKind}>{o.note}</span>}
        </>
      ),
    },
    { key: 'note', header: '备注', hideOnMobile: true, render: (o) => o.note || '—' },
    { key: 'at', header: '标记时间', hideOnMobile: true, render: (o) => formatDateTime(o.created_at) },
    {
      key: 'act',
      header: '',
      align: 'right',
      render: (o) => (
        <Button size="sm" variant="outline" onClick={() => onUnmark(o)}>
          取消标记
        </Button>
      ),
    },
  ]
  return (
    <>
      <Card
        flush
        title="人工豁免"
        subtitle="自家中转、探针、合作机房的出口；可设到期时间"
        extra={
          <Button size="sm" variant="primary" onClick={onAdd}>
            新增豁免
          </Button>
        }
      >
        <Table columns={columns} rows={l.manual} rowKey={(e) => e.id} label="人工豁免" empty="还没有人工豁免" />
      </Card>
      {l.hosts.length > 0 && (
        <Card flush title="按域名豁免" subtitle="动态 IP 的自家入口：每 5 分钟解析一次，地址变了自动跟上；解析失败时沿用上一次的地址">
          <Table columns={hostColumns} rows={l.hosts} rowKey={(h) => h.id} label="按域名豁免" empty="还没有按域名的豁免" />
        </Card>
      )}
      <Card
        flush
        title="自己的机器"
        subtitle="只是标记、不是豁免：封国内机房照样会封；回放里不再算“还没登记”"
        extra={
          <Button size="sm" variant="outline" onClick={onMark}>
            新增标记
          </Button>
        }
      >
        <Table columns={ownColumns} rows={l.own} rowKey={(o) => o.id} label="自己的机器" empty="还没有标记自己的机器" />
      </Card>
      <Card title="自家服务器" subtitle="从服务器表自动推出，不需要登记；永远不会被封">
        {l.infra.length === 0 ? (
          <p className={css.empty}>服务器表里还没有公网地址。</p>
        ) : (
          <div className={css.chips}>
            {l.infra.map((a) => (
              <Tag key={a} tone="outline">
                {a}
              </Tag>
            ))}
          </div>
        )}
      </Card>
    </>
  )
}

function AddModal({ initialPrefix, onClose }: { initialPrefix: string; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateDefense()
  const [form, setForm] = useState<ExemptionForm>({ ...emptyExemptionForm, prefix: initialPrefix })
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)
  const set = <K extends keyof ExemptionForm>(key: K, value: ExemptionForm[K]) => {
    setForm((f) => ({ ...f, [key]: value }))
    setErrors((e) => ({ ...e, [key]: '' }))
  }

  const submit = async (event?: FormEvent) => {
    event?.preventDefault()
    const built = buildExemptionBody(form, new Date())
    if (!built.ok) return setErrors(built.errors)
    setBusy(true)
    try {
      await api.post('v1/node-defense/exemptions', exemptionCreatedSchema, { body: built.body, idempotencyKey: intent.keyFor(built.body) })
      intent.reset()
      toast('已登记豁免')
      onClose()
    } catch (e) {
      fail(e, { fields: setErrors, intent })
    } finally {
      setBusy(false)
      void invalidate()
    }
  }

  return (
    <Modal
      open
      onClose={onClose}
      eyebrow="敏感操作"
      title="新增豁免"
      subtitle="命中的来源永远不会被自动封禁或处置"
      size={480}
      dismissible={!busy}
      actions={
        <>
          <Button size="dialog" onClick={onClose} disabled={busy}>
            取消
          </Button>
          <Button size="dialog" variant="primary" busy={busy} onClick={() => void submit()}>
            登记
          </Button>
        </>
      }
    >
      <form onSubmit={(e) => void submit(e)} noValidate className={css.form}>
        <Input
          label="网段、地址或域名"
          placeholder="203.0.113.0/24 或 entry.example.com"
          mono
          value={form.prefix}
          error={errors.prefix}
          hint="IPv4 最宽 /16，IPv6 最宽 /48；动态 IP 的自家入口写域名，按解析出的地址豁免、换 IP 自动跟上"
          onChange={(e) => set('prefix', e.target.value)}
        />
        <Input label="备注" placeholder="谁的出口、为什么豁免" value={form.note} error={errors.note} hint={`最多 ${NOTE_MAX} 字`} onChange={(e) => set('note', e.target.value)} />
        <Select label="有效期" options={EXPIRY_OPTIONS} value={form.days} onChange={(e) => set('days', e.target.value)} />
        <button type="submit" hidden />
      </form>
    </Modal>
  )
}

function OwnModal({ initialPrefix, onClose }: { initialPrefix: string; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateDefense()
  const [form, setForm] = useState({ prefix: initialPrefix, note: '' })
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)
  const set = (key: 'prefix' | 'note', value: string) => {
    setForm((f) => ({ ...f, [key]: value }))
    setErrors((e) => ({ ...e, [key]: '' }))
  }

  const submit = async (event?: FormEvent) => {
    event?.preventDefault()
    const built = buildOwnBody(form)
    if (!built.ok) return setErrors(built.errors)
    setBusy(true)
    try {
      await api.post('v1/node-defense/own-sources', ownSourceSchema, { body: built.body, idempotencyKey: intent.keyFor(built.body) })
      intent.reset()
      toast('已标成自己的机器')
      onClose()
    } catch (e) {
      fail(e, { fields: setErrors, intent })
    } finally {
      setBusy(false)
      void invalidate()
    }
  }

  return (
    <Modal
      open
      onClose={onClose}
      eyebrow="改动进审计"
      title="标成自己的机器"
      subtitle="只是标记、不是豁免：封国内机房照样会封它"
      size={480}
      dismissible={!busy}
      actions={
        <>
          <Button size="dialog" onClick={onClose} disabled={busy}>
            取消
          </Button>
          <Button size="dialog" variant="primary" busy={busy} onClick={() => void submit()}>
            标记
          </Button>
        </>
      }
    >
      <form onSubmit={(e) => void submit(e)} noValidate className={css.form}>
        <Input
          label="网段或地址"
          placeholder="203.0.113.0/24"
          mono
          value={form.prefix}
          error={errors.prefix}
          hint="IPv4 最宽 /16，IPv6 最宽 /48；单个地址可直接写"
          onChange={(e) => set('prefix', e.target.value)}
        />
        <Input label="备注" placeholder="哪台机器、做什么用" value={form.note} error={errors.note} hint={`选填，最多 ${NOTE_MAX} 字`} onChange={(e) => set('note', e.target.value)} />
        <button type="submit" hidden />
      </form>
    </Modal>
  )
}

const REMOVAL_TEXT = {
  exempt: {
    title: '删除这条豁免？',
    desc: '删除后，这个网段重新受自动规则管辖；如果里面有真用户，开启“封国内机房”的风险等级会跟着升高。',
    action: '删除',
    done: '已删除豁免',
    path: 'v1/node-defense/exemptions',
  },
  own: {
    title: '取消“自己的机器”标记？',
    desc: '取消后，这个网段里认证成功过的来源重新算作“还没登记”，开启“封国内机房”的风险等级可能升高。',
    action: '取消标记',
    done: '已取消标记',
    path: 'v1/node-defense/own-sources',
  },
} as const

function RemoveModal({ target, onClose }: { target: Removal; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateDefense()
  const [note, setNote] = useState('')
  const [error, setError] = useState('')
  const text = REMOVAL_TEXT[target?.kind ?? 'exempt']
  const remove = async () => {
    if (!target) return
    const built = buildWriteReason(note)
    if (!built.ok) return setError(built.error)
    const body = { note: built.note }
    try {
      await api.delete(`${text.path}/${target.id}`, noContent, { body, idempotencyKey: intent.keyFor({ kind: target.kind, id: target.id, ...body }) })
      intent.reset()
      toast(text.done)
      setNote('')
      onClose()
    } catch (e) {
      fail(e, { intent })
    } finally {
      void invalidate()
    }
  }
  return (
    <Modal
      open={target !== null}
      onClose={onClose}
      eyebrow="敏感操作"
      title={text.title}
      subtitle={target ? target.label : undefined}
      size={480}
      actions={
        <>
          <Button size="dialog" onClick={onClose}>
            取消
          </Button>
          <Button size="dialog" variant="danger" onClick={() => void remove()}>
            {text.action}
          </Button>
        </>
      }
    >
      <div className={css.form}>
        <div className={css.rowDesc}>{text.desc}</div>
        <Input
          label="原因"
          placeholder={target?.kind === 'own' ? '为什么取消' : '为什么删除'}
          value={note}
          error={error}
          hint={`选填，最多 ${NOTE_MAX} 字；会进审计`}
          onChange={(e) => {
            setNote(e.target.value)
            setError('')
          }}
        />
      </div>
    </Modal>
  )
}
