import { useEffect, useState } from 'react'
import { formatCount, formatRelativeTime } from '../../../core/format'
import { href, navigate } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { useSaveForm } from '../../../components/ui/save-scope'
import { SettingLine, SettingLines } from '../../../components/ui/setting-line'
import { RadioCards } from '../../kit'
import { Card, Empty, EmptyValue, Input, QueryView, Select, Table, Tag, type TableColumn } from '../../../ui'
import { useFailure } from '../../actions'
import { DEVICE_WINDOWS, okSchema, useDevices, useInvalidateUsers, type DeviceMode, type DeviceWindow, type OnlineDevice } from './queries'
import { devicePolicyAutoBuild, type DevicePolicyForm } from './groups'
import { nearLimit, pips } from './logic'
import signupCss from './Signup.module.css'

// 设计稿的「拒绝新设备 / 踢下最早的设备」按后端两种判定改写（契约后台-03 GET v1/devices）
const MODES: ReadonlyArray<[DeviceMode, string, string]> = [
  ['loose', '拒绝新设备', '节点本地判定，超限的新连接被拒；已在线的设备不受影响'],
  ['strict', '超限停止下发', '面板跨节点汇总，超出上限 + 宽容值后停止向该订阅下发'],
]

const MODE_OPTIONS = MODES.map(([value, title, description]) => ({ value, title, description }))

/** 全局设备数策略（12-24 起在「安全 › 防御 › 设置」，进那一页的保存条） */
export function DevicePolicyCard() {
  const devices = useDevices()
  return (
    <QueryView query={devices} rows={3} isEmpty={() => false} empty={null}>
      {/* 服务端的值变了就换一张新表单：旧草稿不会把别人刚改的策略盖回去。在线数每分钟重取，不影响正在改的 */}
      {(d) => <PolicyForm key={`${d.mode}-${d.grace}-${d.window_minutes}`} mode={d.mode} grace={d.grace} window={d.window_minutes} />}
    </QueryView>
  )
}

/**
 * 接近或超出上限的订阅（「安全 › 待处理 › 风控」列表下方）。
 * props:
 *   - now: 可选的基准时间；不传时组件内部每分钟自动刷新一次，用于计算「最近在线」相对时间。
 */
export function DeviceHotCard({ now: propNow }: { now?: Date } = {}) {
  const [internalNow, setInternalNow] = useState(() => new Date())
  useEffect(() => {
    if (propNow) return
    const timer = setInterval(() => setInternalNow(new Date()), 60_000)
    return () => clearInterval(timer)
  }, [propNow])
  const now = propNow ?? internalNow
  const devices = useDevices()

  return (
    <Card
      flush
      title="接近或超出上限的订阅"
      extra={<a href={href('/security/protect/settings')}>设备数策略</a>}
      footer={
        <span className={signupCss.dpMuted}>
          在线按近 {devices.data?.window_minutes ?? 5} 分钟内的来源 IP 去重；统计生效中订阅里在线最多的 200 条。
        </span>
      }
    >
      <QueryView
        query={devices}
        rows={4}
        isEmpty={(d) => nearLimit(d.devices).length === 0}
        empty={<Empty bare title="没有接近上限的订阅" description="在线设备数达到上限的订阅会出现在这里。" />}
      >
        {(d) => <HotList rows={nearLimit(d.devices)} now={now} />}
      </QueryView>
    </Card>
  )
}

