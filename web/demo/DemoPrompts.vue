<script setup lang="ts">
import { computed } from 'vue'
import { copy } from './http'

const props = defineProps<{ embedded: boolean }>()
const emit = defineEmits<{ choose: [text: string] }>()
const scenarios = computed(() => {
  const checkSales = {
    label: copy('Compare report and orders', '核对报表与订单'),
    prompt: copy('Why does the November sales report differ from the order ledger?', '为什么 11 月销量报表与订单明细对不上？'),
  }
  const checkHost = {
    label: copy('Check host resources', '查看主机资源'),
    prompt: copy('Check the current host’s CPU, memory, disk and network usage and compare with recent history.', '查看当前主机的 CPU、内存、磁盘和网络用量，并与近期历史指标对比。'),
  }
  const checkDocker = {
    label: copy('Diagnose the report worker', '排查报表容器'),
    prompt: copy('Check the Docker report worker and explain its status.', '检查 Docker 报表容器并解释当前状态。'),
  }
  const restart = {
    label: copy('Request a container restart', '申请重启容器'),
    prompt: copy('Ask me to approve restarting the sales-report-worker container.', '请先征求我的同意，再重启 sales-report-worker 容器。'),
  }
  const workspace = {
    label: copy('Create a workspace report', '生成 Workspace 报表'),
    prompt: copy('Generate a sample CSV of book sales in AI Workspace, check it, and attach it here.', '在 AI Workspace 生成一份图书销量示例 CSV，核对后作为附件发给我。'),
  }
  return props.embedded ? [checkSales, checkDocker, restart, checkHost, workspace] : [checkHost, checkDocker, checkSales, restart, workspace]
})
</script>

<template>
  <div class="demo-prompts" :aria-label="copy('Suggested questions', '推荐问题')" role="group">
    <button v-for="{ label, prompt } in scenarios" :key="prompt" type="button" @click="emit('choose', prompt)">{{ label }}</button>
  </div>
</template>
