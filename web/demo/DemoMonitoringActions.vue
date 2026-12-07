<script setup lang="ts">
import { RouterLink } from 'vue-router'
import type { Host } from '@/apis/types'
import { tr } from '@/i18n'
import { workspaceURL } from '@/workspace'

defineProps<{ host: Host }>()
</script>

<template>
  <div v-if="host.online" class="monitor-demo-actions">
    <RouterLink v-if="host.can_agent_terminal" class="oc-text-link" :to="workspaceURL(host.host_id)">
      {{ tr('navigation.app.openWorkspace') }}
    </RouterLink>
    <RouterLink v-if="host.can_docker_view" class="oc-text-link" :to="{ name: 'docker', query: { host: host.host_id } }">
      {{ tr('navigation.app.dockerContainers') }}
    </RouterLink>
  </div>
</template>
