import { useState } from 'react'
import { Button, Checkbox, Input, QueryView, Select, Switch, TextArea, useToast } from '../../../ui'
import { Callout, SectionTitle } from '../../kit'
import { useUserGroups } from '../users/api'
import { assignableGroups, groupOptionLabel } from '../users/model'
import { usePlanPools, VISIBILITIES, type PlanDetail, type Visibility } from './api'
import css from './Detail.module.css'
import {
  canSyncExisting,
  DESCRIPTION_HINT,
  editBody,
  editDirty,
  editFieldKey,
  editForm,
  editProblems,
  MAX_BOOST_TIERS,
  pickPool,
  poolBindingWarning,
  resetLimitLabel,
  savedToast,
  TIERS,
  tierHint,
  trafficFieldLabel,
  VISIBILITY_LABELS,
  type BoostRowForm,
  type EditForm,
  type Fields,
} from './model'
import { useSavePlan } from './write'

const VISIBILITY_OPTIONS = VISIBILITIES.map((v) => ({ value: v, label: VISIBILITY_LABELS[v] }))

/** 表单里有输入框能标出来的错误键；其余（如 pool_ids、update_existing）集中列在保存按钮上面 */
function shownKey(k: string): boolean {
  return (
    /^(name|description|traffic_bytes|max_devices|max_conns|throttle_kbps|unit_amount|validity_days|visible_group_ids|reset\.price|reset\.limit)$/.test(k) ||
    /^tier\./.test(k) ||
    /^boosts\.\d+\.(traffic_bytes|price)$/.test(k)
  )
}

/**
 * 套餐详情的一张表单（2026-11-29 照 GVBoard）：改完点一次「保存」全部生效。
 * base 是表单打开时的套餐快照；别人在这期间改过（row_version 变了）时，没改过表单就静默载入最新，改过就提示。
 */
