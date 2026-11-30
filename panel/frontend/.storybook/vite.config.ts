import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

// Storybook 与 test-storybook 用的 Vite 配置：不挂假后端、不注入主题引导脚本（preview.tsx 自己写 <html> 的属性）。
// 与面板产物一样不把资源内联成 data:（CSP 的 img-src 不放行 data: 以外的内联，旗帜雪碧图必须是独立文件）。
export default defineConfig({
  plugins: [react()],
  define: { __APP_RELEASE__: JSON.stringify('storybook') },
  build: { assetsInlineLimit: 0 },
})
