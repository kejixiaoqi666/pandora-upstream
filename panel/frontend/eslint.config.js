import js from '@eslint/js'
import { defineConfig } from 'eslint/config'
import reactHooks from 'eslint-plugin-react-hooks'
import storybook from 'eslint-plugin-storybook'
import globals from 'globals'
import tseslint from 'typescript-eslint'

export default defineConfig(
  // storybook-static 是 build-storybook 的产物；.storybook 是隐藏目录，flat config 缺省不扫，要显式放进来
  { ignores: ['dist', 'node_modules', 'storybook-static', '!.storybook'] },
  js.configs.recommended,
  tseslint.configs.recommended,
  {
    files: ['src/**/*.{ts,tsx,js}'],
    languageOptions: { globals: globals.browser },
    extends: [reactHooks.configs.flat['recommended-latest']],
  },
  {
    files: ['vite.config.ts', 'eslint.config.js', 'tests/**/*.ts', 'dev/**/*.ts', '.storybook/*.ts'],
    languageOptions: { globals: globals.node },
  },
  {
    files: ['.storybook/*.tsx'],
    languageOptions: { globals: globals.browser },
    extends: [reactHooks.configs.flat['recommended-latest']],
  },
  // story 文件的写法检查（不用 renderer 包直接 import、meta 要默认导出等）
  ...storybook.configs['flat/recommended'],
  // story 名直接写中文（侧栏显示的就是它），大小写规则对中文没有意义
  { files: ['src/**/*.stories.tsx'], rules: { 'storybook/prefer-pascal-case': 'off' } },
  // 依赖方向 core → ui → shell → 两端，两端互不 import；页面只经 kit/index.ts 引套件（docs/style/frontend.md 第 1 节）。
  // 同一文件只有最后一块生效，所以 screens 那两块把所在端的限制也带上；测试不管（会拿两端的文案互相核对）
  ...layerRules(),
)

function layerRules() {
  const ignores = ['src/**/*.test.{ts,tsx}', 'src/**/*.stories.tsx']
  const deny = (regex, message) => ({ regex, message })
  const notInto = (...dirs) => deny(`^(\\.\\./)+(${dirs.join('|')})(/|$)`, `依赖方向是 core → ui → shell → 两端，这里不许 import ${dirs.join('、')}`)
  const kitIndexOnly = deny('^(\\.\\./)+kit/', '页面只从 kit/index.ts 引套件（\'../../kit\'），不深引 kit 里的文件')
  const block = (files, ...patterns) => ({ files, ignores, rules: { 'no-restricted-imports': ['error', { patterns }] } })
  return [
    block(['src/core/**/*.{ts,tsx,js}'], notInto('ui', 'shell', 'admin', 'customer')),
    block(['src/ui/**/*.{ts,tsx}'], notInto('shell', 'admin', 'customer')),
    block(['src/shell/**/*.{ts,tsx}'], notInto('admin', 'customer')),
    block(['src/admin/**/*.{ts,tsx}'], notInto('customer')),
    block(['src/admin/screens/**/*.{ts,tsx}'], notInto('customer'), kitIndexOnly),
    block(['src/customer/**/*.{ts,tsx}'], notInto('admin')),
    block(['src/customer/screens/**/*.{ts,tsx}'], notInto('admin'), kitIndexOnly),
  ]
}
