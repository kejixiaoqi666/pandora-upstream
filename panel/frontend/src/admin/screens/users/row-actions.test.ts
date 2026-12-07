import { describe, expect, it } from 'vitest'
import type { UserStatus } from './schemas'
import { BULK_LABEL, bulkPlan, isDialogAction, isStatusAction, outcomeSummary, rowActions, runBulk, splitActions, STATUS_ACTIONS } from './row-actions'

const row = (status: UserStatus, hasSub = true) => ({ status, hasSub })

describe('rowActions', () => {
  it('正常账号：行菜单与详情页共用这一份，顺序固定，全部能点（没订阅的订阅类灰着写原因）', () => {
    const a = rowActions(row('active'))
    expect(a.map((x) => x.key)).toEqual([
      'detail',
      'email',
      'note',
      'referrer',
      'password',
      'mail',
      'balance',
      'order',
      'reveal',
      'rotate',
      'resetTraffic',
      'orders',
      'traffic',
      'disable',
      'ban',
      'insider',
      'delete',
      'purge',
    ])
    expect(a.every((x) => x.reason === null)).toBe(true)
    const none = rowActions(row('active', false))
    expect(none.find((x) => x.key === 'reveal')?.reason).toBe('这个用户没有订阅')
    expect(none.find((x) => x.key === 'rotate')?.reason).toBe('这个用户没有订阅')
    expect(none.find((x) => x.key === 'resetTraffic')?.reason).toBe('这个用户没有订阅')
    expect(none.find((x) => x.key === 'order')?.reason).toBeNull()
    expect(none.find((x) => x.key === 'email')?.reason).toBeNull()
  })

  it('分隔线：查看 / 资料 / 订阅与订单 / 流量 / 账号处置 五组', () => {
    const a = rowActions(row('active'))
    expect(a.filter((x) => x.separator).map((x) => x.key)).toEqual(['email', 'balance', 'orders', 'disable'])
  })

  it('停用或封禁的账号：「停用」「封禁」换成「启用」', () => {
    for (const status of ['suspended', 'banned'] as const) {
      const keys = rowActions(row(status)).map((x) => x.key)
      expect(keys).toContain('enable')
      expect(keys).not.toContain('disable')
      expect(keys).not.toContain('ban')
    }
  })

  it('已注销：只能看详情与订单，其余灰着写「账号已注销」；注销是红字', () => {
    const a = rowActions(row('deleted'))
    const enabled = a.filter((x) => x.reason === null).map((x) => x.key)
    expect(enabled).toEqual(['detail', 'orders', 'traffic', 'purge'])
    expect(a.find((x) => x.key === 'delete')).toMatchObject({ danger: true, reason: '账号已注销' })
    expect(a.find((x) => x.key === 'password')?.reason).toBe('账号已注销')
  })

  it('待审核、未激活这类账号不能直接停用或封禁', () => {
    expect(rowActions(row('pending')).find((x) => x.key === 'disable')?.reason).toBe('只有正常的账号才能停用')
    expect(rowActions(row('pending')).find((x) => x.key === 'ban')?.reason).toBe('只有正常的账号才能封禁')
  })

  it('要弹对话框的、点了就做的、只是跳转的分得清', () => {
    const active = rowActions(row('active'))
    expect(active.filter((x) => isDialogAction(x.key)).map((x) => x.key)).toEqual(['email', 'note', 'referrer', 'password', 'mail', 'balance', 'reveal', 'rotate', 'resetTraffic', 'insider', 'delete', 'purge'])
    expect(active.filter((x) => isStatusAction(x.key)).map((x) => x.key)).toEqual(['disable', 'ban'])
    expect(STATUS_ACTIONS).toEqual({ disable: 'suspended', ban: 'banned', enable: 'active' })
    for (const nav of ['detail', 'order', 'orders', 'traffic'] as const) {
      expect(isDialogAction(nav)).toBe(false)
      expect(isStatusAction(nav)).toBe(false)
    }
  })
})

