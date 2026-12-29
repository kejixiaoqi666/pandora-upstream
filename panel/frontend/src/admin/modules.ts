export type ModuleKey =
  | 'dash'
  | 'users'
  | 'billing'
  | 'plans'
  | 'marketing'
  | 'reseller'
  | 'tickets'
  | 'content'
  | 'nodes'
  | 'servers'
  | 'subscription'
  | 'payment'
  | 'system'
  | 'security'

interface ModuleDef {
  title: string
  group: string
  /** 全幅：铺满窗口、无页边距，外框不画页头和页签栏（页面自己画栏头）。只有工单 */
  fullBleed?: true
  /** 页面自己画页头（问候语 + 帮助），外框不画标题行；页签栏照画（仪表盘没有页签）。只有仪表盘 */
  ownHead?: true
  /** [标签值, 标签名]；第一项为默认标签 */
  tabs?: ReadonlyArray<readonly [string, string]>
}

// ---------------------------------------------------------------------------
// 后台不分权限：登录了就是管理员，侧栏、⌘K、页签栏列出全部模块与页签。
// 11-10 起照 Xboard「按对象」一级平铺（用户：后台乱、不知道去哪点）：侧栏分组 11-25 起照 Xboard 官方管理端的四块（用户 / 订阅 / 节点 / 系统管理，公告与知识库、支付归系统管理；我们独有的「分销」归订阅管理），
// 「安全」单独放侧栏底部（NAV_FOOT）；每个模块的页签 ≤ 4 个（设置例外）；安全中心 4 页，页内分段 ≤ 4、待处理 5（SUBPAGES），专业分析在「高级」折叠（ADVANCED_PANES）。
// 服务器、订阅下发、支付三个模块只是登记与分发（screens/<模块>/index.tsx），页面组件仍在 nodes / billing / marketing 目录里。旧地址见 LEGACY_TABS。
// ---------------------------------------------------------------------------
export const MODULES: Readonly<Record<ModuleKey, ModuleDef>> = {
  dash: { title: '仪表盘', group: '工作台', ownHead: true },
  users: {
    title: '用户',
    group: '用户管理',
    tabs: [
      ['list', '用户列表'],
      ['groups', '用户组'],
      ['signup', '注册与邀请'],
      ['bulk', '批量运营'],
    ],
  },
  billing: {
    title: '订单',
    group: '订阅管理',
    tabs: [
      ['orders', '订单'],
      ['nodes', '独立节点'],
      ['arrears', '待处理到账'],
      ['adjust', '收入调整'],
    ],
  },
  plans: { title: '套餐', group: '订阅管理' },
  marketing: {
    title: '优惠与礼品卡',
    group: '订阅管理',
    tabs: [
      ['coupons', '优惠券'],
      ['gifts', '礼品卡'],
    ],
  },
  reseller: {
    title: '分销',
    group: '订阅管理',
    tabs: [
      ['applications', '申请审核'],
      ['resellers', '分销商'],
      ['settings', '分销设置'],
    ],
  },
  tickets: { title: '工单', group: '用户管理', fullBleed: true },
  content: {
    title: '公告与知识库',
    group: '系统管理',
    tabs: [
      ['announce', '公告'],
      ['kb', '知识库'],
    ],
  },
  nodes: {
    title: '节点',
    group: '节点管理',
    tabs: [
      ['nodes', '节点'],
      ['pools', '权限组'],
      ['routing', '路由'],
      ['chain', '链式组'],
    ],
  },
  servers: { title: '服务器', group: '节点管理' },
  // 12-06 按设置页的做法分页签：原来 8 张卡叠成一页 4115px（滑不到底），按要改的事分四组，卡片一张不少
  subscription: {
    title: '订阅下发',
    group: '节点管理',
    tabs: [
      ['delivery', '下发设置'],
      ['templates', '模板与域名'],
      ['cover', '节点地址'],
      ['import', '导入页'],
    ],
  },
  payment: {
    title: '支付',
    group: '系统管理',
    tabs: [
      ['providers', '支付渠道'],
      ['withdraw', '提现'],
      ['review', '佣金复核'],
      ['rules', '佣金规则'],
    ],
  },
  system: {
    title: '设置',
    group: '系统管理',
    tabs: [
      ['site', '站点'],
      ['theme', '主题与插槽'],
      ['notify', '通知渠道'],
      ['templates', '邮件模板'],
      ['hooks', 'Webhook'],
      ['switches', '降级开关'],
      ['retention', '数据保留'],
      ['ai', 'AI 运维'],
      ['setup', '上线清单'],
    ],
  },
  security: {
    title: '安全',
    group: '安全',
    // 11-10 第五批：18 个面收成 4 页（见 SUBPAGES 与 ADVANCED_PANES）
    tabs: [
      ['todo', '待处理'],
      ['protect', '防御'],
      ['lists', '名单'],
      ['logs', '日志'],
      ['intel', 'IP 情报'],
    ],
  },
}

