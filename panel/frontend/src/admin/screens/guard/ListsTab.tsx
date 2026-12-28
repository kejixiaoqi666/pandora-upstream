import { useState } from 'react'
import { Add01Icon } from '@hugeicons-pro/core-stroke-rounded'
import { useMutation } from '@tanstack/react-query'
import { noContent } from '../../../core/api'
import { useApi } from '../../../shell/runtime'
import { Button, Card, EmptyValue, FilterTabs, HoldButton, Input, Menu, Modal, Pager, QueryView, SearchField, Select, Table, Tag, TextArea, Time, Toolbar, Truncate, useToast, type TableColumn } from '../../../ui'
import { useFailure, useGuardRules, useIntentKey, useInvalidateGuard } from './queries'
import { ActiveFilters, FilterPopover, IpLink, PageActions, useNow } from '../../kit'
import {
  ACTION_LABEL,
  addBody,
  addProblems,
  addResultText,
  emptyAddForm,
  EXPIRY_OPTIONS,
  KIND_LABEL,
  reasonProblem,
  ruleExpiryText,
  ruleValueText,
  SCOPE_LABEL,
  splitValues,
  type AddForm,
} from './logic'
import { addRulesResponse, RULE_ACTIONS, RULE_KINDS, RULE_SCOPES, type GuardRule, type RuleAction, type RuleKind, type RuleScope } from './schemas'
import css from './guard.module.css'

const PAGE = 50

const toOptions = <T extends string>(values: readonly T[], labels: Record<T, string>) => values.map((v) => ({ value: v, label: labels[v] }))

