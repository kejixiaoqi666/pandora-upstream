import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join } from 'node:path'
import { QueryClient } from '@tanstack/react-query'
import { describe, expect, it } from 'vitest'
import { ApiError } from '../core/api-error'
import { classifyFailure, conflictText, handleFailure } from './actions'
import { createIntentKey } from '../core/intent'
import { passwordStrength } from './ChangePasswordDialog'
import { ADVANCED_PANES, advancedPaneOf, hasOwnHead, isDetailRoute, isFullBleed, MODULES, modulePath, NAV_FOOT, NAV_GROUPS, PALETTE_SETTINGS, paletteGroups, palettePath, paletteQuery, resolveRoute, SUBPAGES, subPageOf } from './modules'
import { documentSiteName } from '../core/site-name'
import { invalidateWithTasks, navBadges, offlineNodeNames, tabBadges, TASKS_QUERY_KEY, taskCount, tasksSchema } from './tasks'

describe('documentSiteName', () => {
  it('reads the server-written application-name meta and falls back to Pandora', () => {
    const doc = (content: string | null) => ({ querySelector: () => (content === null ? null : { getAttribute: () => content }) }) as unknown as Pick<Document, 'querySelector'>
    expect(documentSiteName(doc(' 夜海加速 '))).toBe('夜海加速')
    expect(documentSiteName(doc('   '))).toBe('Pandora')
    expect(documentSiteName(doc(null))).toBe('Pandora')
  })
})

