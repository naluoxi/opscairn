<script setup lang="ts">
import AppIcon from './AppIcon.vue'

defineOptions({ inheritAttrs: false })
withDefaults(defineProps<{ label: string; icon: string; disabled?: boolean; loading?: boolean; tooltip?: boolean }>(), { tooltip: true })
</script>

<template>
  <el-tooltip v-if="tooltip !== false" :content="label" :trigger="['hover', 'focus']" :trigger-keys="[]" :show-after="300" :show-arrow="false">
    <span class="file-button-anchor" :class="$attrs.class">
      <el-button
        v-bind="$attrs"
        class="file-icon-button"
        size="small"
        :aria-label="label"
        :disabled="disabled"
        :loading="loading"
      >
        <AppIcon v-if="!loading" :name="icon" :size="16" />
      </el-button>
    </span>
  </el-tooltip>
  <el-button
    v-else
    v-bind="$attrs"
    class="file-icon-button"
    size="small"
    :aria-label="label"
    :title="label"
    :disabled="disabled"
    :loading="loading"
  >
    <AppIcon v-if="!loading" :name="icon" :size="16" />
  </el-button>
</template>

<style scoped>
.file-button-anchor {
  display: inline-flex;
}
.file-icon-button {
  width: 32px;
  min-width: 32px;
  height: 32px;
  padding: 5px;
  margin-left: 0;
}
@media (max-width: 1023px), (pointer: coarse) {
  .file-icon-button {
    width: 44px;
    min-width: 44px;
    height: 44px;
  }
}
</style>