/**
 * 侧栏导航分组：第一组无标题；非 null 的组标题与组内模块的 group 相同（测试核对）。
 */
export const NAV_GROUPS: ReadonlyArray<readonly [string | null, readonly ModuleKey[]]> = [
  [null, ['dash']],
  ['用户管理', ['users', 'tickets']],
  ['订阅管理', ['plans', 'billing', 'marketing', 'reseller']],
  ['节点管理', ['nodes', 'servers', 'subscription']],
  ['系统管理', ['payment', 'content', 'system']],
]

/** 侧栏底部单列的模块（在账户区上方，不在分组里）：安全。徽标只在有待处理时出现 */
export const NAV_FOOT: readonly ModuleKey[] = ['security']

/**
 * 挪过位置的页签：旧地址（书签、收藏、邮件里的链接）自动改写到新位置，后面的路径段与查询串原样保留。
 * 键 = 旧「模块/页签」或旧「模块/页签/子页」（三段的先匹配），值 = 新「模块[/页签[/子页]]」。
 */
const LEGACY_TABS: Readonly<Record<string, string>> = {
  // 11-10 按对象平铺
  'setup/': 'system/setup',
  'nodes/servers': 'servers',
  'nodes/subscription': 'subscription',
  'billing/providers': 'payment/providers',
  // 12-24 佣金与提现拆成三个页签；11-10 之前它先后在 marketing 与 billing 下
  'payment/commission': 'payment/review',
  'payment/commission/review': 'payment/review',
  'payment/commission/withdraw': 'payment/withdraw',
  'payment/commission/settings': 'payment/rules',
  'billing/commission': 'payment/review',
  'billing/commission/review': 'payment/review',
  'billing/commission/withdraw': 'payment/withdraw',
  'billing/commission/settings': 'payment/rules',
  'marketing/commission': 'payment/review',
  'marketing/commission/review': 'payment/review',
  'marketing/commission/withdraw': 'payment/withdraw',
  'marketing/commission/settings': 'payment/rules',
  'marketing/signup': 'users/signup',
  'marketing/protect': 'users/signup',
  'security/signup': 'users/signup',
  'content/theme': 'system/theme',
  // 11-07 防御中心并入安全中心；11-10 第五批安全中心收成 4 页，旧子页地址直接写到新位置
  'defense/': 'security/protect',
  'defense/sub': 'security/protect/sub',
  'defense/site': 'security/protect/site',
  'defense/behavior': 'security/todo/behavior',
  'defense/cases': 'security/todo/cases',
  'defense/trace': 'security/todo/trace',
  'defense/lists': 'security/lists/lists',
  'defense/geo': 'security/lists/geo',
  'defense/probes': 'security/lists/probes',
  'defense/guardset': 'security/protect/settings',
  'defense/overview': 'security/protect/node',
  'defense/settings': 'security/protect/node',
  'defense/rules': 'security/lists/rules',
  'defense/exempt': 'security/lists/exempt',
  'security/trace': 'security/logs/ranking',
  'security/access': 'security/logs/access',
  'security/audit': 'security/logs/audit',
  'security/switches': 'system/switches',
  // 11-10 第五批：6 页签 18 子页 → 4 页签
  'security/risk': 'security/todo',
  // 12-24 告警从日志挪到待处理
  'security/logs/alerts': 'security/todo/alerts',
  'security/risk/ranking': 'security/logs/ranking',
  'security/sources': 'security/lists',
  'security/nodeguard': 'security/protect/node',
  'security/nodeguard/overview': 'security/protect/node',
  'security/nodeguard/settings': 'security/protect/node',
  'security/nodeguard/rules': 'security/lists/rules',
  'security/nodeguard/exempt': 'security/lists/exempt',
  'security/settings': 'security/protect/settings',
  'security/settings/guard': 'security/protect/settings',
  'security/settings/switches': 'system/switches',
}

