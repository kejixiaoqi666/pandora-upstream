import type { AdminScreenProps } from '../index'
import { ChainTab } from './ChainTab'
import { DETAIL_TABS, NodeDetailPage } from './NodeDetailPage'
import { NodesTab } from './NodesTab'
import { PoolsTab } from './PoolsTab'
import { RoutingTab } from './RoutingTab'

// 节点模块：节点 / 权限组 / 路由。服务器与订阅下发 11-10 起是侧栏里单独的模块（screens/servers、screens/subscription），组件仍在本目录。
export default function Nodes({ tab, rest }: AdminScreenProps) {
  switch (tab) {
    case 'pools':
      return <PoolsTab />
    case 'chain':
      return <ChainTab />
    case 'routing':
      return <RoutingTab rest={rest} />
    default:
      return rest[0] ? (
        <NodeDetailPage id={rest[0]} tab={DETAIL_TABS.find(([k]) => k === rest[1])?.[0] ?? 'metrics'} />
      ) : (
        <NodesTab />
      )
  }
}