describe('resolveRoute', () => {
  it('keeps valid module/tab paths', () => {
    expect(resolveRoute('/users/groups')).toEqual({ module: 'users', tab: 'groups', rest: [], canonical: '/users/groups' })
    expect(resolveRoute('/tickets')).toEqual({ module: 'tickets', tab: null, rest: [], canonical: '/tickets' })
  })

  it('falls back to the first tab and sends unknown paths to the dashboard', () => {
    expect(resolveRoute('/users').canonical).toBe('/users/list')
    expect(resolveRoute('/users/nope').canonical).toBe('/users/list')
    expect(resolveRoute('/').canonical).toBe('/dash')
    expect(resolveRoute('/toString').canonical).toBe('/dash')
    expect(resolveRoute('/a/b/c')).toEqual({ module: 'dash', tab: null, rest: [], canonical: '/dash' })
  })

  it('hands the segments after module and tab to the page as rest', () => {
    expect(resolveRoute('/users/list/0b6c-uuid')).toEqual({ module: 'users', tab: 'list', rest: ['0b6c-uuid'], canonical: '/users/list/0b6c-uuid' })
    expect(resolveRoute('/tickets/TK20260923-ABCDEFGH')).toEqual({ module: 'tickets', tab: null, rest: ['TK20260923-ABCDEFGH'], canonical: '/tickets/TK20260923-ABCDEFGH' })
    expect(resolveRoute('/servers/abc/edit').rest).toEqual(['abc', 'edit'])
  })

  it('decodes rest, re-encodes it in the canonical path and drops empty segments', () => {
    const route = resolveRoute('/content/kb/%E5%B8%AE%E5%8A%A9%2Fa')
    expect(route.rest).toEqual(['帮助/a'])
    expect(route.canonical).toBe('/content/kb/%E5%B8%AE%E5%8A%A9%2Fa')
    expect(resolveRoute('/users/list//abc').canonical).toBe('/users/list/abc')
    expect(resolveRoute('/users/list/%E0%A4%A')).toEqual({ module: 'users', tab: 'list', rest: [], canonical: '/users/list' })
  })

  it('drops the rest that follows an unknown tab', () => {
    expect(resolveRoute('/users/nope/abc')).toEqual({ module: 'users', tab: 'list', rest: [], canonical: '/users/list' })
  })

  it('treats inherited object keys as unknown tabs', () => {
    expect(resolveRoute('/marketing/toString').canonical).toBe('/marketing/coupons')
  })

  it('旧地址自动改写到挪过位置的页签，后面的路径段保留', () => {
    expect(resolveRoute('/marketing/commission/review')).toEqual({ module: 'payment', tab: 'review', rest: [], canonical: '/payment/review' })
    expect(resolveRoute('/marketing/commission').canonical).toBe('/payment/review')
    expect(resolveRoute('/payment/commission').canonical).toBe('/payment/review')
    expect(resolveRoute('/payment/commission/withdraw').canonical).toBe('/payment/withdraw')
    expect(resolveRoute('/payment/commission/settings').canonical).toBe('/payment/rules')
    expect(resolveRoute('/billing/commission/withdraw').canonical).toBe('/payment/withdraw')
    expect(resolveRoute('/billing/providers').canonical).toBe('/payment/providers')
    expect(resolveRoute('/security/signup').canonical).toBe('/users/signup')
    expect(resolveRoute('/marketing/protect').canonical).toBe('/users/signup')
    expect(resolveRoute('/marketing/signup').canonical).toBe('/users/signup')
    expect(resolveRoute('/content/theme').canonical).toBe('/system/theme')
    // 没挪的页签不受影响
    expect(resolveRoute('/marketing/coupons/c1').canonical).toBe('/marketing/coupons/c1')
    expect(resolveRoute('/security/todo').canonical).toBe('/security/todo')
  })

  it('11-10 按对象平铺：服务器、订阅下发、上线清单的旧地址改写到新模块与页签', () => {
    expect(resolveRoute('/nodes/servers')).toEqual({ module: 'servers', tab: null, rest: [], canonical: '/servers' })
    expect(resolveRoute('/nodes/servers/s1')).toEqual({ module: 'servers', tab: null, rest: ['s1'], canonical: '/servers/s1' })
    expect(resolveRoute('/nodes/subscription').canonical).toBe('/subscription/delivery')
    expect(resolveRoute('/setup').canonical).toBe('/system/setup')
    // 节点模块默认落在节点页签
    expect(resolveRoute('/nodes').canonical).toBe('/nodes/nodes')
    expect(modulePath('nodes')).toBe('/nodes/nodes')
    expect(modulePath('servers')).toBe('/servers')
    expect(modulePath('payment')).toBe('/payment/providers')
    expect(modulePath('system', 'setup')).toBe('/system/setup')
  })

  it('防御中心、安全与运维、11-07 的 6 页签旧地址都改写到 11-10 安全中心的 4 页', () => {
    expect(resolveRoute('/defense').canonical).toBe('/security/protect')
    expect(resolveRoute('/defense/behavior').canonical).toBe('/security/todo/behavior')
    expect(resolveRoute('/defense/guardset').canonical).toBe('/security/protect/settings')
    expect(resolveRoute('/defense/exempt').canonical).toBe('/security/lists/exempt')
    expect(resolveRoute('/security/access').canonical).toBe('/security/logs/access')
    expect(resolveRoute('/security/audit').canonical).toBe('/security/logs/audit')
    expect(resolveRoute('/security/trace').canonical).toBe('/security/logs/ranking')
    expect(resolveRoute('/security/switches').canonical).toBe('/system/switches')
    // 11-07 的页签与子页：两段键改页签、三段键把子页挪到别的页签，查询串之外的后续段保留
    expect(resolveRoute('/security/risk').canonical).toBe('/security/todo')
    expect(resolveRoute('/security/risk/behavior').canonical).toBe('/security/todo/behavior')
    expect(resolveRoute('/security/risk/risk').canonical).toBe('/security/todo/risk')
    expect(resolveRoute('/security/risk/ranking').canonical).toBe('/security/logs/ranking')
    expect(resolveRoute('/security/sources/geo').canonical).toBe('/security/lists/geo')
    expect(resolveRoute('/security/nodeguard').canonical).toBe('/security/protect/node')
    expect(resolveRoute('/security/nodeguard/rules').canonical).toBe('/security/lists/rules')
    expect(resolveRoute('/security/nodeguard/exempt/x').canonical).toBe('/security/lists/exempt/x')
    expect(resolveRoute('/security/settings/switches').canonical).toBe('/system/switches')
    // 12-24 告警从日志挪到待处理
    expect(resolveRoute('/security/logs/alerts').canonical).toBe('/security/todo/alerts')
    // 新地址不再被改写，子页留在 rest 里
    expect(resolveRoute('/security/todo/cases')).toEqual({ module: 'security', tab: 'todo', rest: ['cases'], canonical: '/security/todo/cases' })
    // 每条旧地址都落在真实的页签与分段（或「高级」面）上
    for (const target of [
      '/defense/sub', '/defense/site', '/defense/behavior', '/defense/cases', '/defense/trace', '/defense/lists', '/defense/geo',
      '/defense/probes', '/defense/guardset', '/defense/overview', '/defense/settings', '/defense/rules', '/defense/exempt',
      '/security/trace', '/security/access', '/security/audit',
      '/security/protect/sub', '/security/protect/site', '/security/risk/risk', '/security/risk/behavior', '/security/risk/cases', '/security/risk/trace',
      '/security/risk/ranking', '/security/sources/lists', '/security/sources/geo', '/security/sources/probes', '/security/nodeguard/overview',
      '/security/nodeguard/settings', '/security/nodeguard/rules', '/security/nodeguard/exempt', '/security/logs/access', '/security/logs/audit',
      '/security/settings/guard',
    ]) {
      const route = resolveRoute(target)
      expect(route.module, target).toBe('security')
      const pane = advancedPaneOf(route.module, route.tab, route.rest) ?? subPageOf(route.module, route.tab, route.rest)
      expect(pane, target).toBe(route.rest[0])
      const inSubs = SUBPAGES[`security:${route.tab}`]!.some(([k]) => k === pane)
      const inAdvanced = (ADVANCED_PANES[`security:${route.tab}`] ?? []).some(([k]) => k === pane)
      expect(inSubs || inAdvanced, target).toBe(true)
    }
  })

  it('安全中心 5 个页签（IP 情报是单页、没有分段），其余每页分段 ≤ 4（待处理 5）、都登记在 SUBPAGES；高级面不在分段里', () => {
    expect(MODULES.security.tabs!.map(([k]) => k)).toEqual(['todo', 'protect', 'lists', 'logs', 'intel'])
    expect(SUBPAGES['security:intel']).toBeUndefined()
    for (const [tab] of MODULES.security.tabs!) {
      if (tab === 'intel') continue
      const subs = SUBPAGES[`security:${tab}`]!
      expect(subs.length, tab).toBeGreaterThan(0)
      expect(subs.length, tab).toBeLessThanOrEqual(tab === 'todo' ? 5 : 4)
      for (const [k] of ADVANCED_PANES[`security:${tab}`] ?? []) expect(subs.some(([s]) => s === k), `${tab}/${k}`).toBe(false)
    }
    expect(subPageOf('security', 'todo', [])).toBe('behavior')
    expect(subPageOf('security', 'todo', ['nope'])).toBe('behavior')
    // 地址指向高级面时分段仍是默认子页
    expect(subPageOf('security', 'logs', ['ranking'])).toBe('access')
    expect(advancedPaneOf('security', 'logs', ['ranking'])).toBe('ranking')
    expect(advancedPaneOf('security', 'logs', ['audit'])).toBeNull()
    expect(subPageOf('users', 'list', [])).toBeNull()
  })

  it('设置先是站点，上线清单是最后一个页签，模块默认落在站点', () => {
    expect(MODULES.system.tabs!.map(([k]) => k)).toEqual(['site', 'theme', 'notify', 'templates', 'hooks', 'switches', 'retention', 'ai', 'setup'])
    expect(modulePath('system')).toBe('/system/site')
  })

  it('节点模块只剩 节点 / 权限组 / 路由；服务器与订阅下发是独立模块', () => {
    expect(MODULES.nodes.tabs!.map(([k]) => k)).toEqual(['nodes', 'pools', 'routing', 'chain'])
    expect(MODULES.servers.tabs).toBeUndefined()
    expect(MODULES.subscription.tabs!.map(([k]) => k)).toEqual(['delivery', 'templates', 'cover', 'import'])
    expect(MODULES.payment.tabs!.map(([k]) => k)).toEqual(['providers', 'withdraw', 'review', 'rules'])
    expect(MODULES.users.tabs!.map(([k]) => k)).toEqual(['list', 'groups', 'signup', 'bulk'])
  })

  it('modulePath builds canonical links and falls back to the first tab', () => {
    expect(modulePath('billing')).toBe('/billing/orders')
    expect(modulePath('billing', 'arrears')).toBe('/billing/arrears')
    expect(modulePath('billing', 'nope')).toBe('/billing/orders')
    expect(modulePath('dash', 'x')).toBe('/dash')
  })
})

