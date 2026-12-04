<script setup lang="ts">
import { tr } from '@/i18n'
import JDBCDownloadSettings from '@/components/JDBCDownloadSettings.vue'
import SQLShortcutSettings from '@/components/SQLShortcutSettings.vue'
</script>

<template>
  <section :aria-label="tr('database.databaseSettingsView.databaseSettings')">
    <JDBCDownloadSettings />
    <SQLShortcutSettings />
  </section>
</template>

<style scoped>
section > :deep(:first-child) {
  margin-top: 0;
}
</style>
