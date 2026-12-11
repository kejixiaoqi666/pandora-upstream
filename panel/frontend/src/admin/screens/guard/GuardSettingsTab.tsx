import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { formatDateTime } from '../../../core/format'
import { useApi } from '../../../shell/runtime'
import { Button, Card, ConfirmModal, Input, QueryView, Table, useToast, type TableColumn } from '../../../ui'
import { AccountLink, Fold, RadioCards, SettingRow } from '../../kit'
import { useCoUseDisconnects } from './behavior-queries'
import type { CoUseDisconnect } from './behavior-schemas'
import { SimulateCard } from './SimulateCard'
import { advancedConfigured, advancedHasError, MODE_LABEL, reasonProblem, settingsBody, settingsDirty, settingsProblems, settingsToForm, type SettingsForm } from './logic'
import { useFailure, useGuardSettings, useIntentKey, useInvalidateGuard } from './queries'
import { settingsSchema, type GuardMode, type GuardSettings } from './schemas'
import css from './guard.module.css'

export function GuardSettingsTab() {
  const settings = useGuardSettings()
  return (
    <QueryView query={settings} rows={4} isEmpty={() => false} empty={null}>
      {(s) => <Form key={s.updated_at} saved={s} />}
    </QueryView>
  )
}

function NumberField({ label, suffix, hint, value, error, onChange }: { label: string; suffix: string; hint?: string; value: string; error: string | undefined; onChange: (v: string) => void }) {
  return <Input label={label} inputMode="numeric" suffix={suffix} value={value} onChange={(e) => onChange(e.target.value)} error={error} hint={hint} />
}

/** 这次保存新打开、影响面大的几项：每项一句风险，进确认框（≤ 25 字） */
function saveRisks(form: SettingsForm, saved: GuardSettings): string[] {
  const out: string[] = []
  if (form.mode === 'enforce' && saved.mode !== 'enforce') out.push('先放行自己的出口 IP，确认没误伤付费用户')
  if (form.siteRequireIpv4 && !saved.site_require_ipv4) out.push('IPv6 网络的用户将不能登录用户端')
  if (form.subWatermark && !saved.sub_watermark) out.push('专属 SNI 要求自有、配了泛解析的域名')
  if (form.insiderGroupSNI && !saved.insider_group_sni) out.push('先给 Reality 节点末尾加一个专用 SNI')
  return out
}

