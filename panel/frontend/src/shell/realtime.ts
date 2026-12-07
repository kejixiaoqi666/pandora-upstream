import { useEffect, useState } from 'react'
import { isApiError } from '../core/api-error'
import { createRealtimeInvalidator } from '../core/query'
import { openEventStream } from '../core/sse'
import { useRuntime } from './runtime'

// ---------------------------------------------------------------------------
// 实时事件：登录后连 GET v1/events，事件交给失效器按 meta.topics 刷新查询。
// 只有外框用，单独一个文件：事件流解析（core/sse）跟外框分包走，不进登录前的主包。
// unavailable = 4xx 停止。
// ---------------------------------------------------------------------------
export type RealtimeStatus = 'off' | 'connecting' | 'open' | 'reconnecting' | 'unavailable'

export function useRealtime(enabled: boolean): RealtimeStatus {
  const { api, queryClient } = useRuntime()
  const [status, setStatus] = useState<RealtimeStatus>('connecting')

  useEffect(() => {
    if (!enabled) return
    const invalidator = createRealtimeInvalidator(queryClient)
    let opened = false
    let close: (() => void) | null = null
    // 页面隐藏时断开，可见时重连并全部重拉：与查询轮询在后台标签页暂停的口径一致，
    // 否则后台标签页靠事件流到点重连不断续上会话，后台的「空闲过期」永远不触发。
    const start = () => {
      if (close) return
      close = openEventStream({
        connect: async (signal) => {
          setStatus(opened ? 'reconnecting' : 'connecting')
          return api.openStream('v1/events', signal)
        },
        onOpen: ({ reconnected }) => {
          if (reconnected || opened) invalidator.onReconnect()
          opened = true
          setStatus('open')
        },
        onEvent: (event) => invalidator.onEvent(event.event),
        onStop: (error) => setStatus(isApiError(error) && error.status !== 401 ? 'unavailable' : 'off'),
      })
    }
    const pause = () => {
      close?.()
      close = null
    }
    // 4xx 停下的流（onStop）不因切回页面重开：close 仍非空，start 直接返回
    const onVisibility = () => (document.visibilityState === 'hidden' ? pause() : start())
    if (document.visibilityState !== 'hidden') start()
    document.addEventListener('visibilitychange', onVisibility)
    return () => {
      document.removeEventListener('visibilitychange', onVisibility)
      pause()
      invalidator.dispose()
      setStatus('off')
    }
  }, [enabled, api, queryClient])

  return enabled ? status : 'off'
}
