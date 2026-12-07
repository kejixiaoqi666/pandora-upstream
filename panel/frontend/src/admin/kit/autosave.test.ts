import { describe, expect, it, vi } from 'vitest'
import { ApiError } from '../../core/api-error'
import { AutoSaver, type AutoSaveBuild } from './autosave'

interface Form {
  name: string
  on: boolean
}
type Body = Partial<Form>

function setup(opts?: { send?: (b: Body) => Promise<unknown>; fail?: (e: unknown) => void }) {
  let saved: Form = { name: '旧名', on: false }
  const sent: Body[] = []
  const build = (form: Form, s: Form): AutoSaveBuild<Body> => {
    const body: Body = {}
    if (form.name.trim() !== s.name) {
      if (!form.name.trim()) return { errors: { name: '站点名必填' } }
      body.name = form.name.trim()
    }
    if (form.on !== s.on) body.on = form.on
    return Object.keys(body).length ? { body } : null
  }
  const saver = new AutoSaver<Form, Body>({
    saved: () => saved,
    build,
    send:
      opts?.send ??
      (async (b) => {
        sent.push(b)
        saved = { ...saved, ...b }
      }),
    fail: opts?.fail ?? (() => {}),
  })
  return { saver, sent, setSaved: (f: Form) => (saved = f) }
}

describe('AutoSaver', () => {
  it('只提交真正改了的键', async () => {
    const { saver, sent } = setup()
    saver.edit({ name: ' 新名 ' })
    await saver.commit(['name'])
    expect(sent).toEqual([{ name: '新名' }])
    expect(saver.getSnapshot().draft).toEqual({})
  })

  it('值没变不发请求并丢掉草稿', async () => {
    const { saver, sent } = setup()
    saver.edit({ name: '旧名' })
    await saver.commit(['name'])
    expect(sent).toEqual([])
    expect(saver.getSnapshot().draft).toEqual({})
  })

  it('本地校验失败标错、不发请求、保留输入', async () => {
    const { saver, sent } = setup()
    saver.edit({ name: '  ' })
    await saver.commit(['name'])
    expect(sent).toEqual([])
    expect(saver.getSnapshot().errors.name).toBe('站点名必填')
    expect(saver.getSnapshot().draft.name).toBe('  ')
  })

  it('开关即存，且不带其它未提交的键', async () => {
    const { saver, sent } = setup()
    saver.edit({ name: '没失焦的输入' })
    await saver.commit(['on'], { on: true })
    expect(sent).toEqual([{ on: true }])
    expect(saver.getSnapshot().draft.name).toBe('没失焦的输入')
  })

  it('非字段错误回滚显示值并提示', async () => {
    const fail = vi.fn()
    const { saver } = setup({ send: () => Promise.reject(new Error('boom')), fail })
    saver.edit({ name: '新名' })
    await saver.commit(['name'])
    expect(saver.getSnapshot().draft).toEqual({})
    expect(fail).toHaveBeenCalledOnce()
    expect(saver.getSnapshot().pending.size).toBe(0)
  })

  it('422 带 fields 时保留输入并标到字段', async () => {
    const fail = vi.fn()
    const err = new ApiError({ status: 422, code: 'validation_failed' as never, message: '不合法', fields: { name: '服务端说不行' } })
    const { saver } = setup({ send: () => Promise.reject(err), fail })
    saver.edit({ name: '新名' })
    await saver.commit(['name'])
    expect(saver.getSnapshot().draft.name).toBe('新名')
    expect(saver.getSnapshot().errors.name).toBe('服务端说不行')
    expect(fail).not.toHaveBeenCalled()
  })

  it('保存按顺序排队，不丢更新', async () => {
    const order: string[] = []
    let release!: () => void
    const gate = new Promise<void>((r) => (release = r))
    let first = true
    const { saver } = setup({
      send: async (b) => {
        if (first) {
          first = false
          await gate
        }
        order.push(JSON.stringify(b))
      },
    })
    const a = saver.commit(['on'], { on: true })
    saver.edit({ name: 'B' })
    const b = saver.commit(['name'])
    expect(saver.getSnapshot().pending.has('on')).toBe(true)
    expect(order).toEqual([])
    release()
    await Promise.all([a, b])
    expect(order).toEqual(['{"on":true}', '{"name":"B"}'])
  })

  it('Esc 还原：revert 丢掉草稿与错误', async () => {
    const { saver, sent } = setup()
    saver.edit({ name: '' })
    await saver.commit(['name'])
    saver.revert(['name'])
    expect(saver.getSnapshot().draft).toEqual({})
    expect(saver.getSnapshot().errors).toEqual({})
    await saver.commit(['name'])
    expect(sent).toEqual([])
  })
})
