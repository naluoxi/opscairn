<script setup lang="ts">
import { tr } from '@/i18n'
withDefaults(defineProps<{
  loading?: boolean
  error?: string
  unavailable?: string
  count: number
  clearLabel?: string
  searching?: boolean
  emptyText?: string
}>(), { loading: false, error: '', unavailable: '', searching: false })
defineEmits<{ retry: []; clear: [] }>()
</script>

<template>
  <div :aria-busy="loading">
    <div v-if="loading && count === 0" class="oc-collection-state" role="status">
      <p>{{ tr('common.collectionState.loading') }}</p>
    </div>
    <div v-else-if="!loading && error" class="oc-collection-state" role="alert">
      <p class="oc-state-error">{{ error }}</p>
      <el-button @click="$emit('retry')">{{ tr('common.collectionState.retry') }}</el-button>
    </div>
    <div v-else-if="!loading && unavailable" class="oc-collection-state" role="status">
      <p>{{ unavailable }}</p>
    </div>
    <div v-else-if="!loading && count === 0" class="oc-collection-state" role="status">
      <p>{{ searching ? tr('common.collectionState.meiYouPiPeiDeResult') : (emptyText ?? tr('common.collectionState.zanWuShuJu')) }}</p>
      <el-button v-if="searching" @click="$emit('clear')">{{ clearLabel ?? tr('common.collectionState.qingChuSearch') }}</el-button>
    </div>
    <slot v-else />
  </div>
</template>
