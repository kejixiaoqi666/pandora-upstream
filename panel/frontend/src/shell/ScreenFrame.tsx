import { Component, Suspense, type ReactNode } from 'react'
import { Button, Empty, Skeleton } from '../ui'
import { isChunkLoadError } from './chunk-error'
import { reportCrash } from './crash-report'
import css from './ScreenFrame.module.css'
import { reloadForNewVersion } from './stale'

/** 页面块加载中的骨架：一行工具栏 + 一块内容，300ms 内不显现（ui/Skeleton 自带延迟）。 */
function ScreenFallback() {
  return (
    <div className={css.fallback} role="status" aria-label="加载中">
      <Skeleton width={220} height={28} />
      <Skeleton height={240} radius="var(--radius-card)" />
    </div>
  )
}

interface BoundaryProps {
  /** 路由变化即重置：换到别的页面时不再显示上一页的错误 */
  resetKey: string
  children: ReactNode
}

interface BoundaryState {
  error: unknown
  key: string
  /** 已发起自动刷新（发版后旧分包取不到） */
  updating: boolean
}

class ScreenBoundary extends Component<BoundaryProps, BoundaryState> {
  state: BoundaryState = { error: null, key: this.props.resetKey, updating: false }

  static getDerivedStateFromError(error: unknown): Partial<BoundaryState> {
    return { error: error ?? new Error('unknown error') }
  }

  static getDerivedStateFromProps(props: BoundaryProps, state: BoundaryState): Partial<BoundaryState> | null {
    return props.resetKey === state.key ? null : { error: null, key: props.resetKey, updating: false }
  }

  // 分包取不到先自动刷新一次（30 秒内最多一次），用户不用点；刷了还不行才显示手动按钮
  componentDidCatch(error: unknown) {
    reportCrash('screen', error)
    if (isChunkLoadError(error)) this.setState({ updating: reloadForNewVersion() })
  }

  render() {
    const { error, updating } = this.state
    if (error === null) return this.props.children
    const stale = isChunkLoadError(error)
    if (updating) return <Empty title="页面正在更新…" description="马上就好。" />
    return (
      <Empty
        title="页面出错了"
        description={stale ? '页面资源已更新，刷新后即可继续。' : '这个页面遇到意外错误，其它页面不受影响。可以重试，或先去别的页面。'}
        action={
          <Button variant="secondary" size="sm" onClick={() => (stale ? window.location.reload() : this.setState({ error: null }))}>
            {stale ? '刷新页面' : '重试'}
          </Button>
        }
      />
    )
  }
}

export function ScreenFrame({ resetKey, children }: BoundaryProps) {
  return (
    <ScreenBoundary resetKey={resetKey}>
      <Suspense fallback={<ScreenFallback />}>{children}</Suspense>
    </ScreenBoundary>
  )
}
