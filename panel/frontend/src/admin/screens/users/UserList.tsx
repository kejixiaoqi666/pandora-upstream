import { PlusSignIcon } from '@hugeicons-pro/core-stroke-rounded'
import { useMemo, useState } from 'react'
import { isApiError } from '../../../core/api-error'
import { formatCount, formatDateTime, formatFullTime, formatRelativeTime } from '../../../core/format'
import { navigate } from '../../../core/router'
import { ActiveFilters, BulkAction, BulkBar, EmptyArt, FilterButton, PageActions, PageCount, Status } from '../../kit'
import {
  Button,
  Empty,
  EmptyValue,
  FilterTabs,
  Money,
  offsetAfterLimitChange,
  Pager,
  QueryView,
  SearchField,
  Select,
  Table,
  Toolbar,
  type TableColumn,
} from '../../../ui'
import { useInvalidateUsers, usePlanOptions, useUserGroups, useUsers, type UserRow } from './queries'
import type { DetailTab } from './detail'
import { dotTone, listStatusView } from './detail'
import {
  deviceView,
  quotaTraffic,
  listParams,
  shortId,
  sortFromOption,
  SORT_OPTIONS,
  sortOption,
  STATUS_FILTERS,
  subExpiryView,
  userLabel,
  USERS_PAGE_SIZES,
  type StatusFilter,
  type UserSort,
} from './logic'
import { groupOptionLabel } from './groups'
import { bulkPlan, isDialogAction, isStatusAction, rowActions, STATUS_ACTIONS, type BulkKind, type RowActionKey } from './row-actions'
import { AdvancedFilterDrawer } from './AdvancedFilter'
import { CreateUserDialog } from './CreateUserDialog'
import { useSetStatus } from './status-action'
import { BulkDialog, RowActionHost, type RowTarget } from './UserActions'
import { ActionMenu } from './UserMore'
import { advChips, patchAdv, type AdvKey, type AdvState } from './user-filter'
import listCss from './List.module.css'

export interface ListState {
  filter: StatusFilter
  group: string
  q: string
  offset: number
  /** 每页条数，取值见 USERS_PAGE_SIZES */
  limit: number
  /** 高级筛选（身份、订阅与余额条件），键见 user-filter.ts */
  adv: AdvState
  sort: UserSort
}

