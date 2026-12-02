import { useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { Button, useToast } from '../../../ui'
import { useFailure } from '../../actions'
import { useAdminMe } from '../../me'
import { revealedSchema, userDetailSchema } from '../users/api'
import { currentSubscription } from '../users/model'

/**
 * 复制我自己的订阅地址（常用操作右侧）：取当前管理员的用户详情，挑当前订阅，走与用户详情相同的
 * `POST v1/subscriptions/{id}/reveal`（不要原因、不要 reauth，审计照写）。地址只写进剪贴板，不进缓存与 state。
 */
export function CopyMySub() {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const me = useAdminMe()
  const [busy, setBusy] = useState(false)

  const copy = async () => {
    if (!me.data) return
    setBusy(true)
    try {
      const user = await api.get(`v1/users/${encodeURIComponent(me.data.user_id)}`, userDetailSchema)
      const sub = currentSubscription(user.subscriptions)
      if (!sub) {
        toast('当前管理员账号名下没有订阅', 'danger')
        return
      }
      const r = await api.post(`v1/subscriptions/${encodeURIComponent(sub.id)}/reveal`, revealedSchema, { body: {} })
      try {
        await navigator.clipboard.writeText(r.url)
        toast('已复制我的订阅地址，这次查看已写入审计')
      } catch {
        toast('浏览器不让自动复制，请到「用户」里打开自己的订阅手动复制', 'danger')
      }
    } catch (e) {
      fail(e)
    } finally {
      setBusy(false)
    }
  }

  return (
    <Button size="sm" busy={busy} disabled={!me.data} onClick={() => void copy()}>
      复制我的订阅
    </Button>
  )
}
