import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import { ADMIN_MODULES } from '../dev/mock/admin/index.ts'
import { findRoute } from '../dev/mock/types.ts'
import { MODULES, NAV_FOOT, NAV_GROUPS, type ModuleKey } from '../src/admin/modules'

// 后台模块登记点守卫：新模块在 admin/modules.ts 登记之后，
// 侧栏 NAV_GROUPS / NAV_FOOT 与 dev 假后端也要登记（dev/mock/admin/index.ts 的 ADMIN_MODULES），
// 否则侧栏没有入口，或 dev:admin 上该页整页 404。
// SCREENS 由类型管。

const root = fileURLToPath(new URL('..', import.meta.url))
const keys = Object.keys(MODULES) as ModuleKey[]

// 11-10 按对象平铺后，服务器 / 订阅下发 / 支付三个模块只是登记与分发：页面组件与接口调用在原来的目录里，假后端也沿用原模块的文件
const SHARED: Partial<Record<ModuleKey, { screens: ModuleKey; mock: ModuleKey }>> = {
  servers: { screens: 'nodes', mock: 'nodes' },
  subscription: { screens: 'nodes', mock: 'subscription' },
  payment: { screens: 'billing', mock: 'billing' },
}

function sources(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name)
    if (statSync(path).isDirectory()) return sources(path)
    return /\.tsx?$/.test(name) && !/\.test\.tsx?$/.test(name) ? [path] : []
  })
}

const read = (path: string) => readFileSync(path, 'utf8')

// 页面里写死的接口地址：api.get('v1/x') / api.post(`v1/x/${id}/y`)；模板插值当成一个路径段，查询串去掉
const API_CALL = /\bapi\.(get|post|put|patch|delete)\(\s*(['`])(v1\/[^'`?]*)[^'`]*\2/g
function screenCalls(key: ModuleKey): Array<{ method: string; path: string }> {
  const dir = join(root, 'src/admin/screens', SHARED[key]?.screens ?? key)
  return sources(dir).flatMap((f) =>
    [...read(f).matchAll(API_CALL)].map((m) => ({ method: m[1]!.toUpperCase(), path: '/' + m[3]!.replace(/\$\{[^}]*\}/g, 'x') })),
  )
}

describe('admin module registry · sidebar', () => {
  it('puts every module exactly once in the NAV_GROUPS group its MODULES entry names, or in NAV_FOOT', () => {
    // 第一组（仪表盘）不画组标题，标题为 null，按组内模块自己的 group 记；底部单列的也按自己的 group 记
    const placed = [
      ...NAV_GROUPS.flatMap(([group, members]) => members.map((key) => `${key}@${group ?? MODULES[key].group}`)),
      ...NAV_FOOT.map((key) => `${key}@${MODULES[key].group}`),
    ].sort()
    expect(placed).toEqual(keys.map((key) => `${key}@${MODULES[key].group}`).sort())
  })
})

describe('admin module registry · dev mock', () => {
  it.each(keys)('registers the mock module of %s in ADMIN_MODULES', async (key) => {
    const name = SHARED[key]?.mock ?? key
    const file = join(root, 'dev/mock/admin', `${name}.ts`)
    expect(existsSync(file), `dev/mock/admin/${name}.ts 不存在：假后端模块文件按 ModuleKey 命名`).toBe(true)
    const exported = Object.values((await import(`../dev/mock/admin/${name}.ts`)) as Record<string, unknown>)
    expect(
      exported.some((v) => (ADMIN_MODULES as readonly unknown[]).includes(v)),
      `dev/mock/admin/${name}.ts 导出的模块没有登记进 dev/mock/admin/index.ts 的 ADMIN_MODULES`,
    ).toBe(true)
  })

  it.each(keys)('serves every fixed API path the %s screen calls', (key) => {
    const calls = screenCalls(key)
    expect(calls.length, `${key} 页面里没找到 api.<方法>('v1/…') 调用，提取规则失效`).toBeGreaterThan(0)
    const missing = calls.filter((c) => !findRoute(ADMIN_MODULES.map((m) => m.routes), c.method, c.path)).map((c) => `${c.method} ${c.path}`)
    expect(missing, `${key} 页面调用、但假后端没有路由的接口`).toEqual([])
  })
})
