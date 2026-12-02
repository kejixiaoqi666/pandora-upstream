// ---------------------------------------------------------------------------
// 防御中心把这个来源判为异常、要求先过人机验证（403 captcha_required）时，api 客户端调 request()：
// 界面弹验证框，通过后 resolve(true)，api 重放原请求一次；用户取消 resolve(false)，原错误照常抛出。
// api 客户端在 React 之外创建、弹框在 React 之内，用一个可订阅的小仓库接起来（同 admin/reauth.ts）。
// ---------------------------------------------------------------------------
export interface ChallengeController {
  request(): Promise<boolean>
  isPending(): boolean
  subscribe(notify: () => void): () => void
  resolve(ok: boolean): void
}

export function createChallengeController(): ChallengeController {
  let pending: { promise: Promise<boolean>; settle: (ok: boolean) => void } | null = null
  const listeners = new Set<() => void>()
  const notify = () => listeners.forEach((fn) => fn())

  return {
    request() {
      if (!pending) {
        let settle!: (ok: boolean) => void
        const promise = new Promise<boolean>((resolve) => {
          settle = resolve
        })
        pending = { promise, settle }
        notify()
      }
      return pending.promise
    },
    isPending: () => pending !== null,
    subscribe(fn) {
      listeners.add(fn)
      return () => listeners.delete(fn)
    },
    resolve(ok) {
      const current = pending
      pending = null
      current?.settle(ok)
      notify()
    },
  }
}
