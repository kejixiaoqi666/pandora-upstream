import { Component, Suspense, useEffect, useState, type ComponentType, type ReactElement, type ReactNode } from 'react'
import { BootSkeleton } from './BootSkeleton'
import { isChunkLoadError } from './chunk-error'
import { reportCrash } from './crash-report'
import { preloadable } from './preloadable'
import css from './ShellLoader.module.css'
import { reloadForNewVersion } from './stale'

export interface ShellLoaderText {
  /** 新版本已发布、旧分包取不到时的提示 */
  stale: string
  /** 其它加载错误的提示 */
  failed: string
}

/**
 * 外框懒加载：登录首屏只下载登录页，外框（各页面、导航、实时连接）登录后才取。
 * preloadShell 只调一次 load、缓存那个 promise：已登录冷启动时入口可以先调它，与 React 挂载并行下载；取回后直接渲染、不再挂起（见 preloadable.ts）。
 * 入口把当前页分包的 promise 一并交进来：恢复登录比分包先回来时，外框先画占位、不经 Suspense，等两个分包都到了再挂上。
 * 经 Suspense 挂起会触发 React 约 300ms 的骨架节流，外框与页面的查询跟着晚发（11-09 线上冷启动瀑布：分包到齐后空等约 0.2 秒）。
 * 分包取不到（多半是发了新版本、旧文件已删）时边界提示刷新，不白屏。
 */
export function createShellLoader(
  load: () => Promise<{ Shell: ComponentType }>,
  text: ShellLoaderText,
  opts: { skeleton?: boolean } = {},
): { ShellLoader: () => ReactElement; preloadShell: (page?: Promise<unknown>) => void } {
  const { Component: Shell, preload } = preloadable(() => load().then((m) => m.Shell))
  // 冷启动的门：外框与当前页分包都有了结果（失败也算，交给边界）才挂外框
  let gate: Promise<unknown> | null = null
  let open = false
  const preloadShell = (page?: Promise<unknown>): void => {
    gate ??= Promise.allSettled([preload(), page]).then(() => (open = true))
  }

  function ShellFallback() {
    return opts.skeleton ? <BootSkeleton label="加载中" /> : <div className={css.page} role="status" aria-label="加载中" />
  }

  interface ShellBoundaryProps {
    children: ReactNode
  }

  interface ShellBoundaryState {
    error: unknown
    /** 已发起自动刷新（发版后旧分包取不到） */
    updating: boolean
  }

  class ShellBoundary extends Component<ShellBoundaryProps, ShellBoundaryState> {
    state: ShellBoundaryState = { error: null, updating: false }

    static getDerivedStateFromError(error: unknown): Partial<ShellBoundaryState> {
      return { error: error ?? new Error('unknown error') }
    }

    // 分包取不到先自动刷新一次（30 秒内最多一次）；刷了还不行才显示手动按钮
    componentDidCatch(error: unknown) {
      reportCrash('shell', error)
      if (isChunkLoadError(error)) this.setState({ updating: reloadForNewVersion() })
    }

    render() {
      const { error, updating } = this.state
      if (error === null) return this.props.children

      const stale = isChunkLoadError(error)
      return (
        <div className={css.page} role="alert">
          <div className={css.message}>{updating ? '页面正在更新…' : stale ? text.stale : text.failed}</div>
          {!updating && (
            <button type="button" className={css.reload} onClick={() => window.location.reload()}>
              刷新页面
            </button>
          )}
        </div>
      )
    }
  }

  function ShellLoader() {
    const [wait, setWait] = useState(() => gate !== null && !open)
    useEffect(() => {
      if (wait) void gate?.then(() => setWait(false))
    }, [wait])
    if (wait) return <ShellFallback />
    return (
      <ShellBoundary>
        <Suspense fallback={<ShellFallback />}>
          <Shell />
        </Suspense>
      </ShellBoundary>
    )
  }

  return { ShellLoader, preloadShell }
}
