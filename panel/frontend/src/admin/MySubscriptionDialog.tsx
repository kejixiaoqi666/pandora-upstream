import { useQuery } from '@tanstack/react-query'
import { z } from 'zod'
import { useApi } from '../shell/runtime'
import { Button, Modal, QueryView } from '../ui'
import { CopyButton } from './kit'
import css from './MySubscriptionDialog.module.css'

const linksSchema = z.object({
  links: z.array(
    z.object({
      subscription_id: z.string(),
      url: z.string(),
      fetch_count: z.number(),
      last_fetched_at: z.string().nullable(),
      distinct_sources_24h: z.number(),
      expired: z.boolean(),
    }),
  ),
})

/** 管理员自己的订阅链接：订阅里是全部在线节点（含只给管理员用的权限组），只在打开对话框时取，不缓存（链接含令牌） */
export function MySubscriptionDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  return open ? <MySubscriptionBody onClose={onClose} /> : null
}

function MySubscriptionBody({ onClose }: { onClose: () => void }) {
  const api = useApi()
  const query = useQuery({
    queryKey: ['admin', 'me', 'subscription-links'],
    queryFn: ({ signal }) => api.get('v1/me/subscription-links', linksSchema, { signal }),
    gcTime: 0,
    staleTime: 0,
  })
  return (
    <Modal
      open
      title="我的订阅"
      onClose={onClose}
      actions={
        <Button size="dialog" variant="ghost" onClick={onClose}>
          关闭
        </Button>
      }
    >
      <div className={css.body}>
        <p className={css.note}>这是你这个管理员账号自己的订阅链接，里面是全部在线节点（含只给管理员用的权限组）。导入到客户端即可测线路，不要发给别人。</p>
        <QueryView query={query} rows={2} isEmpty={(d) => d.links.length === 0} empty={<p className={css.note}>这个账号名下还没有订阅：到「用户」里给它开通一份套餐后，这里会出现链接。</p>}>
          {(data) => (
            <>
              {data.links.map((l) => (
                <div key={l.subscription_id} className={css.item}>
                  <div className={css.row}>
                    <div className={css.url}>{l.url}</div>
                    <CopyButton value={l.url} label="复制订阅链接" />
                  </div>
                  <div className={css.meta}>{l.expired ? '已过期' : `近 24 小时 ${l.distinct_sources_24h} 个来源拉取过，累计 ${l.fetch_count} 次`}</div>
                </div>
              ))}
            </>
          )}
        </QueryView>
      </div>
    </Modal>
  )
}
