import { DEFENSE_MODES, type DefenseGroup, type DefenseMode, type DefenseSettings } from './schemas'

// ---------------------------------------------------------------------------
// 开关
// ---------------------------------------------------------------------------
export const MODE_LABEL: Readonly<Record<DefenseMode, string>> = { off: '关闭', monitor: '仅观察', enforce: '强制执行' }

export const MODE_OPTIONS = DEFENSE_MODES.map((value) => ({ value, label: MODE_LABEL[value] }))

const RANK: Readonly<Record<DefenseMode, number>> = { off: 0, monitor: 1, enforce: 2 }

export type LevelKey = 'level2' | 'level3' | 'level4' | 'level5'

export interface LevelDef {
  key: LevelKey
  /** 节点上报里的级别名 */
  code: 'L2' | 'L3' | 'L4' | 'L5'
  name: string
  desc: string
}

export const LEVELS: readonly LevelDef[] = [
  { key: 'level2', code: 'L2', name: 'L2 降级', desc: '给可疑来源限速，不断开连接' },
  { key: 'level3', code: 'L3', name: 'L3 拖延', desc: '把高分来源拖进慢速应答' },
  { key: 'level4', code: 'L4', name: 'L4 临时封禁', desc: '按拦截规则丢弃来源，到期自动解除' },
  { key: 'level5', code: 'L5', name: 'L5 长期封禁', desc: '只执行人工确认的封禁规则' },
]

export interface SettingsForm {
  mode: DefenseMode
  level2: DefenseMode
  level3: DefenseMode
  level4: DefenseMode
  level5: DefenseMode
}

export type DefenseForm = SettingsForm

export const formOf = (s: DefenseSettings): SettingsForm => ({ mode: s.mode, level2: s.level2, level3: s.level3, level4: s.level4, level5: s.level5 })

export const sameForm = (a: SettingsForm, b: SettingsForm): boolean =>
  a.mode === b.mode && a.level2 === b.level2 && a.level3 === b.level3 && a.level4 === b.level4 && a.level5 === b.level5

// ---------------------------------------------------------------------------
// 预设档位：把总开关加四级的 3^5 种组合收成四个常用档（用户 2026-11-02 定）；只是填表的快捷方式，接口与存储不变
// ---------------------------------------------------------------------------
export type PresetKey = 'monitor' | 'standard' | 'strict' | 'off'

export interface PresetDef {
  key: PresetKey
  label: string
  /** 一句话：这一档下节点会做什么 */
  summary: string
  form: SettingsForm
}

const allLevels = (mode: DefenseMode): SettingsForm => ({ mode, level2: mode, level3: mode, level4: mode, level5: mode })

export const PRESETS: readonly PresetDef[] = [
  { key: 'monitor', label: '观察', summary: '只记账，不动任何连接', form: allLevels('monitor') },
  {
    key: 'standard',
    label: '标准（推荐）',
    summary: '自动降级与拖延，封禁只记账',
    form: { mode: 'enforce', level2: 'enforce', level3: 'enforce', level4: 'monitor', level5: 'monitor' },
  },
  { key: 'strict', label: '严格', summary: '在标准之上按拦截规则真正封禁', form: allLevels('enforce') },
  { key: 'off', label: '关闭', summary: '应急用：只收集信息，不做处置', form: allLevels('off') },
]

/** 当前表单正好等于哪个预设；都不等于返回 null（页面显示“自定义”） */
export const presetOf = (f: SettingsForm): PresetDef | null => PRESETS.find((p) => sameForm(p.form, f)) ?? null

/** 自定义时的一句话：每级实际生效的档（已按总开关取较低） */
export const effectiveLine = (f: SettingsForm): string => LEVELS.map((l) => `${l.code} ${MODE_LABEL[effectiveMode(f, l.key)]}`).join('，')

/** 备注与原因的长度上限（按字符计，Go 侧按 rune 数校验） */
export const NOTE_MAX = 200

export interface SettingsBody extends SettingsForm {
  note: string
}

