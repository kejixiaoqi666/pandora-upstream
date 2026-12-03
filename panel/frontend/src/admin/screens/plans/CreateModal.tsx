import { useState, type KeyboardEvent, type ReactNode } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, Input, Modal, Segmented, Select, Switch, TextArea, useToast } from '../../../ui'
import { useIntentKey } from '../../actions'
import { planResponseSchema, useApplyPlan, usePlans, usePoolOptions, type PlanKind } from './api'
import { useCatalogFailure } from './failure'
import { PlanPreview } from './PlanPreview'
import { previewFromForm } from './previewModel'
import {
  codeHint,
  createBody,
  createFieldKey,
  createProblems,
  createdToast,
  emptyCreate,
  resetLimitLabel,
  tierHint,
  TIERS,
  pickPool,
  TRAFFIC_RESET_OPTIONS,
  trafficFieldLabel,
  type CreateForm,
  type Fields,
  type TierKey,
  DESCRIPTION_HINT,
} from './model'
import css from './Plans.module.css'

export function CreateModal(props: {
  open: boolean
  initialKind: PlanKind
  /** 复制套餐时给：用它预填整张表单；不给就是空表单 */
  initial?: CreateForm | null
  onClose: () => void
  onCreated: (id: string) => void
}) {
  // 每次打开都从初值开始（key 重置状态）
  return props.open ? <CreateBody key={`${props.initialKind}:${props.initial?.name ?? ''}`} {...props} /> : null
}