export function UserList({
  state,
  onChange,
  openUser,
  now,
}: {
  state: ListState
  onChange: (next: Partial<ListState>) => void
  openUser: (id: string, tab?: DetailTab) => void
  now: Date
}) {
  const users = useUsers(listParams(state.filter, state.group, state.q, state.adv, state.offset, state.limit, state.sort))
  const invalidate = useInvalidateUsers()
  const plans = usePlanOptions()
  // 排序超出后端能处理的人数（422 fields.sort）：错误信封的总述不说原因，把字段里的话直接写出来
  const refusal = isApiError(users.error) && users.error.status === 422 ? (users.error.fields.sort ?? users.error.fields.filter) : undefined
  const [filterOpen, setFilterOpen] = useState(false)
  const [picked, setPicked] = useState<ReadonlySet<string>>(new Set())
  const [rowTarget, setRowTarget] = useState<RowTarget | null>(null)
  const [bulk, setBulk] = useState<BulkKind | null>(null)
  const [creating, setCreating] = useState(false)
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

  const patchAdvanced = (p: Partial<Record<AdvKey, string | undefined>>) => onChange({ adv: patchAdv(state.adv, p), offset: 0 })
  const clearAdvanced = () => onChange({ adv: {}, group: '', offset: 0 })

  const groupOptions = [
    { value: 'none', label: '未分组（默认）' },
    ...(groups.data ?? []).map((g) => ({ value: g.id, label: groupOptionLabel(g) })),
  ]
  // 已选条件：用户组（收在筛选抽屉里）排第一，其余是抽屉里的身份类条件；组名没回来先写「指定用户组」
  const groupLabel = state.group === 'none' ? '未分组' : groups.data?.find((g) => g.id === state.group)?.name
  const active = [
    ...(state.group ? [{ key: 'group', label: `用户组 ${groupLabel ?? '指定用户组'}`, onClear: () => onChange({ group: '', offset: 0 }) }] : []),
    ...advChips(state.adv, (id) => plans.data?.find((p) => p.id === id)?.name).map((c) => ({
      key: c.id,
      label: c.label,
      onClear: () => patchAdvanced(Object.fromEntries(c.keys.map((k) => [k, undefined]))),
    })),
  ]
  const hasFilter = !!state.q || state.filter !== 'all' || active.length > 0

  const tableFooter = (
    <div className={listCss.foot}>
      <span>共 {formatCount(total)} 位</span>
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
      <PageActions>
        <Button variant="primary" icon={PlusSignIcon} onClick={() => setCreating(true)}>
          新建用户
        </Button>
      </PageActions>
      <CreateUserDialog
        open={creating}
        onClose={() => setCreating(false)}
        onCreated={(id) => {
          setCreating(false)
          openUser(id)
        }}
      />
      {picked.size > 0 && (
        <BulkBar count={picked.size} onClear={() => setPicked(new Set())}>
          {(['disable', 'enable', 'group', 'delete'] as const).map((k) => (
            <BulkAction key={k} primary={k === 'group'} onClick={() => setBulk(k)} disabled={bulkPlan(pickedRows, k).todo.length === 0}>
              {BULK_BAR_LABEL[k]}
            </BulkAction>
          ))}
        </BulkBar>
      )}
      <div className={listCss.page}>
        <Toolbar
          end={
            <Select
              aria-label="排序"
              options={SORT_OPTIONS}
              value={sortOption(state.sort)}
              fieldClassName={listCss.sortSelect}
              onChange={(e) => {
                const next = sortFromOption(e.target.value)
                if (next) onChange({ sort: next, offset: 0 })
              }}
            />
          }
        >
          {/* 与节点、套餐、订单页同一种排法（12-25）：搜索、状态页签、「筛选」按钮，右端是排序；用户组收进筛选抽屉 */}
          <SearchField aria-label="搜索用户" placeholder="邮箱、用户 ID 或订阅令牌" delay={300} value={state.q} onChange={(q) => onChange({ q, offset: 0 })} />
          <FilterTabs<StatusFilter>
            label="账号状态"
            items={STATUS_FILTERS.map(([value, label]) => ({ value, label }))}
            value={state.filter}
            onChange={(filter) => onChange({ filter, offset: 0 })}
          />
          <FilterButton count={active.length} onClick={() => setFilterOpen(true)} />
        </Toolbar>
        <ActiveFilters items={active} onClear={clearAdvanced} />
        {refusal ? (
          <Empty bare title="这样查不了" description={refusal} />
        ) : (
          <QueryView
            query={users}
            rows={8}
            shape="table"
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
      </div>
      <AdvancedFilterDrawer
        open={filterOpen}
        onClose={() => setFilterOpen(false)}
        adv={state.adv}
        total={users.isFetching ? null : (users.data?.total ?? null)}
        onPatch={patchAdvanced}
        onClear={clearAdvanced}
        group={{ value: state.group, options: groupOptions, onChange: (group) => onChange({ group, offset: 0 }) }}
      />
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
        const exp = u.current_subscription && subExpiryView(u.current_subscription, now)
        return (
          <div className={listCss.whoText}>
            <span className={listCss.nameLine} title={`${userLabel(u)} · ID ${shortId(u.id)}`}>
              <span className={listCss.name}>{userLabel(u)}</span>
              {v.label !== '正常' && (
                <Status tone={dotTone(v.tone)}>{v.label}</Status>
              )}
              {/* 12-06：用户组不再单占一列（大多数人在默认组，整列是空的），分了组的接在邮箱后，弱化文字 */}
              {u.group_name && (
                <span className={listCss.note} title={`用户组：${u.group_name}`}>
                  {u.group_name}
                </span>
              )}
              {u.admin_note && u.admin_note.trim() !== '' && (
                <span className={listCss.note} title={u.admin_note}>
                  {u.admin_note}
                </span>
              )}
            </span>
            {/* 手机上套餐列隐藏，套餐与到期并进这一格（样稿 m-only） */}
            <span className={`${listCss.small} m-only`}>
              {exp && u.current_subscription ? (
                <>
                  {u.current_subscription.plan_name}
                  {u.current_subscription.is_trial && '（试用）'} · <span className={exp.tone === 'warn' ? listCss.toneWarn : undefined}>{exp.text}</span>
                </>
              ) : (
                '无套餐'
              )}
            </span>
          </div>
        )
      },
    },
    {
      key: 'plan',
      hideOnMobile: true,
      header: '套餐',
      width: '216px',
      // 套餐名与到期并成一行；放不下时省略套餐名，到期总看得见。7 天内到期标黄；已过期的状态在邮箱后面，这里不再标一次
      render: (u) => {
        const s = u.current_subscription
        if (!s) return <span className={listCss.muted}>无套餐</span>
        const exp = subExpiryView(s, now)
        return (
          <span className={listCss.planLine} title={`${s.plan_name} · ${s.is_trial ? '试用 · ' : ''}${exp.text}`}>
            <span className={listCss.planName}>{s.plan_name}</span>
            <span className={listCss.muted}>
              {s.is_trial && ' · 试用'} · <span className={exp.tone === 'warn' ? listCss.toneWarn : undefined}>{exp.text}</span>
            </span>
          </span>
        )
      },
    },
    {
      key: 'traffic',
      hideOnMobile: true,
      header: '本期流量',
      width: '160px',
      // 只留文字，快用完的标黄 / 标红（原来文字下面还有一条进度条，行高翻倍）
      render: (u) => {
        const s = u.current_subscription
        if (!s) return <EmptyValue />
        const t = quotaTraffic(s.traffic)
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
      render: (u) => <Money minor={u.balance} className={u.balance === 0 ? listCss.muted : undefined} />,
    },
    {
      key: 'devices',
      hideOnMobile: true,
      hideBelow: 'tight',
      header: '设备',
      width: '64px',
      align: 'right',
      render: (u) => {
        const s = u.current_subscription
        if (!s) return <EmptyValue />
        const d = deviceView(s.online_devices, s.device_limit)
        const toneClass = d.tone === 'danger' ? listCss.toneDanger : d.tone === 'warn' ? listCss.toneWarn : ''
        return <span className={`num ${toneClass}`}>{d.text}</span>
      },
    },
    {
      key: 'invite',
      hideOnMobile: true,
      hideBelow: 'narrow',
      header: '邀请',
      width: '150px',
      // 一行：邀请人在前，名下邀请人数在后；两样都没有写「—」
      render: (u) => {
        const invited = u.invitee_count > 0 ? `邀请了 ${u.invitee_count} 人` : ''
        const text = [u.referrer?.email, invited].filter(Boolean).join(' · ')
        return (
          <span className={listCss.ref} title={[u.referrer && `邀请人：${u.referrer.email}`, invited].filter(Boolean).join(' · ') || undefined}>
            {text || <EmptyValue />}
          </span>
        )
      },
    },
    {
      key: 'seen',
      hideOnMobile: true,
      header: '最近登录',
      width: '96px',
      align: 'right',
      // 注册时间挪进悬停提示（原来是第二行）
      render: (u) => (
        <span className={listCss.seen} title={`${u.last_login_at ? `登录于 ${formatFullTime(u.last_login_at)}\n` : ''}注册于 ${formatDateTime(u.created_at)}`}>
          {u.last_login_at ? formatRelativeTime(u.last_login_at, now) : '从未登录'}
        </span>
      ),
    },
    {
      key: 'actions',
      header: '',
      width: '48px',
      align: 'right',
      render: (u) => <RowActs user={u} run={run} />,
    },
  ]
}

/**
 * 行末只有「⋯」菜单；点它不进详情（点击与按键都拦在这一格里）。12-06 xiaobai：停用 / 启用不常驻在行上，收进菜单一级
 * （停用、封禁红字，先弹长按确认；启用点了就做、Toast 带「撤销」）。点整行就是进详情，菜单里也有「查看与编辑」。
 */
function RowActs({ user, run }: { user: UserRow; run: (u: UserRow, key: RowActionKey) => void }) {
  const label = userLabel(user)
  return (
    <span className={listCss.rowActs} onClick={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()}>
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
