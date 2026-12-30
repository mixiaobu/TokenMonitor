import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import { fileURLToPath, URL } from 'node:url'

export default defineConfig({
  plugins: [vue()],
  resolve: {
    alias: {
      '@': fileURLToPath(new URL('./src', import.meta.url)),
    },
  },
  server: {
    port: 7765,
    proxy: {
      '/api': {
        // 默认 9191(应用常规端口);后端端口临时变化时可用 TM_PROXY_TARGET 覆盖。
        target: process.env.TM_PROXY_TARGET || 'http://127.0.0.1:9191',
        changeOrigin: true,
      },
    },
  },
  build: {
    outDir: 'dist',
    target: 'es2022',
    sourcemap: false,
  },
})