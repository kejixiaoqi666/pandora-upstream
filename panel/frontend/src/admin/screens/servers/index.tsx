import type { AdminScreenProps } from '../index'
import { ServerDetailPage } from './ServerDetailPage'
import { ServersTab } from './ServersTab'

// 服务器模块（11-10 从「节点与服务器」拆出，侧栏单独一项）；页面都在本目录（12-07 从 nodes/ 搬来），与节点共用的 infra、schemas、queries、logic 仍在 nodes/。
// 地址 /servers（列表，筛选在查询串）与 /servers/<服务器 id>（详情，外框 DETAIL_ROUTES 已登记）。
export default function Servers({ rest }: AdminScreenProps) {
  return rest[0] ? <ServerDetailPage id={rest[0]} /> : <ServersTab />
}
