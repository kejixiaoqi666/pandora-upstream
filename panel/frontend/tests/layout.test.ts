import { readdirSync, readFileSync, statSync, writeFileSync } from 'node:fs'
import { dirname, join, relative, resolve } from 'node:path'
import { describe, expect, it } from 'vitest'

// ---------------------------------------------------------------------------
// 前端文件的大小、命名与摆放（docs/style/frontend.md 第 1、3 节）。
// 与 Go 的 panel/tools/refactorcheck/linelimit_test.go 同一个意思：文件太大就按主题拆，不加豁免。
// 已经不合规的登记在 tests/layout-pending.json，只许变少：
//   - 行数（lines）：不许比登记的多；拆到上限以内时要把登记删掉
//   - 命名（names）、common 里只有一个页面用的（common）：登记的文件改好或删掉时要把登记删掉
// 改完一批后 LAYOUT_UPDATE_PENDING=1 npx vitest run tests/layout.test.ts 重写登记（只该变短）。
// ---------------------------------------------------------------------------

const ROOT = new URL('..', import.meta.url).pathname
const SRC = join(ROOT, 'src')

/** src 下的代码与样式；测试、story 与 dev/ 假后端另算 */
const CODE_MAX_LINES = 500
const TEST_MAX_LINES = 800

/** 生成出来、逐字核对的文件，不算行数：由 Go 测试 panel/internal/module/node/handler/schemas_mock_test.go 生成 */
const GENERATED = new Set(['dev/mock/admin/node-schemas.ts'])

function walk(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const p = join(dir, name)
    if (statSync(p).isDirectory()) return name === 'node_modules' ? [] : walk(p)
    return /\.(ts|tsx|js|css)$/.test(name) ? [relative(ROOT, p)] : []
  })
}

const files = [...walk(SRC), ...walk(join(ROOT, 'tests')), ...walk(join(ROOT, 'dev'))].sort()
const isTestLike = (f: string) => !f.startsWith('src/') || /\.(test|stories)\.tsx?$/.test(f)
const lineCount = (f: string) => readFileSync(join(ROOT, f), 'utf8').split('\n').length - 1
const maxLines = (f: string) => (isTestLike(f) ? TEST_MAX_LINES : CODE_MAX_LINES)

/** 文件名去掉扩展名与 .test / .stories / .module / .worker / .spec / .smoke 后缀 */
const stem = (f: string) => f.split('/').pop()!.replace(/\.(ts|tsx|js|css)$/, '').replace(/(\.(test|stories|module|worker|spec|smoke|config|d))+$/, '')
// 组件大驼峰、hook 以 use 开头、其余小写短横线
const NAME_OK = /^([A-Z][A-Za-z0-9]*|use[A-Z][A-Za-z0-9]*|[a-z0-9]+(-[a-z0-9]+)*)$/

// customer/screens/common 里的文件被哪些页面用：页面目录（screens/<名>）或 customer 下别的文件；经 common 里别的文件间接引用的也算
const COMMON = 'src/customer/screens/common/'
function resolveImport(from: string, spec: string): string | null {
  const base = resolve(dirname(join(ROOT, from)), spec)
  for (const ext of ['', '.ts', '.tsx', '/index.ts', '/index.tsx']) {
    const p = base + ext
    try {
      if (statSync(p).isFile()) return relative(ROOT, p)
    } catch {
      // 换下一个扩展名
    }
  }
  return null
}
function commonUsers(): Map<string, Set<string>> {
  const code = files.filter((f) => f.startsWith('src/') && !/\.(test|stories)\.tsx?$/.test(f) && !f.endsWith('.css'))
  const users = new Map<string, Set<string>>(code.filter((f) => f.startsWith(COMMON)).map((f) => [f, new Set<string>()]))
  const edges: [string, string][] = []
  for (const f of code) {
    const src = readFileSync(join(ROOT, f), 'utf8')
    for (const m of src.matchAll(/(?:from|import)\s*\(?\s*'(\.[^']+)'/g)) {
      const target = resolveImport(f, m[1]!)
      if (target && users.has(target) && target !== f) edges.push([f, target])
    }
  }
  for (const [f, target] of edges) {
    if (!f.startsWith(COMMON)) users.get(target)!.add(f.match(/^src\/customer\/screens\/([^/]+)\//)?.[1] ?? f)
  }
  // 经 common 里别的文件间接引用：把引用方的使用者并进来，直到不再变化
  for (let changed = true; changed; ) {
    changed = false
    for (const [f, target] of edges) {
      if (!f.startsWith(COMMON)) continue
      const into = users.get(target)!
      for (const u of users.get(f)!) {
        if (into.has(u)) continue
        into.add(u)
        changed = true
      }
    }
  }
  return users
}

interface Pending {
  lines: Record<string, number>
  names: string[]
  common: string[]
}
const pendingUrl = new URL('layout-pending.json', import.meta.url)
const users = commonUsers()
const now: Pending = {
  lines: Object.fromEntries(files.filter((f) => !GENERATED.has(f) && lineCount(f) > maxLines(f)).map((f) => [f, lineCount(f)])),
  names: files.filter((f) => !NAME_OK.test(stem(f))),
  common: [...users].filter(([, u]) => u.size < 2).map(([f]) => f).sort(),
}
if (process.env.LAYOUT_UPDATE_PENDING === '1') writeFileSync(pendingUrl, `${JSON.stringify(now, null, 2)}\n`)
const pending: Pending = JSON.parse(readFileSync(pendingUrl, 'utf8'))

describe('frontend file layout', () => {
  it(`files stay within ${CODE_MAX_LINES} lines (tests, stories and dev/ within ${TEST_MAX_LINES})`, () => {
    // 多了：按主题拆开（docs/style/frontend.md 第 1 节），不要把登记改大
    const grown = Object.entries(now.lines).filter(([f, n]) => n > (pending.lines[f] ?? maxLines(f))).map(([f, n]) => `${f}: ${n} 行（上限 ${maxLines(f)}，登记 ${pending.lines[f] ?? '无'}）`)
    expect(grown).toEqual([])
  })

  it('layout-pending.json only lists files still over the limit', () => {
    // 拆到上限以内或删掉了：把 tests/layout-pending.json 里这一项删掉
    expect(Object.keys(pending.lines).filter((f) => !(f in now.lines))).toEqual([])
  })

  it('file names are PascalCase components, useX hooks or kebab-case', () => {
    expect(now.names.filter((f) => !pending.names.includes(f))).toEqual([])
    expect(pending.names.filter((f) => !now.names.includes(f))).toEqual([])
  })

  it('customer/screens/common only holds things two or more pages use', () => {
    // 只有一个页面用的放回那个页面的目录（.agents/rules/screens-customer.md）
    expect(now.common.filter((f) => !pending.common.includes(f))).toEqual([])
    expect(pending.common.filter((f) => !now.common.includes(f))).toEqual([])
  })

  it('generated-file exemptions still exist', () => {
    expect([...GENERATED].filter((f) => !files.includes(f))).toEqual([])
  })
})
