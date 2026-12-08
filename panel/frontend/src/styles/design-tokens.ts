export type TokenGroup = 'neutral' | 'brand' | 'status' | 'overlay' | 'supplement'

export interface ColorToken {
  name: string
  light: string
  dark: string
  group: TokenGroup
  use: string
}

const c = (group: TokenGroup, name: string, light: string, dark: string, use: string): ColorToken => ({
  name,
  light,
  dark,
  group,
  use,
})

// ---------------------------------------------------------------------------
// 颜色：10-16 起默认是用户端样稿 v5 的「森林绿」（另三套配色只记在 dev/prototype/PALETTES.md）。
// 浅色取样稿 :root；样稿没画深色，深色按同一色相自配。两端同一套颜色（D1，11-30）：
// 管理后台不再另有覆盖，品牌色只用在主按钮和选中态。
// --text-3 在 D1 加深了一档（浅 #6a706b → #636864，深 #8a948d → #8d9790），
// 在所有浅底（含 --surface-3、各 -soft）上对比度 ≥ 4.5:1；内置主题的种子由迁移 00188 跟上。
// 12-04 深色按展示稿定稿再调一次：底更深、三层面板拉开、线条与三级文字提亮，--lift 的边线 .04 → .07；
// 文字在各层底上的对比度都不低于改前，内置主题的种子由迁移 00215 跟上。
// ---------------------------------------------------------------------------
export const COLOR_TOKENS: readonly ColorToken[] = [
  c('neutral', '--bg', '#f4f5f2', '#0b0f0d', '页面底色'),
  c('neutral', '--surface', '#fff', '#171d19', '卡片、输入框、表格、菜单'),
  c('neutral', '--surface-2', '#f6f8f6', '#1e2520', '列表行悬停、次级底'),
  c('neutral', '--surface-3', '#eef1ee', '#262e28', '分段控件底、菜单项悬停、中性标签、骨架块'),
  c('neutral', '--border', '#e4e8e5', '#2f3832', '卡片描边、分隔线'),
  c('neutral', '--border-strong', '#d5dcd7', '#3b463e', '输入框和次按钮的描边'),
  c('neutral', '--border-hover', '#b9c3bc', '#46524a', '描边悬停、关闭态开关'),
  c('neutral', '--text', '#141715', '#eef2ee', '正文、标题、Toast 底'),
  c('neutral', '--text-2', '#596059', '#b8c2bb', '辅助说明、未选中导航'),
  c('neutral', '--text-3', '#636864', '#97a39b', '占位符、表头、时间戳、箭头'),

  c('brand', '--brand', '#2c5a3f', '#5cbf83', '两端的主按钮、链接、选中态、焦点框'),
  c('brand', '--brand-hover', '#244c35', '#72cc95', '悬停和按下'),
  c('brand', '--brand-ink', '#1f3d2b', '#a5dcb8', '浅底上的文字、链接悬停'),
  c('brand', '--brand-soft', '#dfe8e1', '#1d3125', '头像、序号圆、主卡光晕、聚焦外圈'),
  c('brand', '--brand-tint', '#f3f7f4', '#141b16', '选中行与套餐卡的浅底'),
  c('brand', '--on-brand', '#fff', '#06120b', '主题色实心底上的字'),
  c('brand', '--brand-deep', '#1f3d2b', '#3f9c66', '主按钮渐变的深端、推荐角标、选中金额格'),
  c('brand', '--brand-line', '#b4c8ba', '#2f4c3a', '主卡与选中项的描边'),
  c('brand', '--brand-mark', '#4cbb72', '#4cbb72', 'Logo 圆点、进度条与强调按钮渐变的亮端'),

  c('status', '--ok', '#1f7a4f', '#6fcf9b', '在线、已支付、已打款、生效中'),
  c('status', '--ok-soft', '#e3f3ea', '#15271e', '成功标签底'),
  c('status', '--ok-line', '#c9f0d8', '#1f3a2b', '成功描边'),
  c('status', '--warn', '#8a5a00', '#f0b35a', '待处理、维护中、7 天内到期、流量 ≥ 80%'),
  c('status', '--warn-soft', '#fbf1dc', '#2c2213', '警告标签底'),
  c('status', '--warn-line', '#f0d9b0', '#4a3a1c', '警告描边'),
  c('status', '--danger', '#a3283a', '#f07a86', '离线、欠费、失败、危险操作、流量 ≥ 95%'),
  c('status', '--danger-soft', '#f9e4e6', '#2c1519', '危险标签底'),
  c('status', '--danger-line', '#eec3c8', '#4d252b', '危险描边'),
  c('status', '--danger-tint', '#fdf3f3', '#221417', '危险区块极浅底'),
  c('status', '--info', '#34507c', '#93b1dc', '处理中、客服已回复、人工确认'),
  c('status', '--info-soft', '#e6ebf3', '#172031', '信息标签底'),
  c('status', '--info-line', '#cdd6e4', '#2a3a52', '信息描边'),

  c('overlay', '--on-ink', '#fff', '#0e1210', '墨色实心底上的字（Toast、批量条）'),
  c('overlay', '--hdr', 'rgba(244,245,242,.9)', 'rgba(14,18,16,.88)', '半透明顶栏'),
  c('overlay', '--scrim', 'rgba(20,40,30,.28)', 'rgba(0,0,0,.55)', '弹窗遮罩'),
  c('overlay', '--shadow', '0 24px 48px -20px rgba(20,40,30,.5)', '0 24px 48px -20px rgba(0,0,0,.7)', '菜单、Toast、弹窗'),
  c('overlay', '--shade', '#14281e', '#000', '半透明分隔线、点阵底纹、阴影的基色（按比例混透明）'),
  c('overlay', '--lift', '0 0 0 1px rgba(20,40,30,.035),0 30px 60px -32px rgba(20,40,30,.22),0 6px 16px -8px rgba(20,40,30,.09)', '0 0 0 1px rgba(255,255,255,.07),0 30px 60px -32px rgba(0,0,0,.7),0 6px 16px -8px rgba(0,0,0,.4)', '用户端卡片的浮起阴影'),

  c('supplement', '--on-danger', '#fff', '#1a0f12', '危险实心按钮上的字'),
  c('supplement', '--toast-ok', '#6fcf9b', '#1f7a4f', 'Toast 成功圆点（反色底）'),
  c('supplement', '--toast-danger', '#f07a86', '#b3263a', 'Toast 错误圆点（反色底）'),
  c('supplement', '--shadow-segment', '0 2px 6px -2px rgba(20,40,30,.25)', '0 2px 6px -2px rgba(0,0,0,.5)', '分段控件选中'),
  c('supplement', '--sidebar', '#151518', '#0a0a0b', '后台侧栏（两种模式下都是深底）'),
  c('supplement', '--sidebar-active', '#26262a', '#1f1f22', '侧栏当前菜单底'),
  c('supplement', '--sidebar-text', '#ecebe7', '#ecebe7', '侧栏字标、当前菜单'),
  c('supplement', '--sidebar-text-2', '#9a988f', '#9a988f', '侧栏未选中菜单'),
  c('supplement', '--sidebar-text-3', '#8a8880', '#8a8880', '侧栏 ADMIN 标记'),
  c('supplement', '--sidebar-brand', '#e46e52', '#e46e52', '侧栏 Logo 点与当前菜单圆点'),
]