export function PlanEditForm({ plan }: { plan: PlanDetail }) {
  const toast = useToast()
  const { busy, save } = useSavePlan()
  const [base, setBase] = useState(plan)
  const [form, setForm] = useState<EditForm>(() => editForm(plan))
  const [errors, setErrors] = useState<Fields>({})
  const [pending, setPending] = useState(false)

  const dirty = editDirty(form, base)
  const stale = !pending && plan.row_version !== base.row_version
  if (stale && !dirty) {
    // 没动过表单：直接换成最新的（React 允许在渲染里按新 props 调整 state）
    setBase(plan)
    setForm(editForm(plan))
  }

  const set = (patch: Partial<EditForm>) => {
    setForm((f) => ({ ...f, ...patch }))
    setErrors({})
  }
  const reload = () => {
    setBase(plan)
    setForm(editForm(plan))
    setErrors({})
  }

  const submit = async () => {
    const problems = editProblems(form, base.kind)
    if (Object.keys(problems).length > 0) {
      setErrors(problems)
      toast('有几处没填对，看标红的地方', 'danger')
      return
    }
    const body = editBody(form, base)
    setPending(true)
    const res = await save(base.id, body, (f) => setErrors(Object.fromEntries(Object.entries(f).map(([k, v]) => [editFieldKey(k), v]))))
    if (res) {
      setBase(res.plan)
      setForm(editForm(res.plan))
      setErrors({})
      toast(savedToast(body, res.synced_subscriptions))
    }
    setPending(false)
  }

  const sub = base.kind === 'subscription'
  const canSave = dirty || form.publish || form.updateExisting
  const loose = Object.entries(errors).filter(([k]) => !shownKey(k))

  return (
    <div className={css.stack}>
      {stale && dirty && (
        <Callout
          action={
            <Button size="sm" onClick={reload}>
              载入最新
            </Button>
          }
        >
          别人刚改过这个套餐。载入最新会丢掉你这里没保存的改动。
        </Callout>
      )}

      <section className={css.stack}>
        <SectionTitle>基本资料</SectionTitle>
        <Input label="名称" value={form.name} onChange={(e) => set({ name: e.target.value })} error={errors.name} />
        <TextArea label="说明" hint={DESCRIPTION_HINT} rows={5} value={form.description} onChange={(e) => set({ description: e.target.value })} error={errors.description} />
      </section>

      <section className={css.stack}>
        {sub ? (
          <>
            <SectionTitle hint="留空 = 这个周期不卖；改价只影响之后的购买">价格</SectionTitle>
            <div className={css.grid3}>
              {TIERS.map((t) => (
                <Input
                  key={t.key}
                  mono
                  inputMode="decimal"
                  label={`${t.label}（元）`}
                  placeholder="不卖"
                  value={form.tiers[t.key]}
                  onChange={(e) => set({ tiers: { ...form.tiers, [t.key]: e.target.value } })}
                  hint={tierHint(form.tiers[t.key], t.key, form.tiers['month:1']) || undefined}
                  error={errors[`tier.${t.key}`]}
                />
              ))}
            </div>
          </>
        ) : (
          <>
            <SectionTitle hint="只影响之后的购买，已买的按原有效期">价格与有效期</SectionTitle>
            <div className={css.grid2}>
              <Input mono inputMode="decimal" label="价格（元）" value={form.once.amount} onChange={(e) => set({ once: { ...form.once, amount: e.target.value } })} error={errors.unit_amount} />
              <Input mono inputMode="numeric" label="有效期（天）" placeholder="留空为永久" value={form.once.days} onChange={(e) => set({ once: { ...form.once, days: e.target.value } })} error={errors.validity_days} />
            </div>
          </>
        )}
      </section>

      <section className={css.stack}>
        <SectionTitle hint={sub ? '新购马上用新用量；老用户默认下个周期切换' : '新购马上用新用量；已买的不受影响'}>用量</SectionTitle>
        <div className={css.grid2}>
          <Input mono inputMode="numeric" label={`${trafficFieldLabel(base.kind, base.traffic_reset)}（GB）`} placeholder="留空为不限" value={form.usage.gb} onChange={(e) => set({ usage: { ...form.usage, gb: e.target.value } })} error={errors.traffic_bytes} />
          <Input mono inputMode="numeric" label="同时在线设备上限" placeholder="留空为不限" value={form.usage.devices} onChange={(e) => set({ usage: { ...form.usage, devices: e.target.value } })} error={errors.max_devices} />
          <Input mono inputMode="numeric" label="同时连接数上限" hint="每台节点上同时打开的连接，TCP 与 UDP 合计；超出的新连接被拒，已连上的不断" placeholder="留空为不限" value={form.usage.conns} onChange={(e) => set({ usage: { ...form.usage, conns: e.target.value } })} error={errors.max_conns} />
          <Input mono inputMode="numeric" label="限速（Mbps）" placeholder="留空为不限速" value={form.usage.mbps} onChange={(e) => set({ usage: { ...form.usage, mbps: e.target.value } })} error={errors.throttle_kbps} />
        </div>
      </section>

      <PoolField planId={base.id} picked={form.poolIds} onPick={(ids) => set({ poolIds: ids })} />

      <section className={css.stack}>
        <SectionTitle hint="用户付费把已用流量清零，上限和到期时间不变">流量重置</SectionTitle>
        <Switch label="允许用户付费重置流量" checked={form.reset.on} onChange={(e) => set({ reset: { ...form.reset, on: e.target.checked } })} />
        {form.reset.on && (
          <div className={css.grid2}>
            <Input mono inputMode="decimal" label="每次价格（元）" value={form.reset.price} onChange={(e) => set({ reset: { ...form.reset, price: e.target.value } })} error={errors['reset.price']} />
            <Input mono inputMode="numeric" label={resetLimitLabel(base.kind, base.traffic_reset)} placeholder="留空为不限" value={form.reset.limit} onChange={(e) => set({ reset: { ...form.reset, limit: e.target.value } })} error={errors['reset.limit']} />
          </div>
        )}
      </section>

      {sub && <BoostField rows={form.boosts} errors={errors} onChange={(rows) => set({ boosts: rows })} />}

      <section className={css.stack}>
        <SectionTitle hint="只想暂停售卖，关掉「允许新购」或改成隐藏；已有订阅不受影响">销售</SectionTitle>
        <Select label="可见范围" options={VISIBILITY_OPTIONS} value={form.sales.visibility} onChange={(e) => set({ sales: { ...form.sales, visibility: e.target.value as Visibility } })} />
        {form.sales.visibility === 'group' && (
          <GroupPicker picked={form.sales.groupIds} onChange={(ids) => set({ sales: { ...form.sales, groupIds: ids } })} error={errors.visible_group_ids} />
        )}
        <div className={css.toggles}>
          <Switch label="允许新购" checked={form.sales.allowNew} onChange={(e) => set({ sales: { ...form.sales, allowNew: e.target.checked } })} />
          {sub && <Switch label="允许续费" checked={form.sales.allowRenewal} onChange={(e) => set({ sales: { ...form.sales, allowRenewal: e.target.checked } })} />}
          <Switch label="允许从其他套餐变更过来" checked={form.sales.allowUpgrade} onChange={(e) => set({ sales: { ...form.sales, allowUpgrade: e.target.checked } })} />
          <Switch label="标为推荐" checked={form.sales.recommended} onChange={(e) => set({ sales: { ...form.sales, recommended: e.target.checked } })} />
        </div>
      </section>

      <div className={css.saveBar}>
        {loose.length > 0 && (
          <p className={css.fieldError} role="alert">
            {loose.map(([, v]) => v).join('；')}
          </p>
        )}
        {canSyncExisting(base) && (
          <div className={css.stackTight}>
            <Checkbox label="同时更新老用户" checked={form.updateExisting} onChange={(e) => set({ updateExisting: e.target.checked })} />
            <p className={css.mutedSmall}>
              勾上：在用的订阅马上换成新的流量、设备数、连接数和限速，送的流量和已用流量都保留。不勾：老用户下个周期再换。
            </p>
          </div>
        )}
        {base.status === 'draft' && <Checkbox label="保存后上架（开始售卖）" checked={form.publish} onChange={(e) => set({ publish: e.target.checked })} />}
        <div className={css.saveActions}>
          <Button disabled={!dirty || busy} onClick={reload}>
            还原
          </Button>
          <Button variant="primary" busy={busy} disabled={!canSave} onClick={() => void submit()}>
            保存
          </Button>
        </div>
      </div>
    </div>
  )
}

