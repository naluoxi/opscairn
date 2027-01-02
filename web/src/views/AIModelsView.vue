<script setup lang="ts">
import SegmentedControl from '@/components/SegmentedControl.vue'
import { punctuation, tr } from '@/i18n'
import { useAlertDialog } from '@/utils/dialogs'
import { onMounted, reactive, ref } from 'vue'
import type { FormInstance, FormRules } from 'element-plus'
import { aiApi, type AIModel, type AIModelInput } from '@/apis/ai'
import ReviewModelSettings from '@/components/ReviewModelSettings.vue'
import AIWebSearchSettings from '@/components/AIWebSearchSettings.vue'
import OutboundProxyFields from '@/components/OutboundProxyFields.vue'
import { proxyDraft, proxyInput, type ProxyView } from '@/utils/outboundProxy'
import FormDialog from '@/components/FormDialog.vue'
import CollectionState from '@/components/CollectionState.vue'
import ReasoningCapabilities from '@/components/ReasoningCapabilities.vue'
import ResourceSelect from '@/components/ResourceSelect.vue'
import { capabilityIssue, emptyCapabilities } from '@/ai/reasoning'
import { formError, requiredText, useDraft, validateAndFocus } from '@/utils/forms'

const showAlert = useAlertDialog()
const models = ref<AIModel[]>([])
const loading = ref(true)
const failed = ref(false)
const saveError = ref('')
const formRef = ref<FormInstance>()
const saving = ref(false)
const dialog = ref(false)
const editing = ref<string>()
const replaceKey = ref(false)
const key = ref('')
const savedProxy = ref<ProxyView>()
const proxy = ref(proxyDraft())
const form = reactive<AIModelInput>(defaults())
const draft = useDraft(() => ({ ...form, proxy: proxy.value, key: key.value, replaceKey: replaceKey.value }))
const rules: FormRules = {
  name: [requiredText(() => tr('ai.aiModelsView.configName'))],
  model: [requiredText(() => tr('ai.aiModelsView.modelName'))],
  base_url: [requiredText(() => tr('ai.aiModelsView.apiAddress')), {
    validator: (_rule, value, callback) => {
      try {
        const url = new URL(value)
        if (!['https:', 'http:'].includes(url.protocol) || url.username || url.password) throw new Error()
        callback()
      } catch {
        callback(new Error(tr('ai.aiModelsView.enterBuHanZhangHaoMiHuoHttpsAddress')))
      }
    }, trigger: 'blur',
  }],
  max_output_tokens: [{ type: 'integer', required: true, min: 1, max: 2147483647, get message() { return tr('ai.aiModelsView.enterYouXiaoDeOutputShangXian') }, trigger: 'change' }],
  max_context_tokens: [{ type: 'integer', required: true, min: 0, max: 2147483647, get message() { return tr('ai.aiModelsView.enterYouXiaoDeShangXiaWenShangXian') }, trigger: 'change' }],
  compaction_percent: [{ type: 'integer', required: true, min: 1, max: 99, get message() { return tr('ai.aiModelsView.percentRange') }, trigger: 'change' }],
  reasoning_capabilities: [{
    validator: (_rule, _value, callback) => {
      const issue = capabilityIssue(form)
      callback(issue ? new Error(issue) : undefined)
    }, trigger: 'change',
  }],
}

function defaults(): AIModelInput {
  return {
    name: '',
    protocol: 'responses',
    base_url: 'https://api.openai.com/v1',
    model: '',
    system_prompt: '',
    chat_token_limit: 'max_completion_tokens',
    max_output_tokens: 4096,
    max_context_tokens: 0,
    compaction_percent: 90,
    supports_images: false,
    effort_format: 'named',
    reasoning: '',
    thinking_budget: 0,
    reasoning_capabilities: emptyCapabilities(),
    cache_mode: 'default',
    use_prompt_cache_key: false,
    prompt_cache_ttl: '',
    enabled: true,
  }
}

