import { useState, type Key } from 'react'
import { useMutation } from '@tanstack/react-query'
import { noContent } from '../../../core/api'
import { useApi } from '../../../shell/runtime'
import { Button, Card, FilterTabs, Pager, QueryView, Table, Tag, Time, Truncate, useToast, type TableColumn } from '../../../ui'
import { Fold } from '../../kit'
import { ApproveWatchModal, type ApproveTarget } from './ApproveWatchModal'
import { useBehaviorRules, useReviewQueue, useSubVerdicts, useVerdicts } from './behavior-queries'
import { evidenceBriefText, isArchiveOnlyVerdict, VERDICT_NAME, v2DispositionLabel, v2DispositionTone } from './behavior-logic'
import type { ReviewQueueItem, RuleDef, SubVerdict, Verdict } from './behavior-schemas'
import { CanaryBindingsCard } from './CanaryBindingsCard'
import { useFailure, useIntentKey, useInvalidateGuard } from './queries'
import { ProfileDrawer, type ProfileTarget } from './ProfileDrawer'
import { TrackScores, V2EvidencePanel } from './V2EvidencePanel'
import css from './guard.module.css'

const PAGE = 20
type Filter = 'pending' | 'manual' | 'would_ban' | 'watch' | 'all'

/** 判定表与人工审核清单是两个接口，列的字段相同；清单不带复核结论与命中规则 */
type Row = ReviewQueueItem & Partial<Pick<Verdict, 'review' | 'hits'>>

/**
 * 行为判定：每个账号的订阅使用方式过一遍规则与 Guard v2 三轨模型；灰区候选须人工确认后才入观察组下发唯一诱饵。
 * 「待人工审核」取人工审核清单的接口，不从判定表里筛：清单里可能有已复核、但还没决定入不入组的账号，「待处理」不列它们
 */
