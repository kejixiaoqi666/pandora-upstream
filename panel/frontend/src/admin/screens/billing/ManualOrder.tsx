import { useEffect, useId, useState } from 'react'
import { isApiError } from '../../../core/api'
import { errorRef } from '../../../core/error-ref'
import { useApi } from '../../../shell/runtime'
import { Button, Input, Modal, Select, useToast } from '../../../ui'
import { useFailure, useIntentKey } from '../../actions'
import { usePlans } from '../plans/api'
import { useInvalidateUsers, useUser } from '../users/api'
import { manualCreatedSchema, useInvalidateBilling, useManualPreview, useUserPick } from './api'
import css from './Billing.module.css'
import {
  belowMinimumText,
  emptyManual,
  manualBelowMinimum,
  manualBody,
  manualCreatedToast,
  manualProblems,
  previewParams,
  planChoiceGroups,
  SETTLEMENTS,
  type ManualForm,
  type Settlement,
} from './model'
import { choiceOf, previewFailure, priceNote, selectedKey, submitGate } from './placement'
import { PlacementError, PlacementPicker } from './PlacementPicker'

/**
 * onClose(新订单 id)：取消时不带参数。
 * entrySubscriptionId：从用户抽屉某一份订阅的「给这份开单」进来时，那份订阅的 id，只用来预选落点
 */
export function ManualOrder({
  open,
  userId,
  entrySubscriptionId = null,
  onClose,
}: {
  open: boolean
  userId: string | null
  entrySubscriptionId?: string | null
  onClose: (createdId?: string) => void
}) {
  // 每次打开都是一张新表单（也是一次新的开单意图）
  return open ? <ManualForm userId={userId} entrySubscriptionId={entrySubscriptionId} onClose={onClose} /> : null
}

