import { lazy, Suspense, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { z } from 'zod'
import { isApiError } from '../core/api-error'
import { navigate, parseHash, useHashLocation } from '../core/router'
import type { SecondFactorChallenge } from '../core/second-factor'
import { BootSkeleton } from '../shell/BootSkeleton'
import { RuntimeProvider, useRuntime, useSession, type AppRuntime } from '../shell/runtime'
import { SessionPending } from '../shell/SessionGate'
import { useAppearanceTheme } from './appearance'
import { AuthPage, consumeQuickLogin } from './AuthPage'
import { REASON_PATH } from './reason/path'
import { authTabFromPath, isHomePath, LOGIN_PATH, mailLoginTokenFromHash, quickLoginTokenFromHash } from './entry-links'
import { hasServerHome, setHomeHidden } from './home'
import { consumeMailLogin } from './MailLinkLogin'
import { useCustomerMe, useSiteConfig } from './queries'
import { ShellLoader } from './ShellLoader'

// 两个共用弹窗只在被拦下时才用到：懒加载，不进登录页主包
const LazyInterceptedDialog = lazy(() => import('../shell/InterceptedDialog').then(({ InterceptedDialog: Component }) => ({ default: Component })))
// 没续原因页只有点了召回邮件的人才打开，单独分包，不进登录前的首屏
const LazyReasonPage = lazy(() => import('./reason/ReasonPage').then(({ ReasonPage: Component }) => ({ default: Component })))
const LazyChallengeDialog = lazy(() => import('../shell/ChallengeDialog').then(({ ChallengeDialog: Component }) => ({ default: Component })))

export function App({ runtime, invite }: { runtime: AppRuntime; invite: string | null }) {
  return (
    <RuntimeProvider runtime={runtime}>
      <Root invite={invite} />
      {/* 不挂的话，被防御中心要求人机验证的请求会一直等（api 客户端等这个弹窗给结果） */}
      <Suspense fallback={null}>
        <LazyInterceptedDialog controller={runtime.interception} />
        <LazyChallengeDialog controller={runtime.challenge} />
      </Suspense>
    </RuntimeProvider>
  )
}

type UrlLoginState =
  | { phase: 'idle' }
  | { phase: 'pending' }
  | { phase: 'failed'; message: string }
  // 邮件链接已过第一步、账号开了两步验证：等输动态码
  | { phase: 'factor'; challenge: SecondFactorChallenge }

function Root({ invite }: { invite: string | null }) {
  useAppearanceTheme()
  const { api } = useRuntime()
  const quick = useQuickLoginFromUrl()
  const mail = useMailLoginFromUrl()
  const session = useSession()
  const signedIn = session === 'signed-in'
  // 和恢复会话并行取菜单开关，不让站点配置拖住正文。
  useSiteConfig(session === 'unknown' || signedIn)
  // 外框分包还在下载时就取 v1/me：没同意协议的人进外框直接看到协议页（TermsGate），不先闪一下外框
  useCustomerMe(signedIn)
  const inviteVisitStarted = useRef(false)

  // 访问量按码计数，后端按 IP 去重，失败不影响页面
  useEffect(() => {
    if (!invite || inviteVisitStarted.current) return
    inviteVisitStarted.current = true
    api.post('v1/invite/visit', z.object({ ok: z.literal(true) }), { auth: false, body: { code: invite } }).catch(() => {})
  }, [invite, api])

  const { path } = useHashLocation()
  const [serverHome] = useState(() => hasServerHome())
  const hashTab = authTabFromPath(path)
  // 未登录、地址没有页面、不是邀请或链接登录、服务端给了首页片段：#root 不渲染，露出首页
  const showHome = serverHome && session === 'signed-out' && !invite && quick.phase === 'idle' && mail.phase === 'idle' && isHomePath(path)

  useLayoutEffect(() => {
    setHomeHidden(!showHome)
  }, [showHome])

  // 退出登录（含令牌失效被清掉）时地址停在空地址上就换成登录页，免得一退出就露出首页；
  // 停在别的页面地址上不动：登录页照常显示，重新登录后回到原来要去的页面（邮件里的深链）。
  // wasSignedIn 初值是 signedIn，开机 unknown 算 false，所以 unknown → signed-out 不会触发跳转，只有 signed-in → signed-out 才跳。
  const wasSignedIn = useRef(signedIn)
  useEffect(() => {
    if (wasSignedIn.current && !signedIn && isHomePath(parseHash(window.location.hash).path)) {
      navigate(LOGIN_PATH, { replace: true })
    }
    wasSignedIn.current = signedIn
  }, [signedIn])

  // 召回邮件里的没续原因：不看登录状态，打开就记
  if (path === REASON_PATH)
    return (
      <Suspense fallback={null}>
        <LazyReasonPage />
      </Suspense>
    )
  if (quick.phase === 'pending' || mail.phase === 'pending') return <BootSkeleton label="正在登录" />
  if (signedIn) return <ShellLoader />
  if (session === 'unknown' || session === 'unavailable') return <SessionPending state={session} />
  if (mail.phase === 'failed') return <AuthPage initialTab="mail" notice={mail.message} />
  if (mail.phase === 'factor') return <AuthPage challenge={mail.challenge} />
  if (quick.phase === 'failed') return <AuthPage initialTab="quick" notice={quick.message} />
  if (showHome) return null
  // key 随地址里的页签变：#/login 与 #/register 之间切换时重新挂载、换到对应页签
  return <AuthPage key={hashTab ?? 'login'} initialTab={invite ? 'reg' : (hashTab ?? 'login')} invite={invite} />
}

// 快捷登录链接 <用户端根>/#/quick-login/<token>：加载即消费，成功失败都先把令牌从地址栏抹掉
function useQuickLoginFromUrl(): UrlLoginState {
  const { api, tokens } = useRuntime()
  const [token] = useState(() => quickLoginTokenFromHash(window.location.hash))
  const [state, setState] = useState<UrlLoginState>(token ? { phase: 'pending' } : { phase: 'idle' })
  const started = useRef(false)

  useEffect(() => {
    if (!token || started.current) return
    started.current = true
    navigate('/subs', { replace: true })
    consumeQuickLogin(api, tokens, token).then(
      () => setState({ phase: 'idle' }),
      (err: unknown) => setState({ phase: 'failed', message: isApiError(err) ? err.message : '快捷登录失败，请稍后重试' }),
    )
  }, [token, api, tokens])

  return state
}

// 邮件登录链接 <用户端根>/#/mail-login/<token>：加载即消费，成功失败都先把令牌从地址栏抹掉
function useMailLoginFromUrl(): UrlLoginState {
  const { api, tokens } = useRuntime()
  const [token] = useState(() => mailLoginTokenFromHash(window.location.hash))
  const [state, setState] = useState<UrlLoginState>(token ? { phase: 'pending' } : { phase: 'idle' })
  const started = useRef(false)

  useEffect(() => {
    if (!token || started.current) return
    started.current = true
    navigate('/subs', { replace: true })
    consumeMailLogin(api, tokens, token).then(
      (challenge) => setState(challenge ? { phase: 'factor', challenge } : { phase: 'idle' }),
      (err: unknown) =>
        setState({ phase: 'failed', message: isApiError(err) ? err.message : '邮件登录失败，请重新获取登录链接' }),
    )
  }, [token, api, tokens])

  return state
}
