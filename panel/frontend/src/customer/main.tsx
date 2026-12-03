import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { createAppRuntime } from '../shell/runtime'
import { RootBoundary } from '../shell/RootBoundary'
import { installStaleGuard } from '../shell/stale'
import '../styles/index.css'
import './home.css'
import './scale.css'
import { App } from './App'
import { mailLoginTokenFromHash, quickLoginTokenFromHash, takeInviteFromUrl } from './entry-links'
import { preloadScreen } from './screens'
import { readCachedSkin } from './skin'
import { SHELLS } from './skins'

installStaleGuard()

// 地址带着快捷 / 邮件登录令牌时不开机恢复旧会话：免得旧会话的 refresh 与这次登录赛跑，最后令牌与 cookie 不是同一个人。
// 这里只读地址判断，消费令牌仍在 App.tsx
const urlLogin =
  quickLoginTokenFromHash(window.location.hash) !== null || mailLoginTokenFromHash(window.location.hash) !== null
const runtime = createAppRuntime('customer', { restoreSession: !urlLogin })
const invite = takeInviteFromUrl()

// 有登录标志的冷启动（多半刷新后还登录着）并行取 Shell 块与当前页的分包，不等开机恢复登录与根组件首次渲染
if (runtime.tokens.hasSessionHint() && !urlLogin) {
  SHELLS[readCachedSkin() ?? 'classic'].preloadShell(preloadScreen(window.location.hash)) // 失败由 ShellLoader 与页面的边界显示
}

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <RootBoundary>
      <App runtime={runtime} invite={invite} />
    </RootBoundary>
  </StrictMode>,
)