describe('isDetailRoute', () => {
  it('详情页：rest 非空且在登记表里', () => {
    expect(isDetailRoute('users', 'list', ['u1'])).toBe(true)
    expect(isDetailRoute('billing', 'orders', ['PD1'])).toBe(true)
    expect(isDetailRoute('nodes', 'nodes', ['n1'])).toBe(true)
    expect(isDetailRoute('servers', null, ['s1'])).toBe(true)
    expect(isDetailRoute('plans', null, ['p1'])).toBe(true)
    expect(isDetailRoute('plans', null, ['p1', 'prices'])).toBe(true)
  })

  it('列表或筛选：rest 为空或不在登记表', () => {
    expect(isDetailRoute('users', 'list', [])).toBe(false)
    expect(isDetailRoute('nodes', 'routing', ['g1'])).toBe(false)
    expect(isDetailRoute('content', 'kb', ['a'])).toBe(false)
    expect(isDetailRoute('tickets', null, ['TK1'])).toBe(false)
    expect(isDetailRoute('users', 'groups', ['g'])).toBe(false)
  })
})

describe('nav groups', () => {
  it('NAV_GROUPS 加 NAV_FOOT 覆盖全部模块各一次，且分组标题与 MODULES.group 一致', () => {
    const keys = [...NAV_GROUPS.flatMap(([, mods]) => mods), ...NAV_FOOT]
    expect(new Set(keys)).toEqual(new Set(Object.keys(MODULES) as typeof keys))
    expect(keys.length).toBe(Object.keys(MODULES).length)
    expect(NAV_GROUPS[0]![0]).toBe(null)
    for (const [title, mods] of NAV_GROUPS) {
      if (title === null) continue
      for (const k of mods) expect(MODULES[k].group).toBe(title)
    }
    // 11-25：侧栏照 Xboard 官方管理端分四块共 13 项，安全在底部单列；分组里每个模块页签 ≤ 4（设置例外）
    expect(NAV_GROUPS.map(([t, mods]) => [t, mods.length])).toEqual([[null, 1], ['用户管理', 2], ['订阅管理', 4], ['节点管理', 3], ['系统管理', 3]])
    expect(NAV_FOOT).toEqual(['security'])
    for (const [, mods] of NAV_GROUPS) for (const k of mods) if (k !== 'system') expect(MODULES[k].tabs?.length ?? 0, k).toBeLessThanOrEqual(4)
  })

  it('全幅仅工单', () => {
    expect(isFullBleed('tickets')).toBe(true)
    expect(isFullBleed('users')).toBe(false)
  })

  it('自画页头仅仪表盘', () => {
    const own = (Object.keys(MODULES) as (keyof typeof MODULES)[]).filter(hasOwnHead)
    expect(own).toEqual(['dash'])
  })
})