function CreateBody({ initialKind, initial, onClose, onCreated }: { initialKind: PlanKind; initial?: CreateForm | null; onClose: () => void; onCreated: (id: string) => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useCatalogFailure()
  const intent = useIntentKey()
  const applyPlan = useApplyPlan()
  const allPlans = usePlans()
  const pools = usePoolOptions(true)
  const [form, setForm] = useState<CreateForm>(() => initial ?? emptyCreate(initialKind))
  const [errors, setErrors] = useState<Fields>({})
  const [busy, setBusy] = useState(false)

  const set = (patch: Partial<CreateForm>) => {
    setForm((f) => ({ ...f, ...patch }))
    setErrors({})
  }
  const setTier = (key: TierKey, value: string) => {
    setForm((f) => ({ ...f, tiers: { ...f.tiers, [key]: value } }))
    setErrors({})
  }

  const submit = async () => {
    const problems = createProblems(form)
    if (Object.keys(problems).length) return setErrors(problems)
    const body = createBody(form)
    setBusy(true)
    try {
      const res = await api.post('v1/plans', planResponseSchema, { body, idempotencyKey: intent.keyFor(['plan-create', body]) })
      intent.reset()
      applyPlan(res.plan)
      toast(createdToast(form.publish))
      onCreated(res.plan.id)
      onClose()
    } catch (e) {
      fail(e, {
        fields: (fs) => setErrors(Object.fromEntries(Object.entries(fs).map(([k, v]) => [createFieldKey(k, form), v]))),
        intent,
      })
    } finally {
      setBusy(false)
    }
  }

  const otherErrors = Object.entries(errors).filter(([k]) => !KNOWN_KEYS.has(k))
  return (
    <Modal
      open
      onClose={onClose}
      title="新建"
      size={640}
      tall
      divided
      dismissible={!busy}
      actions={
        <>
          <Button size="dialog" onClick={onClose} disabled={busy}>
            取消
          </Button>
          <Button size="dialog" variant="primary" busy={busy} onClick={() => void submit()}>
            {form.kind === 'subscription' ? '创建订阅套餐' : '创建一次性套餐'}
          </Button>
        </>
      }
    >
      <div className={css.formStack}>
        <KindCards value={form.kind} onChange={(kind) => set({ kind })} />
        <div className={css.grid2}>
          <Input
            label="名称"
            placeholder={form.kind === 'subscription' ? '如：标准版' : '如：年度买断'}
            value={form.name}
            error={errors.name}
            hint={codeHint(form.name, (allPlans.data ?? []).map((p) => p.code)) || undefined}
            onChange={(e) => set({ name: e.target.value })}
          />
          <TextArea
            label="说明（选填）"
            placeholder={'- 100 GB 流量\n- 最多 3 台设备\n- 解锁流媒体'}
            hint={DESCRIPTION_HINT}
            rows={5}
            value={form.description}
            error={errors.description}
            onChange={(e) => set({ description: e.target.value })}
          />
        </div>
        {form.kind === 'subscription' ? <TierSection form={form} errors={errors} setTier={setTier} /> : <OnceSection form={form} errors={errors} set={set} />}
        <section className={css.section}>
          <h3 className={css.sectionTitle}>额度</h3>
          <p className={css.sectionNote}>用户买了以后每份订阅能用多少流量、最多几台设备同时在线、在一台节点上同时开几条连接；留空就是不限。</p>
          {form.kind === 'subscription' && (
            <div className={css.resetKind}>
              <span className={css.resetKindLabel}>流量清零方式</span>
              <Segmented
                label="流量清零方式"
                options={TRAFFIC_RESET_OPTIONS.map((o) => ({ value: o.value, label: o.label }))}
                value={form.trafficReset}
                onChange={(trafficReset) => set({ trafficReset })}
              />
              <p className={css.sectionNote}>
                {TRAFFIC_RESET_OPTIONS.find((o) => o.value === form.trafficReset)?.hint}建好后不能再改。
              </p>
              {errors.traffic_reset && (
                <p className={css.formError} role="alert">
                  {errors.traffic_reset}
                </p>
              )}
            </div>
          )}
          <div className={css.grid2}>
            <Input
              label={`${trafficFieldLabel(form.kind, form.trafficReset)}（GB）`}
              placeholder="留空为不限"
              inputMode="numeric"
              mono
              value={form.gb}
              error={errors.traffic_bytes}
              onChange={(e) => set({ gb: e.target.value })}
            />
            <Input
              label="设备上限"
              placeholder="留空为不限"
              inputMode="numeric"
              mono
              value={form.devices}
              error={errors.max_devices}
              onChange={(e) => set({ devices: e.target.value })}
            />
            <Input
              label="同时连接数上限"
              placeholder="留空为不限"
              inputMode="numeric"
              mono
              value={form.conns}
              error={errors.max_conns}
              onChange={(e) => set({ conns: e.target.value })}
            />
          </div>
        </section>
        <PoolSection form={form} pools={pools} error={errors.pool_ids} onPick={(id) => set({ poolIds: pickPool(id) })} />
        <section className={css.section}>
          <h3 className={css.sectionTitle}>流量重置</h3>
          <div className={css.switchRow}>
            <Switch checked={form.resetOn} onChange={(e) => set({ resetOn: e.target.checked })} label="允许用户付费重置流量" />
            <span className={css.switchMeta}>已用流量清零，上限不变</span>
          </div>
          {form.resetOn && (
            <div className={css.grid2}>
              <Input
                label="每次价格（元）"
                inputMode="decimal"
                mono
                value={form.resetPrice}
                error={errors['reset.price']}
                onChange={(e) => set({ resetPrice: e.target.value })}
              />
              <Input
                label={resetLimitLabel(form.kind, form.trafficReset)}
                placeholder="留空为不限"
                inputMode="numeric"
                mono
                value={form.resetLimit}
                error={errors['reset.limit']}
                onChange={(e) => set({ resetLimit: e.target.value })}
              />
            </div>
          )}
        </section>
        <section className={css.section}>
          <h3 className={css.sectionTitle}>预览</h3>
          <p className={css.sectionNote}>用户端卡片大致会这样展示，随你填的内容实时变化。</p>
          <PlanPreview data={previewFromForm(form)} />
        </section>
        <section className={css.section}>
          <h3 className={css.sectionTitle}>上架</h3>
          <Switch checked={form.publish} onChange={(e) => set({ publish: e.target.checked })} label="创建后立即上架" />
          <p className={css.sectionNote}>关掉就先存着、不上架，之后在详情页顶部点「发布」。</p>
        </section>
        {otherErrors.length > 0 && (
          <p className={css.formError} role="alert">
            {otherErrors.map(([, v]) => v).join('；')}
          </p>
        )}
      </div>
    </Modal>
  )
}

/** 422 里不属于任何输入框的错误键（kind、reference 等） */
const KNOWN_KEYS = new Set(['name', 'description', 'traffic_reset', 'traffic_bytes', 'max_devices', 'max_conns', 'pool_ids', 'reset.price', 'reset.limit', ...TIERS.map((t) => `tier.${t.key}`), 'unit_amount', 'validity_days'])

// ---------------------------------------------------------------------------
// 类型卡：radiogroup + 左右方向键切换
// ---------------------------------------------------------------------------
const KIND_CARDS: ReadonlyArray<readonly [PlanKind, string, string]> = [
  ['subscription', '订阅套餐', '按月 / 季 / 半年 / 年付费，到期由用户续费；流量随周期或每月清零，建套餐时选'],
  ['one_time', '一次性套餐', '付一次用一段时间或永久，不能续费；整个有效期一份总流量'],
]

function KindCards({ value, onChange }: { value: PlanKind; onChange: (kind: PlanKind) => void }) {
  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return
    e.preventDefault()
    const i = KIND_CARDS.findIndex(([k]) => k === value)
    const next = e.key === 'ArrowRight' ? (i + 1) % KIND_CARDS.length : (i - 1 + KIND_CARDS.length) % KIND_CARDS.length
    onChange(KIND_CARDS[next]![0])
  }
  return (
    <div role="radiogroup" aria-label="类型" className={css.typeGroup} onKeyDown={onKeyDown}>
      {KIND_CARDS.map(([kind, label, desc]) => (
        <button
          key={kind}
          type="button"
          role="radio"
          aria-checked={kind === value}
          tabIndex={kind === value ? 0 : -1}
          className={kind === value ? `${css.typeCard} ${css.typeCardActive}` : css.typeCard}
          onClick={() => onChange(kind)}
        >
          <span className={css.typeCardHead}>
            <span className={css.radioDot} aria-hidden="true">
              {kind === value && <span className={css.radioDotInner} />}
            </span>
            {label}
          </span>
          <span className={css.typeCardDesc}>{desc}</span>
        </button>
      ))}
    </div>
  )
}

