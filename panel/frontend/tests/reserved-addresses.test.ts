// 仓库公开：story、Storybook 配置与说明页、假后端数据里的 IP 只用保留地址
//（192.0.2.0/24、198.51.100.0/24、203.0.113.0/24、2001:db8::/32），出现别的公网地址就失败。
// 另外放行回环与私有网段（10/8、172.16/12、192.168/16、fc00::/7、fe80::/10）以及链路本地 169.254/16、
// 组播与保留段 224/3（含广播 255.255.255.255）：它们不指向任何真实部署，假后端的路由规则、表单占位
// （127.0.0.1:80）与「非公网地址」判定本来就要用。域名另由 seed-emails.test.ts 管邮箱。
import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'

const FRONTEND = fileURLToPath(new URL('..', import.meta.url))

function walk(dir: string, keep: (name: string) => boolean, out: string[] = []): string[] {
  for (const name of readdirSync(dir)) {
    const full = join(dir, name)
    if (statSync(full).isDirectory()) walk(full, keep, out)
    else if (keep(name)) out.push(full)
  }
  return out
}

function scannedFiles(): string[] {
  return [
    ...walk(join(FRONTEND, 'src'), (n) => /\.stories\.tsx?$|\.mdx$/.test(n)),
    ...walk(join(FRONTEND, '.storybook'), (n) => /\.(tsx?|mdx|css|html)$/.test(n)),
    ...walk(join(FRONTEND, 'dev/mock'), (n) => n.endsWith('.ts')),
  ]
}

const IPV4 = /(?<![\w./])(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})(?![\w.])/g
// 至少含一个 ::，或八段全写；排除 09:12:41 这类时间
const IPV6 = /(?<![\w:])(?:[0-9a-f]{0,4}:){2,7}[0-9a-f]{0,4}(?![\w:])/gi

function ipv4Allowed(a: number, b: number, c: number): boolean {
  if (a === 192 && b === 0 && c === 2) return true
  if (a === 198 && b === 51 && c === 100) return true
  if (a === 203 && b === 0 && c === 113) return true
  if (a === 127 || a === 10 || a === 0) return true
  if (a === 172 && b >= 16 && b <= 31) return true
  if (a === 192 && b === 168) return true
  if (a === 169 && b === 254) return true
  if (a >= 224) return true
  return false
}

function ipv6Allowed(text: string): boolean {
  const t = text.toLowerCase()
  // ::ffff: 是 IPv4 映射前缀，后面的 IPv4 部分由 IPV4 那条规则另外检查
  return t.startsWith('2001:db8:') || t.startsWith('::ffff:') || t === '::1' || t === '::' || /^f[cd][0-9a-f]{0,2}:/.test(t) || t.startsWith('fe80:')
}

function findPublicAddresses(source: string): string[] {
  const found: string[] = []
  for (const m of source.matchAll(IPV4)) {
    const [a, b, c, d] = m.slice(1, 5).map(Number) as [number, number, number, number]
    if ([a, b, c, d].some((n) => n > 255)) continue
    if (!ipv4Allowed(a, b, c)) found.push(m[0])
  }
  for (const m of source.matchAll(IPV6)) {
    const text = m[0]
    if (!text.includes('::') && text.split(':').length < 8) continue
    if (!/[0-9a-f]/i.test(text)) continue
    if (!ipv6Allowed(text)) found.push(text)
  }
  return found
}

describe('reserved addresses only', () => {
  it('flags public addresses and passes documentation ranges (self-check)', () => {
    expect(findPublicAddresses('a 192.0.2.7 b 198.51.100.18 c 203.0.113.45 d 2001:db8::1 e 127.0.0.1:80 f 10.8.0.12')).toEqual([])
    expect(findPublicAddresses('node 8.8.4.4 and 2606:4700::1111 and 203.0.114.1')).toEqual(['8.8.4.4', '203.0.114.1', '2606:4700::1111'])
    // 版本号、时间不算地址
    expect(findPublicAddresses('Chrome/129.0.0.0 at 09:12:41 v1.2.3.4-rc')).toEqual([])
    // IPv4 映射前缀本身放行，映射的地址照样检查
    expect(findPublicAddresses("strip '::ffff:' then ::ffff:203.0.113.9 and ::ffff:8.8.8.8")).toEqual(['8.8.8.8'])
  })

  const files = scannedFiles()
  it('scans the stories and the mock data', () => {
    expect(files.some((f) => f.endsWith('.stories.tsx'))).toBe(true)
    expect(files.some((f) => f.includes(`${join('dev', 'mock')}`))).toBe(true)
  })

  it.each(files.map((f) => relative(FRONTEND, f)))('%s uses reserved addresses only', (file) => {
    expect(findPublicAddresses(readFileSync(join(FRONTEND, file), 'utf8'))).toEqual([])
  })
})