// 图表分类色（设计规范第 10 节「图表」，12-06）：只给图表里并列的分类上色，按序号取，第 6 类起与「其他」用 --border-hover。
// 色相避开品牌绿、--warn、--danger，免得读成「能点」或「出问题」；对 --surface 的对比度 ≥ 3（图形要求）。
// 红绿色弱（Machado 2009 的 protan / deutan）下与彼此、与 --danger / --warn 的 CIEDE2000 色差都 ≥ 10：
// 蓝和紫在色弱下会并成一色，所以浅色的紫取深紫、靠明度和蓝分开（守卫：tests/tokens.test.ts「chart colours」）。
// 不进主题（不在 COLOR_TOKENS、后端 DesignTokenKeys 里）：换主题不该让图例对不上。
export const CHART_TOKENS: readonly ColorToken[] = [
  c('supplement', '--chart-1', '#3a6ea5', '#7aa5dc', '图表第 1 类（蓝）'),
  c('supplement', '--chart-2', '#76900b', '#6f8a1a', '图表第 2 类（黄绿）'),
  c('supplement', '--chart-3', '#1f8584', '#55c0bc', '图表第 3 类（青）'),
  c('supplement', '--chart-4', '#3d224f', '#9161c4', '图表第 4 类（紫）'),
  c('supplement', '--chart-5', '#141715', '#eef2ee', '图表第 5 类（墨，与 --text 同值）'),
]

