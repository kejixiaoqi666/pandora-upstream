import { useCallback } from 'react'
import { useNow } from '../../kit'
import { href, navigate, useHashLocation } from '../../../core/router'
import type { AdminScreenProps } from '../index'
import { BulkTab } from './BulkTab'
import { GroupsTab } from './GroupsTab'
import { bulkLinkQuery, DEFAULT_SORT, isStatusFilter, parsePageSize, parseSort, USERS_PAGE } from './model'
import { RegistrationCard } from '../system/ChannelsTab'
import { SignupGrowth } from './SignupGrowth'
import { SignupSecurity } from './SignupSecurity'
import { isDetailTab, type DetailTab } from './detail'
import { UserDetail } from './UserDetail'
import { UserList, type ListState } from './UserList'
import { advQuery, parseAdv } from './userFilter'

export default function Users({ tab, rest }: AdminScreenProps) {
  const now = useNow()
  const location = useHashLocation()
  if (tab === 'groups') return <GroupsTab />
  // 注册与邀请（11-10 从「营销」挪来）：注册模式与邮箱验证（12-06 从「设置 › 通知渠道」按任务挪来，仍读写 v1/settings/mail）、注册方式与试用邀请、注册防护（人机验证、邮箱后缀、注册 IP 限额）
  if (tab === 'signup') {
    return (
      <>
        <RegistrationCard />
        <SignupGrowth />
        <SignupSecurity />
      </>
    )
  }
  // 带着列表筛选打开的批量运营：地址变了（前进后退、再从列表跳一次）就整页重挂，筛选重新取初始值
  if (tab === 'bulk') return <BulkTab key={location.query.toString()} now={now} query={location.query} />
  return <ListTab rest={rest} now={now} />
}

function ListTab({ rest, now }: { rest: string[]; now: Date }) {
  const location = useHashLocation()
  const f = location.query.get('f')
  const limit = parsePageSize(location.query.get('n'))
  // 偏移落在页的起点：手改地址改出的零头偏移按所在页算，页码与「第几条」才对得上
  const rawOffset = Math.max(0, Number.parseInt(location.query.get('o') ?? '', 10) || 0)
  const state: ListState = {
    filter: isStatusFilter(f) ? f : 'all',
    group: location.query.get('g') ?? '',
    q: location.query.get('q') ?? '',
    offset: Math.floor(rawOffset / limit) * limit,
    limit,
    adv: parseAdv(location.query),
    sort: parseSort(location.query.get('s'), location.query.get('so')),
  }
  const advKey = JSON.stringify(state.adv)
  const selected = rest[0] ?? null
  const detailTab: DetailTab = isDetailTab(rest[1]) ? rest[1] : 'profile'

  // 查询串：默认值不写进地址
  const query = useCallback(
    (s: ListState) => ({
      f: s.filter === 'all' ? undefined : s.filter,
      g: s.group || undefined,
      q: s.q || undefined,
      o: s.offset || undefined,
      n: s.limit === USERS_PAGE ? undefined : s.limit,
      s: s.sort.key === DEFAULT_SORT.key ? undefined : s.sort.key,
      so: s.sort.dir === DEFAULT_SORT.dir ? undefined : s.sort.dir,
      ...advQuery(s.adv),
    }),
    [],
  )
  const path = (id: string | null, t?: DetailTab) => (id ? `/users/list/${encodeURIComponent(id)}${t && t !== 'profile' ? `/${t}` : ''}` : '/users/list')

  const onChange = useCallback(
    (next: Partial<ListState>) => navigate('/users/list', { replace: true, query: query({ ...state, ...next }) }),
    // eslint-disable-next-line react-hooks/exhaustive-deps -- state 由地址派生，按其原始值比较
    [state.filter, state.group, state.q, state.offset, state.limit, state.sort.key, state.sort.dir, advKey, query],
  )

  if (selected) {
    return (
      <UserDetail
        id={selected}
        tab={detailTab}
        onTab={(t) => navigate(path(selected, t), { replace: true, query: query(state) })}
        backHref={href('/users/list', query(state))}
        now={now}
      />
    )
  }

  return (
    <UserList
      state={state}
      onChange={onChange}
      openUser={(id, t) => navigate(path(id, t), { query: query(state) })}
      openBulk={() => {
        const q = bulkLinkQuery(state)
        if (q) navigate('/users/bulk', { query: q })
      }}
      now={now}
    />
  )
}

