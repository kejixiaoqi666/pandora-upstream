import { createShellLoader } from '../../shell/ShellLoader'
import type { Skin } from '../skin'

// 每套界面的外框加载器（分包边界）：App.tsx 按界面挑一个画，main.tsx 冷启动按缓存预载。
// 这里只有加载器，外框本身都是懒加载的，登录前的主包不含任何一套外框。
// 四套加载器集中建在这一个文件里（不各放一个 ShellLoader 文件）：少三个模块壳与重复文案，首屏预算只剩一两 KB 余量。
const TEXT = { stale: '网站已更新，请刷新页面', failed: '页面加载失败' }

// Vitayr 与 aurora 共用左侧栏外框，所以共用同一个加载器（同一个分包、同一道门）
const sidebar = createShellLoader(() => import('./sidebar/Shell'), TEXT)

export const SHELLS: Readonly<Record<Skin, ReturnType<typeof createShellLoader>>> = {
  classic: createShellLoader(() => import('../Shell'), TEXT),
  capsule: createShellLoader(() => import('./capsule/Shell'), TEXT),
  vitayr: sidebar,
  aurora: sidebar,
}