export type BuiltSettings = { ok: true; body: SettingsBody } | { ok: false; errors: Record<string, string> }

/** PUT 整份替换：五项都带，原因选填（≤200 字，会进审计）；服务端同样校验 */
export function buildSettingsBody(f: SettingsForm, note: string): BuiltSettings {
  const errors: Record<string, string> = {}
  const trimmed = note.trim()
  if ([...trimmed].length > NOTE_MAX) errors.note = `原因最多 ${NOTE_MAX} 字`
  if (Object.keys(errors).length > 0) return { ok: false, errors }
  return { ok: true, body: { mode: f.mode, level2: f.level2, level3: f.level3, level4: f.level4, level5: f.level5, note: trimmed } }
}

const min = (a: DefenseMode, b: DefenseMode): DefenseMode => (RANK[a] <= RANK[b] ? a : b)

/** 总开关是各级的上限：总开关关闭则各级都不动作，总开关仅观察则各级最多观察 */
export const effectiveMode = (f: SettingsForm, level: LevelKey): DefenseMode => min(f.mode, f[level])

/** 把改动写成一句话列表，给确认框用 */
export function changeLines(from: SettingsForm, to: SettingsForm): string[] {
  const lines: string[] = []
  if (from.mode !== to.mode) lines.push(`总开关：${MODE_LABEL[from.mode]} → ${MODE_LABEL[to.mode]}`)
  for (const l of LEVELS) if (from[l.key] !== to[l.key]) lines.push(`${l.name}：${MODE_LABEL[from[l.key]]} → ${MODE_LABEL[to[l.key]]}`)
  return lines
}

/** 把「会让防御变弱」的改动挑出来：总开关或某级降档（enforce→monitor→off） */
export function weakens(from: SettingsForm, to: SettingsForm): boolean {
  if (RANK[to.mode] < RANK[from.mode]) return true
  return LEVELS.some((l) => RANK[to[l.key]] < RANK[from[l.key]])
}

// ---------------------------------------------------------------------------
// 权限组覆盖（DEF-701「按节点组开关」）
// ---------------------------------------------------------------------------
export interface GroupForm {
  pool_id: string
  form: SettingsForm
  note: string
}

export type BuiltGroup = { ok: true; body: Record<string, string> } | { ok: false; errors: Record<string, string> }

/** 写池覆盖：池与五档都要给，原因选填；服务端同口径校验 */
export function buildGroupBody(f: GroupForm): BuiltGroup {
  const errors: Record<string, string> = {}
  if (f.pool_id === '') errors.pool_id = '必填：选一个权限组'
  const note = f.note.trim()
  if ([...note].length > NOTE_MAX) errors.note = `原因最多 ${NOTE_MAX} 字`
  if (Object.keys(errors).length > 0) return { ok: false, errors }
  const { mode, level2, level3, level4, level5 } = f.form
  return { ok: true, body: { pool_id: f.pool_id, mode, level2, level3, level4, level5, note } }
}

/** 撤覆盖只带原因（选填） */
export function buildGroupDelete(note: string): { ok: true; body: { note: string } } | { ok: false; errors: Record<string, string> } {
  const t = note.trim()
  if ([...t].length > NOTE_MAX) return { ok: false, errors: { note: `原因最多 ${NOTE_MAX} 字` } }
  return { ok: true, body: { note: t } }
}

/** 池覆盖相对全局的差异，一句话说清「这个池为什么不一样」 */
export function groupSummary(g: DefenseGroup, global: DefenseSettings): string {
  const parts: string[] = []
  if (g.mode !== global.mode) parts.push(`总开关 ${MODE_LABEL[global.mode]} → ${MODE_LABEL[g.mode]}`)
  for (const l of LEVELS) if (g[l.key] !== global[l.key]) parts.push(`${l.name} ${MODE_LABEL[global[l.key]]} → ${MODE_LABEL[g[l.key]]}`)
  return parts.length === 0 ? '与全局开关相同' : parts.join('；')
}
