import { useMutation } from '@tanstack/react-query'
import { useId, useState } from 'react'
import type { useSaveForm } from '../../../components/ui/save-scope'
import { SettingLine, SettingLines } from '../../../components/ui/setting-line'
import { formatDateTime } from '../../../core/format'
import { useApi } from '../../../shell/runtime'
import { Button, Card, ConfirmModal, EmptyValue, Input, Percent, Tag, useToast } from '../../../ui'
import { useFailure, useIntentKey, useInvalidateNodes } from './queries'
import { RateScheduleEditor } from './RateScheduleEditor'
import { okResponse, type NodeRow } from './schemas'
import { scheduleDrafts, type NodeSettingsForm } from './settings-form'
import { trafficPercent, trafficUsageLabel } from './xb'
import css from './xb.module.css'

type Form = ReturnType<typeof useSaveForm<NodeSettingsForm, Record<string, unknown>>>

/** 「流量与限速」：输入进整页的保存条；重置用量单独一个按钮，长按确认后立刻生效 */
export function NodeTraffic({ node, baseRate, form }: { node: NodeRow; baseRate: number | null; form: Form }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  const resetTrafficIntent = useIntentKey()
  const id = useId()
  const [resetModalOpen, setResetModalOpen] = useState(false)
  const [resetReason, setResetReason] = useState('')
  const percent = trafficPercent(node.traffic)

  const resetMutation = useMutation({
    mutationFn: (body: { reason: string }) =>
      api.post(`v1/nodes/${node.id}/traffic/reset`, okResponse, {
        body,
        idempotencyKey: resetTrafficIntent.keyFor([node.id, body]),
      }),
    onSuccess: () => {
      resetTrafficIntent.reset()
      toast('本周期用量已清零')
      setResetModalOpen(false)
      setResetReason('')
      void invalidate()
    },
    onError: (e) => {
      fail(e, { intent: resetTrafficIntent })
    },
  })

  return (
    <Card title="流量与限速">
      <SettingLines>
        <SettingLine label="本周期用量" hint={<>从 {formatDateTime(node.traffic.reset_at)} 起</>}>
          <div className={css.usageRow}>
            <div className={css.usageMain}>
              <div className={css.usageText}>
                <span>{trafficUsageLabel(node.traffic)}</span>
                {node.traffic.exceeded_at ? <Tag tone="danger">超限，已停止下发</Tag> : percent !== null && <Percent ratio={Math.min(1, node.traffic.used_bytes / node.traffic.limit_bytes!)} className={css.faint} />}
              </div>
              {percent !== null && (
                <div className={css.loadBar}>
                  <span className={`${css.loadFill} ${percent >= 90 ? css.hot : percent >= 75 ? css.warm : ''}`} style={{ width: `${percent}%` }} />
                </div>
              )}
            </div>
            <Button size="sm" onClick={() => setResetModalOpen(true)}>
              重置用量
            </Button>
          </div>
        </SettingLine>
        <SettingLine focus="traffic-limit" label="每周期流量上限" hint="到上限就停止下发" htmlFor={`${id}-limit`}>
          <Input id={`${id}-limit`} inputMode="decimal" suffix="GiB" placeholder="不限" {...form.text('limit', 'traffic_limit_bytes')} />
        </SettingLine>
        <SettingLine label="每月重置日" hint="从下个重置日起生效" htmlFor={`${id}-day`}>
          <Input id={`${id}-day`} inputMode="numeric" suffix="日" placeholder="不自动重置" {...form.text('resetDay', 'traffic_reset_day')} />
        </SettingLine>
        <SettingLine label="每个用户限速" hint="优先于套餐和用户的限速" htmlFor={`${id}-speed`}>
          <Input id={`${id}-speed`} inputMode="decimal" suffix="Mbps" placeholder="不限" {...form.text('speed', 'speed_limit_kbps')} />
        </SettingLine>
        <SettingLine label="时段倍率" hint={<>按站点时区，其余时段用基础倍率 {baseRate ?? <EmptyValue />}</>}>
          <RateScheduleEditor
            drafts={scheduleDrafts(form.form)}
            disabled={form.busy}
            error={form.errors.traffic_rate_schedule}
            onChange={(next) => form.edit({ schedule: JSON.stringify(next) }, 'traffic_rate_schedule')}
          />
        </SettingLine>
      </SettingLines>

      <ConfirmModal
        open={resetModalOpen}
        title="立即重置节点用量？"
        body={
          <div>
            <p className={css.modalNotice}>重置后该节点当前周期的已用流量将立即清零，超限状态也将解除。</p>
            <Input
              label="原因（可选）"
              maxLength={500}
              value={resetReason}
              placeholder="可选：填写重置原因"
              onChange={(e) => setResetReason(e.target.value)}
            />
          </div>
        }
        confirmLabel="确认重置"
        tone="danger"
        onConfirm={() =>
          resetMutation.mutateAsync({ reason: resetReason.trim() }).then(
            () => undefined,
            () => undefined,
          )
        }
        onCancel={() => {
          setResetModalOpen(false)
          setResetReason('')
        }}
      />
    </Card>
  )
}
