<script setup lang="ts">
import { ref } from 'vue'
import { useSettingsDraft } from '@/settingsDrafts'
import AlertRulesSettings from '@/components/AlertRulesSettings.vue'
import AlertWebhookSettings from '@/components/AlertWebhookSettings.vue'
import AlertDeliveries from '@/components/AlertDeliveries.vue'

const deliveries = ref<InstanceType<typeof AlertDeliveries>>()
const rules = ref<InstanceType<typeof AlertRulesSettings>>()
const webhook = ref<InstanceType<typeof AlertWebhookSettings>>()

useSettingsDraft(
  () => Boolean(rules.value?.dirty || webhook.value?.dirty),
  () => Boolean(rules.value?.writing || webhook.value?.writing),
)
</script>

<template>
  <section class="oc-page alert-settings-page">
    <AlertRulesSettings ref="rules" />
    <AlertWebhookSettings ref="webhook" @tested="deliveries?.reload()" />
    <AlertDeliveries ref="deliveries" />
  </section>
</template>

<style scoped>
.alert-settings-page > :deep(section + section) {
  margin-top: 36px;
}
</style>
