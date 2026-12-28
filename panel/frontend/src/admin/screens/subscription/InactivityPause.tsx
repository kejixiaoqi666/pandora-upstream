import { useMutation, useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import type { SaveResult } from '../../../components/ui/save-scope-logic'
import { useSaveSection } from '../../../components/ui/save-scope'
import { SettingLine, SettingLines } from '../../../components/ui/setting-line'
import { useApi } from '../../../shell/runtime'
import { Card, ConfirmModal, FilterTabs, Input, Pager, QueryView, Reveal, Switch, Table, Tag, Time, useToast } from '../../../ui'
import { AccountLink, BulkAction, BulkBar } from '../../kit'
import {
  checkInactivityForm,
  enableConfirmText,
  inactivityChanges,
  inactivityFormFrom,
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

/** 订阅下发页的「不活跃暂停」：开关、判定天数与流量门槛（开启前先说影响多少份），下面是已暂停列表与批量恢复 */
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

function PolicyForm({ saved }: { saved: Inactivity }) {
  const api = useApi()
  const fail = useFailure()
  const invalidate = useInvalidateSubscription()
  const [form, setForm] = useState<InactivityForm>(() => inactivityFormFrom(saved))
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)
  // 从关到开要先确认影响多少份：保存条的「保存」等在这里，确认框关掉时回它一声
  const [confirm, setConfirm] = useState<{ preview: Inactivity; answer: (ok: boolean) => void } | null>(null)

  const save = async (): Promise<SaveResult> => {
    const out = checkInactivityForm(form)
    setErrors(out.ok ? {} : out.fields)
    if (!out.ok) return false
    const enabling = out.body.enabled && !saved.enabled
    setBusy(true)
    try {
      if (enabling) {
        const preview = await api.post('v1/subscription-inactivity/preview', inactivitySchema, { body: out.body })
        if (!(await new Promise<boolean>((answer) => setConfirm({ preview, answer })))) return false
      }
      await api.request('v1/subscription-inactivity', inactivitySchema, { method: 'PUT', body: out.body })
      await invalidate()
      return enabling ? '已开启不活跃暂停' : true
    } catch (e) {
      fail(e, setErrors)
      return false
    } finally {
      setBusy(false)
    }
  }
  useSaveSection({
    count: inactivityChanges(form, saved),
    save,
    reset: () => {
      setForm(inactivityFormFrom(saved))
      setErrors({})
    },
  })
  const settle = (ok: boolean) => {
    confirm?.answer(ok)
    setConfirm(null)
  }
  const number = (key: 'days' | 'mb', field: string) => ({
    value: form[key],
    error: errors[field],
    disabled: busy,
    onChange: (e: { target: { value: string } }) => {
      setForm((f) => ({ ...f, [key]: e.target.value }))
      if (errors[field]) setErrors((p) => ({ ...p, [field]: '' }))
    },
  })

  return (
    <Card title="不活跃暂停" subtitle="到期日不变，用户可自己恢复" flush aria-label="不活跃暂停">
      <SettingLines>
        <SettingLine
          toggle
          label="暂停长期不用的订阅"
          hint={
            saved.enabled
              ? `还有 ${saved.would_pause} 份用量不足，先预告再暂停`
              : `现在有 ${saved.would_pause} 份满足条件`
          }
        >
          <Switch aria-label="暂停长期不用的订阅" checked={form.enabled} disabled={busy} onChange={(e) => setForm((f) => ({ ...f, enabled: e.target.checked }))} />
        </SettingLine>
        <Reveal open={form.enabled}>
          <SettingLine label="怎样算不活跃" hint="拉订阅不算使用；豁免的不暂停">
            <div className={css.inactInputs}>
              <Input label="连续" suffix="天" inputMode="numeric" {...number('days', 'days')} />
              <Input label="节点流量少于" suffix="MB" inputMode="numeric" {...number('mb', 'threshold_mb')} />
            </div>
          </SettingLine>
        </Reveal>
      </SettingLines>
      <ConfirmModal
        open={confirm !== null}
        title="开启不活跃暂停？"
        body={confirm ? enableConfirmText(confirm.preview.would_pause, confirm.preview.days) : ''}
        confirmLabel="开启"
        onConfirm={() => settle(true)}
        onCancel={() => settle(false)}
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

  // 一份都没有时只说一句，不摆筛选和空表
  const none = by === '' && list.data?.total === 0
  if (none) {
    return (
      <Card title="已暂停的订阅" flush>
        <p className={css.none}>没有暂停中的订阅。</p>
      </Card>
    )
  }

  return (
    <Card title="已暂停的订阅" flush>
      <div className={css.pausedBar}>
        {picked.size > 0 && (
          <BulkBar count={picked.size} onClear={() => setPicked(new Set())}>
            <BulkAction primary busy={resume.isPending} onClick={() => setConfirming(true)}>
              恢复更新
            </BulkAction>
          </BulkBar>
        )}
        <FilterTabs
          label="暂停来源"
          items={FILTERS.map(([value, label]) => ({ value, label }))}
          value={by}
          onChange={(v) => {
            // 换了来源，上一个来源里勾的不能还留着被恢复
            setPicked(new Set())
            setBy(v as Filter)
            setOffset(0)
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
                render: (r) => (
                  <>
                    <AccountLink id={r.user_id} email={r.user_email} />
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
              { key: 'at', header: '暂停时间', hideOnMobile: true, render: (r) => <Time at={r.paused_at} variant="absolute" /> },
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
