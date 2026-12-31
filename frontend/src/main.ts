import { createApp } from 'vue'
import { createPinia, type Pinia } from 'pinia'
import App from './App.vue'
import router from './router'
import './styles/tokens.css'
import './styles/base.css'

const pinia = createPinia()
// 验收测试探测钩子(契约 v1.0.3 §3):Playwright 读取 Pinia store 实时状态
// (live/lastLiveSampleAt/throughput 环等)。沿用 __TM_* 全局约定(见 sse.ts
// __TM_BASE_URL__);生产构建亦挂载,只读引用、无副作用。
;(window as unknown as { __TM_PINIA__?: Pinia }).__TM_PINIA__ = pinia

createApp(App).use(pinia).use(router).mount('#app')