function PolicyForm({ mode: savedMode, grace: savedGrace, window: savedWindow }: { mode: DeviceMode; grace: number; window: DeviceWindow }) {
  const api = useApi()
  const fail = useFailure()
  const invalidate = useInvalidateUsers()
  const saved: DevicePolicyForm = { mode: savedMode, grace: String(savedGrace), window: String(savedWindow) }
  const f = useSaveForm({
    saved,
    build: devicePolicyAutoBuild,
    send: async (body: Record<string, unknown>) => {
      await api.post('v1/settings/device-limit', okSchema, { body })
      await invalidate()
    },
    fail,
  })
  const strict = f.form.mode === 'strict'

  return (
    <Card data-focus="device-policy" title="全局设备数策略" subtitle="单个订阅的上限在用户详情「订阅与设备」里改">
      <SettingLines>
        <div className="pb-(--space-12)">
          <RadioCards label="超出上限时" columns={2} options={MODE_OPTIONS.map((o) => ({ ...o, disabled: f.busy }))} value={f.form.mode} onChange={(mode) => f.edit({ mode })} />
        </div>
        {strict && (
          <SettingLine label="宽容值" htmlFor="device-grace" hint="超过上限加宽容值才停止下发，0 到 5">
            <Input id="device-grace" size="sm" inputMode="numeric" suffix="台" {...f.text('grace')} />
          </SettingLine>
        )}
        <SettingLine label="设备识别窗口" htmlFor="device-window" hint="这段时间内的不同 IP 各算一台">
          <Select id="device-window" size="sm" options={DEVICE_WINDOWS.map((m) => ({ value: String(m), label: `${m} 分钟` }))} {...f.text('window')} />
        </SettingLine>
      </SettingLines>
    </Card>
  )
}

function pipClass(p: 'on' | 'over' | 'off', exceeded: boolean): string | undefined {
  if (p === 'off') return signupCss.dpDot
  if (p === 'on') return `${signupCss.dpDot} ${signupCss.dpDotOn}`
  return exceeded ? `${signupCss.dpDot} ${signupCss.dpDotOverDanger}` : `${signupCss.dpDot} ${signupCss.dpDotOver}`
}

function HotList({ rows, now }: { rows: OnlineDevice[]; now: Date }) {
  // 后端每行带 user_id：直接打开用户抽屉的「订阅」标签（不再按邮箱搜一遍；用户已删时抽屉自己提示找不到）
  const open = (row: OnlineDevice) => navigate(`/users/list/${encodeURIComponent(row.user_id)}/sub`)
  const columns: TableColumn<OnlineDevice>[] = [
    {
      key: 'who',
      header: '订阅',
      render: (d) => (
        <>
          <span>{d.email || <EmptyValue />}</span>
          <span className={signupCss.dpSubLine}>
            {d.plan || <EmptyValue />}
            {d.overridden ? ' · 已单独覆盖上限' : ''}
          </span>
        </>
      ),
    },
    {
      key: 'count',
      header: '在线 / 上限',
      width: '120px',
      align: 'right',
      render: (d) => (
        <span className="num">
          <span className={signupCss.dpDots} aria-hidden="true">
            {pips(d.online, d.limit).map((p, i) => (
              <span key={i} className={pipClass(p, d.exceeded)} />
            ))}
          </span>
          {formatCount(d.online)} / {formatCount(d.limit)}
        </span>
      ),
    },
    {
      key: 'state',
      header: '状态',
      width: '92px',
      // exceeded 是后端按「上限 + 宽容值」算的；超了上限但还在宽容值内的单独标出来
      render: (d) =>
        d.exceeded ? (
          <Tag tone="danger" title="在线数超过「上限 + 宽容值」">
            已超限
          </Tag>
        ) : d.online > d.limit ? (
          <Tag tone="warn" title="在线数超过了上限，但没超过「上限 + 宽容值」，暂不处理">
            宽容内
          </Tag>
        ) : (
          <Tag tone="neutral" title="在线数到了上限，再多一台就超出">
            已满
          </Tag>
        ),
    },
    {
      key: 'seen',
      header: '最近在线',
      width: '100px',
      hideOnMobile: true,
      align: 'right',
      render: (d) => (d.last_seen_at ? <span className={signupCss.dpMuted}>{formatRelativeTime(d.last_seen_at, now)}</span> : <EmptyValue />),
    },
  ]
  return <Table label="接近或超出上限的订阅" columns={columns} rows={rows} rowKey={(d) => d.subscription_id} onRowClick={open} />
}