/**
 * 页签里的分段子页：键是「模块:页签」，值是 [子页值, 名称]，第一项为默认子页；地址里放在页签之后（#/security/todo/cases）。
 * 11-10 第五批：安全中心 4 页，每页的分段 ≤ 4（待处理 5 段：12-24 告警挪进来），专业分析放 ADVANCED_PANES 的折叠里。
 */
export const SUBPAGES: Readonly<Record<string, ReadonlyArray<readonly [string, string]>>> = {
  'security:todo': [
    ['behavior', '行为判定'],
    ['alerts', '告警'],
    ['cases', '案件'],
    ['risk', '风控'],
    ['trace', '溯源'],
  ],
  'security:protect': [
    ['sub', '订阅'],
    ['site', '网站'],
    ['node', '节点'],
    ['settings', '设置'],
  ],
  'security:lists': [
    ['lists', '名单'],
    ['rules', '节点规则'],
    ['exempt', '节点豁免'],
  ],
  'security:logs': [
    ['access', '访问日志'],
    ['audit', '审计日志'],
    ['history', '网关历史'],
  ],
}

/**
 * 页签底部「高级」折叠里的专业分析面（键同 SUBPAGES）：不在分段里，地址 #/security/lists/geo 打开时折叠展开、分段仍显示默认子页。
 */
export const ADVANCED_PANES: Readonly<Record<string, ReadonlyArray<readonly [string, string]>>> = {
  'security:lists': [
    ['geo', 'IP 归属'],
    ['probes', '探测路径'],
  ],
  'security:logs': [
    ['ranking', '来源排行'],
    ['audit-rules', '规则审计'],
  ],
}

/** 当前页签的子页：地址里第一个路径段认得就用它，否则取默认子页；这个页签没有子页时为 null */
export function subPageOf(module: ModuleKey, tab: string | null, rest: readonly string[]): string | null {
  const subs = tab ? SUBPAGES[`${module}:${tab}`] : undefined
  if (!subs) return null
  return subs.find(([k]) => k === rest[0])?.[0] ?? subs[0]![0]
}

/** 地址指向「高级」折叠里的哪个面；不是就 null */
export function advancedPaneOf(module: ModuleKey, tab: string | null, rest: readonly string[]): string | null {
  const panes = tab ? ADVANCED_PANES[`${module}:${tab}`] : undefined
  return panes?.find(([k]) => k === rest[0])?.[0] ?? null
}

/**
 * 「打开某一条」的详情页登记：键是「模块:页签」，没有页签的模块用模块名。
 * rest 非空即详情。只登记这几处——别的页签把 rest 当筛选范围用（如路由页的 rest 是路由组），不能写成「任何 rest 非空」。
 */
const DETAIL_ROUTES: ReadonlySet<string> = new Set(['users:list', 'billing:orders', 'billing:nodes', 'nodes:nodes', 'servers', 'plans'])

export function isDetailRoute(module: ModuleKey, tab: string | null, rest: readonly string[]): boolean {
  return rest.length > 0 && DETAIL_ROUTES.has(tab ? `${module}:${tab}` : module)
}

/** 全幅模块（见 ModuleDef.fullBleed） */
export const isFullBleed = (module: ModuleKey): boolean => MODULES[module].fullBleed === true

/** 页面自己画页头的模块（见 ModuleDef.ownHead） */
export const hasOwnHead = (module: ModuleKey): boolean => MODULES[module].ownHead === true

