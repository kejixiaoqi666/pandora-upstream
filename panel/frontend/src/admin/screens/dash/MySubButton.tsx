import { useState } from 'react'
import { Button } from '../../../ui'
import { MySubscriptionDialog } from '../../MySubscriptionDialog'

/**
 * 问候行右侧「我的订阅」：打开账户菜单里同一个「我的订阅」对话框（v1/me/subscription-links）。
 * 12-06 前这里另有一套实现（取自己的用户详情再 reveal），在没有用户记录的账号上报「资源不存在或无权访问」，与账户菜单两套口径。
 */
export function MySubButton() {
  const [open, setOpen] = useState(false)
  return (
    <>
      <Button size="sm" onClick={() => setOpen(true)}>
        我的订阅
      </Button>
      <MySubscriptionDialog open={open} onClose={() => setOpen(false)} />
    </>
  )
}
