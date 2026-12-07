import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { HoldButton } from '../../../ui'
import { UK, useInvalidateUsers } from './queries'
import { ActionModal } from '../../kit'
import { statusConfirmView } from './status-action'

// 2026-12-06 xiaobai「高风险操作都加上长按确认」：停用、封禁、注销这类撤销不回来的，按钮是「按住××」，单击不生效。
// 哪些操作算高风险、确认在哪个文件，由 tests/high-risk-confirm.test.ts 统一守着；这里守用户页自己的两件事。
describe('用户页的长按确认', () => {
  const noop = () => {}

  it('ActionModal 传了 holdButton 就只放长按键，不再有单击的确认键', () => {
    const out = renderToStaticMarkup(
      <ActionModal open title="注销 a@example.test？" busy={false} confirm="注销" tone="danger" holdButton={<HoldButton onConfirm={noop}>按住注销</HoldButton>} onCancel={noop} onConfirm={noop}>
        <p>正文</p>
      </ActionModal>,
    )
    expect(out).toContain('按住注销')
    expect(out).not.toMatch(/>注销<\/button>/)
  })

  it('停用、封禁的确认框写清后果；是管理员时多一条风险', () => {
    const user = { id: 'u1', email: 'zhang.wei@example.com', status: 'active' as const }
    const off = statusConfirmView(user, 'suspended')
    expect(off.title).toBe('停用 zhang.wei@example.com？')
    expect(off.confirmLabel).toBe('按住停用')
    expect(off.consequence).toContain('登录会话失效')
    expect(off.risks).toEqual([])

    const ban = statusConfirmView({ ...user, is_admin: true }, 'banned')
    expect(ban.confirmLabel).toBe('按住封禁')
    expect(ban.risks.map((r) => r.title)).toEqual(['这是管理员账号'])
  })
})

// 问题清单第 18 条：调余额、停用之后，用户详情的「操作记录」要跟着刷新（原来 useInvalidateUsers 不管它，最多 2 分钟是旧的）
describe('useInvalidateUsers', () => {
  it('连时间线一起标成过期', async () => {
    const client = new QueryClient()
    const key = [...UK, 'timeline', 'u1', '', 0]
    client.setQueryData(key, { events: [] })
    let invalidate: (() => Promise<unknown>) | undefined
    function Probe() {
      invalidate = useInvalidateUsers()
      return null
    }
    renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <Probe />
      </QueryClientProvider>,
    )
    await invalidate!()
    expect(client.getQueryState(key)?.isInvalidated).toBe(true)
  })
})
