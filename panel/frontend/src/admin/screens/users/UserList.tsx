import { useMemo, useState } from 'react'
import { isApiError } from '../../../core/api'
import { formatDateTime, formatMoney, relativeTime } from '../../../core/format'
import { navigate } from '../../../core/router'
import { BulkAction, BulkBar, EmptyArt, PageCount, StatusDot } from '../../kit'
import {
  Button,
  CountBadge,
  Empty,
  offsetAfterLimitChange,
  Pager,
  QueryView,
  Select,
  Table,
  Tag,
  Toolbar,
  type TableColumn,
} from '../../../ui'
import { useInvalidateUsers, usePlanOptions, useUserGroups, useUsers, type UserRow } from './api'
import type { DetailTab } from './detail'
import { dotTone, listStatusView } from './detail'
import {
  bulkLinkQuery,
  deviceView,
  groupOptionLabel,
  isStatusFilter,
  listParams,
  shortId,
  sortFromOption,
  SORT_OPTIONS,
  sortOption,
  STATUS_FILTERS,
  subExpiryView,
  trafficView,
  userLabel,
  USERS_PAGE_SIZES,
  type StatusFilter,
  type UserSort,
} from './model'
import { bulkPlan, isDialogAction, isStatusAction, rowActions, STATUS_ACTIONS, type BulkKind, type RowActionKey } from './rowActions'
import { AdvancedChips, AdvancedFilterPanel } from './AdvancedFilter'
import { SearchBox } from './SearchBox'
import { useSetStatus } from './statusAction'
import { BulkDialog, RowActionHost, type RowTarget } from './UserActions'
import { ActionMenu } from './UserMore'
import { advChips, patchAdv, type AdvKey, type AdvState } from './userFilter'
import listCss from './List.module.css'

export interface ListState {
  filter: StatusFilter
  group: string
  q: string
  offset: number
  /** 每页条数，取值见 USERS_PAGE_SIZES */
  limit: number
  /** 高级筛选（身份、订阅与余额条件），键见 userFilter.ts */
  adv: AdvState
  sort: UserSort
}

const statusSelectOptions = STATUS_FILTERS.filter(([k]) => k !== 'all').map(([value, label]) => ({ value, label }))

