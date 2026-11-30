import type { AdminScreenProps } from '../index'
import { ServerDetailPage } from '../nodes/ServerDetailPage'
import { ServersTab } from '../nodes/ServersTab'

// 服务器模块（11-10 从「节点与服务器」拆出，侧栏单独一项）：只做分发，页面组件仍在 nodes/ 目录里。
// 地址 /servers（列表，筛选在查询串）与 /servers/<服务器 id>（详情，外框 DETAIL_ROUTES 已登记）。
export default function Servers({ rest }: AdminScreenProps) {
  return rest[0] ? <ServerDetailPage id={rest[0]} /> : <ServersTab />
}