/** 名单：IP 或网段、客户端标识、订阅令牌的拦截与放行；放行永远压过拦截 */
export function ListsTab() {
  const [kind, setKind] = useState<RuleKind | ''>('')
  const [action, setAction] = useState<RuleAction | ''>('')
  const [scope, setScope] = useState<RuleScope | ''>('')
  const [q, setQ] = useState('')
  const [offset, setOffset] = useState(0)
  const [adding, setAdding] = useState(false)
  const [removing, setRemoving] = useState<GuardRule | null>(null)
  const list = useGuardRules({
    ...(kind ? { kind } : {}),
    ...(action ? { action } : {}),
    ...(scope ? { scope } : {}),
    ...(q.trim() ? { q: q.trim() } : {}),
    limit: PAGE,
    offset,
  })
  const reset = () => setOffset(0)
  const pickKind = (next: RuleKind | '') => { setKind(next); reset() }
  const pickScope = (next: RuleScope | '') => { setScope(next); reset() }
  const active = [
    ...(kind ? [{ key: 'kind', label: `类型 ${KIND_LABEL[kind]}`, onClear: () => pickKind('') }] : []),
    ...(scope ? [{ key: 'scope', label: `范围 ${SCOPE_LABEL[scope]}`, onClear: () => pickScope('') }] : []),
  ]
  const clearFilters = () => { setKind(''); setScope(''); reset() }
  const now = useNow()

  const columns: TableColumn<GuardRule>[] = [
    { key: 'value', header: '内容', render: (r) => (r.kind === 'ip' ? <span className={`${css.mono} ${css.ellipsis}`} title={r.value}><IpLink ip={r.value} /></span> : r.kind === 'token' ? <Truncate middle mono text={r.value} className={css.mono} /> : <Truncate text={r.value} className={`${css.clip} ${css.mono}`} />) },
    { key: 'kind', header: '类型', width: '150px', hideOnMobile: true, render: (r) => <span className={css.muted}>{KIND_LABEL[r.kind]}</span> },
    { key: 'action', header: '动作', width: '72px', render: (r) => <Tag tone={r.action === 'deny' ? 'danger' : 'neutral'}>{ACTION_LABEL[r.action]}</Tag> },
    { key: 'scope', header: '范围', width: '110px', hideOnMobile: true, render: (r) => SCOPE_LABEL[r.scope] },
    { key: 'note', header: '备注', hideOnMobile: true, render: (r) => (
      <span className={`${css.ellipsis} ${css.muted}`} title={r.note || undefined}>
        {r.source === 'auto' && <Tag tone="warn">自动</Tag>} {r.note || <EmptyValue />}
      </span>
    ) },
    { key: 'at', header: '添加时间', width: '168px', hideOnMobile: true, hideBelow: 'tight', render: (r) => <Time at={r.created_at} variant="absolute" className={css.time} /> },
    { key: 'expires', header: '有效期', width: '188px', render: (r) => <span className={`${css.time} ${r.expires_at ? '' : css.muted}`}>{ruleExpiryText(r, now)}</span> },
    {
      key: 'actions',
      header: '',
      width: '56px',
      align: 'right',
      render: (r) => (
        <Menu
          label={`${ruleValueText(r)} 的操作`}
          triggerLabel={`${ruleValueText(r)} 的操作`}
          triggerClassName={css.menuTrigger}
          trigger={<span aria-hidden="true">⋯</span>}
          align="end"
          entries={[{ kind: 'item', key: 'delete', label: '删除这条', danger: true, onSelect: () => setRemoving(r) }]}
        />
      ),
    },
  ]

  return (
    <div className={css.stack}>
      <PageActions>
        <Button variant="primary" icon={Add01Icon} onClick={() => setAdding(true)}>
          添加名单
        </Button>
      </PageActions>
      <Toolbar>
        <SearchField aria-label="搜索名单" placeholder="内容或备注" value={q} onChange={(next) => { setQ(next); reset() }} />
        <FilterTabs<RuleAction | ''> label="按动作筛选" value={action} onChange={(next) => { setAction(next); reset() }} items={[{ value: '', label: '全部' }, ...toOptions(RULE_ACTIONS, ACTION_LABEL)]} />
        <FilterPopover count={active.length} onClear={clearFilters}>
          <Select label="类型" emptyOption="全部类型" options={toOptions(RULE_KINDS, KIND_LABEL)} value={kind} onChange={(e) => pickKind(e.target.value as RuleKind | '')} />
          <Select label="范围" emptyOption="全部范围" options={toOptions(RULE_SCOPES, SCOPE_LABEL)} value={scope} onChange={(e) => pickScope(e.target.value as RuleScope | '')} />
        </FilterPopover>
      </Toolbar>
      <ActiveFilters items={active} onClear={clearFilters} />
      <Card flush>
        <QueryView query={list} rows={6} isEmpty={(d) => d.rules.length === 0} empty={<p className={css.reasonRow}><span className={css.muted}>{q || kind || action || scope ? '没有符合条件的名单。' : '还没有名单。点右上角「添加名单」，一次可以贴很多行。'}</span></p>}>
          {(d) => (
            <Table<GuardRule>
              label="防御名单"
              columns={columns}
              rows={d.rules}
              rowKey={(r) => r.id}
              footer={d.total > PAGE ? <Pager inline total={d.total} limit={PAGE} offset={offset} onChange={setOffset} /> : <span className={css.footText}>共 {d.total} 条</span>}
            />
          )}
        </QueryView>
      </Card>
      {adding && <AddModal onClose={() => setAdding(false)} />}
      <RemoveConfirm target={removing} onClose={() => setRemoving(null)} />
    </div>
  )
}

