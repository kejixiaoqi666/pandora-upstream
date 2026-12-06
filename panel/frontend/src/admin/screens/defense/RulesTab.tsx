import { useState } from 'react'
import { formatCount, formatDateTime, relativeTime } from '../../../core/format'
import { Button, Card, QueryView, StatStrip, Table, Tag, type TableColumn } from '../../../ui'
import { Callout } from '../../kit'
import { gateSummary } from './exempt'
import { nodeModeLabel } from './logic'
import { useRules } from './queries'
import { ConfirmRuleModal, GreylistModal, PolicyModal, RejectAllModal, RevokeRuleModal, RuleModal } from './RulesModals'
import {
  LEVEL_LABEL,
  STATUS_LABEL,
  crowdsecHealth,
  evidenceBrief,
  greyCountText,
  greyListHealth,
  greyListLabel,
  greylistSummary,
  nodeRulesSync,
  originText,
  policySummary,
  reasonText,
  rejectedNote,
  ruleExpiryText,
  statusTone,
  ttlText,
} from './rules'
import type { DefenseRule, GreyList, Greylist, RulesBundle, RulesNode, RulesOverview } from './schemas'
import css from './defense.module.css'

type Dialog = { kind: 'add' } | { kind: 'policy' } | { kind: 'greylist' } | { kind: 'confirm'; rule: DefenseRule } | { kind: 'revoke'; rule: DefenseRule } | { kind: 'rejectAll'; rules: DefenseRule[] } | null

export function RulesTab() {
  const rules = useRules()
  const [dialog, setDialog] = useState<Dialog>(null)
  const close = () => setDialog(null)
  return (
    <div className={css.stack}>
      <Callout>
        面板决定封谁，节点只执行。规则分三类：针对单个来源的 L4 / L5 规则、由 ASN 数据展开的“国内机房”策略，以及只降级不封禁的“外部情报灰名单”。每条规则都有原因和有效期；与豁免重叠的前缀永远不会下发。L4 / L5 规则到了节点，还要看节点上对应档位是不是“强制执行”，否则只记账。
      </Callout>
      <QueryView query={rules} rows={6} isEmpty={() => false} empty={null}>
        {(v) => <RulesBody v={v} onDialog={setDialog} />}
      </QueryView>
      {dialog?.kind === 'add' && <RuleModal onClose={close} />}
      {dialog?.kind === 'confirm' && <ConfirmRuleModal rule={dialog.rule} onClose={close} />}
      {dialog?.kind === 'revoke' && <RevokeRuleModal rule={dialog.rule} onClose={close} />}
      {dialog?.kind === 'rejectAll' && <RejectAllModal rules={dialog.rules} onClose={close} />}
      {dialog?.kind === 'policy' && rules.data && <PolicyModal policy={rules.data.policy} onClose={close} />}
      {dialog?.kind === 'greylist' && rules.data && <GreylistModal mode={rules.data.greylist.mode} onClose={close} />}
    </div>
  )
}

function RulesBody({ v, onDialog }: { v: RulesOverview; onDialog: (d: Dialog) => void }) {
  const pending = v.rules.filter((r) => r.status === 'pending')
  const others = v.rules.filter((r) => r.status !== 'pending')
  return (
    <>
      {!v.signer_ready && <div className={css.noteWarn}>主密钥封存器没有装配：规则可以管理，但不能签发给节点，节点保持原样。</div>}
      <StatStrip
        label="规则包"
        count={4}
        items={[
          { label: '当前版本', value: v.bundle ? `第 ${v.bundle.seq} 版` : '还没签发' },
          { label: '下发给节点的规则', value: v.bundle ? formatCount(v.bundle.rules) : '0' },
          { label: '其中 自动 / 手工 / 策略', value: v.bundle ? `${v.bundle.auto} / ${v.bundle.manual} / ${formatCount(v.bundle.policy)}` : '—' },
          { label: '待确认的提议', value: formatCount(v.pending) },
        ]}
      />
      <PolicyCard v={v} onEdit={() => onDialog({ kind: 'policy' })} />
      <GreylistCard g={v.greylist} onEdit={() => onDialog({ kind: 'greylist' })} />
      {pending.length > 0 && <PendingCard rows={pending} onConfirm={(rule) => onDialog({ kind: 'confirm', rule })} onRevoke={(rule) => onDialog({ kind: 'revoke', rule })} onRejectAll={() => onDialog({ kind: 'rejectAll', rules: pending })} />}
      <RuleCard rows={others} onAdd={() => onDialog({ kind: 'add' })} onRevoke={(rule) => onDialog({ kind: 'revoke', rule })} />
      <NodesCard nodes={v.nodes} bundle={v.bundle} />
    </>
  )
}

