// vitest 配置 — 当前仅覆盖 src/utils 纯函数测试（environment: node 足够）。
import { defineConfig } from 'vitest/config'

export default defineConfig({
  test: {
    environment: 'node',
    include: ['src/**/*.test.ts'],
  },
})