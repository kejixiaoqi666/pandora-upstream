import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import { ToastProvider } from '../../../ui'
import { makeNaming } from '../common/purchase'
import { link, sub, GIB } from '../common/testing'
import { Copy, type CopyActions } from './Copy'
import { weekUsage } from './model'

// 7 天用量图取按日用量接口；静态渲染里没有运行时，按「还在读」渲染骨架
vi.mock('../common/subscriptions', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../common/subscriptions')>()),
  useSubscriptionUsage: () => ({ isPending: true, isError: false }),
}))

describe('Copy', () => {
  const noop = () => {}
  const actions: CopyActions = {
    onImport: noop,
    onRename: noop,
    onRotate: noop,
  }
  const far = {
    current_period_end: '2099-01-19T12:00:00Z',
    renew_until: '2099-02-19T12:00:00Z',
  }

  it('1. 一次性可叠加：有「再买同款，叠加上去」，stack=o1 出现在 html', () => {
    const s = sub({
      id: 'o1',
      plan_kind: 'one_time',
      stackable: true,
      renewable: false,
      ...far,
      renew_until: null,
      reset_price: null,
    })
    const html = renderToStaticMarkup(
      createElement(
        ToastProvider,
        null,
        createElement(Copy, {
          sub: s,
          naming: makeNaming([s], []),
          link: link('o1', 'a3f9'),
          site: 'Pandora',
          actions,
        }),
      ),
    )
    expect(html).toContain('再买同款，叠加上去')
    expect(html).toMatch(/stack=o1/)
  })

  it('2. 开了付费重置（reset_price: 500, reset_limit: 2, resets_used: 0）：有「重置本期流量」与 reset=r1', () => {
    const s = sub({
      id: 'r1',
      reset_price: 500,
      reset_limit: 2,
      resets_used: 0,
      ...far,
    })
    const html = renderToStaticMarkup(
      createElement(
        ToastProvider,
        null,
        createElement(Copy, {
          sub: s,
          naming: makeNaming([s], []),
          link: link('r1', 'b7c2'),
          site: 'Pandora',
          actions,
        }),
      ),
    )
    expect(html).toContain('重置本期流量')
    expect(html).toMatch(/reset=r1/)
  })

  it('3. 用了 85G/100G：有「流量快用完了」', () => {
    const s = sub({
      id: 's-low',
      usedGiB: 85,
      capGiB: 100,
      traffic_limit: 100 * 1024 ** 3,
      traffic_used: 85 * 1024 ** 3,
      ...far,
    })
    const html = renderToStaticMarkup(
      createElement(
        ToastProvider,
        null,
        createElement(Copy, {
          sub: s,
          naming: makeNaming([s], []),
          link: link('s-low', 'c8d3'),
          site: 'Pandora',
          actions,
        }),
      ),
    )
    expect(html).toContain('流量快用完了')
  })

  it('4. 已到期（status: expired, current_period_end: 2020-01-01T00:00:00Z, renew_until: 2099-02-19T12:00:00Z, changeable: true）：有「续费，恢复使用」「换成别的，马上恢复」「另买一份」，没有「添加到 App」', () => {
    const s = sub({
      id: 's-exp',
      status: 'expired',
      current_period_end: '2020-01-01T00:00:00Z',
      renew_until: '2099-02-19T12:00:00Z',
      changeable: true,
      renewable: true,
    })
    const html = renderToStaticMarkup(
      createElement(
        ToastProvider,
        null,
        createElement(Copy, {
          sub: s,
          naming: makeNaming([s], []),
          link: link('s-exp', 'd9e4'),
          site: 'Pandora',
          actions,
        }),
      ),
    )
    expect(html).toContain('续费，恢复使用')
    expect(html).toContain('换成别的，马上恢复')
    expect(html).toContain('另买一份')
    expect(html).not.toContain('添加到 App')
  })

  it('5. 多份且没起名：有「起个名字，好分清是谁的」，且 html 里「起个名字」只出现在这条提示里（没有起名行）', () => {
    const s1 = sub({ id: 's1', label: null, ...far })
    const s2 = sub({ id: 's2', label: '家里的', ...far })
    const naming = makeNaming([s1, s2], [])
    const html = renderToStaticMarkup(
      createElement(
        ToastProvider,
        null,
        createElement(Copy, {
          sub: s1,
          naming,
          link: link('s1', 'e1f2'),
          site: 'Pandora',
          actions,
        }),
      ),
    )
    expect(html).toContain('起个名字，好分清是谁的')
    // 「起个名字」在 html 中只出现一次（提示条按钮里的文字），起名行不画
    const matches = html.match(/起个名字/g)
    expect(matches?.length).toBe(1)
  })

  it('6. hidden: true 时 html 的 article 带 hidden', () => {
    const s = sub({ id: 's-hid', ...far })
    const html = renderToStaticMarkup(
      createElement(
        ToastProvider,
        null,
        createElement(Copy, {
          sub: s,
          naming: makeNaming([s], []),
          link: link('s-hid', 'f3a4'),
          site: 'Pandora',
          actions,
          hidden: true,
        }),
      ),
    )
    expect(html).toMatch(/<article[^>]*\shidden=""/)
  })

  it('7. 试用标记：is_trial: true 时 html 含「试用」；缺省（false）时不含「试用」', () => {
    const trialSub = sub({ id: 's-trial', is_trial: true, ...far })
    const regularSub = sub({ id: 's-reg', ...far })
    const trialHtml = renderToStaticMarkup(
      createElement(
        ToastProvider,
        null,
        createElement(Copy, {
          sub: trialSub,
          naming: makeNaming([trialSub], []),
          link: link('s-trial', 't1a2'),
          site: 'Pandora',
          actions,
        }),
      ),
    )
    expect(trialHtml).toContain('试用')

    const regHtml = renderToStaticMarkup(
      createElement(
        ToastProvider,
        null,
        createElement(Copy, {
          sub: regularSub,
          naming: makeNaming([regularSub], []),
          link: link('s-reg', 'r1a2'),
          site: 'Pandora',
          actions,
        }),
      ),
    )
    expect(regHtml).not.toContain('试用')
  })

  it('8. 下期用量变更：next_usage 存在时 html 含「下期起每期 200G」；next_usage: null 时不含「下期起」', () => {
    const nextSub = sub({
      id: 's-next',
      next_usage: { traffic_bytes: 200 * GIB, device_limit: 3, throttle_kbps: null },
      ...far,
    })
    const htmlWithNext = renderToStaticMarkup(
      createElement(
        ToastProvider,
        null,
        createElement(Copy, {
          sub: nextSub,
          naming: makeNaming([nextSub], []),
          link: link('s-next', 'n1a2'),
          site: 'Pandora',
          actions,
        }),
      ),
    )
    expect(htmlWithNext).toContain('下期起每期 200G')

    const defaultSub = sub({ id: 's-def', next_usage: null, ...far })
    const htmlDefault = renderToStaticMarkup(
      createElement(
        ToastProvider,
        null,
        createElement(Copy, {
          sub: defaultSub,
          naming: makeNaming([defaultSub], []),
          link: link('s-def', 'd1a2'),
          site: 'Pandora',
          actions,
        }),
      ),
    )
    expect(htmlDefault).not.toContain('下期起')
  })

  it('9. 已到期（照用例 4 覆盖参数）即使给了 next_usage 也不含「下期起」', () => {
    const expiredSub = sub({
      id: 's-exp-next',
      status: 'expired',
      current_period_end: '2020-01-01T00:00:00Z',
      renew_until: '2099-02-19T12:00:00Z',
      changeable: true,
      renewable: true,
      next_usage: { traffic_bytes: 200 * GIB, device_limit: 3, throttle_kbps: null },
    })
    const html = renderToStaticMarkup(
      createElement(
        ToastProvider,
        null,
        createElement(Copy, {
          sub: expiredSub,
          naming: makeNaming([expiredSub], []),
          link: link('s-exp-next', 'e9f4'),
          site: 'Pandora',
          actions,
        }),
      ),
    )
    expect(html).not.toContain('下期起')
  })
  it('没有有效链接时：两个按钮是灰的，页面写明原因并指向工单支持；有链接时不写', () => {
    const s = sub({ id: 'no-link', ...far })
    const render = (l: ReturnType<typeof link> | undefined) =>
      renderToStaticMarkup(
        createElement(
          ToastProvider,
          null,
          createElement(Copy, { sub: s, naming: makeNaming([s], []), link: l, site: 'Pandora', actions }),
        ),
      )
    const without = render(undefined)
    expect(without).toContain('这一份的链接暂时用不了')
    expect(without).toMatch(/href="[^"]*tickets"/)
    expect(render(link('no-link', 'a1b2'))).not.toContain('这一份的链接暂时用不了')
  })

  it('10. 新版式：生效中有「流量」组、链接行带尾号与「复制链接」、标题不是贴纸；已到期没有「流量」组', () => {
    const live = sub({ id: 'l1', reset_price: 500, reset_limit: null, resets_used: 0, ...far })
    const render = (s: ReturnType<typeof sub>) =>
      renderToStaticMarkup(
        createElement(ToastProvider, null, createElement(Copy, { sub: s, naming: makeNaming([s], [link(s.id, 'a1b2')]), link: link(s.id, 'a1b2'), site: 'Pandora', actions })),
      )
    const html = render(live)
    expect(html).toMatch(/<h3[^>]*>流量<\/h3>/)
    expect(html).toContain('Pandora · 按时间')
    expect(html).toMatch(/<code[^>]*>····a1b2<\/code>/)
    expect(html.match(/复制链接/g)?.length).toBe(1)
    // 重置在「流量」组里、「这一份」之前
    expect(html.indexOf('重置本期流量')).toBeLessThan(html.indexOf('这一份'))
    const off = render(sub({ id: 'x1', status: 'expired', current_period_end: '2020-01-01T00:00:00Z', renew_until: '2099-02-19T12:00:00Z' }))
    expect(off).not.toMatch(/<h3[^>]*>流量<\/h3>/)
    expect(off).toContain('复制链接')
  })
})