// ⌘K 里的深链：[模块, 页签, 能在这一页做的事, 子页（可选）]，
// 名称按后端真实能力（换发订阅链接而不是「更换订阅地址」）
const PALETTE_EXTRAS: ReadonlyArray<readonly [ModuleKey, string | null, string, string?]> = [
  ['users', 'list', '重置密码 / 调整余额 / 换发订阅链接'],
  ['users', 'bulk', '批量生成用户 / 群发邮件 / 导出'],
  ['users', 'signup', '注册试用 / 邀请码上限 / 人机验证 / 邮箱后缀'],
  ['plans', null, '新建套餐 / 价格 / 线路 / 版本'],
  ['billing', 'orders', '人工开单 / 标记已支付'],
  ['billing', 'adjust', '收入调整登记与冲销'],
  ['payment', 'withdraw', '提现审核 / 打款'],
  ['nodes', 'nodes', 'REALITY 密钥 / 吊销身份'],
  ['servers', null, '安装命令 / 安装令牌'],
  ['subscription', 'delivery', '信息节点 / 协议前缀 / 拉取上限 / 分流规则'],
  ['subscription', 'templates', '订阅模板 / 订阅域名'],
  ['subscription', 'cover', '伪装域名 / 替换映射 / DoH 密钥'],
  ['system', 'templates', '实发测试信'],
  ['security', 'todo', '共享 IP 聚类', 'risk'],
  // 开关改叫法时这一行跟着改
  ['system', 'switches', '暂停注册 / 暂停下单 / 后台只读'],
  ['security', 'logs', 'IP 访问排行 / 订阅更新排行 / 账号综合排行 / 分流规则审计'],
]

// ⌘K 的「设置项」候选：[模块, 页签, 显示名, 搜索别名, 跳过去要高亮的锚, 页签之后的子页（可选）]。
// 选中后跳到那一页并带 ?focus=<锚>，外框（focus-param.ts）滚到页面里 data-focus=<锚> 的那一块并描边。
// 对比实验测的 6 个设置项全在这里能搜到；注册类设置按任务归到「用户 › 注册与邀请」。
export const PALETTE_SETTINGS: ReadonlyArray<readonly [ModuleKey, string | null, string, string, string, string?]> = [
  ['system', 'notify', '发信（SMTP）', 'smtp 邮件 发信 发件 邮件服务器 邮件通道 smtp 服务器 发信服务器', 'mail'],
  ['system', 'notify', 'Telegram 机器人通知', 'telegram tg 机器人 群通知 告警 bot', 'telegram'],
  ['users', 'signup', '注册模式与邮箱验证', '邮箱验证 注册验证 验证邮箱 注册时验证邮箱 开放注册 注册模式 要不要验证邮箱', 'registration'],
  ['users', 'signup', '人机验证（验证码）', '人机验证 验证码 captcha 滑块 hcaptcha turnstile', 'captcha'],
  ['users', 'signup', '注册邮箱后缀白名单', '邮箱后缀 后缀白名单 允许的邮箱 gmail 别名 注册邮箱域名', 'email_suffix'],
  ['users', 'signup', '注册 IP 与邀请码限制', '注册 ip 限额 邀请码 邀请码上限 注册限制 ip 限制', 'signup_limit'],
  ['payment', 'rules', '佣金比例与提现方式', '佣金 佣金比例 分销比例 提现方式 返利比例', 'commission'],
  ['system', 'site', '订阅域名（域名分工）', '订阅域名 订阅地址 下发域名 面板域名 host 域名 域名分工', 'domains'],
  ['system', 'retention', '数据保留期', '数据保留 日志保留 保留期 清理周期 保留天数', 'retention'],
  ['system', 'site', '站点名与时区', '站点名 站点名称 时区 首页 下载页 品牌名', 'site'],
  ['system', 'theme', '主题与品牌色', '主题 外观 品牌色 配色 插槽', 'theme'],
  ['security', 'protect', '全局设备数策略', '设备策略 设备数 设备上限 宽容值 识别窗口', 'device-policy', 'settings'],
  ['system', 'hooks', 'Webhook 回调', 'webhook 回调 钩子 插件钩子 事件推送', 'hooks'],
  ['system', 'ai', 'AI 运维令牌（MCP）', 'ai mcp 令牌 token claude cursor 智能体 自动运维 接口', 'ai'],
]

