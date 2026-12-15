import { describe, expect, it } from 'vitest'
import {
  upgradeBlockNote,
  upgradeConfirmBody,
  upgradeOffer,
  upgradeReasonText,
  upgradeResultToast,
  upgradeTarget,
  lastUpgradeDetail,
  lastUpgradeLine,
  pruneUpgradePicks,
  UPGRADE_BATCH_MAX,
  upgradePickFull,
  UPGRADE_REASON_TEXT,
  UPGRADE_STATUS,
  installCommandWith,
  groupHealthLines,
  instancePreflightLine,
  instanceUpgradeOffer,
  instanceUpgradeToast,
} from './upgrade'
import { serverInstance, serverSchema, UPGRADE_STATUSES } from './schemas'
import { server } from './testing'

describe('在线升级', () => {
  const EXPECTED_REASON_CODES = [
    'apply_failed',
    'arch_unsupported',
    'backup_invalid',
    'binary_mismatch',
    'busy',
    'confirm_timeout',
    'download_failed',
    'draining',
    'in_progress',
    'manifest_invalid',
    'manifest_missing',
    'no_upgrade_support',
    'not_connected',
    'not_found',
    'not_ready',
    'preflight_unknown',
    'rollback_failed',
    'serial_not_newer',
    'sha256_mismatch',
    'signature_invalid',
    'signature_missing',
    'unknown',
    'up_to_date',
    'version_withdrawn',
  ]

  it('upgradeReasonText maps every code and edge cases', () => {
    for (const [code, text] of Object.entries(UPGRADE_REASON_TEXT)) expect(upgradeReasonText(code)).toBe(text)
    expect(Object.keys(UPGRADE_REASON_TEXT).sort()).toEqual(EXPECTED_REASON_CODES)
    expect(upgradeReasonText('confirm_timeout')).toBe('新版本没能连上面板，已自动装回旧版')
    expect(upgradeReasonText('no_upgrade_support')).toBe('节点端版本太旧或没装升级助手，重装一次后才能在线升级')
    expect(upgradeReasonText('signature_missing')).toBe('面板上没有有效的发布清单签名')
    expect(upgradeReasonText('rollback_failed')).toBe('装回旧版失败，需要登录服务器处理')
    expect(upgradeReasonText('preflight_unknown')).toContain('没有最新的自检结果')
    expect(upgradeReasonText('backup_invalid')).toContain('回退副本无效')
    expect(upgradeReasonText('draining')).toContain('旧进程还在排空连接')
    expect(upgradeReasonText(null)).toBe('节点端没有给出原因')
    expect(upgradeReasonText('')).toBe('节点端没有给出原因')
    expect(upgradeReasonText('weird')).toBe('原因码 weird')
  })

  it('UPGRADE_STATUS covers every status', () => {
    for (const st of UPGRADE_STATUSES) expect(UPGRADE_STATUS[st].label).toBeTruthy()
    expect(UPGRADE_STATUS.sent).toEqual({ label: '升级中', tone: 'neutral' })
    expect(UPGRADE_STATUS.staged).toEqual({ label: '升级中', tone: 'neutral' })
  })

  it('upgradeOffer and upgradeBlockNote', () => {
    expect(upgradeOffer({ upgrade: { available: true, target_version: 'v2026.10.21', reason: null } })).toBe('可升级到 v2026.10.21')
    expect(upgradeBlockNote({ upgrade: { available: true, target_version: 'v2026.10.21', reason: null } })).toBeNull()
    expect(upgradeOffer({ upgrade: { available: false, target_version: null, reason: 'signature_missing' } })).toBeNull()
    expect(upgradeBlockNote({ upgrade: { available: false, target_version: null, reason: 'signature_missing' } })).toBe(
      '不能在线升级：面板上没有有效的发布清单签名',
    )
    expect(upgradeBlockNote({ upgrade: { available: false, target_version: null, reason: 'not_connected' } })).toBeNull()
    expect(upgradeBlockNote({ upgrade: { available: false, target_version: null, reason: 'up_to_date' } })).toBeNull()
    expect(upgradeBlockNote({ upgrade: { available: false, target_version: null, reason: 'no_upgrade_support' } })).toBe(
      '不能在线升级：节点端版本太旧或没装升级助手，重装一次后才能在线升级',
    )
  })

  it('upgradeTarget picks first available version', () => {
    const list = [
      { upgrade: { available: false, target_version: null, reason: 'up_to_date' } },
      { upgrade: { available: true, target_version: 'v2026.10.21', reason: null } },
      { upgrade: { available: true, target_version: 'v2026.10.22', reason: null } },
    ]
    expect(upgradeTarget(list)).toBe('v2026.10.21')
    expect(upgradeTarget([list[0]!])).toBeNull()
  })

  it('caps one upgrade batch at the Go limit of 50', () => {
    expect(UPGRADE_BATCH_MAX).toBe(50)
    const full = new Set(Array.from({ length: 50 }, (_, i) => `s${i}`))
    expect(upgradePickFull(full, 'other')).toBe(true)
    expect(upgradePickFull(full, 's3')).toBe(false)
    full.delete('s0')
    expect(upgradePickFull(full, 'other')).toBe(false)
  })

  it('pruneUpgradePicks drops missing and non-upgradeable', () => {
    const list = [
      { id: 'a', upgrade: { available: true, target_version: 'v2026.10.21', reason: null } },
      { id: 'b', upgrade: { available: false, target_version: null, reason: 'up_to_date' } },
    ]
    expect([...pruneUpgradePicks(new Set(['a', 'b', 'c']), list)].sort()).toEqual(['a'])
  })

  it('lastUpgradeLine and lastUpgradeDetail', () => {
    const now = new Date('2026-10-21T12:00:00Z')
    const rolled = {
      last_upgrade: { status: 'rolled_back' as const, target_version: 'v2026.10.21', reason_code: 'confirm_timeout', updated_at: '2026-10-21T11:00:00Z' },
    }
    expect(lastUpgradeLine(rolled, now)).toEqual({
      label: '已装回旧版',
      tone: 'warn',
      text: '升级到 v2026.10.21没成功：新版本没能连上面板，已自动装回旧版',
    })
    const okOld = {
      last_upgrade: { status: 'succeeded' as const, target_version: 'v2026.10.21', reason_code: null, updated_at: '2026-10-19T11:00:00Z' },
    }
    expect(lastUpgradeLine(okOld, now)).toBeNull()
    const okRecent = {
      last_upgrade: { status: 'succeeded' as const, target_version: 'v2026.10.21', reason_code: null, updated_at: '2026-10-21T11:00:00Z' },
    }
    expect(lastUpgradeLine(okRecent, now)).toEqual({ label: '已升级', tone: 'neutral', text: '已升级到 v2026.10.21' })
    expect(lastUpgradeDetail(okOld)).toEqual({ label: '已升级', tone: 'neutral', text: '已升级到 v2026.10.21' })
    const timed = {
      last_upgrade: { status: 'timed_out' as const, target_version: 'v2026.10.21', reason_code: null, updated_at: '2026-10-21T11:00:00Z' },
    }
    expect(lastUpgradeLine(timed, now)?.text).toBe('升级到 v2026.10.21超时：十几分钟内没有结果，请查看节点端日志')
    const staged = {
      last_upgrade: { status: 'staged' as const, target_version: 'v2026.10.21', reason_code: null, updated_at: '2026-10-21T11:00:00Z' },
    }
    expect(lastUpgradeLine(staged, now)).toEqual({ label: '升级中', tone: 'neutral', text: '正在升级到 v2026.10.21' })
  })

  it('upgradeConfirmBody', () => {
    expect(upgradeConfirmBody(2, 'v2026.10.21')).toContain('会重启这 2 台服务器上的全部节点')
    expect(upgradeConfirmBody(2, 'v2026.10.21')).toContain('目标版本 v2026.10.21。')
  })

  it('upgradeResultToast', () => {
    const names = new Map([['s1', 'hk-1'], ['s2', 'hk-2'], ['s3', 'hk-3'], ['s4', 'hk-4']])
    expect(upgradeResultToast({ target_version: 'v2026.10.21', results: [{ server_id: 's1', ok: true, reason: null }] }, names)).toEqual({
      text: '已向 1 台服务器下发升级到 v2026.10.21',
      tone: 'ok',
    })
    expect(
      upgradeResultToast(
        { target_version: 'v2026.10.21', results: [{ server_id: 's1', ok: false, reason: 'busy' }] },
        names,
      ),
    ).toEqual({ text: '没有发起升级：hk-1（这台已有一次升级在进行）', tone: 'danger' })
    expect(
      upgradeResultToast(
        {
          target_version: 'v2026.10.21',
          results: [
            { server_id: 's1', ok: true, reason: null },
            { server_id: 's2', ok: false, reason: 'not_ready' },
          ],
        },
        names,
      ),
    ).toEqual({ text: '已向 1 台下发升级，1 台没有发起：hk-2（服务器不在服务中）', tone: 'ok' })
    const many = [
      { server_id: 's1', ok: false, reason: 'busy' },
      { server_id: 's2', ok: false, reason: 'busy' },
      { server_id: 's3', ok: false, reason: 'busy' },
      { server_id: 's4', ok: false, reason: 'busy' },
    ]
    expect(upgradeResultToast({ target_version: 'v2026.10.21', results: many }, names).text).toContain('等 4 台')
  })

  it('serverSchema rejects unknown last_upgrade.status', () => {
    expect(
      serverSchema.safeParse({
        ...server(),
        last_upgrade: { status: 'unknown', target_version: 'v2026.10.21', reason_code: null, updated_at: '2026-10-21T00:00:00Z' },
      }).success,
    ).toBe(false)
  })
})