export function UserList({
  state,
  onChange,
  openUser,
  openBulk,
  now,
}: {
  state: ListState
  onChange: (next: Partial<ListState>) => void
  openUser: (id: string, tab?: DetailTab) => void
  /** 把当前筛选带到「批量运营」页（导出、群发、封禁） */
  openBulk: () => void
  now: Date
}) {
  const users = useUsers(listParams(state.filter, state.group, state.q, state.adv, state.offset, state.limit, state.sort))
  const invalidate = useInvalidateUsers()
  const plans = usePlanOptions()
  // 排序超出后端能处理的人数（422 fields.sort）：错误信封的总述不说原因，把字段里的话直接写出来
  const refusal = isApiError(users.error) && users.error.status === 422 ? (users.error.fields.sort ?? users.error.fields.filter) : undefined
  const chips = useMemo(
    () => advChips(state.adv, (id) => plans.data?.find((p) => p.id === id)?.name),
    [state.adv, plans.data],
  )
  // 地址上带着高级筛选打开时面板直接展开；之后由用户自己收放
  const [panelOpen, setPanelOpen] = useState(chips.length > 0)
  const [picked, setPicked] = useState<ReadonlySet<string>>(new Set())
  const [rowTarget, setRowTarget] = useState<RowTarget | null>(null)
  const [bulk, setBulk] = useState<BulkKind | null>(null)
  // 换筛选、搜索、翻页就清掉勾选：看不见的人不能被批量操作碰到
  const listKey = `${state.filter}|${state.group}|${state.q}|${JSON.stringify(state.adv)}|${state.offset}|${state.limit}|${sortOption(state.sort)}`
  const [seenKey, setSeenKey] = useState(listKey)
  if (seenKey !== listKey) {
    setSeenKey(listKey)
    setPicked(new Set())
  }
  const pickedRows = useMemo(() => (users.data?.users ?? []).filter((u) => picked.has(u.id)), [users.data, picked])

  const { setStatus, confirm: statusConfirm } = useSetStatus()
  const runRowAction = (u: UserRow, key: RowActionKey) => {
    switch (key) {
      case 'detail':
        return openUser(u.id)
      case 'traffic':
        return openUser(u.id, 'sub')
      case 'order':
        return navigate('/billing/orders', { query: { new: u.id } })
      case 'orders':
        return navigate('/billing/orders', { query: { user_id: u.id } })
      default:
        if (isStatusAction(key)) void setStatus(u, STATUS_ACTIONS[key])
        else if (isDialogAction(key)) setRowTarget({ id: u.id, action: key })
    }
  }
  const groups = useUserGroups()
  const total = users.data?.total ?? 0

  const hasFilter = !!state.q || state.filter !== 'all' || !!state.group || chips.length > 0
  const patchAdvanced = (p: Partial<Record<AdvKey, string | undefined>>) => onChange({ adv: patchAdv(state.adv, p), offset: 0 })
  const clearAdvanced = () => onChange({ adv: {}, offset: 0 })

  const groupOptions = [
    { value: 'none', label: '未分组（默认）' },
    ...(groups.data ?? []).map((g) => ({ value: g.id, label: groupOptionLabel(g) })),
  ]

  const tableFooter = (
    <div className={listCss.foot}>
      <span>共 {total.toLocaleString('en-US')} 位</span>
      <Pager
        inline
        jump
        total={total}
        limit={state.limit}
        offset={state.offset}
        onChange={(offset) => onChange({ offset })}
        sizes={USERS_PAGE_SIZES}
        onLimitChange={(limit) => onChange({ limit, offset: offsetAfterLimitChange(state.offset, limit) })}
      />
    </div>
  )

  return (
    <>
      <PageCount value={users.data?.total ?? null} />
      {picked.size > 0 ? (
        <BulkBar count={picked.size} onClear={() => setPicked(new Set())}>
          {(['disable', 'enable', 'group', 'delete'] as const).map((k) => (
            <BulkAction key={k} onClick={() => setBulk(k)} disabled={bulkPlan(pickedRows, k).todo.length === 0}>
              {BULK_BAR_LABEL[k]}
            </BulkAction>
          ))}
        </BulkBar>
      ) : (
      <Toolbar
        end={
          <>
          <Button
            variant="secondary"
            size="sm"
            disabled={bulkLinkQuery(state) === null}
            title={bulkLinkQuery(state) === null ? '批量运营不含已注销的账号' : '把当前筛选带到批量运营页，对这些人导出、群发或封禁'}
            onClick={openBulk}
          >
            批量运营
          </Button>
          <Select
            size="sm"
            aria-label="排序"
            options={SORT_OPTIONS}
            value={sortOption(state.sort)}
            fieldClassName={listCss.sortSelect}
            onChange={(e) => {
              const next = sortFromOption(e.target.value)
              if (next) onChange({ sort: next, offset: 0 })
            }}
          />
          </>
        }
      >
        <div className={listCss.search}>
          <SearchBox value={state.q} onChange={(q) => onChange({ q, offset: 0 })} />
        </div>
        <Select
          size="sm"
          aria-label="账号状态"
          emptyOption="全部状态"
          options={statusSelectOptions}
          value={state.filter === 'all' ? '' : state.filter}
          fieldClassName={listCss.filterSelect}
          onChange={(e) => {
            const v = e.target.value
            onChange({ filter: v === '' || !isStatusFilter(v) ? 'all' : v, offset: 0 })
          }}
        />
        <Select
          size="sm"
          aria-label="用户组"
          emptyOption="全部用户组"
          options={groupOptions}
          value={state.group}
          fieldClassName={listCss.filterSelect}
          onChange={(e) => onChange({ group: e.target.value, offset: 0 })}
        />
        <Button
          variant="secondary"
          size="sm"
          aria-expanded={panelOpen}
          aria-controls="users-advanced-filter"
          onClick={() => setPanelOpen((v) => !v)}
        >
          更多筛选
          <CountBadge count={chips.length} aria-label={`已选 ${chips.length} 项`} />
        </Button>
      </Toolbar>
      )}
      {panelOpen && (
        <div id="users-advanced-filter">
          <AdvancedFilterPanel adv={state.adv} onPatch={patchAdvanced} onClear={clearAdvanced} />
        </div>
      )}
      {!panelOpen && (
        <AdvancedChips chips={chips} onRemove={(c) => patchAdvanced(Object.fromEntries(c.keys.map((k) => [k, undefined])))} onClear={clearAdvanced} />
      )}
      {refusal ? (
        <Empty bare title="这样查不了" description={refusal} />
      ) : (
        <QueryView
          query={users}
          rows={8}
          isEmpty={(d) => d.users.length === 0}
          empty={
            <Empty
              bare
              icon={hasFilter ? undefined : <EmptyArt module="users" />}
              title={hasFilter ? '没有符合条件的用户' : '还没有用户'}
              description={hasFilter ? '换个关键词或筛选条件再看看。' : '用户在用户端注册后会出现在这里。'}
            />
          }
        >
          {(d) => (
            <Table
              boxed
              label="用户列表"
              overflowVisible
              fixedLayout
              selection={{ selected: picked, onChange: (next) => setPicked(next as Set<string>) }}
              columns={userColumns(now, runRowAction)}
              rows={d.users}
              rowKey={(u) => u.id}
              onRowClick={(u) => openUser(u.id)}
              footer={tableFooter}
            />
          )}
        </QueryView>
      )}
      <RowActionHost target={rowTarget} onClose={() => setRowTarget(null)} />
      {statusConfirm}
      <BulkDialog kind={bulk} rows={pickedRows} onClose={() => setBulk(null)} onDone={() => { setPicked(new Set()); void invalidate() }} />
    </>
  )
}

