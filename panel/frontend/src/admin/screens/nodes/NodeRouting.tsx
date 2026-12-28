import { PlusSignIcon } from '@hugeicons-pro/core-stroke-rounded'
import { useEffect, useMemo, useRef, useState } from 'react'
import { useSaveSection } from '../../../components/ui/save-scope'
import type { SaveResult } from '../../../components/ui/save-scope-logic'
import { isApiError } from '../../../core/api-error'
import { useApi } from '../../../shell/runtime'
import { Button, Card, Empty, EmptyValue, IconClose, Input, Menu, QueryView, Reveal, Select, Table, Truncate } from '../../../ui'
import {
  MATCH_KINDS,
  MATCH_PLACEHOLDERS,
  MAX_AUDIT_NAME,
  insertRule,
  newRule,
  outboundToRow,
  routeToRow,
  rowsToOutbounds,
  rowsToRoutes,
  sourceLabel,
  type MatchKind,
  type OutboundRow,
  type RuleRow,
} from './routing'
import { EffectivePreview, NodeGroupMembership } from './NodeRouteGroups'
import { MOVED_HINT, type NodeWriter } from './node-writer'
import css from './nodes.module.css'
import { useEffectiveRouting, useFailure, useGlobalRouting, useNodeRouting } from './queries'
import { OutboundFields } from './OutboundFields'
import { routingSaved, type NodeRouting as Routing } from './routing-schemas'

export function NodeRouting({ nodeId, write }: { nodeId: string; write: NodeWriter }) {
  const routing = useNodeRouting(nodeId)
  // 保存前先取服务端现在的一份：页面上的可能已经旧了，版本号却从节点那边拿到了新的
  const latest = async () => (await routing.refetch({ throwOnError: true })).data!
  return (
    <Card title="路由" subtitle="先匹配这个节点的规则，再到路由组，最后全局">
      <QueryView query={routing} rows={3} isEmpty={() => false} empty={null}>
        {(data) => (
          <div className={css.stackLg}>
            <NodeGroupMembership nodeId={nodeId} write={write} current={data.groups} latest={latest} />
            <RoutingEditor nodeId={nodeId} data={data} write={write} latest={latest} />
            <EffectivePreview nodeId={nodeId} />
          </div>
        )}
      </QueryView>
    </Card>
  )
}

const routingKey = (r: Routing) => JSON.stringify([r.routes, r.outbounds])

interface RoutingDraft {
  rules: RuleRow[]
  outbounds: OutboundRow[]
  /** 从哪一份已保存的路由改起：对不上就是中途被别人改过 */
  from: string
}

