<script setup lang="ts">
import { computed, ref } from 'vue'
import { tr } from '@/i18n'
import SegmentedControl from './SegmentedControl.vue'
import SSHLoginKeys from './SSHLoginKeys.vue'
import SSHSessions from './SSHSessions.vue'
import SSHTargets from './SSHTargets.vue'

const section = ref('keys')
const sections = computed(() => [
  { value: 'keys', label: tr('settings.sshGateway.keys') },
  { value: 'connect', label: tr('settings.sshGateway.connect') },
  { value: 'sessions', label: tr('settings.sshGateway.sessions') },
])
</script>

<template>
  <div class="ssh-access">
    <SegmentedControl v-model="section" :options="sections" :aria-label="tr('settings.sshGateway.access')" />
    <SSHLoginKeys v-if="section === 'keys'" />
    <SSHTargets v-else-if="section === 'connect'" />
    <SSHSessions v-else />
  </div>
</template>

<style scoped>
.ssh-access { max-width: 780px; }
.segmented-control { margin-bottom: 14px; }
</style>