// ---------------------------------------------------------------------------
// 价格小节：订阅四档 / 一次性一个价 + 有效天数
// ---------------------------------------------------------------------------
function TierSection({ form, errors, setTier }: { form: CreateForm; errors: Fields; setTier: (key: TierKey, value: string) => void }) {
  return (
    <section className={css.section}>
      <h3 className={css.sectionTitle}>价格 · 填了价格的周期才会售卖</h3>
      <div className={css.grid2}>
        {TIERS.map((tier) => (
          <Input
            key={tier.key}
            label={`${tier.label}（元）`}
            placeholder="不售卖"
            inputMode="decimal"
            mono
            value={form.tiers[tier.key]}
            hint={tierHint(form.tiers[tier.key], tier.key, form.tiers['month:1']!) || undefined}
            error={errors[`tier.${tier.key}`]}
            onChange={(e) => setTier(tier.key, e.target.value)}
          />
        ))}
      </div>
    </section>
  )
}

function OnceSection({ form, errors, set }: { form: CreateForm; errors: Fields; set: (patch: Partial<CreateForm>) => void }) {
  return (
    <section className={css.section}>
      <h3 className={css.sectionTitle}>价格与有效期</h3>
      <div className={css.grid2}>
        <Input
          label="价格（元）"
          inputMode="decimal"
          mono
          value={form.amount}
          error={errors.unit_amount}
          onChange={(e) => set({ amount: e.target.value })}
        />
        <Input
          label="有效期（天）"
          placeholder="留空为永久"
          inputMode="numeric"
          mono
          value={form.days}
          error={errors.validity_days}
          onChange={(e) => set({ days: e.target.value })}
        />
      </div>
    </section>
  )
}

// ---------------------------------------------------------------------------
// 权限组小节：每个权限组一行开关
// ---------------------------------------------------------------------------
function PoolSection({
  form,
  pools,
  error,
  onPick,
}: {
  form: CreateForm
  pools: { data: ReadonlyArray<{ id: string; name: string; active_nodes: number }> | undefined; isPending: boolean }
  error: string | undefined
  onPick: (id: string) => void
}) {
  let body: ReactNode
  if (pools.isPending) {
    body = <p className={css.sectionNote}>载入服务器分组…</p>
  } else if (!pools.data || pools.data.length === 0) {
    body = <p className={css.sectionNote}>还没有可用的服务器分组，先到「节点 › 权限组」建一个。</p>
  } else {
    body = (
      <Select
        label="服务器分组"
        placeholder="请选择"
        options={pools.data.map((p) => ({ value: p.id, label: p.name }))}
        value={form.poolIds.length === 1 ? form.poolIds[0] : ''}
        onChange={(e) => onPick(e.target.value)}
      />
    )
  }
  return (
    <section className={css.section}>
      <h3 className={css.sectionTitle}>服务器分组</h3>
      <p className={css.sectionNote}>用户买了这个套餐，就能用这个分组里的节点。</p>
      {body}
      {error && (
        <p className={css.formError} role="alert">
          {error}
        </p>
      )}
    </section>
  )
}
