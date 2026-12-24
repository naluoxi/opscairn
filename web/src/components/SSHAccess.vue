<script setup lang="ts">
import { computed, ref } from 'vue'
import { tr } from '@/i18n'
import '@/styles/ssh-settings.css'
import SegmentedControl from './SegmentedControl.vue'
import SSHCertificates from './SSHCertificates.vue'
import SSHLoginKeys from './SSHLoginKeys.vue'
import SSHSessions from './SSHSessions.vue'
import SSHTargets from './SSHTargets.vue'

const section = ref('keys')
const sections = computed(() => [
  { value: 'keys', label: tr('settings.sshGateway.keys') },
  { value: 'connect', label: tr('settings.sshGateway.connect') },
  { value: 'certificates', label: tr('settings.sshGateway.certificates') },
  { value: 'sessions', label: tr('settings.sshGateway.sessions') },
])
</script>

<template>
  <div class="ssh-settings ssh-access">
    <SegmentedControl v-model="section" :options="sections" :aria-label="tr('settings.sshGateway.access')" />
    <SSHLoginKeys v-if="section === 'keys'" />
    <SSHTargets v-else-if="section === 'connect'" />
    <SSHCertificates v-else-if="section === 'certificates'" />
    <SSHSessions v-else />
  </div>
</template>

<style scoped>
@media (max-width: 520px) {
  .segmented-control { --segment-inline-padding: 6px; }
}
@media (max-width: 374px) {
  .segmented-control { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); }
}
</style>
