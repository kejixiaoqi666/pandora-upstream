import { SectionTitle } from '../../kit'
import css from './detail.module.css'
import { NodeAccess } from './NodeAccess'
import { NodeGrants } from './NodeGrants'
import { NodeRouting } from './NodeRouting'
import { NodeTraffic } from './NodeTraffic'
import type { NodeRow } from './schemas'

/** 「设置」页签：路由、流量与标签、访问三段编辑器直接铺在一页上，不再开弹窗；各段改完各自保存 */
export function NodeSettings({ node, baseRate }: { node: NodeRow; baseRate: number | null }) {
  if (node.serving_status === 'retired') {
    return <p className={css.faint}>这个节点已下线，设置不能再改；需要的话直接删除。</p>
  }
  return (
    <div className={css.stack}>
      <section>
        <SectionTitle>路由</SectionTitle>
        <NodeRouting nodeId={node.id} />
      </section>
      <section>
        <SectionTitle>流量与标签</SectionTitle>
        <NodeTraffic node={node} baseRate={baseRate} />
      </section>
      <section>
        <SectionTitle>访问</SectionTitle>
        <NodeAccess node={node} />
      </section>
      <section>
        <SectionTitle>单独授权的用户</SectionTitle>
        <NodeGrants nodeId={node.id} />
      </section>
    </div>
  )
}
