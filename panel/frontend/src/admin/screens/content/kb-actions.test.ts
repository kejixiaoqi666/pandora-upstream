import { describe, expect, it } from 'vitest'
import { kbArchivePlan, kbRowEntries } from './kb-actions'

const page = {} as never

describe('知识库行菜单与批量归档', () => {
  it('有已发布版本才能归档，否则灰着写原因', () => {
    expect(kbRowEntries({ published: page, archived: false }).find((e) => e.key === 'archive')?.reason).toBeNull()
    expect(kbRowEntries({ published: null, archived: true }).find((e) => e.key === 'archive')?.reason).toBe('已归档')
    expect(kbRowEntries({ published: null, archived: false }).find((e) => e.key === 'archive')?.reason).toContain('还没有发布')
  })

  it('批量归档只动有已发布版本的', () => {
    const rows = [{ published: page }, { published: null }]
    expect(kbArchivePlan(rows)).toEqual({ todo: [rows[0]], skipped: [rows[1]] })
  })
})
