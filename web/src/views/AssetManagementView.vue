<script setup lang="ts">
import { tr } from '@/i18n'
import { computed, ref } from 'vue'
import { RouterView, useRoute } from 'vue-router'
import AppIcon from '@/components/AppIcon.vue'
import ResourcePageTabs from '@/components/ResourcePageTabs.vue'
import { useAuth } from '@/stores/auth'

const route = useRoute()
const { user } = useAuth()
const admin = computed(() => user.value?.role === 'admin' && user.value.id !== '0')
const activePage = ref<{ openCreate(): void } | null>(null)
</script>

<template>
  <div class="oc-page">
    <header class="oc-page-header">
      <ResourcePageTabs section="assets" />
      <el-button v-if="admin" type="primary" @click="activePage?.openCreate()">
        <AppIcon name="plus" :size="16" />
        {{ route.name === 'databases' ? tr('database.databasesView.xinJianConnection') : tr('assets.hostsView.xinJianAsset') }}
      </el-button>
    </header>
    <RouterView v-slot="{ Component }">
      <component :is="Component" ref="activePage" />
    </RouterView>
  </div>
</template>

<style scoped>
@media (max-width: 900px) {
  .oc-page:has(> .asset-page) .oc-page-header {
    margin-bottom: 8px;
  }

  .oc-page:has(> .asset-page) .oc-page-header .el-button {
    min-height: 44px;
  }
}

/* Give the desktop group sidebar its visible height before rows arrive. */
@media (min-width: 1101px) {
  .oc-page:has(> .asset-page) {
    min-height: 100%;
    display: flex;
    flex-direction: column;
  }

  .asset-page {
    flex: 1;
    display: grid;
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