describe('paletteGroups', () => {
  const flat = (q: string) => paletteGroups(q).flatMap((g) => g.items)

  it('lists every module under 快速跳转 when the query is empty', () => {
    const groups = paletteGroups('')
    expect(groups.map((g) => g.label)).toEqual(['快速跳转'])
    expect(groups[0]!.items.map((i) => i.module)).toEqual(Object.keys(MODULES))
    expect(groups[0]!.items.every((i) => i.kind === '模块' && i.tab === null)).toBe(true)
  })

  it('lists 模块 › 页签 and deep links under 页面 when there is a query', () => {
    expect(paletteGroups('礼品').map((g) => g.label)).toEqual(['页面'])
    // 模块名就带「礼品卡」，所以模块与两个页签都命中；礼品卡页签在其中
    expect(flat('礼品卡').every((i) => i.module === 'marketing')).toBe(true)
    expect(flat('礼品卡').map((i) => [i.tab, i.title])).toContainEqual(['gifts', '优惠与礼品卡 › 礼品卡'])
    expect(flat('reality').map((i) => [i.module, i.tab, i.title])).toEqual([['nodes', 'nodes', '节点 › 节点']])
    expect(flat('安装令牌').map((i) => [i.module, i.tab])).toEqual([['servers', null]])
    expect(flat('设备策略').map((i) => [i.module, i.tab, i.rest])).toEqual([['security', 'protect', 'settings']])
    expect(paletteGroups('完全不存在')).toEqual([])
  })

  it('同一页只列一次：页签与深链都命中时留页签那条', () => {
    // 12-28 录屏：搜「用户」时「用户 › 用户列表」「用户 › 批量运营」各出现两次
    const users = flat('用户').map((i) => `${i.module}/${i.tab}/${i.rest ?? ''}`)
    expect(users).toEqual([...new Set(users)])
    expect(flat('用户').filter((i) => i.module === 'users' && i.tab === 'list')).toMatchObject([{ sub: '用户管理' }])
    // 只有深链命中时照样给出深链，副标题是能做的事
    expect(flat('重置密码')).toMatchObject([{ module: 'users', tab: 'list', sub: '重置密码 / 调整余额 / 换发订阅链接' }])
    // 模块本身与不带页签的深链（套餐）是同一页
    expect(flat('套餐').filter((i) => i.module === 'plans' && i.tab === null)).toHaveLength(1)
  })

  it('每个设置项的定位锚都在页面里有对应的 data-focus 块（?focus= 深链，外框 focus-param.ts）', () => {
    // 锚落在页面元素的 data-focus，或带 focus 属性的行组件上；锚改名或块被删时这里报红
    const screens = new URL('./screens/', import.meta.url).pathname
    const walk = (dir: string): string[] =>
      readdirSync(dir).flatMap((n) => {
        const p = join(dir, n)
        return statSync(p).isDirectory() ? walk(p) : n.endsWith('.tsx') && !n.endsWith('.test.tsx') ? [readFileSync(p, 'utf8')] : []
      })
    const source = walk(screens).join('\n')
    const anchors = PALETTE_SETTINGS.map(([, , , , focus]) => focus)
    expect(anchors.length).toBeGreaterThanOrEqual(12)
    expect(anchors.filter((a) => !new RegExp(`\\b(data-)?focus="${a}"`).test(source))).toEqual([])
  })

  it('能搜到设置项并带上定位锚（对比实验第 5 条、P2）', () => {
    // 改前基线：这几个词一条都搜不到；现在落在「设置项」组，带 module/tab/focus
    const smtp = paletteGroups('SMTP')
    expect(smtp.map((g) => g.label)).toContain('设置项')
    expect(flat('SMTP').map((i) => [i.module, i.tab, i.focus])).toContainEqual(['system', 'notify', 'mail'])
    expect(flat('发信').map((i) => [i.module, i.tab, i.focus])).toContainEqual(['system', 'notify', 'mail'])
    // 注册类设置按任务归到「用户 › 注册与邀请」
    expect(flat('邮箱验证').map((i) => [i.module, i.tab, i.focus])).toContainEqual(['users', 'signup', 'registration'])
    expect(flat('数据保留').map((i) => [i.module, i.tab, i.focus])).toContainEqual(['system', 'retention', 'retention'])
    expect(flat('佣金比例').map((i) => [i.module, i.tab, i.focus])).toContainEqual(['payment', 'rules', 'commission'])
    // 每个设置项候选都带 focus 锚，kind 是「设置项」
    expect(flat('SMTP').filter((i) => i.kind === '设置项').every((i) => typeof i.focus === 'string' && i.focus.length > 0)).toBe(true)
  })

  it('reaches every module and tab (the admin console has no per-page permissions)', () => {
    for (const [key, def] of Object.entries(MODULES)) {
      const pages: Array<readonly [string | null, string]> = def.tabs ? def.tabs.map(([tab, title]) => [tab, `${def.title} › ${title}`] as const) : [[null, def.title]]
      for (const [tab, title] of pages) expect(flat(title).some((i) => i.module === key && i.tab === tab), `${key}/${tab}`).toBe(true)
    }
  })

  it('页签里的分段子页、高级面也搜得到，中间不用打分隔符', () => {
    // 子页与高级面从 SUBPAGES、ADVANCED_PANES 来，选中后带着子页那一段
    expect(flat('告警').map((i) => [i.module, i.tab, i.rest])).toContainEqual(['security', 'todo', 'alerts'])
    expect(flat('IP 归属').map((i) => [i.module, i.tab, i.rest])).toContainEqual(['security', 'lists', 'geo'])
    for (const [key, subs] of [...Object.entries(SUBPAGES), ...Object.entries(ADVANCED_PANES)]) {
      const [module, tab] = key.split(':') as [keyof typeof MODULES, string]
      const tabTitle = MODULES[module].tabs!.find(([k]) => k === tab)![1]
      for (const [sub, title] of subs) expect(flat(`${tabTitle}${title}`).some((i) => i.module === module && i.tab === tab && i.rest === sub), `${key}/${sub}`).toBe(true)
    }
    // 「防御设置」连着打：标题是「安全 › 防御 › 设置」
    expect(flat('防御设置').map((i) => [i.module, i.tab, i.rest])).toEqual([['security', 'protect', 'settings']])
    // 降级开关在「设置」里，按「降级」「暂停」「只读」都能到
    for (const q of ['降级', '暂停', '只读']) expect(flat(q).map((i) => palettePath(i)), q).toContain('/system/switches')
    expect(paletteQuery(flat('告警').find((i) => i.rest === 'alerts')!)).toBeUndefined()
    // 只打分隔符或空白等于没打
    expect(paletteGroups(' › ').map((g) => g.label)).toEqual(['快速跳转'])
  })

  it('drops the tabs the 10-16 redesign removed', () => {
    expect(resolveRoute('/users/resets').canonical).toBe('/users/list')
    expect(resolveRoute('/plans/packs')).toMatchObject({ module: 'plans', tab: null, rest: ['packs'] })
    expect(flat('流量包')).toEqual([])
    expect(flat('挂账')).toEqual([])
  })
})

