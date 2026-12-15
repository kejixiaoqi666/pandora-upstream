// 服务器在线升级与出站组健康：原因文案、可选与批量上限、上次升级、结果提示（12-07 从 nodes/infra.ts 拆出，只搬不改）

import type { Tone } from '../nodes/logic'
import type { Server, ServerInstance, ServerUpgradeResponse, UpgradeStatus } from './schemas'

// ---------------------------------------------------------------------------
// 在线升级
// ---------------------------------------------------------------------------
export const UPGRADE_REASON_TEXT: Readonly<Record<string, string>> = {
  manifest_missing: '面板上没有节点端发布清单',
  signature_missing: '面板上没有有效的发布清单签名',
  manifest_invalid: '发布清单格式不对',
  binary_mismatch: '面板托管的节点端程序与发布清单不符',
  version_withdrawn: '该节点版本已撤回',
  in_progress: '正在升级',
  not_ready: '服务器不在服务中',
  not_connected: '节点端没有连着面板',
  no_upgrade_support: '节点端版本太旧或没装升级助手，重装一次后才能在线升级',
  arch_unsupported: '发布清单里没有这台机器的架构',
  up_to_date: '已是最新版本',
  serial_not_newer: '目标版本不比这台上的新',
  not_found: '服务器不存在或已删除',
  download_failed: '下载新版本失败',
  sha256_mismatch: '下载的文件与发布清单的摘要不符',
  signature_invalid: '发布清单的签名验不过',
  busy: '这台已有一次升级在进行',
  preflight_unknown: '没有最新的自检结果，请等节点端重新上报',
  backup_invalid: '回退副本无效，请先检查副本',
  draining: '旧进程还在排空连接，排空后再升',
  apply_failed: '替换程序或重启失败，已保持旧版',
  confirm_timeout: '新版本没能连上面板，已自动装回旧版',
  rollback_failed: '装回旧版失败，需要登录服务器处理',
  unknown: '节点端没有给出原因',
}

export function upgradeReasonText(code: string | null | undefined): string {
  if (code === null || code === undefined || code === '') return '节点端没有给出原因'
  const text = UPGRADE_REASON_TEXT[code]
  return text ?? `原因码 ${code}`
}

/** 内核层防御参数：安装脚本认的就是这一个单词，命令末尾追加即可；已经带了不重复加，关掉时去掉 */
export const KERNEL_DEFENSE_FLAG = '--kernel-defense'

export function installCommandWith(command: string, kernelDefense: boolean): string {
  const base = command.trimEnd().replace(/\s+--kernel-defense$/, '')
  return kernelDefense ? `${base} ${KERNEL_DEFENSE_FLAG}` : base
}

export const UPGRADE_STATUS: Readonly<Record<UpgradeStatus, { label: string; tone: Tone }>> = {
  sent: { label: '升级中', tone: 'neutral' },
  staged: { label: '升级中', tone: 'neutral' },
  succeeded: { label: '已升级', tone: 'neutral' },
  failed: { label: '失败', tone: 'danger' },
  rolled_back: { label: '已装回旧版', tone: 'warn' },
  timed_out: { label: '超时', tone: 'warn' },
}

export function upgradeOffer(s: Pick<Server, 'upgrade'>): string | null {
  if (s.upgrade.available && s.upgrade.target_version) return `可升级到 ${s.upgrade.target_version}`
  return null
}

// serial_not_newer：节点端的发版序号只跟节点端代码走（build-release.sh），面板发版而节点端没改时最新的服务器落在这里，
// 意思同 up_to_date（二进制里写了版本号，摘要每版都不同），不是要处理的问题
const UPGRADE_BLOCK_SILENT = new Set(['not_ready', 'not_connected', 'up_to_date', 'serial_not_newer', 'in_progress'])

export function upgradeBlockNote(s: Pick<Server, 'upgrade'>): string | null {
  const { available, reason } = s.upgrade
  if (available || reason === null || UPGRADE_BLOCK_SILENT.has(reason)) return null
  return `不能在线升级：${upgradeReasonText(reason)}`
}

