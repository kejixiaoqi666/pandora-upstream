import { describe, expect, it } from 'vitest'
import { announcementRowEntries, announcementWithdrawPlan } from './announce-actions'

const a = (status: string) => ({ status, publish_at: null }) as never

describe('公告行菜单与批量撤回', () => {
  it('已发布与定时的可撤回，草稿与已撤回的灰着写原因', () => {
    expect(announcementRowEntries(a('published')).find((e) => e.key === 'withdraw')?.reason).toBeNull()
    expect(announcementRowEntries(a('scheduled')).find((e) => e.key === 'withdraw')?.reason).toBeNull()
    expect(announcementRowEntries(a('draft')).find((e) => e.key === 'withdraw')?.reason).toContain('草稿')
    expect(announcementRowEntries(a('withdrawn')).find((e) => e.key === 'withdraw')?.reason).toBe('已撤回')
  })

  it('已撤回的只读，菜单里写「查看」', () => {
    expect(announcementRowEntries(a('withdrawn'))[0]?.label).toBe('查看')
    expect(announcementRowEntries(a('published'))[0]?.label).toBe('编辑')
  })

  it('批量撤回只动已发布与定时的', () => {
    const rows = [a('published'), a('draft'), a('scheduled'), a('withdrawn')]
    expect(announcementWithdrawPlan(rows)).toEqual({ todo: [rows[0], rows[2]], skipped: [rows[1], rows[3]] })
  })
})
