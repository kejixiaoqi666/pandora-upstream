import { useMutation } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import { href } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Button, Card, Input, QueryView, Switch, useToast } from '../../../ui'
import { resellerSettingsSchema, useFailure, useInvalidateReseller, useResellerSettings, type ResellerSettings } from './queries'
import { CARD_PREFIX_MAX, discountText, settingsBody, settingsToForm, type SettingsForm } from './logic'
import css from './reseller.module.css'

export function SettingsTab() {
  const settings = useResellerSettings()
  return (
    <QueryView query={settings} rows={3} isEmpty={() => false} empty={null}>
      {(s) => <SettingsCard key={`${s.enabled}-${s.discount_bp}-${s.daily_limit}-${s.card_prefix}`} saved={s} />}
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
      toast('已保存，只影响之后的开通与续费')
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
        flush
        footer={
          <div className={css.footer}>
            <span />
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
            分销订阅要用「分销专用」订阅域名（<a href={href('/subscription/templates')}>去添加</a>）
          </div>
          <div className={css.fields}>
            <Input
              label="统一折扣"
              suffix="%"
              inputMode="decimal"
              value={form.discount}
              onChange={(e) => setForm({ ...form, discount: e.target.value })}
              error={errors.discount_bp}
              hint={`即零售价${discountText(pct)}`}
            />
            <Input
              label="每人每天最多新开"
              suffix="份"
              inputMode="numeric"
              value={form.dailyLimit}
              onChange={(e) => setForm({ ...form, dailyLimit: e.target.value })}
              error={errors.daily_limit}
            />
            <Input
              label="礼品卡前缀"
              value={form.cardPrefix}
              maxLength={CARD_PREFIX_MAX}
              onChange={(e) => setForm({ ...form, cardPrefix: e.target.value.toUpperCase() })}
              error={errors.card_prefix}
              hint={form.cardPrefix.trim() ? `卡密形如 ${form.cardPrefix.trim().toUpperCase()}-XXXX-XXXX-XXXX` : '留空不加前缀；只影响之后开的卡'}
            />
          </div>
        </div>
      </Card>
    </form>
  )
}