describe('安装命令的内核层防御开关', () => {
  const cmd = "curl -fsSL 'https://p.example.com/pdnd/install.sh' | sudo bash -s -- --panel 'p.example.com:9443' --ca-sha256 'ab' --token 'tok'"
  it('adds the flag once at the end and removes it again', () => {
    const on = installCommandWith(cmd, true)
    expect(on).toBe(`${cmd} --kernel-defense`)
    expect(installCommandWith(on, true)).toBe(on)
    expect(installCommandWith(on, false)).toBe(cmd)
    expect(installCommandWith(cmd, false)).toBe(cmd)
  })
  it('leaves the token and every other argument untouched', () => {
    expect(installCommandWith(cmd, true).startsWith(cmd)).toBe(true)
    // 令牌里恰好出现这个词也不会被当成参数去掉：只认命令末尾的独立参数
    const odd = cmd.replace("'tok'", "'a --kernel-defense b'")
    expect(installCommandWith(odd, false)).toBe(odd)
    expect(installCommandWith(`${cmd}\n`, true)).toBe(`${cmd} --kernel-defense`)
  })
})

describe('groupHealthLines', () => {
  const g = (node_id: string, group: string, member: string, up: boolean) => ({ node_id, group, member, up })
  it('离线不显示', () => {
    expect(groupHealthLines({ online: false, outbound_groups: [g('a', 'best', 'jp', false)] })).toEqual([])
  })
  it('按组汇总，任一节点报不通就算被跳过，保持先后', () => {
    const got = groupHealthLines({
      online: true,
      outbound_groups: [g('a', 'best', 'jp', false), g('a', 'best', 'direct', true), g('b', 'best', 'jp', true), g('b', 'cn', 'hk', true)],
    })
    expect(got).toEqual([
      { group: 'best', members: [{ member: 'jp', up: false }, { member: 'direct', up: true }], down: 1 },
      { group: 'cn', members: [{ member: 'hk', up: true }], down: 0 },
    ])
  })
})

