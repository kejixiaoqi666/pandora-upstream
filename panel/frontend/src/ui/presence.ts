import { usePresence } from 'motion/react'
import { useEffect, type RefObject } from 'react'

export { AnimatePresence } from 'motion/react'

/** 退出动画最长等多久：令牌最长 180ms，留足余量；动画被打断或没触发时不让元素卡在页面上 */
const EXIT_FALLBACK_MS = 600

/**
 * 放在 Motion 的 AnimatePresence 里：被移除时不立即卸载，先给元素打上 data-exit、记下它此刻的高度
 *（--exit-h，给「行收起」用），等它自己的 CSS 退出动画播完再卸载。
 *
 * 只借 Motion 的「存在感知」（AnimatePresence + usePresence，约 4 KB br），动画本身仍是 CSS 与令牌：
 * 时长是 --motion-dur-exit（后台与减少动态效果时为 0，没有可等的动画就立即卸载），不在 JS 里写时长、曲线。
 * 退出期间元素 inert，不能再点（免得确认键在淡出时被点第二次）。
 */
export function useExitAnimation(ref: RefObject<HTMLElement | null>) {
  const [isPresent, safeToRemove] = usePresence()
  useEffect(() => {
    if (isPresent || !safeToRemove) return
    const el = ref.current
    if (!el) {
      safeToRemove()
      return
    }
    el.style.setProperty('--exit-h', `${el.offsetHeight}px`)
    el.inert = true
    el.dataset.exit = ''
    // getAnimations 会先算样式，拿得到 data-exit 刚触发的动画；转圈之类的无限动画不等
    const finite = el.getAnimations({ subtree: true }).filter((a) => a.effect?.getTiming().iterations !== Infinity)
    let done = false
    const finish = () => {
      if (done) return
      done = true
      safeToRemove()
    }
    const timer = window.setTimeout(finish, EXIT_FALLBACK_MS)
    void Promise.allSettled(finite.map((a) => a.finished)).then(finish)
    return () => window.clearTimeout(timer)
  }, [isPresent, safeToRemove, ref])
}
