import { useMutation, useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { formatDateTime } from '../../../core/format'
import { isApiError } from '../../../core/api-error'
import { useApi } from '../../../shell/runtime'
import { Button, Card, ConfirmModal, FilterTabs, Input, Pager, QueryView, Table, Tag, useToast } from '../../../ui'
import { SettingRow } from '../../kit'
import {
  checkInactivityForm,
  enableConfirmText,
  inactivityDirty,
  inactivitySchema,
  pausedByText,
  pausedListSchema,
  resumedSchema,
  type Inactivity,
  type InactivityForm,
  type PausedBy,
} from './inactivity-model'
import { SUB_KEY, useFailure, useInvalidateSubscription } from './subscription-queries'
import css from './subscription.module.css'

const PAGE = 50
const KEY = [...SUB_KEY, 'inactivity'] as const

/** 订阅下发页的「不活跃暂停」卡：开关、判定天数与流量门槛、开启前预览影响多少份；下面是已暂停列表与批量恢复 */
export function InactivityPause() {
  const api = useApi()
  const policy = useQuery({
    queryKey: KEY,
    queryFn: ({ signal }) => api.get('v1/subscription-inactivity', inactivitySchema, { signal }),
  })
  return (
    <>
      <QueryView query={policy} rows={3} empty={null}>
        {(saved) => <PolicyForm key={`${saved.enabled}-${saved.days}-${saved.threshold_mb}`} saved={saved} />}
      </QueryView>
      <PausedTable />
    </>
  )
}

type FieldErrors = Partial<Record<'days' | 'threshold_mb', string>>

function PolicyForm({ saved }: { saved: Inactivity }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateSubscription()
  const [form, setForm] = useState<InactivityForm>({ enabled: saved.enabled, days: String(saved.days), mb: String(saved.threshold_mb) })
  const [errors, setErrors] = useState<FieldErrors>({})
  const [confirm, setConfirm] = useState<Inactivity | null>(null)

  const save = useMutation({
    mutationFn: (body: { enabled: boolean; days: number; threshold_mb: number }) =>
      api.request('v1/subscription-inactivity', inactivitySchema, { method: 'PUT', body }),
    onSuccess: () => void invalidate(),
  })
  const preview = useMutation({
    mutationFn: (body: { enabled: boolean; days: number; threshold_mb: number }) =>
      api.post('v1/subscription-inactivity/preview', inactivitySchema, { body }),
  })

  const onError = (e: unknown) => {
    if (isApiError(e) && e.status === 422) {
      setErrors({ days: e.fields.days, threshold_mb: e.fields.threshold_mb })
      return
    }
    fail(e)
  }

  const submit = () => {
    const out = checkInactivityForm(form)
    if (!out.ok) {
      setErrors(out.fields)
      return
    }
    setErrors({})
    // 从关到开：先预览影响多少份，确认后再存
    if (out.body.enabled && !saved.enabled) {
      preview.mutate(out.body, { onSuccess: (v) => setConfirm(v), onError })
      return
    }
    save.mutate(out.body, { onSuccess: () => toast('已保存'), onError })
  }

  const doSave = async () => {
    const out = checkInactivityForm(form)
    if (!out.ok) return
    try {
      await save.mutateAsync(out.body)
      toast('已开启不活跃暂停')
    } catch (e) {
      onError(e)
    } finally {
      setConfirm(null)
    }
  }

  const dirty = inactivityDirty(form, saved)
  const busy = save.isPending || preview.isPending

  return (
    <Card
      title="不活跃暂停"
      subtitle="长期几乎不用的订阅，链接暂停更新；到期日不变，用户可自己恢复"
      flush
      aria-label="不活跃暂停"
    >
      <SettingRow
        title="开启"
        description="管理员和豁免的订阅不会暂停；拉订阅不算使用"
        checked={form.enabled}
        disabled={busy}
        onChange={(v) => setForm((f) => ({ ...f, enabled: v }))}
      />
      <div className={`${css.extrasField} ${css.inactInputs}`}>
        <Input
          label="连续"
          suffix="天"
          inputMode="numeric"
          value={form.days}
          error={errors.days}
          disabled={busy}
          onChange={(e) => {
            setForm((f) => ({ ...f, days: e.target.value }))
            if (errors.days) setErrors((p) => ({ ...p, days: undefined }))
          }}
        />
        <Input
          label="节点流量少于"
          suffix="MB"
          inputMode="numeric"
          value={form.mb}
          error={errors.threshold_mb}
          disabled={busy}
          onChange={(e) => {
            setForm((f) => ({ ...f, mb: e.target.value }))
            if (errors.threshold_mb) setErrors((p) => ({ ...p, threshold_mb: undefined }))
          }}
        />
      </div>
      <div className={`${css.extrasField} ${css.inactFoot}`}>
        <span className={css.faint}>
          {saved.enabled
            ? `按当前设置，还有 ${saved.would_pause} 份订阅用量不足，会先收到预告，3 天后暂停。`
            : `开启后会先发预告，3 天内仍不用才暂停。按当前设置有 ${saved.would_pause} 份订阅满足条件。`}
        </span>
        <Button variant="primary" size="sm" disabled={!dirty || busy} busy={busy} onClick={submit}>
          保存
        </Button>
      </div>
      <ConfirmModal
        open={confirm !== null}
        title="开启不活跃暂停？"
        body={confirm ? enableConfirmText(confirm.would_pause, confirm.days) : ''}
        confirmLabel="开启"
        onConfirm={doSave}
        onCancel={() => setConfirm(null)}
      />
    </Card>
  )
}

type Filter = '' | PausedBy
const FILTERS: readonly [Filter, string][] = [
  ['', '全部'],
  ['system', '长期未用'],
  ['reseller', '分销商暂停'],
  ['admin', '后台暂停'],
]

function PausedTable() {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateSubscription()
  const [by, setBy] = useState<Filter>('')
  const [offset, setOffset] = useState(0)
  const [picked, setPicked] = useState<Set<string>>(new Set())
  const [confirming, setConfirming] = useState(false)
  const list = useQuery({
    queryKey: [...KEY, 'paused', by, offset],
    queryFn: ({ signal }) =>
      api.get('v1/subscription-inactivity/paused', pausedListSchema, { signal, query: { by: by || undefined, limit: PAGE, offset } }),
    // 暂停 / 恢复也发生在用户详情、分销中心和夜间任务里，进页面就重取，别拿两分钟前的空列表
    staleTime: 0,
  })
  const resume = useMutation({
    mutationFn: (ids: string[]) => api.post('v1/subscription-inactivity/resume', resumedSchema, { body: { ids } }),
    onSuccess: () => void invalidate(),
  })

  const doResume = async () => {
    try {
      const r = await resume.mutateAsync([...picked])
      toast(`已恢复 ${r.resumed} 份订阅`)
      setPicked(new Set())
    } catch (e) {
      fail(e)
    } finally {
      setConfirming(false)
    }
  }

  return (
    <Card
      title="已暂停的订阅"
      flush
      extra={
        <Button size="sm" disabled={picked.size === 0} busy={resume.isPending} onClick={() => setConfirming(true)}>
          恢复选中{picked.size > 0 ? `（${picked.size}）` : ''}
        </Button>
      }
    >
      <div className={css.extrasField}>
        <FilterTabs
          label="暂停来源"
          items={FILTERS.map(([value, label]) => ({ value, label }))}
          value={by}
          onChange={(v) => {
            setBy(v as Filter)
            setOffset(0)
            setPicked(new Set())
          }}
        />
      </div>
      <QueryView query={list} rows={3} empty={null}>
        {(d) => (
          <Table
            label="已暂停的订阅"
            rows={d.items}
            rowKey={(r) => r.id}
            selection={{ selected: picked, onChange: (next) => setPicked(next as Set<string>) }}
            empty="没有暂停中的订阅。"
            columns={[
              {
                key: 'user',
                header: '用户',
                mono: true,
                render: (r) => (
                  <>
                    {r.user_email}
                    <span className={`${css.faint} m-only`}> · {pausedByText(r.paused_by)}</span>
                  </>
                ),
              },
              {
                key: 'plan',
                header: '订阅',
                render: (r) => (
                  <>
                    {r.label ? `${r.label} · ` : ''}
                    {r.plan_name}
                    {r.reseller && (
                      <>
                        {' '}
                        <Tag tone="outline">分销</Tag>
                      </>
                    )}
                  </>
                ),
              },
              { key: 'by', header: '原因', hideOnMobile: true, render: (r) => <Tag tone={r.paused_by === 'system' ? 'neutral' : 'warn'}>{pausedByText(r.paused_by)}</Tag> },
              { key: 'at', header: '暂停时间', hideOnMobile: true, render: (r) => formatDateTime(r.paused_at) },
            ]}
            footer={
              <>
                <span>共 {d.total} 份</span>
                <Pager inline total={d.total} limit={PAGE} offset={offset} onChange={setOffset} />
              </>
            }
          />
        )}
      </QueryView>
      <ConfirmModal
        open={confirming}
        title={`恢复 ${picked.size} 份订阅？`}
        body="链接立即恢复更新，不活跃判定从现在重新计时。"
        confirmLabel="恢复"
        onConfirm={doResume}
        onCancel={() => setConfirming(false)}
      />
    </Card>
  )
}