interface ScaleToken {
  name: string
  value: string
  use: string
}

const s = (name: string, value: string, use: string): ScaleToken => ({ name, value, use })

export type Density = 'comfortable' | 'compact'
export const DENSITIES: readonly Density[] = ['comfortable', 'compact']

// ---------------------------------------------------------------------------
// 字号：一条刻度 11 12 13 14 15 16 18 20 24 36，两种密度各取其中几级（规划第 9 节字号表，D1 定稿）。
// 令牌名两端相同，值在 <html data-density> 上取：舒适（用户端）16 / 14 / 13 / 12，紧凑（管理后台）14 / 13 / 13 / 13（12-06 管理端规范：后台最小 13）。
// display 与 h1 两种密度相同，写在 tokens.css 的 :root；其余写在两个密度块里。
// ---------------------------------------------------------------------------
interface TypeToken {
  name: string
  comfortable: string
  compact: string
  weight: number
  tracking: string
  sample: string
  use: string
}

export const TYPE_SCALE: readonly TypeToken[] = [
  { name: 'display', comfortable: '36px', compact: '36px', weight: 600, tracking: '-0.025em', sample: '设计规范', use: '仅营销与空状态' },
  { name: 'h1', comfortable: '24px', compact: '24px', weight: 600, tracking: '-0.015em', sample: '我的订阅', use: '页标题（两端）；用户端档位名与大数字的「¥」、单位；后台仪表盘大数字' },
  { name: 'h2', comfortable: '20px', compact: '20px', weight: 600, tracking: '-0.01em', sample: '订阅地址', use: '后台区块标题（用户端不用）' },
  { name: 'h3', comfortable: '18px', compact: '16px', weight: 600, tracking: '0', sample: '标准版 · 月付', use: '后台卡片与弹窗标题（用户端不用）' },
  { name: 'body', comfortable: '16px', compact: '14px', weight: 400, tracking: '0', sample: '在已登录的设备上打开快捷登录生成链接。', use: '正文：列表行、表格、表单、按钮、导航；用户端的分区与卡片标题（加粗）' },
  { name: 'body-sm', comfortable: '14px', compact: '13px', weight: 400, tracking: '0', sample: '用户端会立即隐藏这条公告。', use: '次要文字：说明、表头、时间、字段名、标签' },
  { name: 'caption', comfortable: '13px', compact: '13px', weight: 400, tracking: '0', sample: '到期 2026-10-31 · 剩余 38 天', use: '页面不用（两端）：ui 组件里还没换成 --fs-body-sm 的遗留' },
  { name: 'micro', comfortable: '12px', compact: '13px', weight: 400, tracking: '0', sample: '3 · VLESS · ADMIN', use: '页面不用（两端）：ui 组件里还没换成 --fs-body-sm 的遗留' },
]

/** 正文行高（--lh-body）：舒适 1.6，紧凑 1.5 */
export const BODY_LEADING: Readonly<Record<Density, string>> = { comfortable: '1.6', compact: '1.5' }

