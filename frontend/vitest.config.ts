// vitest 配置 — node 环境纯函数/逻辑测试(stores/composables 以最小 DOM 桩驱动)。
// 别名与 vite.config.ts 保持一致(vitest.config 优先于 vite.config,须重复声明)。
// vue 插件:vite.config 的 plugins 不被 vitest 继承,.vue 组件单测(如 ExactValue)须在此声明;
// 需要 DOM 的测试文件用 `// @vitest-environment jsdom` 文件级注释切换环境(全局仍为 node)。
import { defineConfig } from 'vitest/config'
import vue from '@vitejs/plugin-vue'
import { fileURLToPath, URL } from 'node:url'

export default defineConfig({
  plugins: [vue()],
  resolve: {
    alias: {
      '@': fileURLToPath(new URL('./src', import.meta.url)),
    },
  },
  test: {
    environment: 'node',
    include: ['src/**/*.test.ts'],
  },
})
