import { createElement } from 'react'
import { renderToString } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { createShellLoader } from './ShellLoader'

const Shell = () => createElement('main', null, 'shell')
const text = { stale: 'stale', failed: 'failed' }

describe('createShellLoader cold-start gate', () => {
  it('shows the placeholder, not Suspense, until the shell and page chunks are both in', async () => {
    const { ShellLoader, preloadShell } = createShellLoader(async () => ({ Shell }), text)
    let pageDone!: () => void
    const page = new Promise<void>((resolve) => (pageDone = resolve))
    preloadShell(page)
    await new Promise((resolve) => setTimeout(resolve, 0))
    // 外框分包已到、页面分包还在路上：仍是占位
    expect(renderToString(createElement(ShellLoader))).toContain('role="status"')

    pageDone()
    await page
    await new Promise((resolve) => setTimeout(resolve, 0))
    expect(renderToString(createElement(ShellLoader))).toContain('<main>shell</main>')
  })

  it('opens the gate when the page chunk fails, leaving the error to the page boundary', async () => {
    const { ShellLoader, preloadShell } = createShellLoader(async () => ({ Shell }), text)
    const page = Promise.reject(new Error('chunk 404'))
    preloadShell(page)
    await page.catch(() => undefined)
    await new Promise((resolve) => setTimeout(resolve, 0))
    expect(renderToString(createElement(ShellLoader))).toContain('<main>shell</main>')
  })
})