export const SPACE_SCALE: readonly ScaleToken[] = [
  s('--space-2', '2px', '控件内的细缝：分段外框与选项、标签上下'),
  s('--space-4', '4px', '图标与文字'),
  s('--space-8', '8px', '按钮组、标签组'),
  s('--space-12', '12px', '表单字段之间'),
  s('--space-16', '16px', '卡片之间、列表行左右、紧凑密度的卡片内边距'),
  s('--space-20', '20px', '不在刻度上：只剩 customer/kit/List 与 showcase 在用，换掉后删'),
  s('--space-24', '24px', '卡片内分组之间、舒适密度的卡片内边距'),
  s('--space-32', '32px', '页面顶部'),
  s('--space-64', '64px', '不在刻度上：没人用，待删'),
]

// ---------------------------------------------------------------------------
// 两端共用的样式规则的清单（.agents/rules/design-spec.md）。守卫只从这里取：源码守卫 tests/tokens.test.ts、
// 运行时守卫 tests/ui/（两端都跑）。改规则先改 design-spec.md，再改这里，最后改页面。
// ---------------------------------------------------------------------------
export type App = 'customer' | 'admin'
export const APP_DENSITY: Readonly<Record<App, Density>> = { customer: 'comfortable', admin: 'compact' }

/** 间距刻度（两端）：浏览器算出的 padding / margin / gap 只落在这些 px 上 */
export const SPACE_LADDER: readonly number[] = [0, 2, 4, 8, 12, 16, 24, 32]

/** 字重只有两种（两端）：--fw-regular、--fw-semibold */
export const FONT_WEIGHTS: readonly number[] = [400, 600]

/** 每端页面能用的字号令牌（TYPE_SCALE 的名字）。用户端另有一档展示数字 DISPLAY_NUMBER_PX */
export const APP_FONT_SIZES: Readonly<Record<App, readonly string[]>> = {
  customer: ['h1', 'body', 'body-sm'],
  admin: ['h1', 'h2', 'h3', 'body', 'body-sm'],
}
/** 用户端大数字（余额、流量）唯一的展示尺寸，只经 customer/kit 的 BigNumber */
export const DISPLAY_NUMBER_PX = 56

/** 这一端浏览器里能出现的字号（px） */
export function allowedFontPx(app: App): number[] {
  const d = APP_DENSITY[app]
  const px = APP_FONT_SIZES[app].map((n) => parseFloat(TYPE_SCALE.find((t) => t.name === n)![d]))
  return [...new Set(app === 'customer' ? [...px, DISPLAY_NUMBER_PX] : px)].sort((a, b) => a - b)
}

/** 两端页面与共用组件都不用的颜色令牌：第三级灰、浅绿与深绿（绿只给能点的）、ok / info 两种状态色 */
export const FORBIDDEN_COLORS: readonly string[] = [
  '--text-3',
  '--brand-ink',
  '--brand-deep',
  '--brand-soft',
  '--brand-tint',
  '--brand-line',
  '--ok',
  '--ok-soft',
  '--ok-line',
  '--info',
  '--info-soft',
  '--info-line',
]

// 圆角：一条刻度，两端相同（D1 定）。组件只用角色令牌 --radius-control（md）、--radius-card（lg）、--dialog-radius（xl）
export const RADIUS_SCALE: readonly ScaleToken[] = [
  s('--radius-tag', '6px', '所有标签（统一方角，不用胶囊）'),
  s('--radius-sm', '8px', '菜单项、分段控件的选项'),
  s('--radius-md', '10px', '按钮、输入框、分段控件外框'),
  s('--radius-lg', '12px', '卡片、菜单、Toast'),
  s('--radius-xl', '16px', '弹窗、抽屉'),
  s('--radius-pill', '999px', '余额、角标、头像、开关'),
]