async function load() {
  loading.value = true
  failed.value = false
  try {
    models.value = await aiApi.models(true)
  } catch {
    failed.value = true
  } finally {
    loading.value = false
  }
}

function edit(model?: AIModel) {
  editing.value = model?.id
  savedProxy.value = model?.proxy
  proxy.value = proxyDraft(model?.proxy)
  Object.assign(form, defaults(), model ? JSON.parse(JSON.stringify(model)) : {})
  if (model) form.reasoning_capabilities = model.reasoning_capabilities == null ? null : JSON.parse(JSON.stringify(model.reasoning_capabilities))
  key.value = ''
  replaceKey.value = !model
  saveError.value = ''
  draft.capture()
  dialog.value = true
}

function protocolChanged() {
  if (form.protocol === 'anthropic') form.effort_format = 'named'
  form.use_prompt_cache_key = false
  form.prompt_cache_ttl = ''
  form.cache_mode = form.protocol === 'anthropic' ? 'anthropic-auto' : 'default'
  if (
    form.base_url === 'https://api.openai.com/v1' &&
    form.protocol === 'anthropic'
  ) {
    form.base_url = 'https://api.anthropic.com/v1'
  } else if (
    form.base_url === 'https://api.anthropic.com/v1' &&
    form.protocol !== 'anthropic'
  ) {
    form.base_url = 'https://api.openai.com/v1'
  }
}

async function save() {
  if (saving.value || !(await validateAndFocus(formRef.value)) || saving.value) return
  saveError.value = ''
  saving.value = true
  try {
    const data: AIModelInput = {
      proxy: proxyInput(proxy.value, savedProxy.value),
      name: form.name,
      protocol: form.protocol,
      base_url: form.base_url,
      model: form.model,
      system_prompt: form.system_prompt,
      max_output_tokens: form.max_output_tokens,
      max_context_tokens: form.max_context_tokens,
      compaction_percent: form.compaction_percent,
      supports_images: form.supports_images,
      effort_format: form.effort_format,
      chat_token_limit: form.chat_token_limit,
      reasoning: form.reasoning,
      thinking_budget: form.thinking_budget,
      reasoning_capabilities: form.reasoning_capabilities,
      cache_mode: form.cache_mode,
      use_prompt_cache_key: form.use_prompt_cache_key,
      prompt_cache_ttl: form.prompt_cache_ttl,
      enabled: form.enabled,
    }
    if (replaceKey.value) data.api_key = key.value
    await aiApi.saveModel(editing.value, data)
    dialog.value = false
    key.value = ''
    await load()
  } catch (error) {
    saveError.value = formError(error)
  } finally {
    saving.value = false
  }
}

function clearSecrets() {
  key.value = ''
  proxy.value.password = ''
}

async function toggle(model: AIModel, enabled: boolean) {
  saving.value = true
  try {
    await aiApi.setEnabled(model.id, enabled)
    await load()
  } catch (error) {
    void showAlert(formError(error), tr('ai.aiModelsView.gengGaiEnableStatus', { name: model.name }))
  } finally {
    saving.value = false
  }
}