export function BehaviorTab() {
  const [filter, setFilter] = useState<Filter>('pending')
  const [offset, setOffset] = useState(0)
  const [target, setTarget] = useState<ProfileTarget | null>(null)
  const [approving, setApproving] = useState<ApproveTarget | null>(null)
  const [expanded, setExpanded] = useState<Set<Key>>(() => new Set())
  const manual = filter === 'manual'
  const verdicts = useVerdicts({
    ...(filter === 'would_ban' || filter === 'watch' ? { verdict: filter } : {}),
    ...(filter === 'pending' ? { pending: true } : {}),
    limit: PAGE,
    offset: manual ? 0 : offset,
  })
  // 一直查着：分段上要带待审核的个数
  const queue = useReviewQueue({ limit: PAGE, offset: manual ? offset : 0 })
  const rules = useBehaviorRules()
  const [rulesOpen, setRulesOpen] = useState(false)

  const toggleExpand = (userId: string) => {
    setExpanded((prev) => {
      const next = new Set(prev)
      if (next.has(userId)) next.delete(userId)
      else next.add(userId)
      return next
    })
  }

  const columns: TableColumn<Row>[] = [
    {
      key: 'email',
      header: '账号',
      render: (v) => (
        <>
          <button type="button" className={css.link} onClick={() => setTarget({ kind: 'account', key: v.user_id })}>
            {v.email || v.user_id.slice(0, 8)}
          </button>
          <div className={css.mobileOnly}>
            <Tag tone={v2DispositionTone(v)}>{v2DispositionLabel(v)}</Tag>
          </div>
          <div className={css.mobileOnly}>
            外泄 {v.leak_score} · 探测 {v.abuse_score} · 合用 {v.resell_score}
          </div>
        </>
      ),
    },
    {
      key: 'verdict',
      header: '结论',
      width: '132px',
      hideOnMobile: true,
      render: (v) => <Tag tone={v2DispositionTone(v)}>{v2DispositionLabel(v)}</Tag>,
    },
    {
      key: 'tracks',
      header: '三轨分（外泄 / 探测 / 合用）',
      width: '210px',
      hideOnMobile: true,
      render: (v) => <TrackScores leak={v.leak_score} abuse={v.abuse_score} resell={v.resell_score} primary={v.primary_track} />,
    },
    {
      key: 'score',
      header: '风险分',
      width: '72px',
      hideBelow: 'tight',
      render: (v) => <span className="num">{v.score}</span>,
    },
    {
      key: 'hits',
      header: '证据与命中摘要',
      fill: true,
      hideOnMobile: true,
      render: (v) => (
        <span className={css.muted}>
          {v.archive_only_note || v.v2_evidence?.summary || v.hits?.map((h) => h.name).join('、') || evidenceBriefText(v.v2_evidence)}
        </span>
      ),
    },
    {
      key: 'review',
      header: '复核',
      width: 'min(184px, 28vw)',
      render: (v) => (
        <span className={css.reviewCell}>
          {v.review ? (
            <Tag tone={v.review === 'confirmed' ? 'danger' : 'neutral'}>{v.review === 'confirmed' ? '已确认' : '误报'}</Tag>
          ) : (
            !v.manual_review_required && <span className={css.muted}>{isArchiveOnlyVerdict(v) ? '免审留档' : '待处理'}</span>
          )}
          {v.manual_review_required && (
            <Button size="sm" onClick={() => setApproving(v)}>
              入观察组
            </Button>
          )}
          {(v.v2_evidence || v.archive_only_note) && (
            <Button size="sm" variant="text" onClick={() => toggleExpand(v.user_id)}>
              <span className={css.toggleText}>{expanded.has(v.user_id) ? '收起' : '证据链'}</span>
            </Button>
          )}
        </span>
      ),
    },
    {
      key: 'at',
      header: '更新',
      width: '156px',
      hideOnMobile: true,
      hideBelow: 'narrow',
      render: (v) => <Time at={v.updated_at} variant="absolute" className={css.time} />,
    },
  ]

  const table = (rows: readonly Row[], total: number) => (
    <Table<Row>
      label="行为判定"
      columns={columns}
      rows={rows}
      rowKey={(v) => v.user_id}
      expanded={{
        keys: expanded,
        render: (v) => (
          <V2EvidencePanel
            evidence={v.v2_evidence}
            archiveOnlyNote={v.archive_only_note}
            scores={{ leak: v.leak_score, abuse: v.abuse_score, resell: v.resell_score, primary: v.primary_track }}
          />
        ),
      }}
      footer={total > PAGE ? <Pager inline total={total} limit={PAGE} offset={offset} onChange={setOffset} /> : <span className={css.footText}>共 {total} 个</span>}
    />
  )
  const empty = <p className={css.reasonRow}><span className={css.muted}>{manual ? '没有等人工审核的账号。' : '没有符合条件的账号。'}</span></p>

  return (
    <div className={css.stack}>
      <FilterTabs<Filter>
        label="按状态筛选"
        value={filter}
        onChange={(f) => {
          setFilter(f)
          setOffset(0)
        }}
        items={[
          { value: 'pending', label: '待处理' },
          { value: 'manual', label: '待人工审核', count: queue.data?.total || null },
          { value: 'would_ban', label: '建议封禁' },
          { value: 'watch', label: '关注' },
          { value: 'all', label: '全部' },
        ]}
      />
      <Card title="账号行为判定" flush>
        {manual ? (
          <QueryView query={queue} rows={6} isEmpty={(d) => d.items.length === 0} empty={empty}>
            {(d) => table(d.items, d.total)}
          </QueryView>
        ) : (
          <QueryView query={verdicts} rows={6} isEmpty={(d) => d.verdicts.length === 0} empty={empty}>
            {(d) => table(d.verdicts, d.total)}
          </QueryView>
        )}
      </Card>
      {/* 人工审核清单只有账号，没有分销订阅 */}
      {!manual && <ResellerSubs filter={filter} />}
      <CanaryBindingsCard onOpenAccount={(id) => setTarget({ kind: 'account', key: id })} />
      {/* 规则一览是参考资料，默认折起；Fold 折起时内容仍挂载，所以只在展开时渲染表 */}
      <Fold title="规则一览" hint={rules.data ? `${rules.data.rules.length} 条规则` : undefined} open={rulesOpen} onToggle={setRulesOpen}>
        {rulesOpen && (
          <QueryView query={rules} rows={4} isEmpty={(d) => d.rules.length === 0} empty={null}>
            {(d) => <RuleTable rows={d.rules} />}
          </QueryView>
        )}
      </Fold>
      <ProfileDrawer start={target} onClose={() => setTarget(null)} />
      {approving && <ApproveWatchModal target={approving} onClose={() => setApproving(null)} />}
    </div>
  )
}

function SubVerdictTag({ v }: { v: SubVerdict }) {
  return <Tag tone={v.verdict === 'would_ban' ? 'danger' : 'warn'}>{VERDICT_NAME[v.verdict] ?? v.verdict}</Tag>
}