function AddModal({ onClose }: { onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateGuard()
  const intent = useIntentKey()
  const [form, setForm] = useState<AddForm>(emptyAddForm)
  const [errors, setErrors] = useState<Record<string, string>>({})
  const set = (patch: Partial<AddForm>) => {
    setForm((f) => ({ ...f, ...patch }))
    setErrors({})
  }
  const add = useMutation({
    mutationFn: () => {
      const body = addBody(form)
      return api.post('v1/guard/rules', addRulesResponse, { body, idempotencyKey: intent.keyFor(body) })
    },
    onSuccess: (r) => {
      intent.reset()
      const sum = addResultText(r)
      toast(sum.text, sum.tone)
      void invalidate('rules')
      onClose()
    },
    onError: (error) => fail(error, { fields: (f) => setErrors(f), intent }),
  })
  const submit = () => {
    const problems = addProblems(form)
    setErrors(problems)
    if (Object.keys(problems).length === 0) add.mutate()
  }
  const n = splitValues(form.values).length
  const hint =
    form.kind === 'ip'
      ? '每行一个 IP 或网段，例如 203.0.113.7、198.51.100.0/24、2001:db8::/32'
      : form.kind === 'ua'
        ? '每行一个关键词，只要客户端标识里包含它就算命中（不分大小写），至少 2 个字符'
        : '每行一个订阅令牌（完整链接里最后一段），也可以直接贴 64 位哈希；页面和数据库里只留哈希'
  return (
    <Modal
      open
      onClose={onClose}
      title="添加名单"
      size={560}
      actions={
        <>
          <Button size="dialog" onClick={onClose} disabled={add.isPending}>
            取消
          </Button>
          <Button size="dialog" variant="primary" busy={add.isPending} onClick={submit}>
            {n > 1 ? `添加 ${n} 条` : '添加'}
          </Button>
        </>
      }
    >
      <form
        className={css.form}
        // 回车不提交：删除只能长按确认
        onSubmit={(e) => e.preventDefault()}
      >
        <div className={css.formRow}>
          <Select label="类型" options={toOptions(RULE_KINDS, KIND_LABEL)} value={form.kind} onChange={(e) => set({ kind: e.target.value as RuleKind })} />
          <Select label="动作" options={toOptions(RULE_ACTIONS, ACTION_LABEL)} value={form.action} onChange={(e) => set({ action: e.target.value as RuleAction })} hint="放行优先于拦截与限流" />
          <Select label="范围" options={toOptions(RULE_SCOPES, SCOPE_LABEL)} value={form.scope} onChange={(e) => set({ scope: e.target.value as RuleScope })} />
        </div>
        <TextArea label="内容" rows={7} value={form.values} onChange={(e) => set({ values: e.target.value })} hint={hint} error={errors.values} />
        <Select label="有效期" options={EXPIRY_OPTIONS} value={form.expires} onChange={(e) => set({ expires: e.target.value })} error={errors.expires_minutes} />
        <Input label="备注（选填）" value={form.note} onChange={(e) => set({ note: e.target.value })} error={errors.note} />
        <Input label="修改原因（选填）" value={form.reason} onChange={(e) => set({ reason: e.target.value })} error={errors.reason} />
        {form.action === 'deny' && <p className={css.faint}>只记录模式下不拦，到「防御设置」切到拦截才生效</p>}
      </form>
    </Modal>
  )
}

function RemoveConfirm({ target, onClose }: { target: GuardRule | null; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateGuard()
  // 关闭动画期间 target 已是 null，正文还要显示刚才那一条
  const [shown, setShown] = useState<GuardRule | null>(target)
  if (target && target !== shown) setShown(target)
  const intent = useIntentKey()
  const [reason, setReason] = useState('')
  const [error, setError] = useState<string | undefined>()
  const remove = useMutation({
    mutationFn: (id: string) => {
      const body = { reason: reason.trim() }
      return api.delete(`v1/guard/rules/${id}`, noContent, { body, idempotencyKey: intent.keyFor([id, body]) })
    },
    onSuccess: () => {
      intent.reset()
      toast('已删除')
      void invalidate('rules')
      close()
    },
    onError: (e) => fail(e, { fields: (f) => setError(f.reason), intent }),
  })
  const close = () => {
    setReason('')
    setError(undefined)
    onClose()
  }
  // 删名单立即放行或拦下一类来源：长按确认；不通过校验或失败就抛出，让长按键复原
  const submit = async () => {
    const problem = reasonProblem(reason)
    setError(problem)
    if (problem || !target) throw new Error(problem ?? 'no target')
    await remove.mutateAsync(target.id)
  }
  return (
    <Modal
      open={target !== null}
      onClose={close}
      title="删除这条名单？"
      size={440}
      actions={
        <>
          <Button size="dialog" onClick={close} disabled={remove.isPending}>
            取消
          </Button>
          <HoldButton busy={remove.isPending} onConfirm={submit}>
            按住删除
          </HoldButton>
        </>
      }
    >
      <form
        className={css.form}
        // 回车不提交：删名单必须长按确认
        onSubmit={(e) => e.preventDefault()}
      >
        <p>
          {shown
            ? shown.action === 'deny'
              ? `删除后「${ruleValueText(shown)}」不再被这条规则拦截，立即生效。`
              : `删除后「${ruleValueText(shown)}」不再被这条规则放行，可能被别的拦截规则挡住，立即生效。`
            : ''}
        </p>
        <Input label="修改原因（选填，写进审计）" value={reason} onChange={(e) => setReason(e.target.value)} error={error} />
      </form>
    </Modal>
  )
}
