import { useState } from 'react'
import { formatCount, formatDateTime, relativeTime } from '../../../core/format'
import { Button, Card, QueryView, StatStrip, Table, Tag, type TableColumn } from '../../../ui'
import { ProfileDrawer, type ProfileTarget } from '../guard/ProfileDrawer'
import { exemptTitle, expiryText, gateSummary, observedText, prefixOfSource, riskView, sourceTag } from './exempt'
import { asnLine, classTitle, confidenceText } from './sources'
import { useExemptions, useReplay } from './queries'
import type { Exemption, ExemptionList, OwnSource, ReplayReport, ReplaySource } from './schemas'
import css from './defense.module.css'
import { AddModal, OwnModal, RemoveModal } from './ExemptModals'

/** 新增弹窗：豁免或标成自己的机器，prefix 是预填的网段（空串 = 手填） */
type Adding = { kind: 'exempt' | 'own'; prefix: string } | null

/** 删除弹窗：删豁免或取消「自己的机器」标记 */
export type Removal = { kind: 'exempt' | 'own'; id: string; label: string } | null

export function ExemptTab() {
  const replay = useReplay()
  const list = useExemptions()
  const [adding, setAdding] = useState<Adding>(null)
  const [removing, setRemoving] = useState<Removal>(null)
  const [profile, setProfile] = useState<ProfileTarget | null>(null)
  return (
    <div className={css.stack}>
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
        subtitle="最近 30 天认证过、却在国内机房网段的来源"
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
    { key: 'hits', header: '认证次数', align: 'right', hideOnMobile: true, render: (s) => <span className="num">{formatCount(s.hits)}</span> },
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
          <Button size="sm" variant="secondary" onClick={() => onUnmark(s)}>
            取消标记
          </Button>
        ) : s.exemption === 'manual' || s.exemption === 'infra' ? null : (
          <span className={css.acts}>
            <Button size="sm" variant="secondary" onClick={() => onExempt(s.source)}>
              豁免
            </Button>
            <Button size="sm" variant="text" onClick={() => onMark(s.source)} title="只是标记、不是豁免：照样会封">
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
  onMark,
  onUnmark,
}: {
  l: ExemptionList
  onAdd: () => void
  onRemove: (e: Exemption) => void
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
        <Button size="sm" variant="danger" onClick={() => onRemove(e)}>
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
        <Button size="sm" variant="secondary" onClick={() => onUnmark(o)}>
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
        subtitle="自家中转、探针、合作机房的出口"
        extra={
          <Button size="sm" variant="primary" onClick={onAdd}>
            新增豁免
          </Button>
        }
      >
        <Table columns={columns} rows={l.manual} rowKey={(e) => e.id} label="人工豁免" empty="还没有人工豁免" />
      </Card>
      <Card
        flush
        title="自己的机器"
        subtitle="只是标记，封国内机房照样会封"
        extra={
          <Button size="sm" variant="secondary" onClick={onMark}>
            新增标记
          </Button>
        }
      >
        <Table columns={ownColumns} rows={l.own} rowKey={(o) => o.id} label="自己的机器" empty="还没有标记自己的机器" />
      </Card>
      <Card title="自家服务器" subtitle="从服务器表自动推出，永远不封">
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
