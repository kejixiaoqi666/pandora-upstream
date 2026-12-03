import { useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, useToast } from '../../../ui'
import { useFailure, useInvalidateNodes } from './queries'
import { adminNodeSchema, type NodeRow } from './schemas'

type SaleNode = Pick<NodeRow, 'id' | 'name' | 'row_version' | 'serving_status' | 'allow_standalone_sale'>

/** 切换节点的独立售卖资格；列表行菜单与访问编辑区共用。PATCH 只带 row_version 与开关，失败后刷新拿最新版本。 */
export function useToggleStandaloneSale() {
  const api = useApi()
  const fail = useFailure()
  const toast = useToast()
  const invalidate = useInvalidateNodes()
  return async (node: SaleNode): Promise<boolean> => {
    const next = !node.allow_standalone_sale
    try {
      await api.request(`v1/nodes/${encodeURIComponent(node.id)}`, adminNodeSchema, { method: 'PATCH', body: { row_version: node.row_version, allow_standalone_sale: next } })
      await invalidate()
      toast(`${node.name} 已${next ? '允许' : '关闭'}独立售卖`, 'ok')
      return true
    } catch (e) {
      fail(e)
      await invalidate()
      return false
    }
  }
}

/** 节点只控制售卖资格，价格与销售规则留在所属套餐。 */
export function StandaloneSale({ node }: { node: SaleNode }) {
  const toggleSale = useToggleStandaloneSale()
  const [busy, setBusy] = useState(false)
  const toggle = async () => {
    setBusy(true)
    try {
      await toggleSale(node)
    } finally {
      setBusy(false)
    }
  }
  return <Button size="xs" variant="link" busy={busy} disabled={node.serving_status === 'retired'} aria-label={`${node.name} ${node.allow_standalone_sale ? '关闭' : '允许'}独立售卖`} onClick={() => void toggle()}>{node.allow_standalone_sale ? '独立售卖已开' : '允许独立售卖'}</Button>
}
