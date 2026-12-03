import { useEffect, useState } from 'react'
import { useRuntime } from '../shell/runtime'
import type { RealtimeStatus } from '../shell/realtime'
import { Button } from '../ui'
import { isDown, NOTICE_TEXT, realtimeNotice, STALL_MS } from './realtime-notice'
import css from './RealtimeNotice.module.css'

/**
 * 外框顶部一条窄提示：实时更新断了、页面数据可能不是最新，旁边「刷新数据」重拉当前页面在用的查询（不整页刷新）。
 * 连回来时提示自动消失；重连成功本身会让失效器把查询全部重拉（shell/realtime.ts 的 onReconnect）。
 */
export function RealtimeNotice({ status }: { status: RealtimeStatus }) {
  const { queryClient } = useRuntime()
  const down = isDown(status)
  // 每进入一次「连不上」算一段（React「随 props 调整 state」的写法，在渲染时比较上一份状态）；
  // 计时器到点只把这一段标成「已久」，连回来再断是新的一段，要重新计满 STALL_MS
  const [prevDown, setPrevDown] = useState(down)
  const [episode, setEpisode] = useState(0)
  if (prevDown !== down) {
    setPrevDown(down)
    if (down) setEpisode((e) => e + 1)
  }
  const [longEpisode, setLongEpisode] = useState<number | null>(null)
  useEffect(() => {
    if (!down) return
    const id = window.setTimeout(() => setLongEpisode(episode), STALL_MS)
    return () => window.clearTimeout(id)
  }, [down, episode])
  const [busy, setBusy] = useState(false)

  const kind = realtimeNotice(status, longEpisode === episode)
  if (!kind) return null

  const refresh = () => {
    setBusy(true)
    void queryClient.refetchQueries({ type: 'active' }).finally(() => setBusy(false))
  }

  return (
    <div className={css.bar} role="status">
      <span className={css.dot} aria-hidden="true" />
      <span className={css.text}>{NOTICE_TEXT[kind]}</span>
      <Button size="sm" busy={busy} onClick={refresh}>
        刷新数据
      </Button>
    </div>
  )
}
