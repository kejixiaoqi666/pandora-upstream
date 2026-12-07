import { MODULES, modulePath, type ModuleKey } from '../../modules'
import type { StatusTone } from '../../kit'
import type { SetupItem, SetupList } from './schemas'

// 上线清单的纯函数：分组、状态文案、去处地址。

export interface SetupGroup {
  level: SetupItem['level']
  title: string
  sub: string
  items: SetupItem[]
}

const GROUPS: ReadonlyArray<{ level: SetupItem['level']; title: string; sub: string }> = [
  { level: 'required', title: '必做', sub: '不配就没法运营' },
  { level: 'recommended', title: '建议', sub: '不配能跑，但有风险或体验差' },
  { level: 'optional', title: '可选', sub: '按需要开' },
]

/** 按重要程度分三组（组内保持后端给的顺序）；空组不出 */
export function setupGroups(list: SetupList): SetupGroup[] {
  return GROUPS.map((g) => ({ ...g, items: list.items.filter((i) => i.level === g.level) })).filter((g) => g.items.length > 0)
}

export const STATE_LABEL: Readonly<Record<SetupItem['state'], string>> = {
  done: '已配好',
  todo: '还没配',
  warn: '要处理',
  unknown: '读不到',
}

export const STATE_TONE: Readonly<Record<SetupItem['state'], StatusTone>> = {
  done: 'ok',
  todo: 'bad',
  warn: 'warn',
  unknown: 'off',
}

/** 可选项没配不算问题，用灰点而不是红点 */
export function itemTone(item: SetupItem): StatusTone {
  if (item.state === 'todo' && item.level === 'optional') return 'off'
  return STATE_TONE[item.state]
}

/** 去处的 hash 路径；后端给了不认识的模块（版本错位）时返回 null，页面就不画链接 */
export function itemPath(item: SetupItem): string | null {
  if (!Object.hasOwn(MODULES, item.module)) return null
  return modulePath(item.module as ModuleKey, item.tab === '' ? null : item.tab)
}

/** 一句话进度：必做与建议还差几项；全部做完时给肯定的话 */
export function progressText(list: SetupList): string {
  const left = list.total - list.done
  return left === 0 ? '必做和建议的项都配好了' : `必做和建议共 ${list.total} 项，已配好 ${list.done} 项，还差 ${left} 项`
}

/** 还没配的必做项数（侧栏或仪表盘提示用） */
export function requiredLeft(list: SetupList): number {
  return list.items.filter((i) => i.level === 'required' && i.state !== 'done').length
}