function PolicyCard({ v, onEdit }: { v: RulesOverview; onEdit: () => void }) {
  const p = v.policy
  const b = v.bundle
  const gate = gateSummary(p)
  return (
    <Card
      title="国内机房策略"
      subtitle="把国内机房 / 云的 ASN 展开成网段下发；自家服务器、人工豁免、最近认证成功过的来源会被切出去"
      extra={
        <>
          <Tag tone={p.mode === 'enforce' ? 'ok' : p.mode === 'monitor' ? 'info' : 'neutral'}>{nodeModeLabel(p.mode)}</Tag>
          <Button size="sm" variant="secondary" onClick={onEdit}>
            修改
          </Button>
        </>
      }
      footer={
        b && b.notes.length > 0 ? (
          <ul className={css.reasons}>
            {b.notes.map((t) => (
              <li key={t}>{t}</li>
            ))}
          </ul>
        ) : null
      }
    >
      <div className={css.rowDesc}>{policySummary(p, b)}</div>
      <div className={css.noteQuiet}>
        开启风险：<Tag tone={gate.tone}>{gate.label}</Tag>{' '}
        {p.gate_ok ? '门禁已通过，可以直接切到“强制执行”。' : `门禁没过也能手动开，按等级确认${p.gate_reasons.length > 0 ? `：${p.gate_reasons.join('；')}` : ''}。`}
        {p.note && ` 最近一次修改的原因：${p.note}`}
      </div>
    </Card>
  )
}

function GreylistCard({ g, onEdit }: { g: Greylist; onEdit: () => void }) {
  const now = new Date()
  const cs = crowdsecHealth(g.crowdsec, now)
  const columns: TableColumn<GreyList>[] = [
    { key: 'name', header: '名单', mono: true, render: (l) => greyListLabel(l.name) },
    {
      key: 'state',
      header: '状态',
      render: (l) => {
        const h = greyListHealth(l)
        return (
          <Tag tone={h.tone} title={h.detail}>
            {h.label}
          </Tag>
        )
      },
    },
    { key: 'rows', header: 'IPv4 / IPv6 段', align: 'right', mono: true, hideOnMobile: true, render: (l) => `${formatCount(l.rows4)} / ${formatCount(l.rows6)}` },
    { key: 'ok', header: '最近成功', hideOnMobile: true, render: (l) => (l.last_success_at ? <span title={relativeTime(l.last_success_at)}>{formatDateTime(l.last_success_at)}</span> : '—') },
  ]
  return (
    <Card
      title="外部情报灰名单"
      subtitle="公开扫描器 / 滥用名单和 CrowdSec 的决定：只把未认证来源降到 L2 / L3，从不丢弃连接；自家服务器、人工豁免和认证成功过的来源不受影响"
      extra={
        <>
          <Tag tone={g.mode === 'enforce' ? 'ok' : g.mode === 'monitor' ? 'info' : 'neutral'}>{nodeModeLabel(g.mode)}</Tag>
          <Button size="sm" variant="secondary" onClick={onEdit}>
            修改
          </Button>
        </>
      }
    >
      <div className={css.rowDesc}>{greylistSummary(g)}</div>
      <div className={css.noteQuiet}>
        CrowdSec：{' '}
        <Tag tone={cs.tone} title={cs.detail}>
          {cs.label}
        </Tag>
        {g.crowdsec.configured && ` 已收 ${formatCount(g.crowdsec.entries)} 条决定${g.crowdsec.dropped > 0 ? `（容量已满，丢掉 ${formatCount(g.crowdsec.dropped)} 条新增）` : ''}${g.crowdsec.synced_at ? `，${relativeTime(g.crowdsec.synced_at)}同步` : ''}。`}
        {g.note && ` 最近一次修改的原因：${g.note}`}
      </div>
      {g.lists.length > 0 && <Table columns={columns} rows={g.lists} rowKey={(l) => l.name} label="灰名单名单" empty="没有配置公开名单" />}
    </Card>
  )
}

function PendingCard({ rows, onConfirm, onRevoke, onRejectAll }: { rows: DefenseRule[]; onConfirm: (r: DefenseRule) => void; onRevoke: (r: DefenseRule) => void; onRejectAll: () => void }) {
  const columns: TableColumn<DefenseRule>[] = [
    {
      key: 'prefix',
      header: '来源',
      mono: true,
      render: (r) => (
        <>
          <span className={css.nowrap}>{r.prefix}</span>
          <span className={css.mobileKind}>被封 {formatCount(r.strikes)} 次</span>
        </>
      ),
    },
    { key: 'why', header: '依据', hideOnMobile: true, render: (r) => evidenceBrief(r) || '—' },
    { key: 'strikes', header: '被封次数', align: 'right', mono: true, hideOnMobile: true, render: (r) => formatCount(r.strikes) },
    { key: 'ttl', header: '提议有效期', render: (r) => ttlText(r.ttl_seconds) },
    {
      key: 'act',
      header: '',
      align: 'right',
      render: (r) => (
        <>
          <Button size="sm" variant="primary" onClick={() => onConfirm(r)}>
            确认
          </Button>{' '}
          <Button size="sm" variant="secondary" onClick={() => onRevoke(r)}>
            驳回
          </Button>
        </>
      ),
    },
  ]
  return (
    <Card flush title="待确认的 L5 提议" subtitle="反复被封的来源，系统只提议、不自动长期封禁；确认后才下发" extra={
        <>
          <Tag tone="warn">{rows.length} 条</Tag>{' '}
          {rows.length > 1 && (
            <Button size="sm" variant="secondary" onClick={onRejectAll}>
              全部驳回
            </Button>
          )}
        </>
      }
    >
      <Table columns={columns} rows={rows} rowKey={(r) => String(r.id)} label="待确认的提议" empty="没有待确认的提议" />
    </Card>
  )
}