const isModule = (value: string): value is ModuleKey => Object.prototype.hasOwnProperty.call(MODULES, value)

interface AdminRoute {
  module: ModuleKey
  tab: string | null
  /** 模块（与标签）之后剩下的路径段，已 URI 解码，交给页面自己解释（如 #/users/list/<用户 id>） */
  rest: string[]
  /** 地址不规范（未知模块、未知标签、缺标签、空段），外框应 replace 成 canonical */
  canonical: string
}

/** 模块的规范地址：给的标签不认得或没给时取第一个标签。 */
export function modulePath(module: ModuleKey, tab?: string | null): string {
  const tabs = MODULES[module].tabs
  if (!tabs) return `/${module}`
  const chosen = tabs.find(([k]) => k === tab)?.[0] ?? tabs[0]![0]
  return `/${module}/${chosen}`
}

function decodeSegments(segments: string[]): string[] | null {
  try {
    return segments.map((s) => decodeURIComponent(s))
  } catch {
    return null
  }
}

/**
 * #/users/list/abc → { module: 'users', tab: 'list', rest: ['abc'] }。
 * 规范化只作用于模块与标签：未知模块落到仪表盘，缺标签补默认标签，
 * 未知标签连同其后的段一起丢掉（那些段是相对于一个不存在的标签的）；
 * 合法地址后面的 rest 原样保留，只去掉空段并重新编码。
 */
export function resolveRoute(path: string): AdminRoute {
  if (path === '/nodes/products') return { module: 'plans', tab: null, rest: [], canonical: '/plans' }
  let [, head = '', ...tail] = path.split('/')
  // 先试「模块/页签/子页」三段（子页挪到了别的页签），再试「模块/页签」两段
  const moved3 = tail.length >= 2 ? LEGACY_TABS[`${head}/${tail[0]}/${tail[1]}`] : undefined
  const moved = moved3 ?? LEGACY_TABS[`${head}/${tail[0] ?? ''}`]
  if (moved) {
    const [newHead = '', ...newTail] = moved.split('/')
    head = newHead
    tail = [...newTail, ...tail.slice(moved3 ? 2 : 1)]
  }
  if (!isModule(head)) return { module: 'dash', tab: null, rest: [], canonical: '/dash' }
  const module = head
  const tabs = MODULES[module].tabs
  let tab: string | null = null
  let restRaw = tail
  if (tabs) {
    const [want = '', ...after] = tail
    if (tabs.some(([k]) => k === want)) {
      tab = want
      restRaw = after
    } else {
      tab = tabs[0]![0]
      restRaw = []
    }
  }
  const rest = decodeSegments(restRaw.filter((s) => s !== '')) ?? []
  const base = tab ? `/${module}/${tab}` : `/${module}`
  const canonical = [base, ...rest.map((s) => encodeURIComponent(s))].join('/')
  return { module, tab, rest, canonical }
}

export interface PaletteItem {
  key: string
  /** 左侧小标签：「模块」或「页面」；后续实体搜索加「用户」「订单」「节点」 */
  kind: string
  title: string
  /** 右侧灰字：模块所属分组，或深链能做的事 */
  sub: string
  /** 标题用等宽字（邮箱、订单号、节点名这类实体） */
  mono?: boolean
  module: ModuleKey
  tab: string | null
  /** 设置项候选：跳到页后要定位并高亮的那一项的锚（外框 focus-param.ts 处理 ?focus=） */
  focus?: string
  /** 页签之后的路径段（目前没有设置项用到） */
  rest?: string
}

/** 选中候选后要去的地址与查询串（定位锚） */
export const palettePath = (item: PaletteItem): string => `${modulePath(item.module, item.tab)}${item.rest ? `/${item.rest}` : ''}`

export function paletteQuery(item: PaletteItem): { query: Record<string, string> } | undefined {
  return item.focus ? { query: { focus: item.focus } } : undefined
}

export interface PaletteGroup {
  label: string
  items: PaletteItem[]
}

const PAGE_LIMIT = 8

