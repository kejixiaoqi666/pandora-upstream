// 分销中心单份订阅的重置链接与销毁确认（从 index.tsx 拆出）

import { useState } from 'react'
import { formatMoney } from '../../../core/format'
import { DangerConfirm, HoldButton, useToast } from '../../../ui'
import { Btn, Sheet } from '../../kit'
import { copyText } from '../../../core/clipboard'
import { endsIntent, useIntentKey } from '../common/intent'
import { useDestroy, useDestroyPreview, useRotate } from './queries'
import { destroyConsequence, linkTail } from './logic'
import type { ResellerItem } from './schemas'
import css from './Reseller.module.css'

export function RotateSheet({ item, onClose }: { item: ResellerItem | null; onClose: () => void }) {
  const toast = useToast()
  const rotate = useRotate()
  const key = useIntentKey()
  const [fresh, setFresh] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)

  function close() {
    setFresh(null)
    setError(null)
    onClose()
  }

  // 那位客户的所有设备断开、影响他人，确认键长按（design-spec-customer 第 9 节）；失败抛出，按钮退回初始状态
  async function go() {
    if (!item) return
    setError(null)
    try {
      const r = await rotate.mutateAsync({ id: item.id, key: key.keyFor(item.id) })
      key.reset()
      setFresh(r.link)
    } catch (e) {
      if (endsIntent(e)) key.reset()
      setError((e instanceof Error && e.message) || '没重置成，请稍后再试')
      throw e
    }
  }

  async function copy() {
    if (fresh && (await copyText(fresh))) toast('新链接已复制')
    else toast('复制失败，请手动选中复制', 'danger')
  }

  return (
    <Sheet
      open={item !== null}
      onClose={close}
      title={fresh ? '已重置链接' : '重置这份的订阅链接？'}
      dismissible={!rotate.isPending}
      actions={
        fresh ? (
          <Btn tone="hot" onClick={() => void copy()}>
            复制新链接
          </Btn>
        ) : (
          <>
            <Btn tone="soft" onClick={close} disabled={rotate.isPending}>
              不重置
            </Btn>
            <HoldButton onConfirm={go} confirmAgainLabel="再点一次确认重置链接" doneLabel="已重置">
              按住重置链接
            </HoldButton>
          </>
        )
      }
    >
      {fresh ? (
        <code className={css.link}>{fresh}</code>
      ) : (
        item && (
          <p className={css.p}>
            「{item.label || item.plan_name}」的旧链接（{linkTail(item.link)}）马上失效，客户要重新添加新链接。到期日、流量和客户账号都不变。
          </p>
        )
      )}
      {error && (
        <p className={css.error} role="alert">
          {error}
        </p>
      )}
    </Sheet>
  )
}

/** 销毁：打开时先预估按哪种规则退、退多少，再长按确认 */
export function DestroyConfirm({ item, onClose }: { item: ResellerItem | null; onClose: () => void }) {
  const toast = useToast()
  const preview = useDestroyPreview(item?.id ?? null)
  const destroy = useDestroy()
  const key = useIntentKey()
  const consequence = preview.isError
    ? `预估没拿到：${preview.error.message}`
    : preview.data
      ? destroyConsequence(preview.data)
      : '正在预估能退多少…'

  return (
    <DangerConfirm
      open={item !== null}
      onClose={onClose}
      title={`销毁「${item ? item.label || item.plan_name : ''}」`}
      consequence={consequence}
      keeps="已扣的钱按上面的规则退回余额，订单记录照留。"
      risks={preview.data ? [] : undefined}
      confirmLabel="按住销毁"
      confirmAgainLabel="再点一次确认销毁"
      onConfirm={async () => {
        if (!item) return
        try {
          const r = await destroy.mutateAsync({ id: item.id, key: key.keyFor(item.id) })
          key.reset()
          toast(r.refund > 0 ? `已销毁，退回 ${formatMoney(r.refund)} 到余额` : '已销毁')
          onClose()
        } catch (e) {
          if (endsIntent(e)) key.reset()
          throw e
        }
      }}
    />
  )
}