describe('splitActions', () => {
  it('一级连「更多」不超过 8 项：常用的按组排，其余一项不少地进「更多」', () => {
    for (const status of ['active', 'suspended', 'banned', 'deleted', 'pending'] as const) {
      const all = rowActions(row(status))
      const { primary, more } = splitActions(all)
      expect(primary.length + 1).toBeLessThanOrEqual(8)
      expect([...primary, ...more].map((x) => x.key).sort()).toEqual(all.map((x) => x.key).sort())
    }
    const { primary, more } = splitActions(rowActions(row('active')))
    expect(primary.map((x) => x.key)).toEqual(['detail', 'balance', 'reveal', 'rotate', 'resetTraffic', 'password', 'disable'])
    expect(primary.filter((x) => x.separator).map((x) => x.key)).toEqual(['balance', 'disable'])
    expect(primary.find((x) => x.key === 'disable')?.danger).toBe(true)
    expect(more.map((x) => x.key)).toEqual(['email', 'note', 'referrer', 'mail', 'order', 'orders', 'traffic', 'ban', 'insider', 'delete', 'purge'])
  })

  it('停用或封禁的账号：「启用」在一级（行上不再常驻启停按钮）', () => {
    const { primary } = splitActions(rowActions(row('suspended')))
    expect(primary.map((x) => x.key)).toContain('enable')
  })
})

describe('bulkPlan', () => {
  const rows: Array<{ status: UserStatus }> = [{ status: 'active' }, { status: 'suspended' }, { status: 'banned' }, { status: 'deleted' }, { status: 'pending' }]
  it('停用只给正常的，启用只给停用或封禁的，注销与调组给没注销的', () => {
    expect(bulkPlan(rows, 'disable').todo).toHaveLength(1)
    expect(bulkPlan(rows, 'enable').todo).toHaveLength(2)
    expect(bulkPlan(rows, 'delete').todo).toHaveLength(4)
    expect(bulkPlan(rows, 'group').todo).toHaveLength(4)
    expect(bulkPlan(rows, 'disable').skipped).toHaveLength(4)
  })
  it('四种批量都有叫法', () => {
    expect(Object.values(BULK_LABEL)).toEqual(['停用', '启用', '调整用户组', '注销'])
  })
})

describe('runBulk 与汇总', () => {
  it('逐个做完：一个失败不影响其余，并发不超过上限', async () => {
    let live = 0
    let peak = 0
    const out = await runBulk(
      [1, 2, 3, 4, 5, 6, 7],
      async (n) => {
        live += 1
        peak = Math.max(peak, live)
        await new Promise((r) => setTimeout(r, 5))
        live -= 1
        if (n === 3) throw new Error('boom')
      },
      (n) => `用户${n}`,
      (e) => (e instanceof Error ? e.message : '失败'),
      3,
    )
    expect(out.done).toBe(6)
    expect(out.failed).toEqual([{ label: '用户3', message: 'boom' }])
    expect(peak).toBeLessThanOrEqual(3)
  })

  it('空名单直接返回', async () => {
    expect(await runBulk([], async () => {}, () => '', () => '')).toEqual({ done: 0, failed: [] })
  })

  it('汇总一句话：成功、跳过、失败（只列前两条原因）', () => {
    expect(outcomeSummary('disable', { done: 3, failed: [] }, 0)).toEqual({ text: '停用成功 3 个', tone: 'ok' })
    const s = outcomeSummary(
      'delete',
      { done: 1, failed: [{ label: 'a', message: '有未打款提现' }, { label: 'b', message: 'x' }, { label: 'c', message: 'y' }] },
      2,
    )
    expect(s.tone).toBe('danger')
    expect(s.text).toBe('注销成功 1 个，跳过 2 个（不适用），失败 3 个（a：有未打款提现；b：x…）')
  })
})