describe('weekUsage', () => {
  it('取最后 7 天，最后一天叫「今天」，其余按星期；合计、日均与柱高相对最多的一天', () => {
    const days = ['2026-11-26', '2026-11-27', '2026-11-28', '2026-11-29', '2026-11-30', '2026-12-01', '2026-12-02', '2026-12-03'].map((date, i) => ({ date, bytes: (i + 1) * GIB }))
    const w = weekUsage(days)!
    expect(w.days.map((d) => d.label)).toEqual(['五', '六', '日', '一', '二', '三', '今天'])
    expect(w.days.filter((d) => d.today).map((d) => d.date)).toEqual(['2026-12-03'])
    expect(w.total).toBe(35 * GIB)
    expect(w.avg).toBe(5 * GIB)
    expect(w.days[6]!.ratio).toBe(1)
    expect(w.avgRatio).toBeCloseTo(5 / 8)
  })

  it('本期不足 7 天只有这几天；全是 0 时柱高为 0、不除以 0；没有数据返回 null', () => {
    const w = weekUsage([{ date: '2026-12-02', bytes: 0 }, { date: '2026-12-03', bytes: 0 }])!
    expect(w.days).toHaveLength(2)
    expect(w.days.map((d) => d.ratio)).toEqual([0, 0])
    expect(w.avgRatio).toBe(0)
    expect(weekUsage([])).toBeNull()
  })
})
