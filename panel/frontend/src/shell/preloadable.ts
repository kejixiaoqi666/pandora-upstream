import { createElement, lazy, useState, type ComponentType } from 'react'

/**
 * 可预取的懒加载组件：`preload()` 只真正调一次 load、缓存那个 promise（失败时忘掉，下次重试）。
 * 分包已经取回时直接渲染，不经 React.lazy：lazy 第一次渲染总要挂起一次（哪怕 promise 已完成），
 * 挂起会触发 React 的骨架节流（约 300ms），外框与页面的查询跟着晚发，预取就白做了。
 * 是否直接渲染在挂载时定一次：中途从 lazy 换成直接渲染会让整棵子树重挂。
 */
export function preloadable<P extends object>(
  load: () => Promise<ComponentType<P>>,
): { Component: ComponentType<P>; preload: () => Promise<ComponentType<P>> } {
  let pending: Promise<ComponentType<P>> | null = null
  let loaded: ComponentType<P> | null = null

  function preload(): Promise<ComponentType<P>> {
    if (!pending) {
      const p = load().then((component) => {
        loaded = component
        return component
      })
      pending = p
      p.catch(() => {
        if (pending === p) pending = null
      })
    }
    return pending
  }

  const Lazy = lazy(() => preload().then((component) => ({ default: component })))

  function Component(props: P) {
    const [ready] = useState(() => loaded)
    return createElement(ready ?? Lazy, props)
  }

  return { Component, preload }
}