describe('passwordStrength', () => {
  it('fills one bar per 4 characters, capped at 4', () => {
    expect([0, 3, 4, 11, 12, 16, 40].map((n) => passwordStrength('x'.repeat(n)))).toEqual([0, 0, 1, 2, 3, 4, 4])
  })
})

describe('dashboard/tasks', () => {
  const payload = {
    as_of: '2026-09-24T08:00:00Z',
    items: [
      { kind: 'tickets_open', count: 7, high_priority: 2, oldest_wait_seconds: null },
      { kind: 'withdrawals_pending', count: 3, amount: 128000 },
      { kind: 'notifications_backlog', queued: 214, failed_total: 9, backlog_state: 'backlogged' },
    ],
  }

  it('侧栏与仪表盘共用的严格 schema：未知 kind、缺字段都判为不符约定', () => {
    expect(tasksSchema.safeParse(payload).success).toBe(true)
    expect(tasksSchema.safeParse({ ...payload, items: [{ kind: 'mystery', count: 1 }] }).success).toBe(false)
    expect(tasksSchema.safeParse({ ...payload, items: [{ kind: 'tickets_open', count: 7 }] }).success).toBe(false)
  })

  it('数据巡检条目：每项 code / count / checked_at，旧的 ledger_drift 不再认', () => {
    const integrity = { kind: 'integrity', checks: [{ code: 'ledger_drift', count: 2, checked_at: '2026-10-20T08:00:00Z', failing_since: '2026-10-20T07:30:00Z', acked_at: null }] }
    const nodeCerts = {
      kind: 'node_certs',
      count: 3,
      failing: 1,
      expiring: 2,
      sample: [{ id: 'n1', name: 'JP-TYO-03' }],
    }
    expect(tasksSchema.safeParse({ ...payload, items: [integrity] }).success).toBe(true)
    expect(tasksSchema.safeParse({ ...payload, items: [nodeCerts] }).success).toBe(true)
    expect(tasksSchema.safeParse({ ...payload, items: [{ kind: 'integrity', checks: [] }] }).success).toBe(true)
    expect(tasksSchema.safeParse({ ...payload, items: [{ kind: 'integrity', checks: [{ code: 'ledger_drift', count: -1, checked_at: 'x' }] }] }).success).toBe(false)
    expect(tasksSchema.safeParse({ ...payload, items: [{ kind: 'integrity', checks: [{ code: 'ledger_drift', count: 1 }] }] }).success).toBe(false)
    // 确认字段 Go 恒回（null 不省略），缺了判为不符约定
    expect(tasksSchema.safeParse({ ...payload, items: [{ kind: 'integrity', checks: [{ code: 'ledger_drift', count: 1, checked_at: 'x', failing_since: null }] }] }).success).toBe(false)
    expect(tasksSchema.safeParse({ ...payload, items: [{ kind: 'ledger_drift', count: 0 }] }).success).toBe(false)
  })

  it('徽标取数：条目缺失（无权限）为 0', () => {
    const items = tasksSchema.parse(payload).items
    expect(taskCount(items, 'tickets_open')).toBe(7)
    expect(taskCount(items, 'withdrawals_pending')).toBe(3)
    expect(taskCount(items, 'nodes_offline')).toBe(0)
    expect(taskCount(undefined, 'tickets_open')).toBe(0)
    const withCerts = tasksSchema.parse({
      as_of: '2026-09-24T08:00:00Z',
      items: [
        { kind: 'node_certs', count: 3, failing: 1, expiring: 2, sample: [{ id: 'n1', name: 'JP-TYO-03' }] },
      ],
    }).items
    expect(taskCount(withCerts, 'node_certs')).toBe(3)
  })

  it('navBadges：侧栏徽标映射与为 0 省略', () => {
    const badgeItems = tasksSchema.parse({
      as_of: '2026-09-24T08:00:00Z',
      items: [
        { kind: 'tickets_open', count: 7, high_priority: 0, oldest_wait_seconds: null },
        { kind: 'orders_pending_stale', count: 2, threshold_seconds: 3600 },
        { kind: 'withdrawals_pending', count: 0, amount: 0 },
        { kind: 'nodes_offline', count: 3, sample: [], longest_offline_seconds: null },
      ],
    }).items
    expect(navBadges(badgeItems)).toEqual({
      tickets: { count: 7, label: '待处理工单 7 个', hot: true },
      billing: { count: 2, label: '超时未支付订单 2 个：下单超过 60 分钟还没到账，与「待处理到账」无关' },
      nodes: { count: 3, label: '离线节点 3 个' },
    })
    const withdrawals = tasksSchema.parse({
      as_of: '2026-09-24T08:00:00Z',
      items: [{ kind: 'withdrawals_pending', count: 3, amount: 12000 }],
    }).items
    expect(navBadges(withdrawals)).toEqual({ payment: { count: 3, label: '提现待审核 3 笔' } })
    // 11-10 起订单与支付是两个模块，各自一个徽标，不再合成一个数
    const both = tasksSchema.parse({
      as_of: '2026-09-24T08:00:00Z',
      items: [
        { kind: 'orders_pending_stale', count: 2, threshold_seconds: 3600 },
        { kind: 'withdrawals_pending', count: 3, amount: 12000 },
      ],
    }).items
    expect(navBadges(both).billing?.count).toBe(2)
    expect(navBadges(both).payment?.count).toBe(3)
    // 分销待审申请挂在「分销」上；0 省略
    const apps = tasksSchema.parse({ as_of: '2026-09-24T08:00:00Z', items: [{ kind: 'reseller_applications', count: 2 }] }).items
    expect(navBadges(apps)).toEqual({ reseller: { count: 2, label: '待审核分销申请 2 条' } })
    expect(navBadges(tasksSchema.parse({ as_of: '2026-09-24T08:00:00Z', items: [{ kind: 'reseller_applications', count: 0 }] }).items)).toEqual({})
    expect(navBadges(undefined)).toEqual({})
  })

  it('tabBadges：把侧栏徽标拆回页签，加起来等于侧栏的数，为 0 省略', () => {
    const items = tasksSchema.parse({
      as_of: '2026-09-24T08:00:00Z',
      items: [
        { kind: 'orders_pending_stale', count: 2, threshold_seconds: 3600 },
        { kind: 'withdrawals_pending', count: 3, amount: 12000 },
        { kind: 'nodes_offline', count: 1, sample: [], longest_offline_seconds: null },
        { kind: 'reseller_applications', count: 2 },
      ],
    }).items
    const tabs = tabBadges(items)
    expect(tabs).toEqual({
      'billing:orders': { count: 2, label: '超时未支付订单 2 个：下单超过 60 分钟还没到账' },
      'payment:withdraw': { count: 3, label: '提现待审核 3 笔' },
      'nodes:nodes': { count: 1, label: '离线节点 1 个' },
      'reseller:applications': { count: 2, label: '待审核分销申请 2 条' },
    })
    expect(tabs['reseller:applications']!.count).toBe(navBadges(items).reseller!.count)
    // 页签上的数就是所在模块侧栏徽标的数
    const nav = navBadges(items)
    expect(tabs['billing:orders']!.count).toBe(nav.billing!.count)
    expect(tabs['payment:withdraw']!.count).toBe(nav.payment!.count)
    expect(tabs['nodes:nodes']!.count).toBe(nav.nodes!.count)
    const zero = tasksSchema.parse({ as_of: '2026-09-24T08:00:00Z', items: [{ kind: 'withdrawals_pending', count: 0, amount: 0 }] }).items
    expect(tabBadges(zero)).toEqual({})
    expect(tabBadges(undefined)).toEqual({})
  })

  it('offlineNodeNames：取 nodes_offline 的样例名，缺席为空', () => {
    const items = tasksSchema.parse({
      as_of: '2026-09-24T08:00:00Z',
      items: [{ kind: 'nodes_offline', count: 4, sample: [{ id: 'n1', name: '新加坡 02' }, { id: 'n2', name: '东京 03' }], longest_offline_seconds: 1380 }],
    }).items
    expect(offlineNodeNames(items)).toEqual(['新加坡 02', '东京 03'])
    expect(offlineNodeNames(undefined)).toEqual([])
  })

  it('invalidateWithTasks：模块写成功后待办（侧栏徽标）一起标旧，别的模块不动', async () => {
    const client = new QueryClient()
    client.setQueryData(TASKS_QUERY_KEY, { as_of: 'x', items: [] })
    client.setQueryData(['admin', 'marketing', 'withdrawals'], [])
    client.setQueryData(['admin', 'users'], [])
    await invalidateWithTasks(client, ['admin', 'marketing'])
    expect(client.getQueryState(TASKS_QUERY_KEY)?.isInvalidated).toBe(true)
    expect(client.getQueryState(['admin', 'marketing', 'withdrawals'])?.isInvalidated).toBe(true)
    expect(client.getQueryState(['admin', 'users'])?.isInvalidated).toBe(false)
  })
})