/** 分销订阅：分销商卖出的每份订阅各算各的，不并进分销商账号；复核按订阅记 */
function ResellerSubs({ filter }: { filter: Filter }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateGuard()
  const [offset, setOffset] = useState(0)
  const list = useSubVerdicts({
    ...(filter === 'would_ban' || filter === 'watch' ? { verdict: filter } : {}),
    ...(filter === 'pending' ? { pending: true } : {}),
    limit: PAGE,
    offset,
  })
  const intent = useIntentKey()
  const review = useMutation({
    mutationFn: (v: { id: string; value: string }) => {
      const body = { review: v.value }
      return api.post(`v1/guard/reseller-verdicts/${v.id}/review`, noContent, { body, idempotencyKey: intent.keyFor([v.id, body]) })
    },
    onSuccess: () => {
      intent.reset()
      toast('已记录')
      void invalidate()
    },
    onError: (e) => fail(e, { intent }),
  })
  const columns: TableColumn<SubVerdict>[] = [
    { key: 'owner', header: '分销商', render: (v) => <>{v.owner_email || v.owner_user_id.slice(0, 8)}<div className={css.faint}>订阅 {v.subscription_id.slice(0, 8)}</div><div className={css.mobileOnly}><SubVerdictTag v={v} /> 风险分 {v.score}</div></> },
    { key: 'verdict', header: '判定', width: '100px', hideOnMobile: true, render: (v) => <SubVerdictTag v={v} /> },
    { key: 'score', header: '风险分', width: '80px', hideOnMobile: true, render: (v) => v.score },
    { key: 'hits', header: '命中的规则', hideOnMobile: true, render: (v) => <Truncate text={v.hits.map((h) => h.name).join('、')} className={`${css.clip} ${css.muted}`} /> },
    {
      key: 'review',
      header: '复核',
      width: '110px',
      hideOnMobile: true,
      render: (v) => (v.review ? <Tag tone={v.review === 'confirmed' ? 'danger' : 'neutral'}>{v.review === 'confirmed' ? '已确认' : '误报'}</Tag> : <span className={css.muted}>待处理</span>),
    },
    {
      key: 'act',
      header: '',
      width: '170px',
      render: (v) => (
        <>
          <Button size="sm" busy={review.isPending} onClick={() => review.mutate({ id: v.subscription_id, value: 'confirmed' })}>确认</Button>{' '}
          <Button size="sm" busy={review.isPending} onClick={() => review.mutate({ id: v.subscription_id, value: v.review ? '' : 'false_positive' })}>{v.review ? '撤销' : '误报'}</Button>
        </>
      ),
    },
    { key: 'at', header: '更新', width: '168px', hideOnMobile: true, render: (v) => <Time at={v.updated_at} variant="absolute" className={css.time} /> },
  ]
  // 没有分销订阅时整张卡不画；加载中、出错照旧显示
  if (list.data && list.data.verdicts.length === 0 && offset === 0) return null
  return (
    <Card title="分销订阅" subtitle="每份订阅单独判定" flush>
      <QueryView query={list} rows={3} isEmpty={(d) => d.verdicts.length === 0} empty={<p className={css.reasonRow}><span className={css.muted}>没有符合条件的分销订阅。</span></p>}>
        {(d) => (
          <Table<SubVerdict>
            label="分销订阅判定"
            columns={columns}
            rows={d.verdicts}
            rowKey={(v) => v.subscription_id}
            footer={d.total > PAGE ? <Pager inline total={d.total} limit={PAGE} offset={offset} onChange={setOffset} /> : <span className={css.footText}>共 {d.total} 份</span>}
          />
        )}
      </QueryView>
    </Card>
  )
}

function RuleTable({ rows }: { rows: readonly RuleDef[] }) {
  const sorted = [...rows].sort((a, b) => a.family.localeCompare(b.family, 'zh-CN'))
  return (
    <Table<RuleDef>
      label="行为规则"
      rows={sorted}
      rowKey={(r) => r.code}
      columns={[
        { key: 'family', header: '家族', width: '80px', render: (r) => <Tag tone="outline">{r.family}</Tag> },
        { key: 'name', header: '规则', render: (r) => <><strong>{r.name}</strong>{r.strong && <> <Tag tone="danger">强信号</Tag></>}<div className={css.faint}>{r.desc}</div></> },
        { key: 'threshold', header: '触发条件', hideOnMobile: true, render: (r) => <span className={css.muted}>{r.threshold}</span> },
        { key: 'weight', header: '分值', width: '60px', render: (r) => r.weight },
        { key: 'accounts', header: '当前命中', width: '90px', render: (r) => `${r.accounts} 个` },
      ]}
    />
  )
}