// ---------------------------------------------------------------------------
// 动效：时长与缓动只用这些令牌（规划第 9 节「过渡动画和微反馈」）。只动 transform 与 opacity（唯一例外：列表行移除时收起 height，见 design-spec-customer 第 9 节「退出动效」）。
// 缓动两种密度相同；时长与幅度随密度：舒适全开，紧凑只留状态反馈、≤ 150ms、没有回弹。
// 系统开了「减少动态效果」时 tokens.css 的 @media 块把它们降成 REDUCED_MOTION 的值。
// 弹簧曲线由 Motion Plus 的 generate_css_easing（spring，perceptual 0.3s，bounce 0.25）生成，
// 总时长 550ms 含回弹；登录后页面里的 Motion 弹簧（D2）取同一组参数。
// ---------------------------------------------------------------------------

/** 长按确认（HoldButton）要按住多久才执行，毫秒（用户 11-30 定 1.2 秒）；CSS 里是 --motion-dur-hold */
export const HOLD_CONFIRM_MS = 1200

export const MOTION_EASE: readonly ScaleToken[] = [
  s('--motion-ease-out', 'cubic-bezier(0.22, 1, 0.36, 1)', '出现：减速'),
  s('--motion-ease-in', 'cubic-bezier(0.4, 0, 1, 1)', '消失：加速'),
  s('--motion-ease-standard', 'cubic-bezier(0.2, 0, 0, 1)', '状态之间的变化'),
  s('--motion-dur-hold', `${HOLD_CONFIRM_MS}ms`, '长按确认按满的时长'),
]

interface DensityToken {
  name: string
  comfortable: string
  compact: string
  use: string
}

const d = (name: string, comfortable: string, compact: string, use: string): DensityToken => ({ name, comfortable, compact, use })

const SPRING_CURVE = 'linear(0, 0.1195, 0.3552, 0.5913, 0.7781, 0.9047, 0.9789, 1.0152, 1.0275, 1.0271, 1.0212, 1.0142, 1.0083, 1.004, 1.0013, 0.9999, 1, 1)'

export const MOTION_TOKENS: readonly DensityToken[] = [
  d('--motion-dur-press', '80ms', '80ms', '按下、松开'),
  d('--motion-dur-fast', '140ms', '140ms', '悬停、聚焦、开关、页签、下拉'),
  d('--motion-dur-base', '220ms', '140ms', '提示条、列表增删、成功失败的状态变化'),
  d('--motion-dur-slow', '300ms', '140ms', '弹窗、抽屉、页面切换（页面切换只用户端）'),
  d('--motion-dur-spring', '550ms', '140ms', '配 --motion-ease-spring 用的总时长（含回弹）'),
  d('--motion-dur-exit', '180ms', '0ms', '弹层收起、列表行移除（Motion 的 AnimatePresence 等它播完再卸载）；后台不播'),
  d('--motion-ease-spring', SPRING_CURVE, 'cubic-bezier(0.22, 1, 0.36, 1)', '按下回弹、开关滑块；紧凑没有回弹'),
  d('--motion-shift', '8px', '4px', '进场位移'),
  d('--motion-scale-press', '0.97', '1', '按下缩放；紧凑不缩放'),
]

/** 减少动态效果时（两种密度一样）：位移、缩放、回弹归零，只剩短淡入淡出 */
export const REDUCED_MOTION: Readonly<Record<string, string>> = {
  '--motion-dur-press': '0ms',
  '--motion-dur-fast': '120ms',
  '--motion-dur-base': '120ms',
  '--motion-dur-slow': '120ms',
  '--motion-dur-spring': '120ms',
  '--motion-dur-exit': '0ms',
  '--motion-ease-spring': 'cubic-bezier(0.2, 0, 0, 1)',
  '--motion-shift': '0px',
  '--motion-scale-press': '1',
}