describe('actions', () => {
  it('classifyFailure：有 fields 且能标表单才标；其余 Toast 服务端文案', () => {
    const invalid = new ApiError({ status: 422, code: 'validation_failed', message: '请求参数校验未通过', fields: { body: '内容需在 1–5000 字之间' } })
    const conflict = new ApiError({ status: 409, code: 'conflict', message: '已被他人修改' })
    expect(classifyFailure(invalid, true)).toEqual({ kind: 'fields', fields: { body: '内容需在 1–5000 字之间' } })
    // 没有表单可标：提示里带后端给的原因，不只剩「请求参数校验未通过」
    expect(classifyFailure(invalid, false)).toEqual({ kind: 'toast', message: '内容需在 1–5000 字之间' })
    const two = new ApiError({ status: 422, code: 'validation_failed', message: '请求参数校验未通过', fields: { from: '同一个地址在同一种客户端上只能有一条启用的替换', to: '地址格式不对' } })
    expect(classifyFailure(two, false)).toEqual({ kind: 'toast', message: '同一个地址在同一种客户端上只能有一条启用的替换（另有 1 处要改）' })
    expect(classifyFailure(new ApiError({ status: 422, code: 'validation_failed', message: '请求参数校验未通过' }), false)).toEqual({ kind: 'toast', message: '请求参数校验未通过' })
    expect(classifyFailure(conflict, true)).toEqual({ kind: 'toast', message: '已被他人修改，已载入最新', reload: true })
    // 业务冲突（不是 conflict 码）照旧原话、不重取
    const pending = new ApiError({ status: 409, code: 'order_pending', message: '已有一张待支付的订单' })
    expect(classifyFailure(pending, true)).toEqual({ kind: 'toast', message: '已有一张待支付的订单' })
    expect(classifyFailure(new Error('boom'), true)).toEqual({ kind: 'toast', message: '操作失败，请稍后重试' })
    // 服务端出错带排障编号（request_id 末尾 8 位），4xx 业务结论不带
    const broken = new ApiError({ status: 500, code: 'internal_error', message: '服务器内部错误', requestId: '019a7c3e-1f20-7abc-8def-0123456789ab' })
    expect(classifyFailure(broken, true)).toEqual({ kind: 'toast', message: '服务器内部错误（排障编号 456789ab）' })
  })

  it('conflictText：话尾的「请刷新…」换成「已载入最新」', () => {
    expect(conflictText('数据已被修改，请刷新后重试')).toBe('数据已被修改，已载入最新，请再操作一次')
    expect(conflictText('有用户组不存在（可能刚被删除），刷新后重试')).toBe('有用户组不存在（可能刚被删除），已载入最新，请再操作一次')
    expect(conflictText('商品刚被别人改过，请刷新后再改')).toBe('商品刚被别人改过，已载入最新，请再操作一次')
    // 服务端没让人「刷新后再做」的是再做也没用的：只说已载入最新，不劝再操作
    expect(conflictText('这条佣金不在待复核状态，可能已被处理，请刷新')).toBe('这条佣金不在待复核状态，可能已被处理，已载入最新')
    expect(conflictText('这笔提现已打款，不能再记录')).toBe('这笔提现已打款，不能再记录，已载入最新')
    expect(conflictText('节点已退役，不能修改')).toBe('节点已退役，不能修改，已载入最新')
  })

  // 契约 1.5 与 R85：后端只重放 2xx，4xx 业务拒绝后同 key 会重新执行或回 409
  const failure = (status: number, code: ConstructorParameters<typeof ApiError>[0]['code'], fields?: Record<string, string>) =>
    new ApiError({ status, code, message: `失败 ${status}`, ...(fields ? { fields } : {}) })

  it('handleFailure：传了 intent 时 4xx 丢弃键、其余保留；回调与选项两种写法等价', () => {
    let n = 0
    const intent = createIntentKey(() => `k${++n}`)
    const toasts: string[] = []
    const toast = (m: string) => void toasts.push(m)
    const key = intent.keyFor('pay')

    // 断网与 5xx：Toast，键保留，重试回放同一把
    expect(handleFailure(failure(0, 'network_error'), { intent }, toast)).toBe(false)
    expect(handleFailure(failure(503, 'service_unavailable'), { intent }, toast)).toBe(false)
    expect(intent.keyFor('pay')).toBe(key)
    // 409：Toast，键丢弃，下一次是新键
    expect(handleFailure(failure(409, 'conflict'), { intent }, toast)).toBe(false)
    const next = intent.keyFor('pay')
    expect(next).not.toBe(key)
    // 422 标表单：键同样丢弃
    let marked: Record<string, string> = {}
    expect(handleFailure(failure(422, 'validation_failed', { note: '太短' }), { fields: (f) => (marked = f), intent }, toast)).toBe(true)
    expect(marked).toEqual({ note: '太短' })
    expect(intent.keyFor('pay')).not.toBe(next)
    // 只传回调（无幂等键的写操作）行为不变
    marked = {}
    expect(handleFailure(failure(422, 'validation_failed', { name: '重复' }), (f) => (marked = f), toast)).toBe(true)
    expect(marked).toEqual({ name: '重复' })
    expect(handleFailure(failure(422, 'validation_failed', { name: '重复' }), undefined, toast)).toBe(false)
    // 没有表单可标的 422：提示里是字段原因，不是统一的校验失败话术
    expect(toasts).toEqual(['失败 0', '失败 503', '失败 409，已载入最新', '重复'])
  })
})
