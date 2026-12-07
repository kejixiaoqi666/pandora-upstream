// 节点列表的一行：状态、负载、下发与勾选（从 NodesTab.tsx 拆出）

import { Fragment, memo, type MouseEvent } from 'react'
import { formatBytes, formatRegion } from '../../../core/format'
import { navigate } from '../../../core/router'
import { Button, Checkbox, Flag, Menu, Switch } from '../../../ui'
import {
  addressLabel,
  nodeState,
  nodeRowEntries,
  type NodeRowKey,
  onlineDevicesLabel,
  onlineUsersView,
  protocolLabel,
  regionLead,
  rowToggle,
  sameNodeLine,
  type NodeLineData,
} from './logic'
import { lineStatus, type LineStatus } from './diagnose'
import { certBadge, sameRunState, type RunState } from './runtime'
import css from './nodes.module.css'
import s from './NodesTab.module.css'
import { trafficUsageLabel } from './xb'

interface NodeLineProps {
  node: NodeLineData
  run: RunState | null
  now: number
  index: number
  picked: boolean
  sorting: boolean
  onPick: (id: string, on: boolean) => void
  onOpen: (id: string) => void
  onMove: (index: number, d: -1 | 1) => void
  onToggle: (id: string) => void
  onAction: (id: string, key: NodeRowKey) => void
  toggling: boolean
  first: boolean
  last: boolean
  /** 靠近列表底部的行，菜单向上弹，免得被表格底边裁掉 */
  flipUp: boolean
}

