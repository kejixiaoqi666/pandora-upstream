import { useMutation } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import { href } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, Card, Input, QueryView, Switch, useToast } from '../../../ui'
import { resellerSettingsSchema, useFailure, useInvalidateReseller, useResellerSettings, type ResellerSettings } from './api'
import { discountText, settingsBody, settingsToForm, type SettingsForm } from './logic'
import css from './reseller.module.css'

export function SettingsTab() {
  const settings = useResellerSettings()
  return (
    <QueryView query={settings} rows={3} isEmpty={() => false} empty={null}>
      {(s) => <SettingsCard key={`${s.enabled}-${s.discount_bp}-${s.daily_limit}`} saved={s} />}
    </QueryView>
  )
}

// 折扣与每日上限动钱：填完点保存（整份提交），不做改完即存
function SettingsCard({ saved }: { saved: ResellerSettings }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateReseller()
  const [form, setForm] = useState<SettingsForm>(() => settingsToForm(saved))
  const [errors, setErrors] = useState<Record<string, string>>({})
  const built = settingsBody(form)
  const dirty = 'body' in built ? JSON.stringify(built.body) !== JSON.stringify(saved) : true

  const save = useMutation({
    mutationFn: (body: ResellerSettings) => api.post('v1/settings/reseller', resellerSettingsSchema, { body }),
    onSuccess: () => {
      toast('分销设置已保存')
      void invalidate()
    },
    onError: (e) => fail(e, setErrors),
  })

  const submit = (e: FormEvent) => {
    e.preventDefault()
    if ('errors' in built) return setErrors(built.errors)
    setErrors({})
    save.mutate(built.body)
  }

  const pct = 'body' in built ? built.body.discount_bp : saved.discount_bp

  return (
    <form onSubmit={submit} noValidate>
      <Card
        title="分销设置"
        subtitle="分销价 = 套餐零售价 × 折扣；没设专属折扣的分销商按这里的统一折扣，分销订阅不能用优惠券"
        flush
        footer={
          <div className={css.footer}>
            <span>只影响之后开通和续费的价格，已开的订阅不变</span>
            <Button type="submit" variant="primary" size="sm" busy={save.isPending} disabled={!dirty}>
              保存设置
            </Button>
          </div>
        }
      >
        <div className={css.form}>
          <Switch
            label="开放分销中心"
            checked={form.enabled}
            onChange={(e) => setForm({ ...form, enabled: e.target.checked })}
          />
          <div className={css.muted}>
            关着时用户端不显示分销中心、不收申请，已通过的分销商也不能开、续；已卖出的订阅照常能用。分销订阅只用「分销专用」订阅域名，先到{' '}
            <a href={href('/subscription/templates')}>订阅下发 › 模板与域名</a> 里加一个，没配之前分销商开不了订阅。
          </div>
          <div className={css.fields}>
            <Input
              label="统一折扣（%）"
              mono
              inputMode="decimal"
              value={form.discount}
              onChange={(e) => setForm({ ...form, discount: e.target.value })}
              error={errors.discount_bp}
              hint={`优惠 ${form.discount || 0}%，即零售价${discountText(pct)}；最多 90%`}
            />
            <Input
              label="每人每天最多新开（份）"
              mono
              inputMode="numeric"
              value={form.dailyLimit}
              onChange={(e) => setForm({ ...form, dailyLimit: e.target.value })}
              error={errors.daily_limit}
              hint="按站点时区算一天，只算新开，续费不算；1–2000"
            />
          </div>
        </div>
      </Card>
    </form>
  )
}
