<script setup lang="ts">
// 统一设置行 — Phase 1.5 §8:左名称+说明,右控件;行距 ≥16px(spec §8)。
// 桌面:flex 行,名称块固定基线宽,控件按 width 模式限宽(地址/Key 320–440,间隔/天数/端口 120–160);
// 移动(<768):全纵向,名称/说明在上,控件占满一行(spec §8)。
// 错误内联显示在控件下方(spec §8:校验失败禁用保存并报错)。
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
  margin-top: var(--sp-4); /* 行距 ≥16px(spec §8) */
}
.row-label {
  flex: none;
  width: 148px;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
  padding-top: 6px; /* 与 34px 控件视觉对齐 */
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
/* 控件限宽(桌面):地址/Key 320–440,间隔/天数/端口 120–160(spec §8 参考宽度) */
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
/* 移动:全纵向,说明在名称行内,控件占满(spec §8) */
@media (max-width: 767px) {
  .setting-row {
    flex-direction: column;
    align-items: stretch; /* C发现①:列向下覆盖桌面 flex-start,使 .row-control 撑满整行(否则控件收缩为内容宽) */
    gap: var(--sp-2);
  }
  .row-label {
    width: 100%;
    padding-top: 0;
    flex-direction: row;
    align-items: baseline;
    gap: var(--sp-2);
    flex-wrap: wrap;
  }
  .w-wide .row-control > :deep(*),
  .w-narrow .row-control > :deep(*) {
    width: 100%;
    max-width: none;
    min-width: 0;
  }
}
</style>
