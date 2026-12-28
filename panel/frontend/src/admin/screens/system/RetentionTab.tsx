import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { SaveScopeProvider, useSaveSection } from '../../../components/ui/save-scope'
import { SettingLine, SettingLines } from '../../../components/ui/setting-line'
import type { SaveResult } from '../../../components/ui/save-scope-logic'
import { useSaveConfirm } from '../../../components/ui/use-save-confirm'
import { useApi } from '../../../shell/runtime'
import { Bytes, Card, ConfirmModal, Input, QueryView, Switch } from '../../../ui'
import { useFailure } from '../../actions'
import { SK } from './queries'
import { dirtyCount, itemBytes, RETENTION_LABELS, retentionBody, retentionErrors, retentionFormFrom, retentionLabel, shortenedItems, type RetentionForm } from './retention'
import css from './retention.module.css'
import sys from './system.module.css'
import { retentionSchema, tableSizesSchema, type Retention } from './schemas'

const RETENTION_KEY = [...SK, 'retention'] as const

// 设置 › 数据保留：各类数据留多少天与每周一份全量备份的开关，整份从保存条提交；旁边列各类现在占多少
export function RetentionTab() {
  const api = useApi()
  const q = useQuery({ queryKey: RETENTION_KEY, queryFn: ({ signal }) => api.get('v1/settings/retention', retentionSchema, { signal }) })
  return (
    <SaveScopeProvider>
      <QueryView query={q} rows={8} empty={null}>
        {(saved) => <RetentionCard key={JSON.stringify(saved)} saved={saved} />}
      </QueryView>
    </SaveScopeProvider>
  )
}

function RetentionCard({ saved }: { saved: Retention }) {
  const api = useApi()
  const client = useQueryClient()
  const fail = useFailure()
  // 占用只在打开这一页时读一次（只查系统目录）；读不到不挡保存
  const sizes = useQuery({ queryKey: [...SK, 'table-sizes'], queryFn: ({ signal }) => api.get('v1/system/table-sizes', tableSizesSchema, { signal }), staleTime: 60_000 })
  const [form, setForm] = useState<RetentionForm>(() => retentionFormFrom(saved))
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)
  // 调短要先确认
  const confirm = useSaveConfirm()
  const shortened = shortenedItems(form, saved.items)
  const largest = Math.max(1, ...saved.items.map((it) => itemBytes(it, sizes.data) ?? 0))

  const save = async (): Promise<SaveResult> => {
    const local = retentionErrors(form, saved.items)
    setErrors(local)
    if (Object.keys(local).length > 0) return false
    if (shortened.length > 0 && !(await confirm.ask())) return false
    setBusy(true)
    try {
      const r = await api.post('v1/settings/retention', retentionSchema, { body: retentionBody(form, saved.items) })
      client.setQueryData(RETENTION_KEY, r)
      return '数据保留已保存，下一次清理按新的天数'
    } catch (e) {
      fail(e, (f) => setErrors(f))
      return false
    } finally {
      setBusy(false)
    }
  }
  useSaveSection({
    count: dirtyCount(form, saved),
    save,
    reset: () => {
      setForm(retentionFormFrom(saved))
      setErrors({})
    },
  })

  return (
    <div className={sys.stack} data-focus="retention">
      <Card title="各类数据留多久" subtitle="账本、订单与支付不会删" flush>
        <div className={css.list}>
          {saved.items.map((it) => {
            const bytes = itemBytes(it, sizes.data)
            const hint = RETENTION_LABELS[it.field]?.hint
            return (
              <div key={it.field} className={css.item}>
                <div className={css.what}>
                  <span>{retentionLabel(it.field)}</span>
                  {hint && <span className={css.hint}>{hint}</span>}
                </div>
                <Input
                  size="sm"
                  inputMode="numeric"
                  aria-label={`${retentionLabel(it.field)}留多少天`}
                  value={form.days[it.field] ?? ''}
                  suffix="天"
                  error={errors[`days.${it.field}`]}
                  disabled={busy}
                  onChange={(e) => {
                    setForm({ ...form, days: { ...form.days, [it.field]: e.target.value } })
                    if (errors[`days.${it.field}`]) setErrors((prev) => ({ ...prev, [`days.${it.field}`]: '' }))
                  }}
                />
                <div className={css.size} title={bytes == null ? '和别的项共用表，占用算在那一项里' : '这一类的表现在一共占多少（含索引）'}>
                  {bytes != null && (
                    <span className={css.track} aria-hidden="true">
                      <span className={css.fill} style={{ width: `${(bytes / largest) * 100}%` }} />
                    </span>
                  )}
                  <Bytes value={bytes} className={css.bytes} />
                </div>
              </div>
            )
          })}
        </div>
      </Card>
      <Card flush title="备份">
        <SettingLines>
          <SettingLine toggle label="每周一份全量备份" hint="在本机多留一份整库备份">
            <Switch aria-label="每周一份全量备份" checked={form.weekly} disabled={busy} onChange={(e) => setForm({ ...form, weekly: e.target.checked })} />
          </SettingLine>
        </SettingLines>
      </Card>
      <ConfirmModal
        open={confirm.asking}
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
        onCancel={() => confirm.settle(false)}
        onConfirm={() => confirm.settle(true)}
      />
    </div>
  )
}