export const NodeLine = memo(function NodeLine({ node: n, run, now, index, picked, sorting, onPick, onOpen, onMove, onToggle, onAction, toggling, first, last, flipUp }: NodeLineProps) {
  // 12-06 做减法：一行只回答「这是哪个节点、谁能用、有没有人在用、要不要管」。
  // 标签、ECH、地址、中转数、设备数、本周期用量不再画在行里：标签用上面的标签筛选找、在详情「设置」里看；
  // 地址照样能搜、在详情页头；设备数与本周期用量在对应数字的悬停里
  const status = lineStatus(n, run, certBadge(n.cert, now))
  const online = onlineUsersView(n)
  const devices = onlineDevicesLabel(n)
  const serving = nodeState(n).filter === 'online'
  const pools = n.pools.map((p) => p.name).join('、')
  const toggleState = rowToggle(n)
  const lead = regionLead(n.name)
  const regionTip = [formatRegion(n.region_code), n.city?.trim()].filter(Boolean).join(' · ')
  // 每段各自不断开（服务器名里的「-」不当断点），段与段之间的「 · 」处才折行
  const sub = [protocolLabel(n.node_type), n.server_name, n.allow_standalone_sale ? '独立售卖' : null].filter((x): x is string => !!x)
  const traffic = !serving && n.traffic_bytes_24h === 0 ? '—' : formatBytes(n.traffic_bytes_24h)
  const trafficTitle = n.traffic.limit_bytes !== null ? `本周期用量 ${trafficUsageLabel(n.traffic)}` : undefined
  const mobileSummary = [serving ? `在线 ${online.value} 人` : null, online.note, traffic === '—' ? null : traffic].filter(Boolean).join(' · ')

  // 状态格不再另起一行「看服务器 →」（12-06）：去处理的入口排在「⋯」里「打开详情」的下一项；删除红字
  const fix = status?.action ?? null
  const rowMenu = nodeRowEntries(n).flatMap((e) => [
    { kind: 'item' as const, key: e.key, label: e.label, danger: e.key === 'delete', disabled: e.reason !== null, hint: e.reason ?? undefined, onSelect: () => onAction(n.id, e.key) },
    ...(e.key === 'detail' && fix ? [{ kind: 'item' as const, key: 'fix', label: fix.label, onSelect: () => navigate(fix.path, { query: fix.query }) }] : []),
  ])

  // 整行可点开详情（原来行末的「详情」去掉了）；点到勾选框、开关、菜单、链接时不跳
  const openRow = (e: MouseEvent<HTMLDivElement>) => {
    if (sorting || (e.target as HTMLElement).closest('button, a, input, label, [role="menu"]')) return
    onOpen(n.id)
  }

  return (
    <div className={`${s.grid} ${s.line} ${sorting ? '' : s.clickable} ${picked ? s.picked : ''} ${n.serving_status === 'retired' ? s.retired : ''}`} onClick={openRow}>
      <span>{!sorting && <Checkbox small aria-label={`选择 ${n.name}`} checked={picked} onChange={(e) => onPick(n.id, e.target.checked)} />}</span>
      <button type="button" className={s.nameCell} onClick={() => onOpen(n.id)} disabled={sorting} title={addressLabel(n)}>
        {/* 行首只画旗（12-06：不带「JP 日本」），地区与城市在旗的悬停里；名称以国旗 emoji 开头的不再画 */}
        <span className={s.nameRow}>
          {lead === 'flag' && (
            <span className={s.flag} title={regionTip} role="img" aria-label={regionTip}>
              <Flag code={n.region_code} />
            </span>
          )}
          <span className={s.nameLine}>{n.name}</span>
        </span>
        <span className={s.sub}>
          {sub.map((part, i) => (
            <Fragment key={i}>
              {i > 0 && ' · '}
              <span className={s.subPart}>{part}</span>
            </Fragment>
          ))}
        </span>
        {mobileSummary && <span className={s.mobileSummary}>{mobileSummary}</span>}
      </button>
      <span className={`${css.muted} ${css.ellipsis} ${s.colHideMobile}`} title={pools || undefined}>
        {pools || '—'}
      </span>
      <span className={`${s.num} ${css.right} ${s.colHideMobile} ${online.value === '—' || online.value === '0' ? s.idle : ''}`} title={online.note ?? devices ?? undefined}>
        {online.value}
      </span>
      <span className={`${s.num} ${css.right} ${s.colHideMobile} ${traffic === '—' ? s.idle : ''}`} title={trafficTitle}>
        {traffic}
      </span>
      <span className={s.stateCell}>
        {sorting ? (
          <>
            <span className={s.switchCell}>
              <Button size="xs" variant="text" aria-label={`${n.name} 上移`} disabled={first} onClick={() => onMove(index, -1)}>
                ↑
              </Button>
            </span>
            <span className={s.statusCell}>
              <Button size="xs" variant="text" aria-label={`${n.name} 下移`} disabled={last} onClick={() => onMove(index, 1)}>
                ↓
              </Button>
            </span>
            <span />
          </>
        ) : (
          <>
            <span className={s.switchCell}>
              {toggleState && (
                <Switch
                  aria-label={`${toggleState.on ? '隐藏' : '显示'} ${n.name}`}
                  title={toggleState.reason ?? (toggleState.on ? '点一下隐藏（不再下发给用户）' : '点一下显示（下发给用户）')}
                  checked={toggleState.on}
                  disabled={toggling || toggleState.reason !== null}
                  onChange={() => onToggle(n.id)}
                />
              )}
            </span>
            <span className={s.statusCell}>{status && <StatusView status={status} />}</span>
            <span className={s.menuCell}>
              <Menu
                label={`${n.name} 的操作`}
                triggerLabel={`${n.name} 的操作`}
                triggerClassName={s.menuTrigger}
                trigger={<span aria-hidden="true">⋯</span>}
                align="end"
                placement={flipUp ? 'top' : 'bottom'}
                entries={rowMenu}
              />
            </span>
          </>
        )}
      </span>
    </div>
  )
}, sameLineProps)

/** 状态一格：圆点 + 一句话（有问题时是问题本身），只占一行；悬停看完整说明，去处理的入口在行尾「⋯」 */
function StatusView({ status }: { status: LineStatus }) {
  return (
    <span className={s.status} title={status.detail || undefined}>
      <span className={`${css.dot} ${css[`dot_${status.tone}`]}`} aria-hidden="true" />
      <span className={status.tone === 'ok' || status.tone === 'neutral' ? s.statusText : `${s.statusText} ${s[`diag_${status.tone}`]}`}>{status.text}</span>
    </span>
  )
}

function sameLineProps(a: NodeLineProps, b: NodeLineProps): boolean {
  return (
    a.index === b.index &&
    a.now === b.now &&
    a.picked === b.picked &&
    a.sorting === b.sorting &&
    a.first === b.first &&
    a.last === b.last &&
    a.flipUp === b.flipUp &&
    a.onPick === b.onPick &&
    a.onOpen === b.onOpen &&
    a.onMove === b.onMove &&
    a.onToggle === b.onToggle &&
    a.onAction === b.onAction &&
    a.toggling === b.toggling &&
    sameRunState(a.run, b.run) &&
    sameNodeLine(a.node, b.node)
  )
}