// ---------------------------------------------------------------------------
// 角色令牌（roles.css）。ROLE_TOKENS 两种密度相同（颜色怎么用、字体、圆角、边框）；
// DENSITY_ROLE_TOKENS 按密度取值（控件高度、内边距、字号映射、表格行高、装饰开关）。
// ---------------------------------------------------------------------------
export const ROLE_TOKENS: readonly ScaleToken[] = [
  s('--accent', 'var(--brand)', '主按钮、开关、选中、进度'),
  s('--accent-hover', 'var(--brand-hover)', '主按钮悬停'),
  s('--on-accent', 'var(--on-brand)', '主按钮上的字'),
  s('--focus-halo', 'var(--brand-soft)', '输入框聚焦外圈 3px'),
  s('--focus-ring', 'var(--brand)', '键盘焦点外圈'),
  s('--link', 'var(--brand)', '文字链接'),
  s('--link-hover', 'var(--brand-ink)', '链接悬停'),
  s('--link-decoration', 'none', '链接下划线'),
  s('--link-underline', 'transparent', '下划线颜色'),
  s('--link-hover-decoration', 'none', '链接悬停不加下划线，只变色（12-06，两端）'),
  s('--font-ui', 'var(--font-sans)', '正文字体：两端都是 Geist 加系统中文字体'),
  s('--radius-control', 'var(--radius-md)', '按钮、输入框圆角'),
  s('--radius-card', 'var(--radius-lg)', '卡片圆角'),
  s('--dialog-radius', 'var(--radius-xl)', '弹窗圆角（窄屏底部抽屉的上两角同值）'),
  s('--panel-radius', 'var(--radius-xl)', '后台右侧内容面板的圆角'),
  s('--panel-gap', 'var(--space-8)', '内容面板与窗口边、侧栏的间距'),
  s('--panel-bg', 'var(--surface)', '内容面板底色'),
  s('--panel-edge', 'var(--border-strong)', '内容面板外边：深色下面板与底色只差一档亮度，用 --border 看不出圆角'),
  s('--panel-shadow', '0 1px 3px color-mix(in srgb, var(--shade) 6%, transparent)', '内容面板的淡阴影'),
  s('--card-border', 'var(--border)', '卡片边框色（后台面板里透明）'),
  s('--card-shadow', '0 1px 2px color-mix(in srgb, var(--shade) 6%, transparent)', '卡片阴影（后台面板里无）'),
  s('--card-head-pad', 'var(--space-16)', '卡头与卡尾左右内边距（后台面板里 0）'),
  s('--card-head-h', '48px', '卡头最小高度（后台面板里 32）'),
  s('--card-head-rule', '1px', '卡头下分隔线粗细（后台面板里 0）'),
  s('--card-title-size', 'var(--fs-body)', '卡片标题字号（后台面板里 h3）'),
  s('--table-box-border', 'var(--border)', '带框表格的外框色（后台面板里透明）'),
  s('--table-edge-pad', '14px', '表格首末列外侧内边距（后台面板里 0）'),
  s('--tab-pad-inline', '12px', '页签左右内边距（后台面板里 0，文字与页标题对齐）'),
  s('--tab-gap', 'var(--space-4)', '页签之间（后台面板里 24）'),
  s('--row-pad-inline', 'var(--space-16)', '行式列表与设置行左右内边距（后台面板里 0）'),
  s('--segment-radius', 'var(--radius-md)', '分段控件外框圆角'),
  s('--segment-option-radius', 'var(--radius-sm)', '分段选项圆角'),
  s('--control-border-width', '1px', '输入框边框宽度'),
  s('--control-bg', 'var(--surface)', '输入框底色'),
  s('--control-border-color', 'var(--border-strong)', '输入框边框色'),
  s('--control-focus-border', 'var(--accent)', '输入框聚焦时的边框色'),
  s('--popover-border', 'var(--border)', '菜单、弹窗、下拉列表的边框色'),
  s('--popover-shadow', 'var(--shadow)', '浮层阴影'),
  s('--label-color', 'var(--text-2)', '表单字段标签颜色'),
  s('--label-weight', 'var(--fw-regular)', '表单字段标签字重'),
  s('--switch-knob-on', '#fff', '开关选中时的圆钮'),
  s('--switch-on', 'var(--accent)', '开关打开时的轨道色'),
  s('--segment-bg', 'var(--bg)', '分段控件底'),
  s('--segment-bg-sm', 'var(--bg)', '小号分段底'),
  s('--segment-ring', '0 0 0 1px var(--border-strong)', '分段控件外框描边'),
  s('--segment-on-bg', 'var(--surface)', '分段控件选中项的底'),
  s('--filter-on-bg', 'color-mix(in srgb, var(--text) 16%, transparent)', '筛选胶囊选中项的底：半透明墨色，白卡、页面底、深色上都看得出（浅色、深色对背后都 ≥ 1.35:1），没有外框，比分段弱一级'),
]

