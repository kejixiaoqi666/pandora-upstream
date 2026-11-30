import { useState, useSyncExternalStore } from 'react'
import { signOut, useRuntime } from './runtime'
import { Button } from '../ui/Button'
import { Modal } from '../ui/Modal'
import css from './InterceptedDialog.module.css'
import type { InterceptionController } from './interception'

// 面板前面的边缘防护（Cloudflare 托管质询、WAF、nginx 限速）在浏览器里只能用「整页刷新」重新走一遍：
// 质询页由 Cloudflare 注入，我们既看不到也点不了它的复选框。所以这个弹窗给三条路——
// 刷新页面重来、退出登录（换一个出口再登）、或者先关掉。两个入口（后台 / 用户端）共用它。
export function InterceptedDialog({ controller }: { controller: InterceptionController }) {
  const blocked = useSyncExternalStore(controller.subscribe, controller.isBlocked, () => false)
  return blocked ? <Intercepted ray={controller.ray()} onDone={() => controller.clear()} /> : null
}

function Intercepted({ ray, onDone }: { ray: string | undefined; onDone: () => void }) {
  const runtime = useRuntime()
  const [busy, setBusy] = useState(false)

  const reload = () => {
    // 刷新前清掉状态：万一浏览器用了缓存、页面没真的重载，也不会卡在一个永远关不掉的弹窗上
    onDone()
    window.location.reload()
  }

  const signOutNow = async () => {
    setBusy(true)
    // 被拦截时退出接口本身也可能被拦：signOut 内部吞掉失败，本地照样清令牌、回到登录页
    await signOut(runtime)
    onDone()
    setBusy(false)
  }

  return (
    <Modal
      open
      onClose={onDone}
      eyebrow="安全验证"
      title="请求被安全验证拦截"
      size={480}
      dismissible={!busy}
      actions={
        <>
          <Button size="dialog" variant="secondary" onClick={onDone} disabled={busy}>
            稍后再说
          </Button>
          <Button size="dialog" variant="secondary" onClick={() => void signOutNow()} busy={busy}>
            退出登录
          </Button>
          <Button size="dialog" variant="primary" onClick={reload} disabled={busy}>
            刷新页面
          </Button>
        </>
      }
    >
      <div className={css.wrap}>
        <div className={css.badge} aria-hidden="true">
          <ShieldQuestion />
        </div>
        <p className={css.lead}>
          当前请求触发了站点安全防护，请刷新页面完成人机验证后继续使用。如果反复出现，可以退出登录后重新登录再试。
        </p>
        {ray && (
          <p className={css.ray}>
            排障编号 <code>{ray}</code>，反复被拦时报给站点管理员。
          </p>
        )}
      </div>
    </Modal>
  )
}

/** 带问号的盾牌：与设计稿一致，替用户问「为什么被挡了」 */
function ShieldQuestion() {
  return (
    <svg viewBox="0 0 24 24" width={30} height={30} fill="none" stroke="currentColor" strokeWidth={1.6} strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M12 3l7 3v5.5c0 4.2-2.9 7.6-7 9.5-4.1-1.9-7-5.3-7-9.5V6l7-3z" />
      <path d="M9.8 9.6a2.3 2.3 0 1 1 3.3 2.1c-.7.3-1.1.9-1.1 1.6v.4" />
      <circle cx="12" cy="16.4" r="0.7" fill="currentColor" stroke="none" />
    </svg>
  )
}
