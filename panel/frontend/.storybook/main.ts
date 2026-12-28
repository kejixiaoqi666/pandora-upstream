import type { StorybookConfig } from '@storybook/react-vite'
import { fileURLToPath } from 'node:url'

// Storybook：设计规范与 ui/ 组件的唯一演示与验收处。
// 只在开发与 CI 里跑，不进面板产物，不部署到公网。
const config: StorybookConfig = {
  framework: {
    name: '@storybook/react-vite',
    options: {
      // 工程根的 vite.config.ts 按 mode 返回 admin / customer 入口、其余 mode 直接抛错，Storybook 用自己的
      builder: { viteConfigPath: fileURLToPath(new URL('./vite.config.ts', import.meta.url)) },
    },
  },
  stories: ['../src/styles/*.mdx', '../src/styles/*.stories.tsx', '../src/ui/**/*.stories.tsx', '../src/components/ui/*.stories.tsx'],
  addons: ['@storybook/addon-docs', '@storybook/addon-a11y', '@storybook/addon-vitest'],
  core: { disableTelemetry: true, disableWhatsNewNotifications: true },
  // 组件 props 表由 react-docgen 出，够用；不起 TypeScript 编译器
  typescript: { reactDocgen: 'react-docgen' },
}

export default config