export const DENSITY_ROLE_TOKENS: readonly DensityToken[] = [
  // 字号映射两种密度写法相同，但必须写在密度块里（var() 在声明处求值）
  d('--body-size', 'var(--fs-body)', 'var(--fs-body)', '正文字号'),
  d('--body-leading', 'var(--lh-body)', 'var(--lh-body)', '正文行高 1.6 / 1.5'),
  d('--button-font-size', 'var(--fs-body)', 'var(--fs-body)', '按钮字号 16 / 14'),
  d('--button-font-size-sm', 'var(--fs-body-sm)', 'var(--fs-body-sm)', '小号按钮字号 14 / 13'),
  d('--segment-font-size', 'var(--fs-body-sm)', 'var(--fs-body)', '分段 / 筛选页签选项字号：用户端 14；后台与正文同为 14（12-06 起不再用 13）'),
  d('--segment-font-size-sm', 'var(--fs-body-sm)', 'var(--fs-body)', '小号分段选项字号：用户端 14；后台与常规分段同为 14，只矮一档'),
  d('--menu-font-size', 'var(--fs-body-sm)', 'var(--fs-body)', '菜单条目字号：两端都是 14'),
  d('--tag-font-size', 'var(--fs-body-sm)', 'var(--fs-body-sm)', '标签字号 14 / 12'),
  d('--h-control', '50px', '32px', '主按钮与输入框高度'),
  d('--h-control-sm', '44px', '28px', '小号控件：用户端手指可点下限 / 后台工具栏与表格内'),
  d('--h-control-xs', '32px', '24px', '用户端顶栏控件 / 后台紧凑按钮'),
  d('--h-dialog-action', '50px', '32px', '弹窗按钮高度'),
  d('--hit-min', '0px', '0px', '按钮看不见的最小点击高度（紧凑在触屏设备上 44，见 roles.css）'),
  d('--pad-button', '24px', '12px', '按钮水平内边距'),
  d('--pad-button-sm', '16px', '12px', '小号按钮水平内边距'),
  d('--pad-button-dialog', '24px', '12px', '弹窗底部按钮水平内边距（两端都与常规相同，在刻度上）'),
  d('--button-strong-pad-extra', '0px', '0px', '主按钮、危险按钮比同尺寸次按钮多出的水平内边距（两端 0：+2 会落在刻度外）'),
  d('--pad-input', '12px', '12px', '输入框水平内边距'),
  d('--pad-card', 'var(--space-24)', 'var(--space-16)', '卡片内边距'),
  d('--card-body-pad', 'var(--pad-card)', 'var(--pad-card)', '卡片内容区内边距（后台面板里只留上边）'),
  d('--row-h', '56px', '40px', '表格单行的行高'),
  d('--row-h-2', '72px', '56px', '表格双行的行高'),
  d('--label-size', 'var(--fs-body-sm)', 'var(--fs-body-sm)', '表单字段标签字号 14 / 13'),
  d('--button-weight', 'var(--fw-semibold)', 'var(--fw-regular)', '按钮字重（后台次按钮 400）'),
  d('--button-strong-weight', 'var(--fw-semibold)', 'var(--fw-semibold)', '实心按钮字重'),
  d('--dialog-title-size', 'var(--fs-body)', 'var(--fs-h3)', '弹窗、抽屉标题字号 16 / 16'),
  d('--stat-value-size', 'var(--fs-body)', 'var(--fs-h3)', '指标条（StatStrip）的数字字号 16 / 16：用户端不用 h3'),
  d('--dialog-action-flex', '1', '0 1 auto', '弹窗底部按钮：舒适平分整行，紧凑按内容宽'),
  d('--dialog-grow', '0', '1', '弹窗底部左右之间的弹性空白'),
  d('--segment-pad', '4px', '2px', '分段控件外框内边距'),
  d('--segment-h', '36px', '28px', '分段选项高度'),
  d('--segment-option-pad', '16px', '12px', '分段选项水平内边距'),
  d('--segment-on-weight', 'var(--fw-semibold)', 'var(--fw-semibold)', '选中项字重'),
  d('--tab-on-weight', 'var(--fw-regular)', 'var(--fw-regular)', '选中页签字重：两端都靠下划线与 --text 区分，不加粗（section 子导航另行加粗）'),
  d('--strong-weight', 'var(--fw-semibold)', 'var(--fw-semibold)', '<b> / <strong> 的字重：两端都是 600'),
  d('--segment-h-sm', '30px', '28px', '小号分段选项高度'),
  d('--segment-option-pad-sm', '12px', '12px', '小号分段选项水平内边距（后台与常规同值）'),
  d('--segment-ring-sm', 'none', 'var(--segment-ring)', '小号分段外框描边（后台与常规同一外观）'),
  d('--switch-w', '32px', '30px', '开关轨道宽（高都是 18）'),
  d('--tag-h', 'auto', '22px', '标签高度'),
  d('--tag-pad', '2px 8px', '0 8px', '标签内边距'),
  d('--tag-weight', 'var(--fw-regular)', 'var(--fw-regular)', '标签字重'),
  d('--tag-dot', '0px', '6px', '状态标签前的圆点直径（舒适不画）'),
  // 装饰：舒适开、紧凑关
  d('--button-primary-bg', 'var(--brand)', 'var(--accent)', '主按钮底'),
  d('--button-primary-hover-bg', 'var(--brand-hover)', 'var(--accent-hover)', '主按钮悬停底'),
  d('--button-primary-border', 'transparent', 'transparent', '主按钮边框'),
  d('--button-primary-shadow', 'none', 'none', '主按钮高光与投影'),
  d('--button-secondary-border', 'transparent', 'var(--border-strong)', '次按钮边框'),
  d('--button-secondary-shadow', '0 0 0 1px var(--border), 0 6px 14px -10px color-mix(in srgb, var(--shade) 40%, transparent)', 'none', '次按钮描边与投影'),
  d('--button-secondary-hover-bg', 'var(--surface)', 'var(--surface-2)', '次按钮悬停底'),
  d('--button-hover-filter', 'none', 'none', '实心与次按钮悬停提亮'),
  d('--button-press', 'translateY(1px)', 'none', '按下位移'),
  d('--dialog-backdrop-filter', 'blur(3px)', 'none', '弹窗遮罩模糊'),
  d('--page-bg', 'var(--bg)', 'var(--bg)', '页面底：两种密度都是纯底色'),
  // 危险按钮：用户端实心红；后台是次按钮外观的红字（12-06 管理端规范：不再有红色实心，删除本来就走长按）
  d('--button-danger-bg', 'var(--danger)', 'var(--surface)', '危险按钮底'),
  d('--button-danger-color', 'var(--on-danger)', 'var(--danger)', '危险按钮字色'),
  d('--button-danger-border', 'transparent', 'var(--border-strong)', '危险按钮边框'),
  d('--button-danger-hover-bg', 'color-mix(in srgb, var(--danger) 86%, var(--shade))', 'var(--danger-tint)', '危险按钮悬停底'),
]

/** 比较 CSS 值时忽略空白、大小写与小数点前的 0：rgba(20, 20, 24, 0.4) ≡ rgba(20,20,24,.4)。 */
export function normalizeCssValue(value: string): string {
  return value
    .trim()
    .toLowerCase()
    .replace(/\s*,\s*/g, ',')
    .replace(/\s+/g, ' ')
    .replace(/(^|[^\d.])0\.(\d)/g, '$1.$2')
    .replace(/'/g, '"')
}
