import { Component, type ReactNode } from 'react'
import { isChunkLoadError } from './chunk-error'
import { reportCrash } from './crash-report'
import css from './ShellLoader.module.css'
import { reloadForNewVersion } from './stale'

interface State {
  error: unknown
  /** 已发起自动刷新（分包取不到、多半是刚发了新版本） */
  updating: boolean
}

/**
 * 整个入口的最后一道边界：外框、登录页、会话恢复里任何一处渲染出错，都不留白屏。
 * 分包取不到先自动刷新一次；其它错误给一句话和「刷新页面」。页面里的错误仍由 ScreenFrame 就地接住，不会走到这里。
 */
export class RootBoundary extends Component<{ children: ReactNode }, State> {
  state: State = { error: null, updating: false }

  static getDerivedStateFromError(error: unknown): Partial<State> {
    return { error: error ?? new Error('unknown error') }
  }

  componentDidCatch(error: unknown) {
    reportCrash('root', error)
    if (isChunkLoadError(error)) this.setState({ updating: reloadForNewVersion() })
  }

  render() {
    const { error, updating } = this.state
    if (error === null) return this.props.children
    const stale = isChunkLoadError(error)
    return (
      <div className={css.page} role="alert">
        <div className={css.message}>{updating ? '页面正在更新…' : stale ? '页面资源已更新，刷新后即可继续。' : '页面遇到了意外错误，刷新后可以继续使用。'}</div>
        {!updating && (
          <button type="button" className={css.reload} onClick={() => window.location.reload()}>
            刷新页面
          </button>
        )}
      </div>
    )
  }
}
