import { href } from '../../../core/router'
import { formatDateTime } from '../../../core/format'
import { Empty, QueryView, Table, Tag } from '../../../ui'
import { useNow } from '../../kit'
import { grantState, sortGrants, useNodeGrants } from '../users/grants'
import css from './detail.module.css'

const SOURCE: Record<'admin' | 'order', string> = { admin: '后台授予', order: '用户购买' }

/** 节点「设置」页签里的「单独授权的用户」：只读列表；授予、换一份放、收回都在用户详情的「独立节点」里做，点邮箱过去 */
export function NodeGrants({ nodeId }: { nodeId: string }) {
  const q = useNodeGrants(nodeId)
  const now = useNow()
  return (
    <QueryView
      query={q}
      rows={3}
      isEmpty={(p) => p.grants.length === 0}
      empty={<Empty bare title="没有单独授权的用户" description="到用户详情的「独立节点」里可以把这个节点单独给某个用户；用户也可以在节点商店里单买。" />}
    >
      {(page) => (
        <Table
          boxed
          label="单独授权的用户"
          rowKey={(r) => r.id}
          rows={sortGrants(page.grants)}
          columns={[
            {
              key: 'user',
              header: '用户',
              render: (r) => <a href={href(`/users/list/${encodeURIComponent(r.user_id)}/grants`)}>{r.user_email || r.user_id.slice(0, 8)}</a>,
            },
            {
              key: 'state',
              header: '状态',
              width: '110px',
              render: (r) => {
                const s = grantState(r, now)
                return <Tag tone={s.tone}>{s.label}</Tag>
              },
            },
            { key: 'source', header: '来源', width: '100px', hideOnMobile: true, render: (r) => <span className={css.faint}>{SOURCE[r.source]}</span> },
            { key: 'exp', header: '到期', width: '150px', render: (r) => <span className={css.faint}>{r.expires_at ? formatDateTime(r.expires_at) : '长期有效'}</span> },
          ]}
          footer={<span>共 {page.grants.length} 条</span>}
        />
      )}
    </QueryView>
  )
}
