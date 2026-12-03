import { useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { Switch, useToast } from '../../../ui'
import { useFailure, useInvalidateNodes } from './queries'
import { adminNodeSchema, type NodeRow } from './schemas'
import css from './xb.module.css'

type RelayOnlyNode = Pick<NodeRow, 'id' | 'name' | 'row_version' | 'serving_status' | 'relay_only'>

/** 订阅里只出中转线、不出节点自己的直连线（入口转发在别的面板做）；没有启用的中转时后端照常出节点自己的线。PATCH 只带 row_version 与开关。 */
export function RelayOnlySwitch({ node }: { node: RelayOnlyNode }) {
  const api = useApi()
  const fail = useFailure()
  const toast = useToast()
  const invalidate = useInvalidateNodes()
  const [busy, setBusy] = useState(false)
  const toggle = async (next: boolean) => {
    setBusy(true)
    try {
      await api.request(`v1/nodes/${encodeURIComponent(node.id)}`, adminNodeSchema, { method: 'PATCH', body: { row_version: node.row_version, relay_only: next } })
      await invalidate()
      toast(next ? `${node.name} 的订阅只出中转线` : `${node.name} 的订阅恢复出直连线`, 'ok')
    } catch (e) {
      fail(e)
      await invalidate()
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className={css.cardDesc}>
      <Switch
        checked={node.relay_only}
        aria-label={`${node.name} 订阅只出中转线`}
        disabled={node.serving_status === 'retired' || busy}
        onChange={(e) => void toggle(e.target.checked)}
      />{' '}
      订阅里只出中转线，不出本节点自己的线路（需要至少一条启用的中转才生效；落地地址不会出现在订阅里）
    </div>
  )
}
