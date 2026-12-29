import { useMutation } from '@tanstack/react-query'
import { useState, type ReactNode } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, Checkbox, Input, Modal, Reveal, Segmented, useToast } from '../../../ui'
import { batchEditBody, batchEditError } from './logic'
import batchCss from './NodeBatchEdit.module.css'
import { PoolPicker } from './PoolPicker'
import { useFailure, useIntentKey, useInvalidateNodes, usePools, useRouteGroups } from './queries'
import { RateScheduleEditor } from './RateScheduleEditor'
import { okUpdated, type NodeRow, type RateRange } from './schemas'
import { dedupeTags, parseLimitGiB, parseResetDay, rangesFromDrafts, scheduleError, splitTags, tagsError, type RateRangeDraft } from './xb'

export function NodeBatchEdit({
  rows,
  open,
  onClose,
  onDone,
}: {
  rows: NodeRow[]
  open: boolean
  onClose: () => void
  onDone: () => void
}) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateNodes()
  const pools = usePools()
  const routeGroups = useRouteGroups()
  const intent = useIntentKey()

  // 勾选状态
  const [editPool, setEditPool] = useState(false)
  const [editRate, setEditRate] = useState(false)
  const [editTags, setEditTags] = useState(false)
  const [editLimit, setEditLimit] = useState(false)
  const [editResetDay, setEditResetDay] = useState(false)
  const [editSchedule, setEditSchedule] = useState(false)
  const [editRouteGroups, setEditRouteGroups] = useState(false)

  // 字段草稿值
  const [poolIds, setPoolIds] = useState<string[]>([])
  const [trafficRate, setTrafficRate] = useState<string>('1.00')
  const [tagsText, setTagsText] = useState<string>('')
  const [limitGiB, setLimitGiB] = useState<string>('')
  const [resetDay, setResetDay] = useState<string>('')
  const [scheduleDrafts, setScheduleDrafts] = useState<RateRangeDraft[]>([])
  const [routeMode, setRouteMode] = useState<'add' | 'remove'>('add')
  const [routeGroupIds, setRouteGroupIds] = useState<string[]>([])

  // 校验错误状态
  const [rateErr, setRateErr] = useState<string | null>(null)
  const [tagsErr, setTagsErr] = useState<string | null>(null)
  const [limitErr, setLimitErr] = useState<string | null>(null)
  const [resetDayErr, setResetDayErr] = useState<string | null>(null)
  const [scheduleErr, setScheduleErr] = useState<string | null>(null)
  const [routeErr, setRouteErr] = useState<string | null>(null)

  const resetForm = () => {
    setEditPool(false)
    setEditRate(false)
    setEditTags(false)
    setEditLimit(false)
    setEditResetDay(false)
    setEditSchedule(false)
    setEditRouteGroups(false)
    setRouteMode('add')
    setRouteGroupIds([])
    setPoolIds([])
    setTrafficRate('1.00')
    setTagsText('')
    setLimitGiB('')
    setResetDay('')
    setScheduleDrafts([])
    setRateErr(null)
    setTagsErr(null)
    setLimitErr(null)
    setResetDayErr(null)
    setScheduleErr(null)
    setRouteErr(null)
  }

  const handleClose = () => {
    resetForm()
    onClose()
  }

  const anyChecked = editPool || editRate || editTags || editLimit || editResetDay || editSchedule || editRouteGroups

  const mutateBatch = useMutation({
    mutationFn: (body: ReturnType<typeof batchEditBody>) =>
      api.post('v1/nodes/edit:batch', okUpdated, {
        body,
        idempotencyKey: intent.keyFor(body),
      }),
    onSuccess: (res) => {
      intent.reset()
      toast(`已修改 ${res.updated} 个节点，订阅与节点端几秒内生效`)
      void invalidate()
      onDone()
      handleClose()
    },
    onError: (e) => {
      fail(batchEditError(e), { intent })
      void invalidate()
    },
  })

  const busy = mutateBatch.isPending

  const handleSubmit = () => {
    if (!anyChecked || mutateBatch.isPending) return

    let hasClientErr = false
    const set: Record<string, unknown> = {}

    if (editPool) {
      set.pool_ids = poolIds
    }

    if (editRate) {
      const r = Number(trafficRate.trim())
      if (!Number.isFinite(r) || r < 0 || r > 9999.99 || Math.round(r * 100) / 100 !== r) {
        setRateErr('倍率要在 0 到 9999.99 之间，最多两位小数')
        hasClientErr = true
      } else {
        setRateErr(null)
        set.traffic_rate = r
      }
    }

    if (editTags) {
      const rawTags = splitTags(tagsText)
      const err = tagsError(rawTags)
      if (err) {
        setTagsErr(err)
        hasClientErr = true
      } else {
        setTagsErr(null)
        set.tags = dedupeTags(rawTags)
      }
    }

    if (editLimit) {
      const parsed = parseLimitGiB(limitGiB)
      if (parsed === 'invalid') {
        setLimitErr('必须是正数（GiB）；不限请留空')
        hasClientErr = true
      } else {
        setLimitErr(null)
        set.traffic_limit_bytes = parsed
      }
    }

    if (editResetDay) {
      const parsed = parseResetDay(resetDay)
      if (parsed === 'invalid') {
        setResetDayErr('必须是 1 到 31 之间的整数；不自动重置请留空（短月取月末）')
        hasClientErr = true
      } else {
        setResetDayErr(null)
        set.traffic_reset_day = parsed
      }
    }

    if (editSchedule) {
      const ranges: RateRange[] = rangesFromDrafts(scheduleDrafts)
      const err = scheduleError(ranges)
      if (err) {
        setScheduleErr(err)
        hasClientErr = true
      } else {
        setScheduleErr(null)
        set.traffic_rate_schedule = ranges
      }
    }

    if (editRouteGroups) {
      if (routeGroupIds.length === 0) {
        setRouteErr('至少选一个路由组')
        hasClientErr = true
      } else {
        setRouteErr(null)
        set[routeMode === 'add' ? 'route_groups_add' : 'route_groups_remove'] = routeGroupIds
      }
    }

    if (hasClientErr) return

    const body = batchEditBody(rows, set)
    mutateBatch.mutate(body)
  }

  return (
    <Modal
      open={open}
      onClose={handleClose}
      size="md"
      title={`批量修改 ${rows.length} 个节点`}
      subtitle="勾上要改的项；有一个节点不合法，整批都不改"
      dismissible={!mutateBatch.isPending}
      actions={
        <>
          <Button size="dialog" variant="text" onClick={handleClose} disabled={mutateBatch.isPending}>
            取消
          </Button>
          <Button
            size="dialog"
            variant="primary"
            disabled={!anyChecked || mutateBatch.isPending}
            busy={mutateBatch.isPending}
            onClick={handleSubmit}
          >
            保存
          </Button>
        </>
      }
    >
      <div className={batchCss.batchForm}>
        <BatchItem label="权限组" checked={editPool} disabled={busy} onCheck={setEditPool}>
          <PoolPicker labelHidden pools={pools.data ?? []} value={poolIds} disabled={busy} onChange={setPoolIds} hint="替换原有的权限组；在役节点至少留一个" />
        </BatchItem>
        <BatchItem label="基础倍率" checked={editRate} disabled={busy} onCheck={setEditRate}>
          <Input
            type="number"
            step="0.01"
            min="0"
            max="9999.99"
            value={trafficRate}
            aria-label="基础倍率"
            disabled={busy}
            error={rateErr}
            onChange={(e) => {
              setTrafficRate(e.target.value)
              setRateErr(null)
            }}
            placeholder="1.00"
          />
        </BatchItem>
        <BatchItem label="标签" checked={editTags} disabled={busy} onCheck={setEditTags}>
          <Input
            value={tagsText}
            aria-label="标签"
            disabled={busy}
            error={tagsErr}
            onChange={(e) => {
              setTagsText(e.target.value)
              setTagsErr(null)
            }}
            placeholder="多个用逗号分隔"
            hint="替换原有标签；留空就清掉"
          />
        </BatchItem>
        <BatchItem label="流量上限（GiB）" checked={editLimit} disabled={busy} onCheck={setEditLimit}>
          <Input
            value={limitGiB}
            aria-label="流量上限（GiB）"
            disabled={busy}
            error={limitErr}
            onChange={(e) => {
              setLimitGiB(e.target.value)
              setLimitErr(null)
            }}
            placeholder="留空就是不限"
          />
        </BatchItem>
        <BatchItem label="每月重置日" checked={editResetDay} disabled={busy} onCheck={setEditResetDay}>
          <Input
            value={resetDay}
            aria-label="每月重置日"
            disabled={busy}
            error={resetDayErr}
            onChange={(e) => {
              setResetDay(e.target.value)
              setResetDayErr(null)
            }}
            placeholder="1–31，留空就不自动重置"
          />
        </BatchItem>
        <BatchItem label="时段倍率" checked={editSchedule} disabled={busy} onCheck={setEditSchedule}>
          <RateScheduleEditor
            drafts={scheduleDrafts}
            onChange={(next) => {
              setScheduleDrafts(next)
              setScheduleErr(null)
            }}
            disabled={busy}
            error={scheduleErr}
          />
          <div className={batchCss.fieldHint}>替换原有时段；一段不加就清掉</div>
        </BatchItem>
        {/* 只加入或移出所选的组，节点原有的其他组不动 */}
        <BatchItem label="路由组" checked={editRouteGroups} disabled={busy} onCheck={setEditRouteGroups}>
          <div>
            <Segmented
              label="路由组操作"
              size="sm"
              value={routeMode}
              onChange={setRouteMode}
              options={[
                { value: 'add', label: '加入' },
                { value: 'remove', label: '移出' },
              ]}
            />
          </div>
          <PoolPicker
            label="选择路由组"
            labelHidden
            emptyText="还没有路由组，先到「路由」新建"
            pools={(routeGroups.data ?? []).map((g) => ({ id: g.id, name: g.name, status: 'active' }))}
            value={routeGroupIds}
            disabled={busy}
            error={routeErr ?? undefined}
            onChange={(next) => {
              setRouteGroupIds(next)
              setRouteErr(null)
            }}
            hint="原有的其他组不动"
          />
        </BatchItem>
      </div>
    </Modal>
  )
}

/** 一项：勾上才出输入框；取消勾选只是收起，填过的内容还在，但不会提交 */
function BatchItem({ label, checked, disabled, onCheck, children }: { label: string; checked: boolean; disabled: boolean; onCheck: (on: boolean) => void; children: ReactNode }) {
  return (
    <div className={batchCss.batchItem}>
      <div className={batchCss.batchCheck}>
        <Checkbox label={label} checked={checked} disabled={disabled} onChange={(e) => onCheck(e.target.checked)} />
      </div>
      <div className={batchCss.batchCell}>
        <Reveal open={checked} className={batchCss.batchField}>
          {children}
        </Reveal>
      </div>
    </div>
  )
}
