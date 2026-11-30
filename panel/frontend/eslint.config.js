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
)
