import { formatPercentFine } from '../../../core/format'
import { QueryView } from '../../../ui'
import { Row, RowList, SectionTitle } from '../../kit'
import css from '../nodes/nodes.module.css'
import { useServerPeerLoss } from '../nodes/queries'
import type { PeerLoss } from './schemas'

const TOP = 5

/** 后端给的是千分数 */
const pct = (permille: number): string => formatPercentFine(permille / 1000)

/** 前几名占掉的重传份额之外，剩下流量的重传率；后端没给（没有其余流量）就不写 */
function summary(d: PeerLoss): string {
  const base = `近 ${d.window_hours} 小时整机重传 ${pct(d.total_retrans_permille)}`
  if (d.rest_retrans_permille === null || d.peers.length === 0) return base
  return `${base}；去掉下面这些网段后 ${pct(d.rest_retrans_permille)}`
}

/** 服务器详情的「网络」：重传最高的客户端网段，分清是机器问题还是个别用户线路 */
export function ServerPeerLoss({ serverId }: { serverId: string }) {
  const q = useServerPeerLoss(serverId)
  return (
    <section>
      <SectionTitle>网络</SectionTitle>
      <QueryView query={q} empty={<div className={css.faint}>还没有重传数据（节点版本较旧或刚接入）</div>} isEmpty={(d) => d.peers.length === 0}>
        {(d) => (
          <>
            <div className={css.faint}>{summary(d)}</div>
            <RowList label="重传最高的客户端网段">
              {d.peers
                .filter((p) => p.prefix !== '')
                .slice(0, TOP)
                .map((p) => (
                  <Row
                    key={p.prefix}
                    title={p.prefix}
                    meta={`${p.conns} 条连接 · 占整机重传 ${pct(p.share_of_retrans_permille)}`}
                    value={pct(p.retrans_permille)}
                  />
                ))}
            </RowList>
          </>
        )}
      </QueryView>
    </section>
  )
}