function Form({ saved }: { saved: GuardSettings }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateGuard()
  const [form, setForm] = useState<SettingsForm>(() => settingsToForm(saved))
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [confirming, setConfirming] = useState(false)
  const [reason, setReason] = useState('')
  const dirty = settingsDirty(form, saved)
  // 折叠的高级组：已配置过就默认展开；点开点合由用户定，校验没过时强制展开免得错误藏在里面
  const [advancedOpen, setAdvancedOpen] = useState(() => advancedConfigured(form))
  const set = (patch: Partial<SettingsForm>) => {
    setForm((f) => ({ ...f, ...patch }))
    setErrors({})
  }

  const intent = useIntentKey()
  const save = useMutation({
    mutationFn: () => {
      const body = settingsBody(form, reason)
      return api.put('v1/guard/settings', settingsSchema, { body, idempotencyKey: intent.keyFor(body) })
    },
    onSuccess: () => {
      intent.reset()
      toast('防御设置已保存')
      void invalidate()
    },
    onError: (error) => fail(error, { fields: (f) => setErrors(f), intent }),
  })

  const risks = saveRisks(form, saved)
  const enforcing = form.mode === 'enforce' && saved.mode !== 'enforce'
  const submit = () => {
    const problems = settingsProblems(form)
    const rp = reasonProblem(reason)
    if (rp) problems.reason = rp
    setErrors(problems)
    if (Object.keys(problems).length > 0) return
    if (risks.length > 0) setConfirming(true)
    else save.mutate()
  }

  return (
    <div className={css.stack}>
      <Card
        title="处置方式"
        subtitle={`上次保存 ${formatDateTime(saved.updated_at)}`}
        footer={
          <>
            <Input
              label="修改原因（选填）"
              value={reason}
              onChange={(e) => {
                setReason(e.target.value)
                setErrors((x) => ({ ...x, reason: '' }))
              }}
              error={errors.reason || undefined}
            />
            <Button variant="primary" disabled={!dirty} busy={save.isPending} onClick={submit}>
              保存全部设置
            </Button>
          </>
        }
      >
        <div className={css.settingBlock}>
          <RadioCards<GuardMode>
            label="命中规则的请求怎么办"
            columns={2}
            value={form.mode}
            onChange={(mode) => set({ mode })}
            options={[
              { value: 'monitor', title: MODE_LABEL.monitor, description: '照常放行，只记一笔；新规则先用这个' },
              { value: 'enforce', title: MODE_LABEL.enforce, description: '订阅回「不存在」，网站入口回「太频繁」' },
            ]}
          />
        </div>
      </Card>

      <Card title="订阅防御">
        <div className={css.settingBlock}>
          <NumberField label="每 IP 每分钟拉取上限" suffix="次" hint="0 为不限" value={form.subPerMinute} onChange={(v) => set({ subPerMinute: v })} error={errors.sub_ip_per_minute} />
          <div>
            <SettingRow
              title="拦机房来源"
              description="自己挂在云主机上的客户端也会命中"
              checked={form.blockDatacenter}
              onChange={(v) => set({ blockDatacenter: v })}
            />
            <SettingRow title="拦公开的扫描器" checked={form.blockScanner} onChange={(v) => set({ blockScanner: v })} />
          </div>
          <NumberField label="猜链接判定线" suffix="个/10 分钟" hint="0 为不启用" value={form.subEnumLimit} onChange={(v) => set({ subEnumLimit: v })} error={errors.sub_enum_limit} />
          <SettingRow
            title="订阅水印"
            description="订阅被转出后，可在「溯源」页查回账号"
            checked={form.subWatermark}
            onChange={(v) => set({ subWatermark: v })}
          />
          <SettingRow
            title="内鬼组用真线路 + 专用 SNI"
            description="哪个专用 SNI 被封，就是内鬼组泄露"
            checked={form.insiderGroupSNI}
            onChange={(v) => set({ insiderGroupSNI: v })}
          />
          <SettingRow
            title="命中后先要人机验证"
            description="需先在「用户 › 注册与邀请」配好验证"
            checked={form.siteChallenge}
            onChange={(v) => set({ siteChallenge: v })}
          />
        </div>
      </Card>

      <Card title="拉取额度与自动封禁">
        <div className={css.settingBlock}>
          <NumberField label="每条链接每日拉取上限" suffix="次" hint="0 为不限" value={form.dailyPullLimit} onChange={(v) => set({ dailyPullLimit: v })} error={errors.sub_daily_pull_limit} />
          <SettingRow
            title="自动临时封禁坏来源"
            description="反复作恶的来源自动加一条带到期的拦截"
            checked={form.autoBan}
            onChange={(v) => set({ autoBan: v })}
          >
            <div className={css.settingBlock}>
              <NumberField label="10 分钟内坏请求达到" suffix="次" value={form.autoBanHits} onChange={(v) => set({ autoBanHits: v })} error={errors.auto_ban_hits} />
              <NumberField label="封禁时长" suffix="分钟" value={form.autoBanMinutes} onChange={(v) => set({ autoBanMinutes: v })} error={errors.auto_ban_minutes} />
            </div>
          </SettingRow>
          <SettingRow
            title="拦下真实订阅时出报告"
            description="发到告警中心与管理员群组"
            checked={form.blockReport}
            onChange={(v) => set({ blockReport: v })}
          />
        </div>
      </Card>

      <Card title="家庭合用短时断连">
        <div className={css.settingBlock}>
          <SettingRow
            title="家庭合用超限断连 5 分钟"
            description="并发出口 IP 超设备上限即暂断，到期恢复"
            checked={form.couseDisconnect}
            onChange={(v) => set({ couseDisconnect: v })}
          />
          {(form.couseDisconnect || Boolean(errors.couse_disconnect_minutes)) && (
            <NumberField
              label="断连恢复时长"
              suffix="分钟"
              hint="填 1 到 60 分钟"
              value={form.couseDisconnectMinutes}
              onChange={(v) => set({ couseDisconnectMinutes: v })}
              error={errors.couse_disconnect_minutes}
            />
          )}
        </div>
        <CoUseActiveLeases />
      </Card>

      <Card title="面板入口防御">
        <div className={css.settingBlock}>
          <NumberField label="每 IP 每分钟请求上限" suffix="次" hint="0 为不限" value={form.sitePerMinute} onChange={(v) => set({ sitePerMinute: v })} error={errors.site_ip_per_minute} />
          <div>
            <SettingRow
              title="拦机房来源"
              description="开 VPN 登录的用户也会命中"
              checked={form.siteBlockDatacenter}
              onChange={(v) => set({ siteBlockDatacenter: v })}
            />
            <SettingRow title="拦公开的扫描器" checked={form.siteBlockScanner} onChange={(v) => set({ siteBlockScanner: v })} />
          </div>
        </div>
      </Card>

      <Fold title="高级设置" hint="评分、网络要求、模拟、告警" open={advancedOpen || advancedHasError(errors)} onToggle={(next) => !advancedHasError(errors) && setAdvancedOpen(next)}>
      <Card title="风险评分" subtitle="全填 0 为不评分">
        <div className={css.settingBlock}>
          <div className={css.formRow}>
            <NumberField label="观察线（只记录）" suffix="分" value={form.scoreObserve} onChange={(v) => set({ scoreObserve: v })} error={errors.score_observe} />
            <NumberField label="蜜罐线（给假订阅）" suffix="分" value={form.scoreHoneypot} onChange={(v) => set({ scoreHoneypot: v })} error={errors.score_honeypot} />
            <NumberField label="拦截线" suffix="分" value={form.scoreBlock} onChange={(v) => set({ scoreBlock: v })} error={errors.score_block} />
          </div>
        </div>
      </Card>

      <Card title="用户端网络要求">
        <div className={css.settingBlock}>
          <SettingRow
            title="用户端只接受 IPv4"
            description="不影响订阅拉取、支付回调与后台"
            checked={form.siteRequireIpv4}
            onChange={(v) => set({ siteRequireIpv4: v })}
          />
        </div>
      </Card>

      <SimulateCard form={form} />

      <Card title="告警">
        <div className={css.settingBlock}>
          <NumberField label="每小时命中告警线" suffix="次" hint="0 为不告警" value={form.alertHits} onChange={(v) => set({ alertHits: v })} error={errors.alert_hits_per_hour} />
          <NumberField label="疑似泄露告警线" suffix="个 IP/天" hint="0 为不告警" value={form.alertLeakIPs} onChange={(v) => set({ alertLeakIPs: v })} error={errors.alert_leak_ips} />
        </div>
      </Card>
      </Fold>

      <ConfirmModal
        open={confirming}
        title={enforcing ? '开始拦截？' : '保存这些改动？'}
        body={
          <ul className={css.riskList}>
            {risks.map((r) => (
              <li key={r}>{r}</li>
            ))}
          </ul>
        }
        confirmLabel={enforcing ? '开始拦截' : '保存'}
        tone="danger"
        onConfirm={async () => {
          setConfirming(false)
          await save.mutateAsync().catch(() => undefined)
        }}
        onCancel={() => setConfirming(false)}
      />
    </div>
  )
}