function RuleCard({ rows, onAdd, onRevoke }: { rows: DefenseRule[]; onAdd: () => void; onRevoke: (r: DefenseRule) => void }) {
  const columns: TableColumn<DefenseRule>[] = [
    {
      key: 'prefix',
      header: '来源',
      mono: true,
      render: (r) => (
        <>
          <span className={css.nowrap}>{r.prefix}</span>
          <span className={css.mobileKind}>
            <Tag tone={statusTone(r.status)}>{STATUS_LABEL[r.status]}</Tag> <span className={css.faint}>L{r.level}</span>
          </span>
        </>
      ),
    },
    { key: 'level', header: '级别', hideOnMobile: true, render: (r) => <span className={css.nowrap}>{LEVEL_LABEL[r.level]}</span> },
    {
      key: 'why',
      header: '来源 / 原因',
      hideOnMobile: true,
      render: (r) => (
        <span className={css.net} title={evidenceBrief(r) || r.note}>
          <span>
            {r.origin === 'manual' && r.reason === 1 ? originText(r) : `${originText(r)} · ${reasonText(r.reason)}`}
          </span>
          {(r.note || evidenceBrief(r)) && <span className={css.netAsn}>{r.note || evidenceBrief(r)}</span>}
        </span>
      ),
    },
    { key: 'state', header: '状态', hideOnMobile: true, render: (r) => <Tag tone={statusTone(r.status)}>{STATUS_LABEL[r.status]}</Tag> },
    { key: 'exp', header: '有效期', render: (r) => <span className={r.status === 'active' ? undefined : css.faint}>{ruleExpiryText(r, formatDateTime)}</span> },
    {
      key: 'act',
      header: '',
      align: 'right',
      render: (r) =>
        r.status === 'active' ? (
          <Button size="sm" variant="secondary" onClick={() => onRevoke(r)}>
            撤销
          </Button>
        ) : null,
    },
  ]
  return (
    <Card
      flush
      title="规则"
      subtitle="生效中的，以及最近 7 天撤销或到期的"
      extra={
        <Button size="sm" variant="primary" onClick={onAdd}>
          新增规则
        </Button>
      }
    >
      <Table columns={columns} rows={rows} rowKey={(r) => String(r.id)} label="防御规则" empty="还没有规则。自动规则会在画像评分极高的来源出现时生成。" />
    </Card>
  )
}

function NodesCard({ nodes, bundle }: { nodes: RulesNode[]; bundle: RulesBundle | null }) {
  const now = new Date()
  const columns: TableColumn<RulesNode>[] = [
    { key: 'name', header: '服务器', render: (n) => n.name },
    {
      key: 'sync',
      header: '规则同步',
      render: (n) => {
        const s = nodeRulesSync(n, bundle, now)
        return (
          <Tag tone={s.tone} title={s.detail}>
            {s.label}
          </Tag>
        )
      },
    },
    { key: 'seq', header: '节点版本', align: 'right', mono: true, hideOnMobile: true, render: (n) => (n.rules_seq === 0 ? '—' : `第 ${n.rules_seq} 版`) },
    { key: 'active', header: '有效规则', align: 'right', mono: true, hideOnMobile: true, render: (n) => formatCount(n.rules_active) },
    { key: 'drops', header: '已丢弃 / 本来会丢', align: 'right', mono: true, hideOnMobile: true, render: (n) => `${formatCount(n.rule_drops)} / ${formatCount(n.would_rule_drop)}` },
    { key: 'grey', header: '灰名单 降级 / 本来会降级', align: 'right', mono: true, hideOnMobile: true, render: (n) => greyCountText(n) },
    {
      key: 'rejected',
      header: '拒收',
      hideOnMobile: true,
      render: (n) => (rejectedNote(n) === '' ? '—' : <span className={css.noteWarn}>{rejectedNote(n)}</span>),
    },
    { key: 'last', header: '最近上报', render: (n) => <span title={relativeTime(n.reported_at)}>{formatDateTime(n.reported_at)}</span> },
  ]
  return (
    <Card flush title="节点上的规则" subtitle="每台节点最近一次上报的规则状态">
      <Table columns={columns} rows={nodes} rowKey={(n) => n.server_id} label="节点规则同步" empty="还没有节点上报过防御状态" />
    </Card>
  )
}
