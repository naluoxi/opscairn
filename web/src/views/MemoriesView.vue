<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { hostApi } from '@/apis/hosts'
import type { Host } from '@/apis/types'
import type { MemoryKind } from '@/apis/memory'
import { formError } from '@/utils/forms'
import ResourcePageTabs from '@/components/ResourcePageTabs.vue'
import MemoryList from '@/components/MemoryList.vue'
import CollectionState from '@/components/CollectionState.vue'
import AppIcon from '@/components/AppIcon.vue'

const route = useRoute()
const kind = computed(() => route.meta.memoryKind as MemoryKind)
const hostId = computed(() => kind.value === 'machine' ? String(route.params.hostId) : undefined)
const hosts = ref<Host[]>([])
const loading = ref(false)
const error = ref('')
const machineName = computed(() => hosts.value.find(host => host.host_id === hostId.value)?.name)
let request: AbortController | undefined

async function loadHosts() {
  request?.abort()
  const current = new AbortController()
  request = current
  loading.value = true
  error.value = ''
  hosts.value = []
  try {
    const result = await hostApi.list(current.signal)
    if (current === request) hosts.value = result
  } catch (cause) {
    if (!current.signal.aborted) error.value = formError(cause, tr('memory.memoriesView.assetInformationLoadFailed'))
  } finally {
    if (current === request) loading.value = false
  }
}
watch(() => [kind.value, hostId.value], loadHosts, { immediate: true })
onBeforeUnmount(() => request?.abort())
</script>

<template>
  <section class="oc-page">
    <header class="oc-page-header">
      <ResourcePageTabs v-if="kind !== 'machine'" section="memories" />
      <h1 v-else-if="machineName">{{ machineName }}</h1>
      <RouterLink v-if="kind === 'machine'" class="back-link" to="/assets/hosts">
        <AppIcon name="chevronLeft" :size="15" />{{ tr('memory.memoriesView.returnAsset') }}
      </RouterLink>
    </header>
    <CollectionState :loading="loading" :error="error" :count="1" @retry="loadHosts">
      <MemoryList
        v-if="!error"
        :key="`${kind}:${hostId ?? ''}`"
        :kind="kind"
        :host-id="hostId"
        :hosts="hosts"
        :hosts-loading="loading"
      />
    </CollectionState>
  </section>
</template>

<style scoped>
.back-link {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  color: var(--oc-secondary);
  font-size: 13px;
  text-decoration: none;
  flex-shrink: 0;
}
.back-link:hover {
  color: var(--oc-primary);
}

@media (max-width: 600px) {
  .oc-page-header h1 {
    min-width: 0;
    overflow-wrap: anywhere;
  }

  .back-link {
    min-height: 40px;
  }
}
</style>