const BULK_BAR_LABEL: Readonly<Record<BulkKind, string>> = { disable: '停用', enable: '启用', group: '调整用户组', delete: '注销' }

export function userColumns(now: Date, run: (u: UserRow, key: RowActionKey) => void): TableColumn<UserRow>[] {
  return [
    {
      key: 'user',
      header: '用户',
      // 12-06 做减法：每格一行。邮箱后只在账号不是「正常」时接状态（停用、封禁、已过期、待验证），
      // 「正常」不再每行写一遍（原来单独一列）；短 ID 挪进悬停提示（按 ID 搜照样能搜到，详情页头有 ID 与复制）
      render: (u) => {
        const v = listStatusView(u)
        return (
          <div className={listCss.whoText}>
            <span className={listCss.nameLine} title={`${userLabel(u)} · ID ${shortId(u.id)}`}>
              <span className={listCss.name}>{userLabel(u)}</span>
              {v.label !== '正常' && (
                <StatusDot tone={dotTone(v.tone)}>{v.label}</StatusDot>
              )}
              {u.admin_note && u.admin_note.trim() !== '' && (
                <span className={listCss.note} title={u.admin_note}>
                  {u.admin_note}
                </span>
              )}
            </span>
            {/* 手机上套餐列隐藏，套餐与到期并进这一格（样稿 m-only） */}
            <span className={`${listCss.small} m-only`}>
              {u.current_subscription
                ? `${u.current_subscription.plan_name}${u.current_subscription.is_trial ? '（试用）' : ''} · ${subExpiryView(u.current_subscription, now).text}`
                : '无套餐'}
            </span>
          </div>
        )
      },
    },
    {
      key: 'plan',
      hideOnMobile: true,
      header: '套餐',
      width: '200px',
      // 套餐名与到期并成一行（原来两行），到期是灰字
      render: (u) => {
        const s = u.current_subscription
        if (!s) return <span className={listCss.muted}>无套餐</span>
        const exp = subExpiryView(s, now)
        return (
          <span className={listCss.oneLine} title={`${s.plan_name} · ${exp.text}`}>
            {s.plan_name}
            {s.is_trial && (
              <Tag tone="outline" className={listCss.trial}>
                试用
              </Tag>
            )}
            <span className={listCss.muted}> · {exp.text}</span>
          </span>
        )
      },
    },
    {
      key: 'traffic',
      hideOnMobile: true,
      header: '本期流量',
      width: '136px',
      // 只留文字，快用完的标黄 / 标红（原来文字下面还有一条进度条，行高翻倍）
      render: (u) => {
        const s = u.current_subscription
        if (!s) return <span className={listCss.muted}>—</span>
        const t = trafficView(s.traffic.limit, s.traffic.consumed)
        const toneClass = t.tone === 'danger' ? listCss.toneDanger : t.tone === 'warn' ? listCss.toneWarn : undefined
        return <span className={`${listCss.trafficText} ${toneClass ?? ''}`} title={`已用 ${t.percent}%`}>{t.text}</span>
      },
    },
    {
      key: 'balance',
      hideOnMobile: true,
      header: '余额',
      width: '88px',
      align: 'right',
      mono: true,
      render: (u) => <span className={u.balance === 0 ? listCss.muted : undefined}>{formatMoney(u.balance)}</span>,
    },
    {
      key: 'devices',
      hideOnMobile: true,
      hideBelow: 'tight',
      header: '设备',
      width: '64px',
      align: 'right',
      mono: true,
      render: (u) => {
        const s = u.current_subscription
        if (!s) return <span className={listCss.muted}>—</span>
        const d = deviceView(s.online_devices, s.device_limit)
        const toneClass = d.tone === 'danger' ? listCss.toneDanger : d.tone === 'warn' ? listCss.toneWarn : undefined
        return <span className={toneClass}>{d.text}</span>
      },
    },
    {
      key: 'group',
      hideOnMobile: true,
      header: '用户组',
      width: '84px',
      // 默认组不写（每行都是「默认」等于没说），只写分了组的
      render: (u) => (u.group_name ? <span className={listCss.oneLine} title={u.group_name}>{u.group_name}</span> : null),
    },
    {
      key: 'invite',
      hideOnMobile: true,
      hideBelow: 'narrow',
      header: '邀请',
      width: '150px',
      render: (u) => (
        <div className={listCss.stack}>
          {u.referrer ? (
            <span className={listCss.ref} title={`邀请人：${u.referrer.email}`}>
              {u.referrer.email}
            </span>
          ) : (
            <span className={listCss.muted}>—</span>
          )}
          {u.invitee_count > 0 && <span className={listCss.small}>邀请了 {u.invitee_count} 人</span>}
        </div>
      ),
    },
    {
      key: 'seen',
      hideOnMobile: true,
      header: '最近登录',
      width: '88px',
      align: 'right',
      // 注册时间挪进悬停提示（原来是第二行）
      render: (u) => (
        <span className={listCss.muted} title={`注册于 ${formatDateTime(u.created_at)}`}>
          {u.last_login_at ? relativeTime(u.last_login_at, now) : '从未登录'}
        </span>
      ),
    },
    {
      key: 'actions',
      header: '',
      width: '84px',
      align: 'right',
      render: (u) => <RowActs user={u} run={run} />,
    },
  ]
}

