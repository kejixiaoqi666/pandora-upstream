import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { formatBytes } from '../../../core/format'
import { useApi } from '../../../shell/runtime'
import { Button, Card, ConfirmModal, Input, QueryView, useToast } from '../../../ui'
import { SettingRow } from '../../kit'
import { useFailure } from '../../actions'
import { SK } from './queries'
import { isDirty, itemBytes, RETENTION_LABELS, retentionBody, retentionErrors, retentionFormFrom, retentionLabel, shortenedItems, type RetentionForm } from './retention'
import css from './retention.module.css'
import sys from './system.module.css'
import { retentionSchema, tableSizesSchema, type Retention } from './schemas'

const RETENTION_KEY = [...SK, 'retention'] as const

// 设置 › 数据保留：各类数据留多少天（整份保存）与每周一份全量备份的开关；旁边列各类现在占多少
export function RetentionTab() {
  const api = useApi()
  const q = useQuery({ queryKey: RETENTION_KEY, queryFn: ({ signal }) => api.get('v1/settings/retention', retentionSchema, { signal }) })
  return (
    <QueryView query={q} rows={8} empty={null}>
      {(saved) => <RetentionCard key={JSON.stringify(saved)} saved={saved} />}
    </QueryView>
  )
}

function RetentionCard({ saved }: { saved: Retention }) {
  const api = useApi()
  const client = useQueryClient()
  const toast = useToast()
  const fail = useFailure()
  // 占用只在打开这一页时读一次（只查系统目录）；读不到不挡保存
  const sizes = useQuery({ queryKey: [...SK, 'table-sizes'], queryFn: ({ signal }) => api.get('v1/system/table-sizes', tableSizesSchema, { signal }), staleTime: 60_000 })
  const [form, setForm] = useState<RetentionForm>(() => retentionFormFrom(saved))
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [confirming, setConfirming] = useState(false)

  const save = useMutation({
    mutationFn: () => api.post('v1/settings/retention', retentionSchema, { body: retentionBody(form, saved.items) }),
    onSuccess: (r) => {
      toast('数据保留已保存，下一次清理按新的天数')
      client.setQueryData(RETENTION_KEY, r)
    },
    onError: (e) => fail(e, (f) => setErrors(f)),
  })
  const dirty = isDirty(form, saved)
  const shortened = shortenedItems(form, saved.items)

  const submit = () => {
    const local = retentionErrors(form, saved.items)
    setErrors(local)
    if (Object.keys(local).length) return
    if (shortened.length) return setConfirming(true)
    save.mutate()
  }

  return (
    <div className={sys.stack} data-focus="retention">
      <Card
        title="各类数据留多久"
        subtitle="每天凌晨分批清理；账本、订单、支付不在这里，不会删"
        flush
        footer={
          <div className={css.footer}>
            <span className={css.faint}>{dirty ? '有没保存的改动' : '保存后下一次清理就按新的天数'}</span>
            <span>
              {dirty && (
                <Button
                  onClick={() => {
                    setForm(retentionFormFrom(saved))
                    setErrors({})
                  }}
                  disabled={save.isPending}
                >
                  还原
                </Button>
              )}{' '}
              <Button variant="primary" busy={save.isPending} disabled={!dirty} onClick={submit}>
                保存
              </Button>
            </span>
          </div>
        }
      >
        <div className={css.list}>
          {saved.items.map((it) => {
            const bytes = itemBytes(it, sizes.data)
            const hint = RETENTION_LABELS[it.field]?.hint
            return (
              <div key={it.field} className={css.item}>
                <div>
                  <div className={css.name}>{retentionLabel(it.field)}</div>
                  {hint && <div className={css.hint}>{hint}</div>}
                </div>
                <div className={css.size} title={bytes == null ? '和别的项共用表，占用算在那一项里' : '这一类的表现在一共占多少（含索引）'}>
                  {bytes == null ? '—' : formatBytes(bytes)}
                </div>
                <Input
                  size="sm"
                  inputMode="numeric"
                  aria-label={`${retentionLabel(it.field)}留多少天`}
                  value={form.days[it.field] ?? ''}
                  hint={`${it.min}–${it.max} 天，缺省 ${it.default}`}
                  error={errors[`days.${it.field}`]}
                  disabled={save.isPending}
                  onChange={(e) => {
                    setForm({ ...form, days: { ...form.days, [it.field]: e.target.value } })
                    if (errors[`days.${it.field}`]) setErrors((prev) => ({ ...prev, [`days.${it.field}`]: '' }))
                  }}
                />
              </div>
            )
          })}
        </div>
      </Card>
      <Card title="备份">
        <SettingRow
          title="每周一份全量备份"
          description="每天的备份只带核心数据（账号、订阅、订单、账本、设置、审计、工单等），流量曲线、访问留证、拉取日志、风控与防御统计只带表结构。打开后每周再在本机留一份整库备份（最新 2 份，不传异地），和上面的天数一起保存。"
          checked={form.weekly}
          disabled={save.isPending}
          onChange={(v) => setForm({ ...form, weekly: v })}
        />
      </Card>
      <ConfirmModal
        open={confirming}
        title="调短保留期"
        tone="danger"
        body={
          <>
            下一次清理（每天凌晨）会删掉更早的数据，删了找不回来：
            <ul className={css.changes}>
              {shortened.map((s) => (
                <li key={s.field}>
                  {s.label}：{s.from} 天 → {s.to} 天
                </li>
              ))}
            </ul>
          </>
        }
        confirmLabel="调短并保存"
        onCancel={() => setConfirming(false)}
        onConfirm={async () => {
          setConfirming(false)
          await save.mutateAsync().catch(() => undefined)
        }}
      />
    </div>
  )
}