/** 本节点的规则与私有出站：一个接口整份提交，进整页的保存条。draft 为空 = 没改，跟着服务端走 */
function RoutingEditor({ nodeId, data, write, latest }: { nodeId: string; data: Routing; write: NodeWriter; latest: () => Promise<Routing> }) {
  const api = useApi()
  const fail = useFailure()
  const global = useGlobalRouting()
  const effective = useEffectiveRouting(nodeId)
  const saved = useMemo(
    () => ({ rules: data.routes.map(routeToRow), outbounds: data.outbounds.map(outboundToRow), from: routingKey(data) }),
    [data],
  )
  const [draft, setDraft] = useState<RoutingDraft | null>(null)
  const [ruleErrors, setRuleErrors] = useState<Record<number, string>>({})
  const [outErrors, setOutErrors] = useState<Record<number, string>>({})
  const [formError, setFormError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const errorBox = useRef<HTMLDivElement>(null)
  const { rules, outbounds } = draft ?? saved
  const edit = (patch: Partial<Pick<RoutingDraft, 'rules' | 'outbounds'>>) => setDraft((d) => ({ ...(d ?? saved), ...patch }))

  // 整份路由的错误没有对应的输入框，滚过去才看得见
  useEffect(() => {
    if (formError) errorBox.current?.scrollIntoView({ block: 'center' })
  }, [formError])

  const tags = [
    ['direct', '直连 direct'],
    ['block', '拦截 block'],
    ...outbounds.filter((o) => o.tag.trim()).map((o) => [o.tag.trim(), `${o.tag.trim()}（本节点）`]),
    // 本节点看得见的其他范围出站：所在路由组与全局（取生效预览里胜出的那条，标注来源）；预览还没回来时先列全局
    ...(effective.data ? effective.data.outbounds.filter((o) => o.source.scope !== 'node').map((o) => [o.tag, `${o.tag}（${sourceLabel(o.source)}）`]) : (global.data?.outbounds ?? []).map((o) => [o.tag, `${o.tag}（全局）`])),
  ] as Array<[string, string]>

  const reset = () => {
    setDraft(null)
    setRuleErrors({})
    setOutErrors({})
    setFormError(null)
  }

  const save = async (): Promise<SaveResult> => {
    setFormError(null)
    const { routes, errors } = rowsToRoutes(rules)
    const parsed = rowsToOutbounds(outbounds)
    setRuleErrors(errors)
    setOutErrors(parsed.errors)
    if (Object.keys(errors).length || Object.keys(parsed.errors).length) return false
    setBusy(true)
    try {
      const now = await latest()
      if (draft && draft.from !== routingKey(now)) {
        setDraft({ ...draft, from: routingKey(now) })
        setFormError(MOVED_HINT)
        return false
      }
      await write(() => api.put(`v1/nodes/${nodeId}/routing`, routingSaved, { body: { row_version: now.row_version, outbounds: parsed.outbounds, routes } }))
      setDraft(null)
      return true
    } catch (e) {
      // 行版本冲突 write 已经提示过，其余（引用了不存在的出站等）写在这一块里
      const text = isApiError(e) ? Object.entries(e.fields).filter(([k]) => k !== 'row_version').map(([, v]) => v).join('；') : ''
      if (text) setFormError(text)
      else if (!isApiError(e, 'conflict')) fail(e)
      return false
    } finally {
      setBusy(false)
    }
  }
  const changed = (a: unknown, b: unknown) => (JSON.stringify(a) === JSON.stringify(b) ? 0 : 1)
  useSaveSection({ count: changed(rules, saved.rules) + changed(outbounds, saved.outbounds), save, reset })

  const hasFallback = rules.some((r) => r.kind === 'fallback' && !r.legacy && r.enabled)

  return (
    <>
      <section>
        <div className={css.sectionHead}>
          <h4 className={css.sectionTitle}>分流规则</h4>
          {hasFallback && <span className={css.trafficWarn}>有兜底规则，路由组与全局的规则都不会生效</span>}
          <span className={css.sectionHeadEnd}>
            <AddRuleButton rows={rules} disabled={busy} onChange={(next) => edit({ rules: next })} />
          </span>
        </div>
        {rules.length === 0 ? (
          <div className={css.faint}>没有自己的规则，沿用路由组与全局的。</div>
        ) : (
          <RuleRows rows={rules} errors={ruleErrors} outbounds={tags} disabled={busy} onChange={(next) => edit({ rules: next })} emptyHint="" inlineAdd={false} />
        )}
      </section>

      <section>
        <div className={css.sectionHead}>
          <h4 className={css.sectionTitle}>私有出站</h4>
          <span className={css.faint}>{outbounds.length > 0 ? '同名时盖过路由组与全局的出站' : '没有，规则可以直接用路由组与全局的出站'}</span>
          <span className={css.sectionHeadEnd}>
            <Button size="sm" icon={PlusSignIcon} disabled={busy} onClick={() => edit({ outbounds: [...outbounds, { tag: '', type: 'socks', settings: '{}' }] })}>
              添加出站
            </Button>
          </span>
        </div>
        {outbounds.length > 0 && <OutboundRows rows={outbounds} errors={outErrors} disabled={busy} onChange={(next) => edit({ outbounds: next })} />}
      </section>

      {formError && (
        <div ref={errorBox} role="alert" className={css.errorBox}>
          {formError}
        </div>
      )}
    </>
  )
}

/** 出站行编辑器：标签 + 类型 + 服务器端口账号等填写项（或粘贴代理链接）+ 删除 */
function OutboundRows({ rows, errors, disabled, onChange }: { rows: OutboundRow[]; errors: Record<number, string>; disabled: boolean; onChange: (rows: OutboundRow[]) => void }) {
  const update = (i: number, patch: Partial<OutboundRow>) => onChange(rows.map((x, j) => (j === i ? { ...x, ...patch } : x)))
  return (
    <div className={css.rules}>
      {rows.map((o, i) => (
        <div key={i} className={css.outboundRow}>
          <OutboundFields row={o} disabled={disabled} error={errors[i]} onChange={(patch) => update(i, patch)} />
          {!disabled && (
            <Button size="xs" variant="text" aria-label={`删除出站 ${o.tag || i + 1}`} onClick={() => onChange(rows.filter((_, j) => j !== i))}>
              <IconClose />
            </Button>
          )}
        </div>
      ))}
    </div>
  )
}

/** 「添加规则」：放在规则段头（设计稿）；末尾是兜底时插到兜底之前 */
export function AddRuleButton({ rows, disabled, onChange }: { rows: RuleRow[]; disabled: boolean; onChange: (rows: RuleRow[]) => void }) {
  return (
    <Button size="sm" icon={PlusSignIcon} disabled={disabled} onClick={() => onChange(insertRule(rows, newRule()))}>
      添加规则
    </Button>
  )
}

/**
 * 规则行编辑器：匹配类型 + 值 + 出站 + 审计名，上下移与删除。启用与备注不在界面上编辑，保存时原样带回。
 * 旧匹配类型（域名、端口、网络、来源）的规则只读显示匹配条件、原样保存；出站仍可改，也可移动或删除。
 * inlineAdd 为 false 时由调用方把 AddRuleButton 放在段头
 */
export function RuleRows({
  rows,
  errors,
  outbounds,
  disabled,
  onChange,
  emptyHint,
  inlineAdd = true,
}: {
  rows: RuleRow[]
  errors: Record<number, string>
  outbounds: ReadonlyArray<readonly [string, string]>
  disabled: boolean
  onChange: (rows: RuleRow[]) => void
  emptyHint: string
  inlineAdd?: boolean
}) {
  const update = (i: number, patch: Partial<RuleRow>) => onChange(rows.map((r, j) => (j === i ? { ...r, ...patch } : r)))
  const move = (i: number, d: -1 | 1) => {
    const j = i + d
    if (j < 0 || j >= rows.length) return
    const next = [...rows]
    ;[next[i], next[j]] = [next[j]!, next[i]!]
    onChange(next)
  }
  const last = rows.length - 1
  return (
    <div className={`${css.rules} ${css.mobileScroll} ${css.ruleTable}`}>
      {rows.length === 0 ? (
        <Empty bare title="没有规则" description={emptyHint} />
      ) : (
        // 12-06：与全站表格同一套（ui/Table），行内控件用 ui 的 sm 尺寸；删除收进行尾「⋯」
        <Table<{ r: RuleRow; i: number }>
          label="规则"
          overflowVisible
          fixedLayout
          rowKey={({ i }) => i}
          rows={rows.map((r, i) => ({ r, i }))}
          columns={[
            { key: 'no', header: '#', width: '36px', render: ({ i }) => <span className={`${css.num} ${css.faint}`}>{i + 1}</span> },
            {
              key: 'kind',
              header: '匹配类型',
              width: '160px',
              render: ({ r, i }) =>
                r.legacy ? (
                  <span className={css.faint} title="旧匹配类型，只读显示，保存时原样保留">{r.legacy.label}</span>
                ) : (
                  <Select aria-label="匹配类型" size="sm" value={r.kind} disabled={disabled} onChange={(e) => update(i, { kind: e.target.value as MatchKind, value: e.target.value === 'fallback' ? '' : r.value })} options={MATCH_KINDS.map(([value, label]) => ({ value, label }))} />
                ),
            },
            {
              key: 'value',
              header: '内容',
              render: ({ r, i }) => (
                <div className={css.ruleCell}>
                  {r.legacy ? (
                    <span className={`${css.mono} ${css.breakAll}`}>{r.legacy.value}</span>
                  ) : (
                    <Input aria-label="匹配值" aria-invalid={errors[i] ? true : undefined} size="sm" mono value={r.value} disabled={disabled || r.kind === 'fallback'} placeholder={r.kind === 'fallback' ? '全部流量' : (MATCH_PLACEHOLDERS[r.kind] ?? '多个用逗号分隔')} onChange={(e) => update(i, { value: e.target.value })} />
                  )}
                  <Reveal open={!!errors[i]} className={css.ruleError}>
                    {errors[i]}
                  </Reveal>
                </div>
              ),
            },
            {
              key: 'out',
              header: '出站',
              width: '176px',
              render: ({ r, i }) => <Select aria-label="出站" size="sm" placeholder="选择出站" value={r.outbound} disabled={disabled} onChange={(e) => update(i, { outbound: e.target.value })} options={outbounds.map(([value, label]) => ({ value, label }))} />,
            },
            {
              key: 'audit',
              header: <span title="填了节点就按订阅统计命中这条规则的次数，在「安全 › 日志 › 规则审计」里看">审计名</span>,
              width: '96px',
              // 手机上也显示：是可编辑的值，藏起来就既看不到已填的、也改不了（12-06 定）
              render: ({ r, i }) => <Input aria-label={`第 ${i + 1} 条审计名`} size="sm" value={r.audit} disabled={disabled} placeholder="不审计" maxLength={MAX_AUDIT_NAME} onChange={(e) => update(i, { audit: e.target.value })} />,
            },
            {
              key: 'note',
              header: '备注',
              width: '96px',
              hideOnMobile: true,
              hideBelow: 'tight',
              render: ({ r }) => (r.note ? <Truncate text={r.note} className={css.faint} /> : <EmptyValue className={css.faint} />),
            },
            {
              key: 'tools',
              header: '顺序',
              width: '96px',
              align: 'right',
              render: ({ i }) => (
                <span className={css.ruleTools}>
                  <Button size="xs" variant="text" aria-label={`第 ${i + 1} 条上移`} disabled={disabled || i === 0} onClick={() => move(i, -1)}>
                    ↑
                  </Button>
                  <Button size="xs" variant="text" aria-label={`第 ${i + 1} 条下移`} disabled={disabled || i === last} onClick={() => move(i, 1)}>
                    ↓
                  </Button>
                  <Menu
                    label={`第 ${i + 1} 条规则的操作`}
                    triggerLabel={`第 ${i + 1} 条规则的操作`}
                    triggerClassName={css.ruleMenu}
                    trigger={<span aria-hidden="true">⋯</span>}
                    align="end"
                    placement={rows.length > 4 && i >= rows.length - 2 ? 'top' : 'bottom'}
                    entries={[{ key: 'delete', label: '删除', danger: true, disabled, onSelect: () => onChange(rows.filter((_, j) => j !== i)) }]}
                  />
                </span>
              ),
            },
          ]}
        />
      )}
      {inlineAdd && !disabled && (
        <div>
          <AddRuleButton rows={rows} disabled={disabled} onChange={onChange} />
        </div>
      )}
    </div>
  )
}
