import { describe, expect, it } from 'vitest'
import type { TableColumn } from '../../../ui'
import { orderColumns } from '../billing/OrdersTab'
import { userColumns } from './UserList'

// 12-06 回归：1280 宽屏幕（后台最常见的笔记本宽度）上，表格的定宽列加起来不能把弹性列挤没。
// 内容区 = 1280 − 侧栏 232 − 页边距 32×2 = 984；≤1339 时 hideBelow 'tight' / 'narrow' 的列已收起（ui/Table.module.css）。
// 改前：用户表弹性的「用户」列只剩约 116px（25 行邮箱全被截成「zhan…」）；订单表定宽列合计 1058px，比内容区还宽，最右一列被裁掉。
const CONTENT_1280 = 984
const PICK_COL = 38

function fixedWidthAt1280<T>(cols: TableColumn<T>[], pick: boolean): number {
  return cols.filter((c) => !c.hideBelow && c.width).reduce((sum, c) => sum + parseInt(c.width!, 10), pick ? PICK_COL : 0)
}

describe('1280 宽屏幕上列宽放得下', () => {
  it('用户表：「用户」列至少 240px，放得下常见邮箱', () => {
    const fixed = fixedWidthAt1280(userColumns(new Date(), () => {}), true)
    expect(CONTENT_1280 - fixed).toBeGreaterThanOrEqual(240)
  })

  it('订单表：定宽列合计不超过内容区，用户、套餐两列各至少 120px', () => {
    const cols = orderColumns(() => {}, '套餐')
    const fixed = fixedWidthAt1280(cols, false)
    const flexible = cols.filter((c) => !c.hideBelow && !c.width).length
    expect(fixed).toBeLessThanOrEqual(CONTENT_1280)
    expect((CONTENT_1280 - fixed) / flexible).toBeGreaterThanOrEqual(120)
  })
})