/**
 * 行末（2026-11-10 第三批）：「停用 / 启用」文字动作 + 「⋯」菜单；点它们不进详情（点击与按键都拦在这一格里）。
 * 停用先弹长按确认，启用点了就做、Toast 带「撤销」；已注销只剩菜单。12-06 删了「详情」：点整行就是进详情，菜单里也有「查看与编辑」。
 */
function RowActs({ user, run }: { user: UserRow; run: (u: UserRow, key: RowActionKey) => void }) {
  const label = userLabel(user)
  const toggle: { key: RowActionKey; label: string } | null =
    user.status === 'active' ? { key: 'disable', label: '停用' } : user.status === 'suspended' || user.status === 'banned' ? { key: 'enable', label: '启用' } : null
  return (
    <span className={listCss.rowActs} onClick={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()}>
      {toggle && (
        <button type="button" className={listCss.rowLink} aria-label={`${toggle.label} ${label}`} onClick={() => run(user, toggle.key)}>
          {toggle.label}
        </button>
      )}
      <ActionMenu
        label={`${label}的操作`}
        triggerLabel={`${label}的操作`}
        triggerClassName={listCss.menuTrigger}
        trigger={<span aria-hidden="true">⋯</span>}
        align="end"
        actions={rowActions({ status: user.status, hasSub: user.current_subscription !== null })}
        run={(key) => run(user, key)}
      />
    </span>
  )
}
