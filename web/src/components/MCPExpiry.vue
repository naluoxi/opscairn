<script setup lang="ts">
import { computed } from 'vue'
import { tr } from '@/i18n'
import { expiryOptions, validExpiry } from '@/utils/mcpExpiry'

const props = defineProps<{ limit: string; after?: string; disabled?: boolean }>()
const expiry = defineModel<Date>({ required: true })
const options = computed(() => expiryOptions(props.limit, props.after))
function disabledDate(date: Date) {
  return !validExpiry(date, props.limit, props.after)
}
</script>

<template>
  <section class="expiry">
    <h2>{{ tr(after ? 'settings.mcp.newExpiry' : 'settings.mcp.duration') }}</h2>
    <div class="controls">
      <div class="presets" role="group" :aria-label="tr('settings.mcp.duration')">
        <button
          v-for="option in options" :key="option.days" type="button"
          :aria-pressed="expiry.getTime() === option.date.getTime()" :disabled="disabled || option.disabled"
          @click="expiry = option.date"
        >{{ option.days ? tr('settings.mcp.days', { count: option.days }) : tr('settings.mcp.year') }}</button>
      </div>
      <el-date-picker
        v-model="expiry" type="date" :clearable="false" :editable="false"
        :aria-label="tr(after ? 'settings.mcp.newExpiry' : 'settings.mcp.duration')"
        :disabled-date="disabledDate" :disabled="disabled"
      />
    </div>
    <p>{{ tr('settings.mcp.expiryHint') }}</p>
  </section>
</template>

<style scoped>
.expiry { margin-top: 18px; line-height: 1.55; }
h2 { margin: 0; color: var(--oc-text); font-size: 15px; font-weight: 600; }
.controls { display: flex; flex-wrap: wrap; align-items: center; gap: 10px 16px; margin-top: 8px; }
.presets { display: flex; flex: 1 1 260px; gap: 4px; padding: 3px; border-radius: 8px; background: var(--oc-bg); }
button {
  flex: 1 1 0;
  padding: 5px 3px;
  border: 0;
  border-radius: 5px;
  background: transparent;
  color: var(--oc-secondary);
  font: inherit;
  font-size: 13px;
  line-height: 1.5;
  cursor: pointer;
}
button:enabled:hover { color: var(--oc-primary); }
button[aria-pressed=true] { color: var(--oc-action-ink); background: var(--oc-surface); box-shadow: 0 1px 4px #1423401a; font-weight: 600; }
button:disabled { opacity: .45; cursor: not-allowed; }
.controls :deep(.el-date-editor) { flex: 1 1 155px; width: 155px; max-width: 100%; }
p { margin: 6px 0 0; color: var(--oc-muted); font-size: 13px; }
@media (max-width: 540px) {
  button { min-height: 34px; }
}
</style>
