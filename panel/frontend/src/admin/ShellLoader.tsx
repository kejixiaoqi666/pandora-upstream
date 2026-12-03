import { createShellLoader } from '../shell/ShellLoader'

// skeleton：外框分包到齐前画外框剪影（样式在 styles/boot.css），不是整屏空白
export const { ShellLoader, preloadShell } = createShellLoader(
  () => import('./Shell'),
  {
    stale: '后台已更新，请刷新页面',
    failed: '后台加载失败',
  },
  { skeleton: true },
)