function ManualForm({ userId, entrySubscriptionId, onClose }: { userId: string | null; entrySubscriptionId: string | null; onClose: (createdId?: string) => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const intent = useIntentKey()
  const invalidate = useInvalidateBilling()
  const invalidateUsers = useInvalidateUsers()
  const prefill = useUser(userId)
  const plans = usePlans()
  const [form, setForm] = useState<ManualForm>(() => emptyManual())
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)
  const radioId = useId()

  // 从用户抽屉进来：详情回来后选中这个人（只在还没选人时）
  const [prefilled, setPrefilled] = useState(false)
  if (!prefilled && prefill.data && form.user === null) {
    setPrefilled(true)
    setForm((f) => ({ ...f, user: { id: prefill.data.id, email: prefill.data.email } }))
  }

  const groups = planChoiceGroups(plans.data ?? [])
  const selectedPlanId = form.choice.split(':', 1)[0] ?? ''
  const selectedGroup = groups.find((g) => g.planId === selectedPlanId)
  const choices = selectedGroup?.prices ?? []
  const chosen = choices.find((c) => c.value === form.choice)
  // 管理员自己点的落点；换了用户、套餐或价格，选项就变了，点过的作废
  const [picked, setPicked] = useState('')
  const set = <K extends keyof ManualForm>(key: K, value: ManualForm[K]) => {
    setForm((f) => ({ ...f, [key]: value }))
    if (key === 'user' || key === 'choice') setPicked('')
    setErrors({})
  }

  // 入口订阅只对入口那位用户有效：中途换了人就不再预选；服务端说它不对（422 entry_subscription_id）时也不再带
  const [entryRejected, setEntryRejected] = useState<string | null>(null)
  const entry = entryRejected === null && form.user !== null && form.user.id === userId ? entrySubscriptionId : null
  const params = previewParams(form, entry)
  const preview = useManualPreview(params)
  const failure = previewFailure(preview.error ? (isApiError(preview.error) ? preview.error : { status: 0, fields: {}, message: preview.error.message }) : null)
  if (failure.entryRejected !== null && entryRejected === null) setEntryRejected(failure.entryRejected)
  const selected = selectedKey(preview.data, picked)
  const option = preview.data?.options.find((o) => o.key === selected)
  const target = option ? choiceOf(option) : null
  // 低于最低付款额：preview 按落点给出应付与判定，页面不再读渠道列表自己算
  const below = manualBelowMinimum(form.settlement, option, preview.data?.min_payment)
  // 只有一个落点且服务端说它开不了：按钮灰着，原因写在落点区
  const onlyOption = preview.data?.options.length === 1 ? preview.data.options[0] : undefined
  const gate = submitGate({
    hasInputs: params !== null,
    loading: params !== null && preview.isPending,
    failed: preview.isError,
    failedLabel: failure.fields.price_id ? '先换一个价格' : undefined,
    selected,
    blocked: below ? '低于最低付款额' : null,
    unavailable: onlyOption?.unavailable_reason ?? null,
  })

  const submit = async () => {
    const problems = manualProblems(form, target)
    if (Object.keys(problems).length) return setErrors(problems)
    const body = manualBody(form, target)
    setBusy(true)
    try {
      const r = await api.post('v1/orders/manual', manualCreatedSchema, { body, idempotencyKey: intent.keyFor(body) })
      intent.reset()
      toast(manualCreatedToast(r, form.settlement, target?.kind))
      onClose(r.order_id)
    } catch (e) {
      // 低于最低付款额的 422 带 fields.settlement：随通用的 fields 落到「结算方式」上（下一步就是换结算方式）
      fail(e, { fields: setErrors, intent })
      // 订阅状态在预览之后变了（落点已失效）或没选落点：重新取一遍选项，点过的作废
      if (isApiError(e) && (e.status === 409 || e.fields.target !== undefined)) {
        setPicked('')
        void preview.refetch()
      }
      // 最低额在 preview 之后变了（渠道刚改过）：finally 里失效 billing 前缀会重取 preview，提示与两个按钮跟着出来
    } finally {
      setBusy(false)
      void invalidate()
      void invalidateUsers()
    }
  }

  return (
    <Modal
      open
      size={520}
      onClose={() => onClose()}
      dismissible={!busy}
      title="人工开单"
      subtitle="替用户下单：待支付、线下已收款或赠送"
      actions={
        <>
          <Button size="dialog" onClick={() => onClose()} disabled={busy}>
            取消
          </Button>
          <Button size="dialog" variant="primary" busy={busy} disabled={!gate.ok} onClick={() => void submit()}>
            {!gate.ok ? gate.label : form.settlement === 'offline' ? '入账并开通' : form.settlement === 'grant' ? '赠送开通' : '创建订单'}
          </Button>
        </>
      }
    >
      <div className={css.dialogBody}>
        <UserPicker
          value={form.user}
          loading={userId !== null && prefill.isPending}
          onChange={(user) => set('user', user)}
          error={errors.user_id}
        />
        <Select
          label="套餐"
          placeholder={plans.isPending ? '读取中…' : groups.length ? '先选择套餐产品' : '没有在售的套餐'}
          options={groups.map((g) => ({ value: g.planId, label: `${g.planKind === 'one_time' ? '一次性套餐' : '订阅套餐'} · ${g.planName}` }))}
          value={selectedPlanId}
          onChange={(e) => set('choice', e.target.value ? `${e.target.value}:` : '')}
          error={errors.price_id || errors.plan_id || failure.fields.price_id}
        />
        {selectedGroup && (
          <Select
            label="计费周期"
            placeholder={choices.length === 1 ? choices[0]!.label : '选择月付、季付、半年付或年付'}
            options={choices.map(({ value, label }) => ({ value, label }))}
            value={form.choice.includes(':') && form.choice.endsWith(':') ? '' : form.choice}
            onChange={(e) => set('choice', e.target.value)}
            error={errors.price_id || errors.plan_id || failure.fields.price_id}
          />
        )}
        {chosen && form.settlement !== 'grant' && <span className={css.small}>{priceNote(chosen.amount, option)}</span>}

        <fieldset className={`${css.stack} ${css.fieldset}`}>
          <legend className={css.fieldLabel}>结算方式</legend>
          <div className={css.placeList}>
            {SETTLEMENTS.map((s) => {
              const on = form.settlement === s.value
              return (
                <label key={s.value} className={on ? `${css.placeItem} ${css.placeItemOn}` : css.placeItem}>
                  <input
                    type="radio"
                    name="manual-settlement"
                    className={css.placeRadio}
                    value={s.value}
                    checked={on}
                    aria-labelledby={`${radioId}-${s.value}-t`}
                    aria-describedby={`${radioId}-${s.value}-h`}
                    onChange={() => set('settlement', s.value as Settlement)}
                  />
                  <span className={css.placeText}>
                    <span id={`${radioId}-${s.value}-t`} className={css.placeTitle}>
                      {s.label}
                    </span>
                    <span id={`${radioId}-${s.value}-h`} className={css.placeResult}>
                      {s.hint}
                    </span>
                  </span>
                </label>
              )
            })}
          </div>
          {errors.settlement && (
            <span role="alert" className={`${css.small} ${css.tone_danger}`}>
              {errors.settlement}
            </span>
          )}
        </fieldset>

        {params !== null && failure.general !== null && <PlacementError message={failure.general} onRetry={() => void preview.refetch()} />}
        {preview.data && chosen && (
          <PlacementPicker
            options={preview.data.options}
            selected={selected}
            targetPlan={chosen.planName}
            settlement={form.settlement}
            entrySubscriptionId={entry}
            onPick={(key) => {
              setPicked(key)
              setErrors({})
            }}
          />
        )}
        {entryRejected !== null && entrySubscriptionId !== null && form.user?.id === userId && (
          <span className={`${css.small} ${css.tone_warn}`}>没能预选「给这份开单」点的那份（{entryRejected}），请自己选这单落到哪一份。</span>
        )}
        {errors.target && (
          <span role="alert" className={`${css.small} ${css.tone_danger}`}>
            {errors.target}
          </span>
        )}
        {below && (
          <div className={css.minWarn} role="alert">
            <span>{belowMinimumText(below)}</span>
            <span className={css.minWarnActions}>
              <Button size="xs" onClick={() => set('settlement', 'grant')}>
                改用赠送
              </Button>
              <Button size="xs" onClick={() => set('settlement', 'offline')}>
                改用线下已收款
              </Button>
            </span>
          </div>
        )}
        {form.settlement === 'offline' && (
          <Input label="线下凭证号" mono placeholder="银行流水号、收据编号等" value={form.reference} onChange={(e) => set('reference', e.target.value)} error={errors.reference} />
        )}
        <Input label="开单原因（写入审计）" placeholder="如：工单 #2041 补偿" value={form.reason} onChange={(e) => set('reason', e.target.value)} error={errors.reason} />
      </div>
    </Modal>
  )
}

