import { PlusSignIcon } from '@hugeicons-pro/core-stroke-rounded'
import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import { isApiError } from '../../../core/api-error'
import { useApi } from '../../../shell/runtime'
import { Button, Empty, IconClose, Input, Menu, QueryView, Select, Table, useToast } from '../../../ui'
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
import css from './nodes.module.css'
import { useEffectiveRouting, useFailure, useGlobalRouting, useInvalidateNodes, useNodeRouting } from './queries'
import { OutboundFields } from './OutboundFields'
import { routingSaved, type NodeRouting as Routing } from './routing-schemas'

export function NodeRouting({ nodeId }: { nodeId: string }) {
  const routing = useNodeRouting(nodeId)
  return (
    <QueryView query={routing} rows={3} isEmpty={() => false} empty={null}>
      {(data) => (
        <div className={css.stackLg}>
          <NodeGroupMembership key={`groups-${data.row_version}`} nodeId={nodeId} rowVersion={data.row_version} current={data.groups} />
          <RoutingEditor key={data.row_version} nodeId={nodeId} data={data} />
          <EffectivePreview nodeId={nodeId} />
        </div>
      )}
    </QueryView>
  )
}

function RoutingEditor({ nodeId, data }: { nodeId: string; data: Routing }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  const global = useGlobalRouting()
  const effective = useEffectiveRouting(nodeId)
  const [rules, setRules] = useState<RuleRow[]>(() => data.routes.map(routeToRow))
  const [outbounds, setOutbounds] = useState<OutboundRow[]>(() => data.outbounds.map(outboundToRow))
  const [ruleErrors, setRuleErrors] = useState<Record<number, string>>({})
  const [outErrors, setOutErrors] = useState<Record<number, string>>({})
  const [formError, setFormError] = useState<string | null>(null)

  const tags = [
    ['direct', '直连 direct'],
    ['block', '拦截 block'],
    ...outbounds.filter((o) => o.tag.trim()).map((o) => [o.tag.trim(), `${o.tag.trim()}（本节点）`]),
    // 本节点看得见的其他范围出站：所在路由组与全局（取生效预览里胜出的那条，标注来源）；预览还没回来时先列全局
    ...(effective.data ? effective.data.outbounds.filter((o) => o.source.scope !== 'node').map((o) => [o.tag, `${o.tag}（${sourceLabel(o.source)}）`]) : (global.data?.outbounds ?? []).map((o) => [o.tag, `${o.tag}（全局）`])),
  ] as Array<[string, string]>

  const save = useMutation({
    mutationFn: (body: object) => api.put(`v1/nodes/${nodeId}/routing`, routingSaved, { body }),
    onSuccess: () => {
      toast('单节点路由已保存，已通知节点')
      void invalidate()
    },
    onError: (error) => {
      if (isApiError(error) && error.status === 422) return setFormError(Object.values(error.fields).join('；') || error.message)
      if (isApiError(error, 'conflict')) {
        toast('节点已被其他人修改，已刷新到最新', 'danger')
        void invalidate()
        return
      }
      fail(error)
    },
  })

  const submit = () => {
    setFormError(null)
    const { routes, errors } = rowsToRoutes(rules)
    const parsed = rowsToOutbounds(outbounds)
    setRuleErrors(errors)
    setOutErrors(parsed.errors)
    if (Object.keys(errors).length || Object.keys(parsed.errors).length) return
    save.mutate({ row_version: data.row_version, outbounds: parsed.outbounds, routes })
  }

  return (
    <div className={css.stackLg}>
      <section>
        <div className={css.sectionHead}>
          <h4 className={css.sectionTitle}>分流规则</h4>
          <span className={css.faint}>本节点的规则排在所在路由组与全局规则之前，自上而下匹配，命中即停；这里的兜底规则会遮住组与全局的全部规则</span>
          <span className={css.sectionHeadEnd}>
            <AddRuleButton rows={rules} disabled={save.isPending} onChange={setRules} />
          </span>
        </div>
        <RuleRows rows={rules} errors={ruleErrors} outbounds={tags} disabled={save.isPending} onChange={setRules} emptyHint="沿用路由组与全局规则。加一条规则只影响这个节点。" inlineAdd={false} />
      </section>

      <section>
        <div className={css.sectionHead}>
          <h4 className={css.sectionTitle}>本节点私有出站</h4>
          <span className={css.faint}>全局与路由组的出站在「路由」标签统一管理，这里可以直接引用；同名时本节点的覆盖它们</span>
        </div>
        <OutboundRows rows={outbounds} errors={outErrors} disabled={save.isPending} onChange={setOutbounds} emptyHint="没有私有出站。" />
      </section>

      {formError && <div className={css.errorBox}>{formError}</div>}
      <div className={css.formActions}>
        <Button variant="primary" busy={save.isPending} onClick={submit}>
          保存并通知节点
        </Button>
      </div>
    </div>
  )
}

/** 出站行编辑器：标签 + 类型 + 服务器端口账号等填写项（或粘贴代理链接）+ 删除（编辑弹窗够宽，逐行平铺；全局路由页右栏窄，改用列表 + 弹窗） */
function OutboundRows({ rows, errors, disabled, onChange, emptyHint }: { rows: OutboundRow[]; errors: Record<number, string>; disabled: boolean; onChange: (rows: OutboundRow[]) => void; emptyHint: string }) {
  const update = (i: number, patch: Partial<OutboundRow>) => onChange(rows.map((x, j) => (j === i ? { ...x, ...patch } : x)))
  return (
    <div className={css.rules}>
      {rows.length === 0 && <div className={css.faint}>{emptyHint}</div>}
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
      {!disabled && (
        <div>
          <Button size="sm" icon={PlusSignIcon} onClick={() => onChange([...rows, { tag: '', type: 'socks', settings: '{}' }])}>
            添加出站
          </Button>
        </div>
      )}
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
          rowKey={({ i }) => i}
          rows={rows.map((r, i) => ({ r, i }))}
          columns={[
            { key: 'no', header: '#', width: '36px', render: ({ i }) => <span className={`${css.num} ${css.faint}`}>{i + 1}</span> },
            {
              key: 'kind',
              header: '匹配类型',
              width: '112px',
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
                    <Input aria-label="匹配值" size="sm" mono value={r.value} disabled={disabled || r.kind === 'fallback'} placeholder={r.kind === 'fallback' ? '全部流量' : (MATCH_PLACEHOLDERS[r.kind] ?? '多个用逗号分隔')} onChange={(e) => update(i, { value: e.target.value })} />
                  )}
                  {errors[i] && <span className={css.error}>{errors[i]}</span>}
                </div>
              ),
            },
            {
              key: 'out',
              header: '出站',
              width: '150px',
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
              render: ({ r }) => <span className={`${css.faint} ${css.ellipsis}`} title={r.note || undefined}>{r.note || '—'}</span>,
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
