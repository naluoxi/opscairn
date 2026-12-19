<script setup lang="ts">
import { tr } from '@/i18n'
import type { DownloadOptions, downloadCommand } from '@/utils/agentDownload'

const options = defineModel<DownloadOptions>({ required: true })
defineProps<{ windows: boolean; error?: ReturnType<typeof downloadCommand>['error'] }>()
</script>

<template>
  <details class="download-options">
    <summary>{{ tr('assets.agentEnrollment.downloadOptions') }}</summary>
    <div class="option-fields">
      <span class="oc-help">{{ tr('assets.agentEnrollment.downloadScope') }}</span>
      <el-checkbox v-if="!windows" v-model="options.separate">{{ tr('assets.agentEnrollment.separateProxies') }}</el-checkbox>
      <div class="oc-form-grid">
        <label>
          {{ !windows && options.separate ? 'HTTPS_PROXY' : tr('assets.agentEnrollment.networkProxy') }}
          <el-input v-model="options.proxy" placeholder="http://127.0.0.1:7890" maxlength="2048" autocomplete="off" clearable />
        </label>
        <label v-if="!windows && options.separate">
          HTTP_PROXY
          <el-input v-model="options.httpProxy" placeholder="http://127.0.0.1:7890" maxlength="2048" autocomplete="off" clearable />
        </label>
        <label>
          GHProxy
          <el-input v-model="options.ghProxy" placeholder="https://ghproxy.example.com/" maxlength="2048" autocomplete="off"
            clearable @update:model-value="options.trusted = false" />
        </label>
      </div>
      <span v-if="!windows && options.separate" class="oc-help">{{ tr('assets.agentEnrollment.githubHTTPS') }}</span>
      <template v-if="options.ghProxy.trim() && error !== 'prefix'">
        <span class="trust-warning">{{ tr('assets.agentEnrollment.proxyWarning') }}</span>
        <el-checkbox v-model="options.trusted">{{ tr('assets.agentEnrollment.trustProxy') }}</el-checkbox>
      </template>
    </div>
  </details>
  <div v-if="error" class="download-error" :class="{ 'trust-error': error === 'trust' }" role="alert">
    <template v-if="error === 'proxy'">{{ tr('assets.agentEnrollment.invalidProxy') }}</template>
    <template v-else-if="error === 'prefix'">{{ tr('assets.agentEnrollment.invalidGHProxy') }}</template>
    <template v-else-if="error === 'trust'">{{ tr('assets.agentEnrollment.confirmGHProxy') }}</template>
    <template v-else>{{ tr('assets.agentEnrollment.unsupportedProxy') }}</template>
  </div>
</template>

<style scoped>
.download-options {
  margin: 12px 0 16px;
  font-size: 14px;
  color: var(--oc-text);
}
summary { cursor: pointer; width: fit-content; }
.option-fields { display: grid; gap: 10px; padding: 12px 0 4px; }
.option-fields .oc-form-grid { row-gap: 12px; }
.option-fields label { min-width: 0; }
.option-fields .el-input { margin-top: 6px; }
.option-fields .el-checkbox { height: auto; line-height: 1.5; white-space: normal; }
.trust-warning, .download-error { font-size: 13px; line-height: 1.5; }
.trust-warning { color: var(--oc-secondary); }
.download-options[open] + .trust-error { display: none; }
.download-error { margin: -6px 0 12px; color: var(--oc-danger-ink); }
</style>
