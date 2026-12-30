<script lang="ts">
// 重导出别名:实现唯一来源为 components/PageHeader.vue(避免双实现漂移)。
// views/ 可统一从 '@/components/ui/PageHeader.vue' 导入。
// 透明包装(h 渲染函数):attrs(含 props/事件)与 slots 原样透传,不做 props 类型核对
// (as any 仅为绕过 h() 对必填 props 的实例级类型核对,运行时行为不变)。
import { h } from 'vue'
import PageHeader from '../PageHeader.vue'

export default {
  name: 'PageHeaderAlias',
  inheritAttrs: false,
  setup(_props, { attrs, slots }) {
    return () => h(PageHeader as any, attrs, slots)
  },
}
</script>
