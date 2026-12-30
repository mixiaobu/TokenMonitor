<script setup lang="ts">
// 表单行 — design-system §3:桌面 label 左列(13px text-2,右对齐,宽 labelWidth 默认 132px)+ 控件右列;
// hint 12px text-3 控件下 4px;error 12px danger 替换 hint;required 时 label 后 12px「*」(brand 色)。移动:label 上置。
withDefaults(
  defineProps<{
    label: string
    hint?: string
    error?: string
    required?: boolean
    labelWidth?: string
  }>(),
  { labelWidth: '132px' },
)
</script>

<template>
  <div class="form-field">
    <label class="field-label" :style="{ width: labelWidth }">
      {{ label }}
      <span v-if="required" class="required-mark">*</span>
    </label>
    <div class="field-control">
      <slot />
      <div v-if="error" class="field-error">{{ error }}</div>
      <div v-else-if="hint" class="field-hint">{{ hint }}</div>
    </div>
  </div>
</template>

<style scoped>
.form-field {
  display: flex;
  align-items: flex-start;
  gap: var(--sp-3);
  min-height: 34px;
}
.field-label {
  flex: none;
  font-size: 13px;
  color: var(--text-2);
  text-align: right;
  padding-top: 7px;
  line-height: 20px;
}
.required-mark {
  color: var(--brand);
  font-size: 12px;
  margin-left: 2px;
}
.field-control {
  flex: 1;
  min-width: 0;
}
.field-hint {
  margin-top: 4px;
  font-size: var(--fs-aux);
  color: var(--text-3);
}
.field-error {
  margin-top: 4px;
  font-size: var(--fs-aux);
  color: var(--danger);
}
@media (max-width: 767px) {
  .form-field {
    flex-direction: column;
    gap: var(--sp-1);
  }
  .field-label {
    width: auto !important;
    text-align: left;
    padding-top: 0;
  }
}
</style>