export function upgradeTarget(list: readonly Pick<Server, 'upgrade'>[]): string | null {
  for (const s of list) {
    if (s.upgrade.available && s.upgrade.target_version) return s.upgrade.target_version
  }
  return null
}

export function upgradeSelectable(s: Pick<Server, 'upgrade'>): boolean {
  return s.upgrade.available
}

/** 勾不了的行为什么勾不了（勾选框禁用时悬停显示）：节点端没变与已是最新都说「已是最新」 */
export function upgradeUnpickableWhy(s: Pick<Server, 'upgrade'>): string {
  const { reason } = s.upgrade
  if (reason === 'up_to_date' || reason === 'serial_not_newer') return '已是最新版本'
  return `不能在线升级：${upgradeReasonText(reason)}`
}

/** 一次批量升级最多几台：与 Go 的 UpgradeBatchMax 同值，超过后端整批拒绝 */
export const UPGRADE_BATCH_MAX = 50

/** 已勾满上限时，没勾的卡片不能再勾 */
export function upgradePickFull(picked: ReadonlySet<string>, id: string): boolean {
  return picked.size >= UPGRADE_BATCH_MAX && !picked.has(id)
}

export function pruneUpgradePicks(picked: ReadonlySet<string>, list: readonly Pick<Server, 'id' | 'upgrade'>[]): Set<string> {
  const out = new Set<string>()
  const byId = new Map(list.map((s) => [s.id, s]))
  for (const id of picked) {
    const s = byId.get(id)
    if (s && s.upgrade.available) out.add(id)
  }
  return out
}

const MS_24H = 24 * 60 * 60 * 1000

function lastUpgradePresentation(
  lu: NonNullable<Server['last_upgrade']>,
  hideSucceededAfter24h: boolean,
  now: Date,
): { label: string; tone: Tone; text: string } | null {
  const { status, target_version, reason_code, updated_at } = lu
  if (hideSucceededAfter24h && status === 'succeeded' && now.getTime() - new Date(updated_at).getTime() >= MS_24H) return null
  const { label, tone } = UPGRADE_STATUS[status]
  let text: string
  if (status === 'sent' || status === 'staged') text = `正在升级到 ${target_version}`
  else if (status === 'succeeded') text = `已升级到 ${target_version}`
  else if (status === 'rolled_back') text = `升级到 ${target_version}没成功：${upgradeReasonText(reason_code)}`
  else if (status === 'timed_out' && reason_code === null) text = `升级到 ${target_version}超时：十几分钟内没有结果，请查看节点端日志`
  else text = `升级到 ${target_version}${UPGRADE_STATUS[status].label}：${upgradeReasonText(reason_code)}`
  return { label, tone, text }
}

export function lastUpgradeLine(s: Pick<Server, 'last_upgrade'>, now: Date = new Date()): { label: string; tone: Tone; text: string } | null {
  if (s.last_upgrade === null) return null
  return lastUpgradePresentation(s.last_upgrade, true, now)
}

export function lastUpgradeDetail(s: Pick<Server, 'last_upgrade'>): { label: string; tone: Tone; text: string } | null {
  if (s.last_upgrade === null) return null
  return lastUpgradePresentation(s.last_upgrade, false, new Date())
}

export function upgradeConfirmBody(count: number, version: string): string {
  return `会重启这 ${count} 台服务器上的全部节点，正在连接的用户会断开后自动重连。新版本 3 分钟内连不上面板时，会自动装回旧版。整个过程约几分钟，结果显示在各台的卡片上。目标版本 ${version}。`
}

