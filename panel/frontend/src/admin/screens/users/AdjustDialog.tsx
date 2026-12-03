import { useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, Input, Modal, Select, TextArea, useToast } from '../../../ui'
import { useFailure } from '../../actions'
import { adjustedSchema, usePlanOptions, type SubscriptionRow } from './api'
import { adjustDiff, initialAdjustForm, isOneTime, periodEditable, type AdjustForm, type AdjustKey, type AdjustMode } from './adjust'
import { changePlanCandidates } from './detail'
import { subName, trafficQuota } from './model'
import css from './Adjust.module.css'
import ucss from './Users.module.css'

/**
 * 「调整」：一屏改这一份的套餐、流量、已用、到期、限速、设备数与属主的后台备注（用户 2026-11-10 定，向 Xboard 的单表单靠拢）。
 * 只交改了的项，先「预览改动」逐项看改前 → 改后再提交；后端一个事务、逐项审计，不填原因、不动钱，用户端不显示调整字样。
 * 菜单里的换套餐、改到期、改每期流量、改限速、改设备上限是它的快捷方式（4.7）：传 focus，打开时焦点落在那一项、那一项底色标出。
 */
export function AdjustDialog({
  subscription,
  note,
  now,
  focus = null,
  onClose,
  onDone,
}: {
  subscription: SubscriptionRow | null
  note: string | null
  now: Date
  /** 从快捷方式打开时要定位的那一项 */
  focus?: AdjustKey | null
  onClose: () => void
  onDone: () => void
}) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const plans = usePlanOptions()
  const [form, setForm] = useState<AdjustForm | null>(null)
  const [initial, setInitial] = useState<AdjustForm | null>(null)
  const [preview, setPreview] = useState(false)
  const [errors, setErrors] = useState<Partial<Record<AdjustKey, string>>>({})
  const [busy, setBusy] = useState(false)

  // 只认订阅 id 填初值（详情重拉会换新对象，不能因此清掉正在填的值）
  const [openedFor, setOpenedFor] = useState<string | null>(null)
  const subId = subscription?.id ?? null
  if (subId !== openedFor) {
    setOpenedFor(subId)
    const init = subscription ? initialAdjustForm(subscription, note) : null
    setInitial(init)
    setForm(init)
    setPreview(false)
    setErrors({})
  }
  if (!subscription || !form || !initial) return null
  const s = subscription
  const oneTime = isOneTime(s)
  const hasQuota = trafficQuota(s.quotas) !== undefined
  const endEditable = periodEditable(s)
  const catalog = plans.data ?? []
  const planName = (id: string) => catalog.find((p) => p.id === id)?.name ?? (id === s.plan_id ? s.plan_name : id.slice(0, 8))
  const candidates = changePlanCandidates(catalog, s.plan_id)
  const diff = adjustDiff(s, initial, form, { now, planName })

  const set = <K extends keyof AdjustForm>(key: K, value: AdjustForm[K], err: AdjustKey) => {
    setForm({ ...form, [key]: value })
    setErrors((e) => ({ ...e, [err]: undefined }))
  }
  // 定位：焦点落在这一项的第一个控件上（弹窗认 data-autofocus），这一项的字段标底色
  const at = (key: AdjustKey) => focus === key
  const mark = (key: AdjustKey, extra?: string) => [extra, at(key) ? css.focus : undefined].filter(Boolean).join(' ') || undefined
  const modes = (unlimited: string, withPlan = true): { value: AdjustMode; label: string }[] => [
    ...(withPlan ? [{ value: 'plan' as const, label: '跟随套餐' }] : []),
    { value: 'limit', label: '填具体值' },
    { value: 'unlimited', label: unlimited },
  ]

  const toPreview = () => {
    if (Object.keys(diff.errors).length > 0) return setErrors(diff.errors)
    setPreview(true)
  }
  const submit = async () => {
    setBusy(true)
    try {
      await api.post(`v1/subscriptions/${encodeURIComponent(s.id)}/adjust`, adjustedSchema, { body: diff.body })
      toast(`已调整${subName(s)}：${diff.rows.map((r) => r.label).join('、')}`)
      onDone()
      onClose()
    } catch (e) {
      // 字段错误回到编辑页标在对应项上
      fail(e, {
        fields: (f) => {
          setErrors(f as Partial<Record<AdjustKey, string>>)
          setPreview(false)
        },
      })
    } finally {
      setBusy(false)
    }
  }

  const nothing = diff.rows.length === 0 && Object.keys(diff.errors).length === 0
  return (
    <Modal
      open
      onClose={onClose}
      dismissible={!busy}
      size="lg"
      title={preview ? '确认调整' : '调整'}
      subtitle={subName(s)}
      actions={
        preview ? (
          <>
            <Button size="dialog" onClick={() => setPreview(false)} disabled={busy}>
              返回修改
            </Button>
            <Button size="dialog" variant="primary" busy={busy} onClick={() => void submit()}>
              确认提交
            </Button>
          </>
        ) : (
          <>
            <Button size="dialog" onClick={onClose} disabled={busy}>
              取消
            </Button>
            <Button size="dialog" variant="primary" disabled={nothing} onClick={toPreview}>
              预览改动
            </Button>
          </>
        )
      }
    >
      {preview ? (
        <>
          <p className={ucss.dialogText}>下面 {diff.rows.length} 项会在一次提交里改完，每项各写一条审计；没列出的不动。</p>
          <table className={css.diff}>
            <thead>
              <tr>
                <th scope="col">项目</th>
                <th scope="col">改前</th>
                <th scope="col">改后</th>
              </tr>
            </thead>
            <tbody>
              {diff.rows.map((r) => (
                <tr key={r.key}>
                  <td>{r.label}</td>
                  <td className={css.before}>{r.before}</td>
                  <td className={css.after}>{r.after}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </>
      ) : (
        <>
          <p className={ucss.dialogText}>只改你动过的项，其余不变；下一步会列出改前 → 改后再提交。不建订单、不动余额。</p>
          <div className={css.grid}>
            <Select
              fieldClassName={mark('plan_id', css.wide)}
              data-autofocus={at('plan_id')}
              label="套餐"
              options={[{ value: s.plan_id, label: `${s.plan_name}（现在）` }, ...candidates.map((p) => ({ value: p.id, label: p.name }))]}
              value={form.plan}
              onChange={(e) => set('plan', e.target.value, 'plan_id')}
              hint={plans.isPending ? '正在读取套餐…' : '只列同类型、同流量重置方式的已发布套餐；只换套餐，其余不变'}
              error={errors.plan_id}
            />
            <Select
              label={oneTime ? '流量（总量）' : '每期流量'}
              fieldClassName={mark('traffic')}
              data-autofocus={at('traffic')}
              options={modes('不限', !oneTime)}
              value={form.trafficMode}
              disabled={!hasQuota}
              onChange={(e) => set('trafficMode', e.target.value as AdjustMode, 'traffic')}
              hint={!hasQuota ? '这一份没有流量配额' : oneTime ? '一次性套餐的总量，不清零' : '之后每个新周期、续费后都照这里'}
            />
            <Input
              label="流量（GiB）"
              fieldClassName={mark('traffic')}
              inputMode="decimal"
              mono
              value={form.trafficGiB}
              disabled={!hasQuota || form.trafficMode !== 'limit'}
              onChange={(e) => set('trafficGiB', e.target.value, 'traffic')}
              error={errors.traffic}
            />
            <Input
              label={oneTime ? '已用流量（GiB）' : '本期已用（GiB）'}
              inputMode="decimal"
              mono
              value={form.usedGiB}
              disabled={!hasQuota}
              onChange={(e) => set('usedGiB', e.target.value, 'used_bytes')}
              error={errors.used_bytes}
            />
            <Input
              label="到期时间"
              fieldClassName={mark('period_end')}
              data-autofocus={at('period_end') || undefined}
              type="datetime-local"
              value={form.periodEnd}
              disabled={!endEditable}
              onChange={(e) => set('periodEnd', e.target.value, 'period_end')}
              hint={endEditable ? '不折算流量；已过期的用「加时长」' : '只能改正在生效、不是永久的订阅'}
              error={errors.period_end}
            />
            <Select
              label="限速"
              fieldClassName={mark('throttle_kbps')}
              data-autofocus={at('throttle_kbps')}
              options={modes('不限速')}
              value={form.speedMode}
              onChange={(e) => set('speedMode', e.target.value as AdjustMode, 'throttle_kbps')}
            />
            <Input
              label="限速（Mbps）"
              fieldClassName={mark('throttle_kbps')}
              inputMode="decimal"
              mono
              value={form.speedMbps}
              disabled={form.speedMode !== 'limit'}
              onChange={(e) => set('speedMbps', e.target.value, 'throttle_kbps')}
              error={errors.throttle_kbps}
            />
            <Select
              label="设备数"
              fieldClassName={mark('device_limit')}
              data-autofocus={at('device_limit')}
              options={modes('不限')}
              value={form.devicesMode}
              onChange={(e) => set('devicesMode', e.target.value as AdjustMode, 'device_limit')}
            />
            <Input
              label="同时在线设备（台）"
              fieldClassName={mark('device_limit')}
              inputMode="numeric"
              mono
              value={form.devices}
              disabled={form.devicesMode !== 'limit'}
              onChange={(e) => set('devices', e.target.value, 'device_limit')}
              error={errors.device_limit}
            />
            <TextArea
              fieldClassName={css.wide}
              label="后台备注（这位用户的，只有后台看得到）"
              rows={3}
              value={form.note}
              onChange={(e) => set('note', e.target.value, 'admin_note')}
              error={errors.admin_note}
            />
          </div>
        </>
      )}
    </Modal>
  )
}
