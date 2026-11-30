import { createElement, Suspense, type ComponentType } from 'react'
import { renderToString } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import { preloadable } from './preloadable'

const Page = ({ name }: { name: string }) => createElement('p', null, `page ${name}`)
const render = (C: ComponentType<{ name: string }>) =>
  renderToString(createElement(Suspense, { fallback: createElement('i', null, 'loading') }, createElement(C, { name: 'x' })))

describe('preloadable', () => {
  it('loads once and shares the promise between preload and render', async () => {
    const load = vi.fn(async () => Page)
    const { preload } = preloadable(load)
    await Promise.all([preload(), preload()])
    expect(load).toHaveBeenCalledTimes(1)
  })

  it('renders a preloaded component directly, without suspending first', async () => {
    const { Component, preload } = preloadable(async () => Page)
    await preload()
    const html = render(Component)
    expect(html).toContain('<p>page x</p>')
    expect(html).not.toContain('loading')
  })

  it('suspends to the fallback while the chunk is still on its way', () => {
    const { Component } = preloadable(() => new Promise<typeof Page>(() => undefined))
    expect(render(Component)).toContain('loading')
  })

  it('forgets a failed load so the next attempt fetches again', async () => {
    const load = vi.fn().mockRejectedValueOnce(new Error('chunk 404')).mockResolvedValue(Page)
    const { preload } = preloadable(load)
    await expect(preload()).rejects.toThrow('chunk 404')
    await expect(preload()).resolves.toBe(Page)
    expect(load).toHaveBeenCalledTimes(2)
  })
})
