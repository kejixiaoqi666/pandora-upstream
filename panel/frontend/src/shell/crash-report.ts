// ---------------------------------------------------------------------------
// 前端报错上报：三个错误边界（RootBoundary、ShellLoader、ScreenFrame）接住的渲染错误，
// 加全局的 error 与 unhandledrejection，发到本入口的 POST v1/client-errors，服务端脱敏后写进 serve.log，
// 每天巡检按消息与浏览器出「前端报错排行」（prod-ops 的 check.sh）。
// 只发报错本身与 hash 路由的模块名：不带地址的查询串、不带令牌段、不带请求数据；服务端还会再脱敏一遍。
// 每个页面最多发 5 条、同样的报错只发一次；发不出去就算了，不重试、不打扰用户。
// 分包取不到（发了新版本）不报：那是自动刷新管的，不是崩溃。
// 整理与发送在 crash-send.ts，出错时才按需加载（首屏体积预算见 panel/web/app_test.go）；这里只留入口与监听。
// ---------------------------------------------------------------------------

export type CrashSource = 'root' | 'shell' | 'screen' | 'error' | 'unhandledrejection'

/** 三个错误边界的 componentDidCatch 与全局监听共用这一个；加载上报分包失败就不报了 */
export function reportCrash(source: CrashSource, thrown: unknown): void {
  import('./crash-send').then((m) => m.reportCrash(source, thrown)).catch(() => undefined)
}

/**
 * 用户碰壁：页面没崩，但用户落到了走不下去的提示（「这一份现在不能这样操作」「这单没有付成」）。
 * 前端判断错了（12-10 续费页：原价格档下架的订阅被判成不能续）时服务端全是 200、也没有报错，只有这一条能看见。
 * kind 是提示代号「页面.情形[.细分]」（如 checkout.sub_gone.renew），小写字母、数字、下划线，服务端按形状核；
 * 同一个标签页同一个代号只报一次。发到同一个上报口（source=notice），服务端记一行「用户碰壁」，
 * 每小时报错分组按天看哪个代号新冒出或变多（prod-ops「用户碰壁」）。页面里用 ReportNotice 组件，不直接调。
 */
export function reportNotice(kind: string): void {
  import('./crash-send').then((m) => m.reportNotice(kind)).catch(() => undefined)
}

/** 入口已经跑起来的标志：core/boot-guard.js 看到它就不报「没起来」，之后的报错归这里管 */
export const BOOTED_FLAG = '__pandoraBooted'

/** 在两个入口的 main 里各调一次：接住边界之外的报错（事件回调、异步里抛的，以及没有边界兜着的渲染错误） */
export function installCrashReporter(): void {
  ;(window as unknown as Record<string, unknown>)[BOOTED_FLAG] = true
  window.addEventListener('error', (event) => reportCrash('error', event.error ?? event.message))
  window.addEventListener('unhandledrejection', (event) => reportCrash('unhandledrejection', event.reason))
}
