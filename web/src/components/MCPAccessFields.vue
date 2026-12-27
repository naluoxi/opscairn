<script setup lang="ts">
import { computed } from 'vue'
import type { useMCPAccess } from '@/composables/useMCPAccess'
import { tr } from '@/i18n'
import { scopeLabels } from '@/utils/mcp'
import ResourceSelect from './ResourceSelect.vue'

const props = defineProps<{ form: ReturnType<typeof useMCPAccess>; disabled: boolean }>()
const { grant } = props.form
const selectedAll = computed(() => props.form.choices.length === grant.scopes.length)
</script>

<template>
  <section>
    <div class="row">
      <h2>{{ tr('settings.mcp.scopes') }}</h2>
      <el-button
        v-if="form.choices.length > 1"
        link type="primary" :disabled="disabled" @click="grant.scopes = selectedAll ? [] : [...form.choices]"
      >
        {{ selectedAll ? tr('settings.mcp.clear') : tr('settings.mcp.select') }}
      </el-button>
    </div>
    <p>{{ form.originalScopes ? tr('settings.mcp.editHint') : tr('settings.mcp.choose') }}</p>
    <el-checkbox-group v-model="grant.scopes" class="scopes" :aria-label="tr('settings.mcp.scopes')" :disabled="disabled">
      <el-checkbox
        v-for="scope in form.choices" :key="scope" :value="scope"
        :disabled="scope === 'files.write' && !grant.scopes.includes('files.read')"
      >
        {{ tr(scopeLabels[scope]) }}
        <span
          v-if="form.originalScopes && form.originalScopes.has(scope) !== grant.scopes.includes(scope)"
          class="change" :class="{ removed: form.originalScopes.has(scope) }"
        >{{ form.originalScopes.has(scope) ? '−' : '+' }}</span>
      </el-checkbox>
    </el-checkbox-group>
    <p v-if="grant.scopes.includes('assets.create') || grant.scopes.includes('database.create')">{{ tr('settings.mcp.creationHint') }}</p>
    <p v-if="grant.scopes.includes('memory')">{{ tr('settings.mcp.memoryHint') }}</p>
  </section>

  <section v-if="form.fields.length">
    <h2>{{ tr('settings.mcp.resources') }}</h2>
    <el-checkbox v-model="grant.all_resources" :disabled="disabled">{{ tr('settings.mcp.all') }}</el-checkbox>
    <template v-if="!grant.all_resources">
      <p v-if="form.reselect && !form.valid" role="status">{{ tr('settings.mcp.reselectResources') }}</p>
      <div v-for="item in form.fields" :key="item.field" class="target">
        <label :for="item.field">{{ item.label }} {{ item.required ? '*' : '' }}</label>
        <ResourceSelect
          :id="item.field" v-model="grant[item.field]" multiple filterable clearable
          :loading="item.list.state.loading" :disabled="disabled" :aria-label="item.label"
          :aria-required="item.required" :placeholder="tr('settings.mcp.pick')"
        >
          <el-option v-for="[id, label] in item.options" :key="id" :label="`${label} #${id}`" :value="id" />
          <el-option v-for="id in item.unavailable" :key="id" :label="`#${id} ${tr('common.gatewaySelector.unavailable')}`" :value="id" />
        </ResourceSelect>
        <p v-if="item.list.state.failed" role="alert" class="oc-state-error">
          {{ tr('common.forms.requestFailed') }}
          <el-button link type="primary" @click="item.list.load">{{ tr('common.collectionState.retry') }}</el-button>
        </p>
        <p v-else-if="item.unavailable.length" role="alert" class="oc-state-error">{{ tr('settings.mcp.unavailableResources') }}</p>
      </div>
      <p v-if="form.tooMany" role="alert" class="oc-state-error">{{ tr('settings.mcp.limit') }}</p>
    </template>
  </section>
</template>

<style scoped>
section { margin-top: 18px; }
.row { display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap; }
h2 { margin: 0; font-size: 15px; font-weight: 600; color: var(--oc-text); }
p { margin: 4px 0 0; font-size: 13px; }
p:not(.oc-state-error) { color: var(--oc-muted); }
.scopes { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 2px 14px; margin-top: 6px; }
.el-checkbox { height: auto; min-height: 30px; margin: 0; white-space: normal; }
.el-checkbox :deep(.el-checkbox__label) { line-height: 1.45; }
.change { margin-inline-start: 4px; color: var(--oc-primary); font-weight: 700; }
.change.removed { color: var(--oc-danger-ink); }
.target { margin-top: 8px; }
.target label { display: block; margin-bottom: 4px; font-size: 13px; }
@media (max-width: 540px) {
  .scopes { grid-template-columns: 1fr; }
  .el-checkbox { min-height: 36px; }
}
</style>