async function toggleVision(model: AIModel, supports_images: boolean) {
  saving.value = true
  try {
    await aiApi.saveModel(model.id, { ...model, proxy: undefined, supports_images })
    await load()
  } catch (error) {
    void showAlert(formError(error), tr('ai.aiModelsView.gengGaiShiJueSettings', { name: model.name }))
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>

<template>
  <section class="oc-page ai-models">
    <div class="oc-collection">
      <div class="oc-toolbar model-toolbar">
        <span class="oc-count">{{ !loading && !failed ? tr('ai.aiModelsView.geModel', { count: models.length }) : '' }}</span>
        <div>
          <el-button :loading="loading" @click="load">{{ tr('ai.aiModelsView.refresh') }}</el-button>
          <el-button type="primary" :disabled="saving" @click="edit()">{{ tr('ai.aiModelsView.tianJiaModel') }}</el-button>
        </div>
      </div>
      <CollectionState :loading="loading" :error="failed ? tr('ai.aiModelsView.modelListLoadFailed') : ''" :count="models.length" :empty-text="tr('ai.aiModelsView.notYetConfigModel')" @retry="load">
        <el-table v-responsive-table class="oc-list-surface" v-loading="loading" :data="models" :empty-text="tr('ai.aiModelsView.notYetConfigModel')">
          <el-table-column class-name="oc-mobile-primary" prop="name" :label="tr('ai.aiModelsView.name')" min-width="160" show-overflow-tooltip />
          <el-table-column prop="protocol" :label="tr('ai.aiModelsView.diaoYongFormat')" min-width="170" />
          <el-table-column class-name="oc-mobile-full" prop="model" :label="tr('ai.aiModelsView.model')" min-width="180" show-overflow-tooltip />
          <el-table-column class-name="oc-mobile-full" :label="tr('ai.aiModelsView.huanCunCeLue')" min-width="140">
            <template #default="{ row }">
              <div v-if="row.use_prompt_cache_key">{{ tr('ai.aiModelsView.promptCacheKey') }}</div>
              <div v-if="row.prompt_cache_ttl">{{ tr('ai.aiModelsView.cacheTTL') }} · {{ row.prompt_cache_ttl }}</div>
              <div v-if="row.cache_mode === 'anthropic-auto'">{{ tr('ai.aiModelsView.anthropicQianZhuiHuanCun') }}</div>
              <div v-else-if="row.cache_mode === 'responses-explicit'">{{ tr('ai.aiModelsView.explicitCacheBreakpoints') }}</div>
              <div v-else-if="!row.use_prompt_cache_key && !row.prompt_cache_ttl">{{ tr('ai.aiModelsView.gongYingShangDefault') }}</div>
            </template>
          </el-table-column>
          <el-table-column :label="tr('ai.aiModelsView.shiJue')" width="90">
            <template #default="{ row }">
              <el-switch
                :model-value="row.supports_images"
                :disabled="saving"
                :aria-label="tr('ai.aiModelsView.shiJueName', { name: row.name })"
                @change="toggleVision(row, Boolean($event))"
              />
            </template>
          </el-table-column>
          <el-table-column :label="tr('ai.aiModelsView.status')" width="100">
            <template #default="{ row }">
              <el-switch
                :model-value="row.enabled"
                :disabled="saving"
                :aria-label="tr('ai.aiModelsView.enable', { name: row.name })"
                @change="toggle(row, Boolean($event))"
              />
            </template>
          </el-table-column>
          <el-table-column :label="tr('ai.aiModelsView.actions')" width="100" align="right" header-align="left" fixed="right" class-name="oc-actions model-actions">
            <template #default="{ row }">
              <el-button class="model-edit-action" text type="primary" :disabled="saving" @click="edit(row)">{{ tr('ai.aiModelsView.edit') }}</el-button>
            </template>
          </el-table-column>
        </el-table>
      </CollectionState>
      <p class="field-help">{{ tr('ai.aiModelsView.providerTrust') }}</p>
    </div>
    <ReviewModelSettings :models="models" :models-ready="!failed && !loading" />
    <AIWebSearchSettings />
    <FormDialog
      v-model="dialog"
      :title="editing ? tr('ai.aiModelsView.editModel') : tr('ai.aiModelsView.tianJiaModel')"
      width="680px"
      :dirty="draft.dirty.value"
      :busy="saving"
      @closed="clearSecrets"
    >
      <el-alert v-if="saveError" :title="saveError" type="error" :closable="false" class="oc-form-error" />
      <el-form ref="formRef" class="model-form" label-position="top" :model="form" :rules="rules" :disabled="saving">
        <div class="oc-form-grid">
          <el-form-item :label="tr('ai.aiModelsView.configName')" prop="name">
            <el-input
              v-model="form.name"
              maxlength="120"
              :placeholder="tr('ai.aiModelsView.liRuRiChangYunWeiZhuShou')"
            />
          </el-form-item>
          <el-form-item :label="tr('ai.aiModelsView.diaoYongFormat')">
            <ResourceSelect v-model="form.protocol" :aria-label="tr('ai.aiModelsView.diaoYongFormat')" @change="protocolChanged">
              <el-option value="responses" label="Responses" />
              <el-option value="chat-completions" label="Chat Completions" />
              <el-option value="anthropic" label="Anthropic" />
            </ResourceSelect>
          </el-form-item>
        </div>
        <el-form-item label="API Base URL" prop="base_url">
          <el-input
            v-model="form.base_url"
            placeholder="https://api.example.com/v1"
          />
          <span class="field-help">{{ tr('ai.aiModelsView.tianXieJiChuAddressKeHanV1') }}</span>
          <span v-if="/^http:\/\//i.test((form.base_url ?? '').trim())" class="field-help" role="status">{{ tr('ai.aiModelsView.httpBuJiaMiPingJuNengBeiRead') }}</span>
        </el-form-item>
        <OutboundProxyFields v-model="proxy" :saved="savedProxy" />
        <el-form-item :label="tr('ai.aiModelsView.modelName')" prop="model">
          <el-input
            v-model="form.model"
            maxlength="200"
            :placeholder="tr('ai.aiModelsView.tianXieFuWuShangTiDeModelId')"
          />
        </el-form-item>
        <el-form-item label="API Key">
          <el-checkbox v-if="editing" v-model="replaceKey">
            {{ tr('ai.aiModelsView.tiHuanMiYao') }}
          </el-checkbox>
          <el-input
            v-if="replaceKey"
            v-model="key"
            type="password"
            autocomplete="new-password"
            show-password
            :placeholder="tr('ai.aiModelsView.buXuYaoMiYaoDeKeLiuKong')"
          />
        </el-form-item>
        <div class="oc-form-grid">
          <el-form-item :label="tr('ai.aiModelsView.zuiDaOutputTokens')" prop="max_output_tokens">
            <el-input-number
              v-model="form.max_output_tokens"
              :min="1"
              :max="2147483647"
              :controls="false"
            />
          </el-form-item>
          <el-form-item :label="tr('ai.aiModelsView.zuiDaShangXiaWenTokensShiWeiConfig')" prop="max_context_tokens">
            <el-input-number
              v-model="form.max_context_tokens"
              :min="0"
              :max="2147483647"
              :step="1024"
              :controls="false"
            />
          </el-form-item>
        </div>
        <div class="oc-form-grid">
          <el-form-item :label="tr('ai.aiModelsView.compactionThreshold')" prop="compaction_percent">
            <el-input-number
              v-model="form.compaction_percent"
              :aria-label="tr('ai.aiModelsView.compactionThreshold')"
              :min="1"
              :max="99"
              :precision="0"
              :disabled="!form.max_context_tokens"
            >
              <template #suffix>%</template>
            </el-input-number>
          </el-form-item>
          <el-form-item :label="tr('ai.aiModelsView.shiJue')">
            <el-switch
              v-model="form.supports_images"
              :active-text="tr('ai.aiModelsView.zhiChiImageInput')"
            />
          </el-form-item>
          <el-form-item
            v-if="form.protocol !== 'anthropic'"
            :label="tr('ai.aiModelsView.tuiLiQiangDuFormat')"
          >
            <SegmentedControl
              v-model="form.effort_format"
              :options="[
                { value: 'named', label: tr('ai.aiModelsView.dangWeiName') },
                { value: 'numeric', label: tr('ai.aiModelsView.shuZhi') },
              ]"
            />
          </el-form-item>
          <el-form-item v-if="form.protocol !== 'anthropic'" :label="tr('ai.aiModelsView.promptCacheKey')">
            <el-switch v-model="form.use_prompt_cache_key" :aria-label="tr('ai.aiModelsView.promptCacheKey')" active-text="prompt_cache_key" />
          </el-form-item>
          <el-form-item v-if="form.protocol === 'responses'" :label="tr('ai.aiModelsView.cacheTTL')">
            <ResourceSelect v-model="form.prompt_cache_ttl" :empty-values="[undefined, null]" :aria-label="tr('ai.aiModelsView.cacheTTL')">
              <el-option value="" :label="tr('ai.aiModelsView.gongYingShangDefault')" />
              <el-option value="30m" label="30m" />
              <el-option value="12h" label="12h" />
            </ResourceSelect>
          </el-form-item>
          <el-form-item v-if="form.protocol === 'responses'" :label="tr('ai.aiModelsView.qianZhuiHuanCun')">
            <el-switch
              v-model="form.cache_mode"
              active-value="responses-explicit"
              inactive-value="default"
              :active-text="tr('ai.aiModelsView.explicitCacheBreakpoints')"
              :aria-label="tr('ai.aiModelsView.explicitCacheBreakpoints')"
            />
          </el-form-item>
          <el-form-item v-if="form.protocol === 'anthropic'" :label="tr('ai.aiModelsView.qianZhuiHuanCun')">
            <SegmentedControl
              v-model="form.cache_mode"
              :options="[
                { value: 'anthropic-auto', label: tr('ai.aiModelsView.ziDongHuanCun') },
                { value: 'default', label: tr('ai.aiModelsView.buXianShiEnable') },
              ]"
            />
          </el-form-item>
        </div>
        <el-form-item
          v-if="form.protocol === 'chat-completions'"
          :label="tr('ai.aiModelsView.outputShangXianZiDuan')"
        >
          <SegmentedControl
            v-model="form.chat_token_limit"
            class="token-limit-options"
            :options="[
              { value: 'max_completion_tokens', label: punctuation.withParentheses('max_completion_tokens', 'OpenAI') },
              { value: 'max_tokens', label: tr('ai.aiModelsView.maxTokensDeepseekDengJianRongFuWu') },
            ]"
          />
        </el-form-item>
        <fieldset class="oc-fieldset">
          <legend>{{ tr('ai.aiModelsView.siKaoNengLi') }}</legend>
          <el-form-item prop="reasoning_capabilities">
            <ReasoningCapabilities
              v-model="form.reasoning_capabilities"
              :protocol="form.protocol"
              :effort-format="form.effort_format"
              :max-output="form.max_output_tokens"
            />
          </el-form-item>
        </fieldset>
        <el-form-item :label="tr('ai.aiModelsView.systemTiShiCi')">
          <el-input
            v-model="form.system_prompt"
            type="textarea"
            :rows="4"
            maxlength="32768"
            :placeholder="tr('ai.aiModelsView.liuKongShiYongPingTaiTiShiCi')"
          />
        </el-form-item>
        <el-alert
          v-if="editing"
          :title="tr('ai.aiModelsView.saveEditHuiTingZhiCiXingDeRequest')"
          type="info"
          :closable="false"
        />
      </el-form>
      <template #footer="{ close }">
        <el-button :disabled="saving" @click="close">{{ tr('ai.aiModelsView.close') }}</el-button>
        <el-button class="oc-stable-loading" type="primary" :loading="saving" :aria-busy="saving" @click="save">
          {{ tr('ai.aiModelsView.save') }}
        </el-button>
      </template>
    </FormDialog>
  </section>
</template>

<style scoped>
.model-toolbar {
  border-bottom-color: transparent;
}

@media (width > 1024px) {
  :deep(td.model-actions.is-right > .cell) {
    justify-content: flex-start;
  }

  .model-edit-action {
    padding-inline-start: 0;
  }
}

.field-help {
  display: block;
  width: 100%;
  margin-top: 6px;
  font-size: 12px;
  line-height: 1.6;
  color: var(--oc-muted);
}

.model-form :deep(.el-input-number) {
  width: 100%;
}

@media (max-width: 640px) {
  .model-form :deep(.segmented-control) {
    display: flex;
    width: 100%;
  }

  .model-form :deep(.el-radio-button) {
    flex: 1;
    min-width: 0;
  }

  .token-limit-options {
    flex-direction: column;
    align-items: stretch;
    gap: 8px;
  }
}
</style>