/** 权限组：照 Xboard 一个下拉选一个，保存后生效 */
function PoolField({ planId, picked, onPick }: { planId: string; picked: string[]; onPick: (ids: string[]) => void }) {
  const poolsQuery = usePlanPools(planId)
  return (
    <section className={css.stack}>
      <SectionTitle hint="保存即生效，老用户的线路也跟着换">权限组</SectionTitle>
      <QueryView query={poolsQuery} rows={2} empty={null} isEmpty={() => false}>
        {(pools) => {
          const warning = poolBindingWarning(pools, picked)
          return (
            <>
              {warning && <Callout>{warning}</Callout>}
              {picked.length > 1 && <Callout>这个套餐现在绑了 {picked.length} 个权限组（旧数据）。在下面选一个，保存后就只绑它。</Callout>}
              {pools.length === 0 ? (
                <p className={css.mutedSmall}>还没有可用的权限组，先到「节点 › 权限组」建一个。</p>
              ) : (
                <Select
                  label="权限组"
                  placeholder="请选择"
                  options={pools.map((pool) => ({ value: pool.id, label: pool.name }))}
                  value={picked.length === 1 ? picked[0] : ''}
                  onChange={(e) => onPick(pickPool(e.target.value))}
                />
              )}
            </>
          )
        }}
      </QueryView>
    </section>
  )
}

/** 流量加油包：每档流量 + 价格，至多 MAX_BOOST_TIERS 档，空 = 不卖 */
function BoostField({ rows, errors, onChange }: { rows: BoostRowForm[]; errors: Fields; onChange: (rows: BoostRowForm[]) => void }) {
  const setRow = (i: number, patch: Partial<BoostRowForm>) => onChange(rows.map((r, j) => (j === i ? { ...r, ...patch } : r)))
  return (
    <section className={css.stack}>
      <SectionTitle hint="买到的流量只在本周期有效">流量加油包</SectionTitle>
      {rows.length === 0 && <p className={css.mutedSmall}>还没有档位，用户看不到加油包。</p>}
      {rows.map((r, i) => (
        <div key={i} className={css.boostRow}>
          <Input mono inputMode="numeric" label={`第 ${i + 1} 档流量（GB）`} value={r.gb} onChange={(e) => setRow(i, { gb: e.target.value })} error={errors[`boosts.${i}.traffic_bytes`]} />
          <Input mono inputMode="decimal" label="价格（元）" value={r.price} onChange={(e) => setRow(i, { price: e.target.value })} error={errors[`boosts.${i}.price`]} />
          <Button size="sm" aria-label={`删除第 ${i + 1} 档`} onClick={() => onChange(rows.filter((_, j) => j !== i))}>
            删除
          </Button>
        </div>
      ))}
      <div>
        <Button size="sm" disabled={rows.length >= MAX_BOOST_TIERS} onClick={() => onChange([...rows, { gb: '', price: '' }])}>
          添加一档
        </Button>
      </div>
    </section>
  )
}

function GroupPicker({ picked, onChange, error }: { picked: readonly string[]; onChange: (ids: string[]) => void; error?: string }) {
  const groups = useUserGroups()
  const toggle = (id: string) => onChange(picked.includes(id) ? picked.filter((x) => x !== id) : [...picked, id])
  const [initial] = useState(() => [...picked])
  const shown = assignableGroups(groups.data ?? [], [...initial, ...picked])
  return (
    <fieldset className={`${css.stack} ${css.fieldset}`}>
      <legend className={css.legend}>可见的用户组</legend>
      {groups.data && shown.length === 0 ? (
        <p className={css.mutedSmall}>还没有可选的用户组，先到「用户 · 用户组」建一个或启用。</p>
      ) : (
        <div className={css.toggles}>
          {shown.map((g) => (
            <Checkbox key={g.id} label={groupOptionLabel(g)} checked={picked.includes(g.id)} onChange={() => toggle(g.id)} />
          ))}
        </div>
      )}
      {error && (
        <p className={css.fieldError} role="alert">
          {error}
        </p>
      )}
    </fieldset>
  )
}
