import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { noContent } from '../../../core/api'
import { formatDateTime } from '../../../core/format'
import { useApi } from '../../../shell/runtime'
import { Button, Card, FilterTabs, Pager, QueryView, Table, Tag, useToast, type TableColumn } from '../../../ui'
import { Fold } from '../../kit'
import { useBehaviorRules, useSubVerdicts, useVerdicts } from './behaviorQueries'
import { VERDICT_NAME } from './behaviorLogic'
import type { RuleDef, SubVerdict, Verdict } from './behaviorSchemas'
import { useFailure, useIntentKey, useInvalidateGuard } from './queries'
import { ProfileDrawer, type ProfileTarget } from './ProfileDrawer'
import css from './guard.module.css'

const PAGE = 20
type Filter = 'pending' | 'would_ban' | 'watch' | 'all'

/** 行为判定：每个账号的订阅使用方式过一遍规则，分够了就标「关注」或「建议封禁」；这里只标记，处置在案件里做 */
export function BehaviorTab() {
  const [filter, setFilter] = useState<Filter>('pending')
  const [offset, setOffset] = useState(0)
  const [target, setTarget] = useState<ProfileTarget | null>(null)
  const list = useVerdicts({
    ...(filter === 'would_ban' || filter === 'watch' ? { verdict: filter } : {}),
    ...(filter === 'pending' ? { pending: true } : {}),
    limit: PAGE,
    offset,
  })
  const rules = useBehaviorRules()
  const [rulesOpen, setRulesOpen] = useState(false)

  const columns: TableColumn<Verdict>[] = [
    {
      key: 'email',
      header: '账号',
      render: (v) => (
        <button type="button" className={css.link} onClick={() => setTarget({ kind: 'account', key: v.user_id })}>
          {v.email || v.user_id.slice(0, 8)}
        </button>
      ),
    },
    { key: 'verdict', header: '判定', width: '100px', render: (v) => <Tag tone={v.verdict === 'would_ban' ? 'danger' : 'warn'}>{VERDICT_NAME[v.verdict] ?? v.verdict}</Tag> },
    { key: 'score', header: '风险分', width: '80px', render: (v) => v.score },
    { key: 'hits', header: '命中的规则', hideOnMobile: true, render: (v) => <span className={`${css.ellipsis} ${css.muted}`}>{v.hits.map((h) => h.name).join('、')}</span> },
    {
      key: 'review',
      header: '复核',
      width: '110px',
      hideOnMobile: true,
      render: (v) => (v.review ? <Tag tone={v.review === 'confirmed' ? 'danger' : 'ok'}>{v.review === 'confirmed' ? '已确认' : '误报'}</Tag> : <span className={css.muted}>待处理</span>),
    },
    { key: 'at', header: '更新', width: '168px', hideOnMobile: true, render: (v) => <span className={css.time}>{formatDateTime(v.updated_at)}</span> },
  ]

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
          { value: 'would_ban', label: '建议封禁' },
          { value: 'watch', label: '关注' },
          { value: 'all', label: '全部' },
        ]}
      />
      <Card flush>
        <QueryView query={list} rows={6} isEmpty={(d) => d.verdicts.length === 0} empty={<p className={css.reasonRow}><span className={css.muted}>没有符合条件的账号。</span></p>}>
          {(d) => (
            <Table<Verdict>
              label="行为判定"
              columns={columns}
              rows={d.verdicts}
              rowKey={(v) => v.user_id}
              footer={d.total > PAGE ? <Pager inline total={d.total} limit={PAGE} offset={offset} onChange={setOffset} /> : <span className={css.footText}>共 {d.total} 个</span>}
            />
          )}
        </QueryView>
      </Card>
      <ResellerSubs filter={filter} />
      {/* 规则一览是参考资料，默认折起；Fold 折起时内容仍挂载，所以只在展开时渲染表 */}
      <Fold title="规则一览" hint={rules.data ? `${rules.data.rules.length} 条规则，按家族分组；强信号单独就能让账号进入关注` : undefined} open={rulesOpen} onToggle={setRulesOpen}>
        {rulesOpen && (
          <QueryView query={rules} rows={4} isEmpty={(d) => d.rules.length === 0} empty={null}>
            {(d) => <RuleTable rows={d.rules} />}
          </QueryView>
        )}
      </Fold>
      <ProfileDrawer start={target} onClose={() => setTarget(null)} />
    </div>
  )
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
    { key: 'owner', header: '分销商', render: (v) => <>{v.owner_email || v.owner_user_id.slice(0, 8)}<div className={css.faint}>订阅 {v.subscription_id.slice(0, 8)}</div></> },
    { key: 'verdict', header: '判定', width: '100px', render: (v) => <Tag tone={v.verdict === 'would_ban' ? 'danger' : 'warn'}>{VERDICT_NAME[v.verdict] ?? v.verdict}</Tag> },
    { key: 'score', header: '风险分', width: '80px', render: (v) => v.score },
    { key: 'hits', header: '命中的规则', hideOnMobile: true, render: (v) => <span className={`${css.ellipsis} ${css.muted}`}>{v.hits.map((h) => h.name).join('、')}</span> },
    {
      key: 'review',
      header: '复核',
      width: '110px',
      hideOnMobile: true,
      render: (v) => (v.review ? <Tag tone={v.review === 'confirmed' ? 'danger' : 'ok'}>{v.review === 'confirmed' ? '已确认' : '误报'}</Tag> : <span className={css.muted}>待处理</span>),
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
    { key: 'at', header: '更新', width: '168px', hideOnMobile: true, render: (v) => <span className={css.time}>{formatDateTime(v.updated_at)}</span> },
  ]
  // 没有分销订阅时整张卡不画；加载中、出错照旧显示
  if (list.data && list.data.verdicts.length === 0 && offset === 0) return null
  return (
    <Card title="分销订阅" subtitle="分销商卖出的每份订阅单独判定，不并进分销商账号" flush>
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
