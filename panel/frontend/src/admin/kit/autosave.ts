import { isApiError } from '../../core/api'

/** build 的结果：要发的请求体 / 本地校验错误 / null = 没有真正的改动 */
export type AutoSaveBuild<B> = { body: B } | { errors: Record<string, string> } | null

export interface AutoSaveDeps<F extends object, B> {
  /** 服务端当前值（表单形状） */
  saved: () => F
  /** 用「已保存的值 + 要提交的那几个键」拼出的表单算请求体：只含改动、校验失败给 errors；页面沿用自己原有的 body 构造函数 */
  build: (form: F, saved: F) => AutoSaveBuild<B>
  /** 发请求；成功时缓存应已刷新（返回的 Promise 等到刷新完），失败抛出 */
  send: (body: B) => Promise<unknown>
  /** 失败的提示（reauth 取消静默、其余 Toast）；422 带 fields 的由控制器标到字段下，不进这里 */
  fail: (error: unknown) => void
}

export interface AutoSaveSnapshot<F extends object> {
  draft: Partial<F>
  errors: Record<string, string>
  pending: ReadonlySet<keyof F>
  /** 刚保存成功的键，短暂显示「已保存」 */
  done: ReadonlySet<keyof F>
}

const DONE_MS = 2000

/**
 * 「改完即存」的控制器（框架无关，便于单测）：
 * - 草稿只放用户改过、还没存成功的键；
 * - commit 只提交指定的键（其余键按已保存的值），每次保存只含真正改了的键；
 * - 本地校验不过只标错、不发请求；
 * - 请求串行排队，不会并发打架；保存中的键由页面禁用控件；
 * - 失败：422 带 fields 的文本保留输入并标错（开关等回滚），其余回滚显示值并提示。
 */
export class AutoSaver<F extends object, B> {
  private snap: AutoSaveSnapshot<F> = { draft: {}, errors: {}, pending: new Set(), done: new Set() }
  private listeners = new Set<() => void>()
  private chain: Promise<unknown> = Promise.resolve()

  constructor(private deps: AutoSaveDeps<F, B>) {}

  setDeps(deps: AutoSaveDeps<F, B>) {
    this.deps = deps
  }

  subscribe = (fn: () => void) => {
    this.listeners.add(fn)
    return () => {
      this.listeners.delete(fn)
    }
  }

  getSnapshot = () => this.snap

  private update(patch: Partial<AutoSaveSnapshot<F>>) {
    this.snap = { ...this.snap, ...patch }
    this.listeners.forEach((l) => l())
  }

  edit(patch: Partial<F>) {
    this.update({ draft: { ...this.snap.draft, ...patch } })
  }

  clearError(key: string) {
    if (!this.snap.errors[key]) return
    this.update({ errors: { ...this.snap.errors, [key]: '' } })
  }

  revert(keys: (keyof F)[]) {
    const draft = { ...this.snap.draft }
    for (const k of keys) delete draft[k]
    this.update({ draft, errors: {} })
  }

  /** patch 先并入草稿再提交（开关、下拉选中即存用） */
  commit(keys: (keyof F)[], patch?: Partial<F>): Promise<unknown> {
    if (patch) this.edit(patch)
    const todo = keys.filter((k) => !this.snap.pending.has(k) && k in this.snap.draft)
    if (todo.length === 0) return this.chain
    const saved = this.deps.saved()
    const candidate = { ...saved }
    for (const k of todo) candidate[k] = this.snap.draft[k] as F[keyof F]
    const built = this.deps.build(candidate, saved)
    if (built === null) {
      this.revert(todo)
      return this.chain
    }
    if ('errors' in built) {
      this.update({ errors: { ...this.snap.errors, ...built.errors } })
      return this.chain
    }
    const body = built.body
    this.update({ errors: {}, pending: new Set([...this.snap.pending, ...todo]) })
    const run = async () => {
      try {
        await this.deps.send(body)
        const draft = { ...this.snap.draft }
        for (const k of todo) delete draft[k]
        this.update({ draft, done: new Set([...this.snap.done, ...todo]) })
        setTimeout(() => {
          const done = new Set(this.snap.done)
          for (const k of todo) done.delete(k)
          this.update({ done })
        }, DONE_MS)
      } catch (e) {
        if (isApiError(e) && Object.keys(e.fields).length > 0) {
          // 文本留着让人改；开关、列表这类没法「改一改再存」的回滚，错误照样标出来
          const draft = { ...this.snap.draft }
          for (const k of todo) if (typeof draft[k] !== 'string') delete draft[k]
          this.update({ draft, errors: { ...this.snap.errors, ...e.fields } })
        } else {
          const draft = { ...this.snap.draft }
          for (const k of todo) delete draft[k]
          this.update({ draft })
          this.deps.fail(e)
        }
      } finally {
        const pending = new Set(this.snap.pending)
        for (const k of todo) pending.delete(k)
        this.update({ pending })
      }
    }
    this.chain = this.chain.then(run)
    return this.chain
  }
}