export function upgradeResultToast(r: ServerUpgradeResponse, names: ReadonlyMap<string, string>): { text: string; tone: 'ok' | 'danger' } {
  const failed = r.results.filter((x) => !x.ok)
  const n = r.results.length - failed.length
  const m = failed.length
  const listPart = (items: typeof failed) => {
    const shown = items.slice(0, 3).map((x) => `${names.get(x.server_id) ?? x.server_id}（${upgradeReasonText(x.reason)}）`)
    if (items.length <= 3) return shown.join('、')
    return `${shown.join('、')}等 ${m} 台`
  }
  if (m === 0) return { text: `已向 ${n} 台服务器下发升级到 ${r.target_version}`, tone: 'ok' }
  if (n === 0) return { text: `没有发起升级：${listPart(failed)}`, tone: 'danger' }
  return { text: `已向 ${n} 台下发升级，${m} 台没有发起：${listPart(failed)}`, tone: 'ok' }
}

/** 单台机器升级的结果提示：请求只带一台服务器，结果就一条 */
export function instanceUpgradeToast(r: ServerUpgradeResponse, label: string): { text: string; tone: 'ok' | 'danger' } {
  const x = r.results[0]
  if (x?.ok) return { text: `已向「${label}」下发升级到 ${r.target_version}`, tone: 'ok' }
  return { text: `「${label}」没有发起升级：${upgradeReasonText(x?.reason)}`, tone: 'danger' }
}

/** 机器行要不要给「升级」按钮：只看这台机器自己能不能升 */
export function instanceUpgradeOffer(i: Pick<ServerInstance, 'upgrade' | 'identity_status'>): string | null {
  if (i.identity_status !== 'active' || !i.upgrade.available || !i.upgrade.target_version) return null
  return i.upgrade.target_version
}

type Preflight = NonNullable<ServerInstance['upgrade']['preflight']>

const BACKUP_TEXT: Record<Preflight['backup'], string> = {
  unknown: '未核实',
  missing: '缺失',
  invalid: '无效',
  mismatch: '不匹配',
  unverified: '缺少比对记录',
  expired: '匹配，但回退窗口已过',
  verified: '匹配且在窗口内，不保证可退',
}

/** 自检只说明当前机器的情况，是否能升级仍由面板决定。 */
export function instancePreflightLine(i: Pick<ServerInstance, 'online' | 'upgrade'>): string | null {
  if (!i.online) return null
  const check = i.upgrade.preflight
  if (!check) return '旧进程与回退副本未核实'
  if (check.process === 'legacy') return '旧版不支持自检，升级前请人工核实旧进程和回退副本'
  const process = { unknown: '旧进程未核实', draining: '旧进程正在排空连接', clear: '无旧进程' }
  return `${process[check.process]} · 回退副本${BACKUP_TEXT[check.backup]}`
}

export function instanceUpgradeConfirmBody(version: string): string {
  return `会重启这台机器上的全部节点，连着它的用户会断开后自动重连；同一服务器下的其他机器不动。新版本 3 分钟内连不上面板时，会自动装回旧版。目标版本 ${version}。`
}

/** 出站组一行：组名与它的成员，down 是正被跳过的成员数 */
export interface GroupHealthLine {
  group: string
  members: { member: string; up: boolean }[]
  down: number
}

/**
 * 一台机器的出站组健康（后端 instance.outbound_groups，按节点逐条）按组名汇总：每个节点各查各的，
 * 同名组在几个节点上都有时，任一节点报某成员不通就算它被跳过；组与成员保持后端给的先后。离线不显示（面板内存里没有）。
 */
export function groupHealthLines(i: Pick<ServerInstance, 'online' | 'outbound_groups'>): GroupHealthLine[] {
  if (!i.online) return []
  const byGroup = new Map<string, Map<string, boolean>>()
  for (const g of i.outbound_groups) {
    let members = byGroup.get(g.group)
    if (!members) byGroup.set(g.group, (members = new Map()))
    members.set(g.member, (members.get(g.member) ?? true) && g.up)
  }
  return [...byGroup].map(([group, members]) => {
    const list = [...members].map(([member, up]) => ({ member, up }))
    return { group, members: list, down: list.filter((m) => !m.up).length }
  })
}