function CoUseActiveLeases() {
  const leases = useCoUseDisconnects({ active_only: true, limit: 10, offset: 0 })
  const columns: TableColumn<CoUseDisconnect>[] = [
    {
      key: 'account',
      header: '当前暂断账号',
      render: (r) => (
        <>
          <AccountLink id={r.user_id} email={r.email} fallback={r.user_id.slice(0, 8)} />
          <div className={css.mobileOnly}>
            {r.subscription_id.slice(0, 8)} · 恢复 {formatDateTime(r.blocked_until)}
          </div>
        </>
      ),
    },
    { key: 'sub', header: '订阅', width: '110px', hideOnMobile: true, render: (r) => <span className={css.mono}>{r.subscription_id.slice(0, 8)}</span> },
    { key: 'devices', header: '并发出口 / 上限', width: '140px', render: (r) => <span className="num">{r.peak_devices} / {r.device_limit}</span> },
    { key: 'since', header: '暂断时刻', width: '156px', hideOnMobile: true, render: (r) => <span className={css.time}>{formatDateTime(r.disconnected_at)}</span> },
    { key: 'until', header: '自动恢复时刻', fill: true, hideOnMobile: true, render: (r) => <span className={css.time}>{formatDateTime(r.blocked_until)}</span> },
  ]
  return (
    <QueryView
      query={leases}
      rows={2}
      isEmpty={(d) => d.disconnects.length === 0}
      empty={
        <p className={css.reasonRow}>
          <span className={css.muted}>当前无活跃的合用短时断连租约。</span>
        </p>
      }
    >
      {(d) => <Table<CoUseDisconnect> label="活跃合用短时断连租约" columns={columns} rows={d.disconnects} rowKey={(r) => r.id} />}
    </QueryView>
  )
}
