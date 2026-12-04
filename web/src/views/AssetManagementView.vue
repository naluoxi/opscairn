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
