<script setup lang="ts">
// 统一设置行:左名称+说明,右控件;行距 ≥16px。
// 桌面:flex 行,名称块固定基线宽,控件按 width 模式限宽(地址/Key 320–440,间隔/天数/端口 120–160)。
// 移动(<768):短选项(auto/narrow)左标签右控件,控件保持自身宽度;
// 长字段与块级控件(wide/fill)整行:说明在上,控件在下占满。
// 错误内联显示在控件下方(校验失败禁用保存并报错)。
withDefaults(
  defineProps<{
    /** 行名称(左) */
    label: string
    /** 说明文字(名称下方,aux 字号) */
    hint?: string
    /** 校验错误;非空时行内标红 */
    error?: string
    /** 控件宽度模式:wide=320–440px,narrow=120–160px,fill=占满可用宽,auto=内容宽 */
    width?: 'wide' | 'narrow' | 'fill' | 'auto'
  }>(),
  { width: 'auto' },
)
</script>

<template>
  <div class="setting-row" :class="[`w-${width}`]">
    <div class="row-label">
      <span class="row-name">{{ label }}</span>
      <span v-if="hint" class="row-hint">{{ hint }}</span>
    </div>
    <div class="row-control">
      <slot />
      <p v-if="error" class="row-error">{{ error }}</p>
    </div>
  </div>
</template>

<style scoped>
.setting-row {
  display: flex;
  align-items: flex-start;
  gap: var(--sp-4);
  min-width: 0;
}
.setting-row + .setting-row {
  margin-top: var(--sp-4); /* 行距 ≥16px */
}
.row-label {
  flex: none;
  width: 148px;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
  padding-top: 6px; /* 与 --ctl-h 控件视觉对齐 */
}
.row-name {
  font-size: var(--fs-body);
  font-weight: 500;
  color: var(--text-1);
  overflow-wrap: anywhere;
}
.row-hint {
  font-size: var(--fs-aux);
  color: var(--text-3);
  line-height: 1.45;
  overflow-wrap: anywhere;
}
.row-control {
  flex: 1 1 auto;
  min-width: 0;
}
/* 窄控件(开关/下拉/短输入)右对齐成列:同列开关/控件边缘对齐(任务书 §设置);
   宽输入/填充控件保持左起,避免长字段被推离标签。 */
.w-narrow .row-control,
.w-auto .row-control {
  display: flex;
  flex-direction: column;
  align-items: flex-end;
}
/* 控件限宽(桌面):地址/Key 320–440,间隔/天数/端口 120–160(参考宽度) */
.w-wide .row-control > :deep(*) {
  max-width: 440px;
  min-width: 0;
}
.w-narrow .row-control > :deep(*) {
  width: 140px;
  max-width: 160px;
  min-width: 120px;
}
.w-fill .row-control > :deep(*) {
  width: 100%;
}
.row-error {
  margin-top: var(--sp-1);
  font-size: var(--fs-aux);
  color: var(--danger);
}
/* 移动:短选项(auto/narrow)左标签右控件、控件保持自身宽度,不独占整行;
   长字段与块级控件(wide/fill)整行:说明在上,控件在下占满。 */
@media (max-width: 767px) {
  .setting-row {
    flex-wrap: wrap; /* 窄屏放不下时控件自动换行,不横向溢出 */
    align-items: center;
    gap: var(--sp-2) var(--sp-3);
  }
  .row-label {
    flex: 1 1 auto;
    width: auto;
    padding-top: 0; /* 垂直居中,去掉桌面与控件对齐的补偿 */
    gap: 2px;
  }
  .row-control {
    flex: 0 0 auto;
  }
  .w-wide,
  .w-fill {
    flex-direction: column;
    align-items: stretch;
  }
  .w-wide .row-label,
  .w-fill .row-label {
    width: 100%;
    flex: none;
    flex-direction: row;
    align-items: baseline;
    gap: var(--sp-2);
    flex-wrap: wrap;
  }
  .w-wide .row-control,
  .w-fill .row-control {
    width: 100%;
  }
  .w-wide .row-control > :deep(*),
  .w-fill .row-control > :deep(*) {
    width: 100%;
    max-width: none;
    min-width: 0;
  }
}
</style>
