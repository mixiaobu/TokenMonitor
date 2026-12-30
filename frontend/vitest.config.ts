// vitest 配置 — node 环境纯函数/逻辑测试(stores/composables 以最小 DOM 桩驱动)。
// 别名与 vite.config.ts 保持一致(vitest.config 优先于 vite.config,须重复声明)。
import { defineConfig } from 'vitest/config'
import { fileURLToPath, URL } from 'node:url'

export default defineConfig({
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