describe('单台机器升级', () => {
  const opt = (available: boolean, reason: string | null) => ({ available, target_version: 'v2026.12.2', reason })
  const checked = '2026-12-02T10:00:00Z'
  const schema = serverInstance.shape.upgrade

  it('旧面板缺省自检，离线即使带着旧结果也不显示', () => {
    const old = schema.parse(opt(true, null))
    expect(instancePreflightLine({ online: true, upgrade: old })).toBe('旧进程与回退副本未核实')
    const upgrade = schema.parse({ ...old, preflight: { process: 'clear', backup: 'verified', checked_at: checked } })
    expect(upgrade.preflight?.checked_at).toBe(checked)
    expect(instancePreflightLine({ online: false, upgrade })).toBeNull()
    expect(instancePreflightLine({ online: true, upgrade })).toBe('无旧进程 · 回退副本匹配且在窗口内，不保证可退')
  })

  it('旧版节点提示人工核实，仍按面板给的升级选项显示按钮', () => {
    const upgrade = schema.parse({ ...opt(true, null), preflight: { process: 'legacy', backup: 'unknown', checked_at: null } })
    expect(instancePreflightLine({ online: true, upgrade })).toBe('旧版不支持自检，升级前请人工核实旧进程和回退副本')
    expect(instanceUpgradeOffer({ identity_status: 'active', upgrade })).toBe('v2026.12.2')
  })

  it('没有新鲜结果不能算通过', () => {
    const upgrade = schema.parse({ ...opt(false, 'preflight_unknown'), preflight: { process: 'unknown', backup: 'unknown', checked_at: null } })
    expect(instancePreflightLine({ online: true, upgrade })).toBe('旧进程未核实 · 回退副本未核实')
  })

  it.each([
    ['missing', '缺失'],
    ['invalid', '无效'],
    ['mismatch', '不匹配'],
    ['unverified', '缺少比对记录'],
    ['expired', '匹配，但回退窗口已过'],
  ])('旧进程排空时也单独说明回退副本：%s', (backup, text) => {
    const upgrade = schema.parse({ ...opt(false, 'draining'), preflight: { process: 'draining', backup, checked_at: checked } })
    expect(instancePreflightLine({ online: true, upgrade })).toContain(`旧进程正在排空连接 · 回退副本${text}`)
  })

  it('只有身份有效且自己能升的机器给按钮', () => {
    expect(instanceUpgradeOffer({ identity_status: 'active', upgrade: opt(true, null) })).toBe('v2026.12.2')
    expect(instanceUpgradeOffer({ identity_status: 'active', upgrade: opt(false, 'up_to_date') })).toBeNull()
    expect(instanceUpgradeOffer({ identity_status: 'revoked', upgrade: opt(true, null) })).toBeNull()
  })
  it('结果提示写机器名与原因', () => {
    const id = '018e0000-0000-7000-8000-0000000000a0'
    expect(instanceUpgradeToast({ target_version: 'v2', results: [{ server_id: id, ok: true, reason: null }] }, 'hk-2')).toEqual({ text: '已向「hk-2」下发升级到 v2', tone: 'ok' })
    expect(instanceUpgradeToast({ target_version: 'v2', results: [{ server_id: id, ok: false, reason: 'in_progress' }] }, 'hk-2')).toEqual({ text: '「hk-2」没有发起升级：正在升级', tone: 'danger' })
  })
})