/** 比对用的文字：不分大小写，去掉空白与「›」「/」，「防御设置」才对得上「安全 › 防御 › 设置」 */
const paletteText = (value: string): string => value.toLowerCase().replace(/[\s›/]+/g, '')

/** 一个页签下能直接打开的子页：分段子页加「高级」折叠里的面 */
const subPagesOf = (module: ModuleKey, tab: string): ReadonlyArray<readonly [string, string]> => [
  ...(SUBPAGES[`${module}:${tab}`] ?? []),
  ...(ADVANCED_PANES[`${module}:${tab}`] ?? []),
]

/** 「模块 › 页签 › 子页」，没有的那一段不写 */
function pageTitle(module: ModuleKey, tab: string | null, sub?: string): string {
  const def = MODULES[module]
  const tabTitle = tab ? def.tabs?.find(([k]) => k === tab)?.[1] : undefined
  const subTitle = tab && sub ? subPagesOf(module, tab).find(([k]) => k === sub)?.[1] : undefined
  return [def.title, tabTitle, subTitle].filter(Boolean).join(' › ')
}

/**
 * ⌘K 候选，按组给出（设计稿：空查询只有「快速跳转」一组，列全部模块；
 * 有查询时「页面」一组列匹配的模块、「模块 › 页签」与深链）。
 * 实体搜索（用户 / 订单 / 节点）由调用方追加分组，不在这里。
 */
export function paletteGroups(query: string): PaletteGroup[] {
  const modules: PaletteItem[] = (Object.entries(MODULES) as [ModuleKey, ModuleDef][]).map(([key, def]) => ({
    key,
    kind: '模块',
    title: def.title,
    sub: def.group,
    module: key,
    tab: null,
  }))
  const q = paletteText(query)
  if (!q) return [{ label: '快速跳转', items: modules }]

  const pages: PaletteItem[] = [...modules]
  for (const [key, def] of Object.entries(MODULES) as [ModuleKey, ModuleDef][]) {
    def.tabs?.forEach(([tab, title]) => pages.push({ key: `${key}/${tab}`, kind: '页面', title: `${def.title} › ${title}`, sub: def.group, module: key, tab }))
  }
  PALETTE_EXTRAS.forEach(([module, tab, sub, rest]) => {
    pages.push({ key: `x:${sub}`, kind: '页面', title: pageTitle(module, tab, rest), sub, module, tab, rest })
  })
  // 页签里的分段子页与「高级」折叠里的面排在页签后面：同名时先给页签
  for (const [key, def] of Object.entries(MODULES) as [ModuleKey, ModuleDef][]) {
    def.tabs?.forEach(([tab]) =>
      subPagesOf(key, tab).forEach(([sub]) => pages.push({ key: `${key}/${tab}/${sub}`, kind: '页面', title: pageTitle(key, tab, sub), sub: def.group, module: key, tab, rest: sub })),
    )
  }
  // 深链与页签、子页可能是同一页：都命中时只留排在前面的那条，免得一页列两次
  const seen = new Set<string>()
  const hits = pages
    .filter((item) => paletteText(`${item.title} ${item.sub}`).includes(q))
    .filter((item) => {
      const target = `${item.module}/${item.tab ?? ''}/${item.rest ?? ''}`
      if (seen.has(target)) return false
      seen.add(target)
      return true
    })
    .slice(0, PAGE_LIMIT)

  // 设置项：按显示名或别名匹配，跳过去带上 focus 锚（对比实验第 5 条：⌘K 要能搜设置项并定位）
  const settings: PaletteItem[] = PALETTE_SETTINGS.filter(([, , title, aliases]) => paletteText(`${title} ${aliases}`).includes(q)).map(
    ([module, tab, title, , focus, rest]) => ({ key: `s:${focus}`, kind: '设置项', title, sub: pageTitle(module, tab, rest), module, tab, focus, rest }),
  ).slice(0, PAGE_LIMIT)

  const groups: PaletteGroup[] = []
  if (hits.length) groups.push({ label: '页面', items: hits })
  if (settings.length) groups.push({ label: '设置项', items: settings })
  return groups
}
