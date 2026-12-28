// 防御的节点同步：面板期望与节点回报对比、内核层状态（12-07 从 logic.ts 拆出，只搬不改）

import { EMPTY_VALUE } from '../../../core/format'
import type { TagTone } from '../../../ui'
import { DEFENSE_MODES, type DefenseMode, type DefenseServer, type DefenseSettings } from './schemas'
import { LEVELS, MODE_LABEL, effectiveMode } from './logic'
import type { DefenseForm, LevelDef } from './logic'

// ---------------------------------------------------------------------------
// 节点同步状态：面板期望 vs 节点回报
// ---------------------------------------------------------------------------
export type SyncKind = 'synced' | 'pending' | 'capped' | 'unknown' | 'stale'

export interface SyncView {
  kind: SyncKind
  label: string
  tone: TagTone
  /** 悬停 / 展开时的补充说明 */
  detail: string
}

/** 节点空闲时每 5 分钟报一次，超过三倍间隔没报视为失联 */
export const STALE_MS = 15 * 60_000

export function parseEffective(raw: string): Partial<Record<LevelDef['code'], DefenseMode>> {
  const out: Partial<Record<LevelDef['code'], DefenseMode>> = {}
  for (const part of raw.split(',')) {
    const [k, v] = part.trim().split('=')
    const level = LEVELS.find((l) => l.code === k)
    if (level && (DEFENSE_MODES as readonly string[]).includes(v ?? '')) out[level.code] = v as DefenseMode
  }
  return out
}

/** 这台服务器实际该按哪一档运行：有权限组覆盖时用覆盖后的档位（desired_*），否则用全局开关 */
export function desiredFor(server: DefenseServer, global: DefenseSettings): { mode: DefenseMode; levels: DefenseForm; revision: number } {
  const mode = (DEFENSE_MODES as readonly string[]).includes(server.desired_mode) ? (server.desired_mode as DefenseMode) : global.mode
  const parsed = parseEffective(server.desired_levels)
  const levels: DefenseForm = {
    mode,
    level2: parsed.L2 ?? global.level2,
    level3: parsed.L3 ?? global.level3,
    level4: parsed.L4 ?? global.level4,
    level5: parsed.L5 ?? global.level5,
  }
  return { mode, levels, revision: global.revision }
}

export function serverSync(server: DefenseServer, desired: DefenseSettings, now: Date): SyncView {
  const age = now.getTime() - new Date(server.reported_at).getTime()
  if (age > STALE_MS) return { kind: 'stale', label: '失联', tone: 'warn', detail: '节点超过 15 分钟没有上报，显示的是它最后一次的状态。' }
  const want = desiredFor(server, desired)
  if (server.applied_revision === 0) {
    return { kind: 'unknown', label: '未应用', tone: 'neutral', detail: '节点还没有应用过面板下发的开关（节点版本较旧，或刚连上）；按它本地的 defense.json 运行。' }
  }
  if (server.applied_revision < want.revision) {
    return {
      kind: 'pending',
      label: '待应用',
      tone: 'info',
      detail: `面板这台的开关是第 ${want.revision} 版${server.pools > 0 ? `（含 ${server.pools} 个权限组覆盖）` : ''}，节点停在第 ${server.applied_revision} 版；它在线时会很快跟上。`,
    }
  }
  const eff = parseEffective(server.effective_levels)
  const form = want.levels
  const diff = LEVELS.filter((l) => eff[l.code] !== undefined && eff[l.code] !== effectiveMode(form, l.key))
  if (diff.length > 0) {
    return {
      kind: 'capped',
      label: '本地压低',
      tone: 'warn',
      detail: `节点本地配置限制了这几级：${diff.map((l) => `${l.name}（实际${MODE_LABEL[eff[l.code]!]}）`).join('、')}。本地总开关关闭永远优先于面板。`,
    }
  }
  return {
    kind: 'synced',
    label: '已同步',
    tone: 'ok',
    detail: `节点已应用第 ${server.applied_revision} 版开关${server.pools > 0 ? `（含 ${server.pools} 个权限组覆盖）` : ''}。`,
  }
}

// ---------------------------------------------------------------------------
// 内核层状态（节点上报的 kernel_fw 码，取值定义在 pdnd/kernel/defense_fw_run.go 的 FWState*）
// ---------------------------------------------------------------------------
export interface KernelFWView {
  label: string
  tone: TagTone
  detail: string
}

export function kernelFWView(server: Pick<DefenseServer, 'kernel_fw' | 'kernel_fw_scan_flags'>): KernelFWView {
  const flagged = server.kernel_fw_scan_flags > 0 ? `累计标记了 ${server.kernel_fw_scan_flags} 个端口扫描来源。` : '还没有标记过端口扫描来源。'
  switch (server.kernel_fw) {
    case 'ok':
      return { label: '运行中', tone: 'ok', detail: `规则已应用到内核，助手在正常出检测快照。${flagged}` }
    case 'idle':
      return { label: '待命', tone: 'neutral', detail: '节点打开了内核层，但 L4、L5 在这台节点上都是关闭，没有要下发的规则。' }
    case 'off':
      return { label: '未启用', tone: 'neutral', detail: '这台节点没有打开内核层（节点 defense.json 的 kernel_fw），只有进程内防御。安装命令加 --kernel-defense 可以启用。' }
    case 'truncated':
      return { label: '放行名单已满', tone: 'warn', detail: '认证成功的来源超过了内核层放行名单的上限，内核层这一轮只标记、不丢包（真用户不会被误伤）；进程内防御不受影响。' }
    case 'helper_error':
      return { label: '助手应用失败', tone: 'danger', detail: '内核层助手没能应用最新规则，内核里仍是上一份。到节点上看 journalctl -u pandora-native-defense。' }
    case 'no_helper':
      return { label: '助手未就绪', tone: 'danger', detail: '节点写不了规则文件：内核层助手没装，或规则目录不可写。重跑安装命令并加 --kernel-defense。' }
    case 'no_snapshot':
      return { label: '等待助手', tone: 'warn', detail: '助手还没有出过检测快照，或快照已过期（助手可能没在运行）。刚启用的话一分钟内会好。' }
    case '':
      return { label: EMPTY_VALUE, tone: 'neutral', detail: '这台节点没有上报内核层状态（节点版本较旧，或不是 Linux）。' }
    default:
      return { label: '未知', tone: 'neutral', detail: '节点报了面板不认识的内核层状态，可能是节点比面板新。' }
  }
}