// ---------------------------------------------------------------------------
// 用户选择器：输入邮箱或用户 ID 搜索（防抖 300ms），点一条选中；选中后显示邮箱与「更换」
// ---------------------------------------------------------------------------
function UserPicker({
  value,
  loading,
  onChange,
  error,
}: {
  value: ManualForm['user']
  loading: boolean
  onChange: (user: ManualForm['user']) => void
  error?: string
}) {
  const [text, setText] = useState('')
  const [term, setTerm] = useState('')
  useEffect(() => {
    const timer = setTimeout(() => setTerm(text), 300)
    return () => clearTimeout(timer)
  }, [text])
  const pick = useUserPick(term, value === null)
  const found = pick.data ?? []
  // 读取失败有排障编号就带上（与 ui/QueryView 同口径，不分 4xx / 5xx）
  const pickRef = errorRef(pick.error)

  if (value)
    return (
      <div className={css.stack}>
        <span className={css.fieldLabel}>用户</span>
        <div className={css.picked}>
          <span className={`${css.ellipsis} ${css.spacer}`}>{value.email}</span>
          <Button size="xs" variant="ghost" onClick={() => onChange(null)}>
            更换
          </Button>
        </div>
      </div>
    )
  return (
    <div className={css.stack}>
      <Input
        label="用户"
        type="search"
        placeholder={loading ? '读取用户中…' : '输入邮箱或用户 ID 搜索'}
        value={text}
        onChange={(e) => setText(e.target.value)}
        error={error}
        data-autofocus=""
      />
      {term.trim() !== '' && (
        <ul className={css.pickList} aria-label="匹配的用户">
          {pick.isPending ? (
            <li className={css.pickEmpty}>搜索中…</li>
          ) : pick.isError ? (
            <li className={css.pickEmpty}>搜索失败：{pick.error.message}{pickRef ? `（排障编号 ${pickRef}）` : ''}</li>
          ) : found.length === 0 ? (
            <li className={css.pickEmpty}>没有匹配的用户</li>
          ) : (
            found.map((u) => (
              <li key={u.id}>
                <button type="button" className={css.pickItem} onClick={() => onChange({ id: u.id, email: u.email })}>
                  <span className={css.ellipsis}>{u.email}</span>
                  <span className={`${css.mono} ${css.small}`}>#{u.id.slice(0, 8)}</span>
                </button>
              </li>
            ))
          )}
        </ul>
      )}
    </div>
  )
}
