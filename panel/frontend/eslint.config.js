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
    rules: {
      // 构建不带垫片：Chromium 92 及以前没有它，生产报过 TypeError（报错分组 err-a7eefa80c092）
      'no-restricted-properties': ['error', { object: 'Object', property: 'hasOwn', message: '老内核没有 Object.hasOwn，用 Object.prototype.hasOwnProperty.call' }],
    },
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
  // 教程视频的画面，只在录制用的浏览器里跑
  { files: ['dev/tutorial/*.js'], languageOptions: { globals: globals.browser } },
  { files: ['src/**/*.stories.tsx'], rules: { 'storybook/prefer-pascal-case': 'off' } },
  // 数字、金额、时间的写法只有 core/format.ts 一份（docs/style/display.md）；确实不是给人看的（探测时区等）就地 eslint-disable 并写理由
  {
    files: ['src/**/*.{ts,tsx}'],
    ignores: ['src/core/format.ts', 'src/**/*.test.{ts,tsx}', 'src/**/*.stories.tsx'],
    rules: {
      'no-restricted-syntax': [
        'error',
        { selector: 'CallExpression[callee.property.name=/^(toFixed|toLocaleString|toLocaleDateString|toLocaleTimeString)$/]', message: '格式化只经 core/format.ts：计数 formatCount、小数 trimDecimals、金额 formatMoney / moneyInput、日期 formatDate、时刻 formatClock' },
        { selector: 'MemberExpression[object.name="Intl"]', message: '格式化只经 core/format.ts，不直接用 Intl' },
      ],
    },
  },
  // 依赖方向 core → ui → shell → 两端，两端互不 import；页面只经 kit/index.ts 引套件（docs/style/frontend.md 第 1 节）。
  // shadcn 装进来的 src/components、src/hooks、src/lib 算 ui 这一层：上面几层都能引，它们不引 shell 与两端；core 不引 components、hooks。
  // 相对路径（../shell/x）与别名（@/shell/x）两种写法都认。
  // 同一文件只有最后一块生效，所以 screens 那两块把所在端的限制也带上；测试不管（会拿两端的文案互相核对）
  ...layerRules(),
)

function layerRules() {
  const ignores = ['src/**/*.test.{ts,tsx}', 'src/**/*.stories.tsx']
  const deny = (regex, message) => ({ regex, message })
  const notInto = (...dirs) => deny(`^((\\.\\./)+|@/)(${dirs.join('|')})(/|$)`, `依赖方向是 core → ui → shell → 两端，这里不许 import ${dirs.join('、')}`)
  const kitIndexOnly = deny('^((\\.\\./)+|@/(admin|customer)/)kit/', '页面只从 kit/index.ts 引套件（\'../../kit\'），不深引 kit 里的文件')
  const block = (files, ...patterns) => ({ files, ignores, rules: { 'no-restricted-imports': ['error', { patterns }] } })
  return [
    block(['src/core/**/*.{ts,tsx,js}'], notInto('ui', 'components', 'hooks', 'shell', 'admin', 'customer')),
    block(['src/ui/**/*.{ts,tsx}', 'src/components/**/*.{ts,tsx}', 'src/hooks/**/*.{ts,tsx}', 'src/lib/**/*.{ts,tsx}'], notInto('shell', 'admin', 'customer')),
    block(['src/shell/**/*.{ts,tsx}'], notInto('admin', 'customer')),
    block(['src/admin/**/*.{ts,tsx}'], notInto('customer')),
    block(['src/admin/screens/**/*.{ts,tsx}'], notInto('customer'), kitIndexOnly),
    block(['src/customer/**/*.{ts,tsx}'], notInto('admin')),
    block(['src/customer/screens/**/*.{ts,tsx}'], notInto('admin'), kitIndexOnly),
  ]
}
