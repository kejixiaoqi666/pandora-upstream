import { PlusSignIcon } from '@hugeicons/core-free-icons'
import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import { isApiError } from '../../../core/api'
import { useApi } from '../../../shell/runtime'
import { Button, Empty, IconClose, Input, QueryView, Select, useToast } from '../../../ui'
import { MATCH_KINDS, MAX_AUDIT_NAME, insertRule, newRule, outboundToRow, routeToRow, rowsToOutbounds, rowsToRoutes, sourceLabel, type MatchKind, type OutboundRow, type RuleRow } from './logic'
import { EffectivePreview, NodeGroupMembership } from './NodeRouteGroups'
import css from './nodes.module.css'
import { useEffectiveRouting, useFailure, useGlobalRouting, useInvalidateNodes, useNodeRouting } from './queries'
import { OutboundFields } from './OutboundFields'
import { routingSaved, type NodeRouting as Routing } from './schemas'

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
            <Button size="xs" variant="ghost" aria-label={`删除出站 ${o.tag || i + 1}`} onClick={() => onChange(rows.filter((_, j) => j !== i))}>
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
  return (
    <div className={css.rules}>
      {rows.length === 0 && <Empty bare title="没有规则" description={emptyHint} />}
      {rows.length > 0 && (
        <div className={`${css.ruleRow} ${css.ruleHead}`} aria-hidden="true">
          <span className={css.rNo}>#</span>
          <span className={css.rKind}>匹配类型</span>
          <span className={css.rValue}>内容</span>
          <span className={css.rOut}>出站</span>
          <span className={css.rAudit} title="填了就统计每个订阅命中这条规则的次数，不记访问内容">审计名</span>
          <span className={css.rNote}>备注</span>
          <span className={`${css.ruleTools} ${css.rTools}`}>顺序</span>
        </div>
      )}
      {rows.map((r, i) => (
        <div key={i} className={css.ruleRow}>
          <span className={`${css.mono} ${css.faint} ${css.rNo}`}>{i + 1}</span>
          {r.legacy ? (
            <span className={css.rLegacy} title="旧匹配类型，只读显示，保存时原样保留">
              <span>{r.legacy.label}</span>
              <span className={`${css.mono} ${css.breakAll}`}>{r.legacy.value}</span>
            </span>
          ) : (
            <>
              <Select aria-label="匹配类型" size="sm" fieldClassName={css.rKind} value={r.kind} disabled={disabled} onChange={(e) => update(i, { kind: e.target.value as MatchKind, value: e.target.value === 'fallback' ? '' : r.value })} options={MATCH_KINDS.map(([value, label]) => ({ value, label }))} />
              <Input aria-label="匹配值" size="sm" mono fieldClassName={css.rValue} value={r.value} disabled={disabled || r.kind === 'fallback'} placeholder={r.kind === 'fallback' ? '全部流量' : r.kind === 'geoip' ? '两位代码如 CN，内网填 private' : r.kind === 'geosite' ? 'v2fly 分类名如 google、openai' : r.kind === 'app_protocol' ? 'tls、http、quic、bittorrent' : '多个用逗号分隔'} onChange={(e) => update(i, { value: e.target.value })} />
            </>
          )}
          <Select aria-label="出站" size="sm" fieldClassName={css.rOut} placeholder="选择出站" value={r.outbound} disabled={disabled} onChange={(e) => update(i, { outbound: e.target.value })} options={outbounds.map(([value, label]) => ({ value, label }))} />
          <Input aria-label={`第 ${i + 1} 条审计名`} size="sm" fieldClassName={css.rAudit} value={r.audit ?? ''} disabled={disabled} placeholder="不审计" maxLength={MAX_AUDIT_NAME} onChange={(e) => update(i, { audit: e.target.value })} />
          <span className={`${css.rNote} ${css.faint} ${css.ellipsis}`} title={r.note || undefined}>{r.note || '—'}</span>
          <span className={`${css.ruleTools} ${css.rTools}`}>
            <Button size="xs" variant="ghost" aria-label={`第 ${i + 1} 条上移`} disabled={disabled || i === 0} onClick={() => move(i, -1)}>
              ↑
            </Button>
            <Button size="xs" variant="ghost" aria-label={`第 ${i + 1} 条下移`} disabled={disabled || i === rows.length - 1} onClick={() => move(i, 1)}>
              ↓
            </Button>
            <Button size="xs" variant="ghost" aria-label={`删除第 ${i + 1} 条`} disabled={disabled} onClick={() => onChange(rows.filter((_, j) => j !== i))}>
              <IconClose />
            </Button>
          </span>
          {errors[i] && <span className={`${css.error} ${css.rErr}`}>{errors[i]}</span>}
        </div>
      ))}
      {inlineAdd && !disabled && (
        <div>
          <AddRuleButton rows={rows} disabled={disabled} onChange={onChange} />
        </div>
      )}
    </div>
  )
}
