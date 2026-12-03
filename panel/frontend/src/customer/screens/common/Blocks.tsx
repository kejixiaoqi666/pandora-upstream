import { useState } from 'react'
import { isApiError } from '../../../core/api'
import { errorRef } from '../../../core/error-ref'
import { Button, Empty } from '../../../ui'
import { Btn, Sheet } from '../../kit'
import { useAppearance } from '../../queries'
import { skinOf } from '../../skin'
import css from './common.module.css'

/** 契约 GET v1/appearance：slot 内容是服务端净化过的 HTML；与登录页 customer.login.notice 同一做法。 */
export function Slot({ name }: { name: string }) {
  const html = useAppearance().data?.slots[name]
  if (!html) return null
  return <div className={css.slot} dangerouslySetInnerHTML={{ __html: html }} />
}

// 顶栏界面里的「用户须知」只在本次打开页面后首次进来时弹一次（不落本地存储，刷新后再弹），经典界面仍是页内说明
let noticeShown = false

/** 选购页说明：经典界面是页内的插槽，顶栏界面（ez-theme 的做法）是进页面时弹出的「用户须知」。 */
export function SlotNotice({ name }: { name: string }) {
  const appearance = useAppearance().data
  const html = appearance?.slots[name]
  const [open, setOpen] = useState(() => !noticeShown)
  if (!html) return null
  if (skinOf(appearance) !== 'topnav') return <Slot name={name} />
  const close = () => {
    noticeShown = true
    setOpen(false)
  }
  return (
    <Sheet
      open={open}
      onClose={close}
      title="用户须知"
      actions={
        <Btn size="sm" onClick={close}>
          我知道了
        </Btn>
      }
    >
      <div className={css.slot} dangerouslySetInnerHTML={{ __html: html }} />
    </Sheet>
  )
}

/** 卡片内的加载失败：bare 空状态 + 重试；网络断开与服务端错误给不同的现状句。 */
export function LoadError({ error, onRetry, what = '内容' }: { error: unknown; onRetry: () => void; what?: string }) {
  const offline = isApiError(error, 'network_error')
  // 读取失败有排障编号就带上（与 ui/QueryView 同口径，不分 4xx / 5xx）
  const ref = errorRef(error)
  const reason = offline ? '检查网络后重试。' : error instanceof Error && error.message ? error.message : '稍后重试。'
  return (
    <Empty
      bare
      title={offline ? '网络连接失败' : `${what}加载失败`}
      description={ref ? `${reason}（排障编号 ${ref}）` : reason}
      action={
        <Button size="sm" onClick={onRetry}>
          重试
        </Button>
      }
    />
  )
}
