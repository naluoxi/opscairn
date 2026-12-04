<script setup lang="ts">
import SegmentedControl from './SegmentedControl.vue'
import { tr } from '@/i18n'
import { computed, nextTick, onBeforeUnmount, reactive, ref, shallowReactive, watch } from 'vue'
import AppearanceImagePicker from './AppearanceImagePicker.vue'
import { useSettingsDraft } from '@/settingsDrafts'
import { isCancel } from 'axios'
import type { FormInstance, FormRules } from 'element-plus'
import {
  defaultPersonalAppearance, desktopMediaSlots, mediaSlots as slots,
  type AppearanceOpacities, type AppearanceSettings, type MediaSlot, type PersonalAppearance,
} from '@/apis/appearance'
import { useAuth } from '@/stores/auth'
import {
  loadPersonalAppearance,
  previewPersonalAppearance,
  saveAIOutputDetails,
  savePersonalAppearance,
  useAppearance,
} from '@/stores/appearance'
import { canDiscard, formError, validateAndFocus } from '@/utils/forms'

const { user } = useAuth()
const { showAIOutputDetails, mobileAppearanceViewport } = useAppearance()
const backgrounds = [
  { slot: 'page', get name() { return tr('appearance.personalAppearanceSettings.pageWallpaper') }, get label() { return tr('appearance.personalAppearanceSettings.managementPage') }, mask: 'page_mask_opacity', text: 'page_text_opacity' },
  { slot: 'workspace', get name() { return tr('appearance.personalAppearanceSettings.workspaceWallpaper') }, get label() { return tr('appearance.personalAppearanceSettings.workbench') }, mask: 'workspace_mask_opacity', text: 'workspace_text_opacity' },
  { slot: 'terminal', get name() { return tr('appearance.personalAppearanceSettings.terminalWallpaper') }, get label() { return tr('appearance.personalAppearanceSettings.terminal') }, mask: 'terminal_mask_opacity', text: 'terminal_text_opacity' },
] as const
const opacityFields = [
  'page_mask_opacity', 'workspace_mask_opacity', 'terminal_mask_opacity',
  'page_text_opacity', 'workspace_text_opacity', 'terminal_text_opacity',
] as const

function bySlot<T>(value: T): Record<MediaSlot, T> {
  return Object.fromEntries(slots.map((slot) => [slot, value])) as Record<MediaSlot, T>
}

function copy(value: PersonalAppearance): PersonalAppearance {
  return { ...value, ...(value.mobile ? { mobile: { ...value.mobile } } : {}), media: { ...value.media } }
}

const draft = ref(defaultPersonalAppearance())
const baseline = ref(defaultPersonalAppearance())
const editingMobile = ref(mobileAppearanceViewport.value)
const backgroundOpacities = computed(() => editingMobile.value && draft.value.mobile ? draft.value.mobile : draft.value)
const visibleBackgrounds = computed(() => backgrounds.map(item => ({
  ...item, slot: editingMobile.value && draft.value.mobile ? `mobile_${item.slot}` as const : item.slot,
})))
const availableSlots = computed(() => draft.value.mobile ? slots : desktopMediaSlots)
const outputDetailsDraft = ref<boolean>()
const outputDetails = computed({
  get: () => outputDetailsDraft.value ?? showAIOutputDetails.value,
  set: (value: boolean) => { outputDetailsDraft.value = value === showAIOutputDetails.value ? undefined : value },
})
const actions = reactive(bySlot<AppearanceSettings['media']['avatar']>('keep'))
const files = shallowReactive<Partial<Record<MediaSlot, File>>>({})
const localURLs: Partial<Record<MediaSlot, string>> = {}
const pendingURLs = new Set<string>()
const selectionRevision = bySlot(0)
const decoding = reactive(bySlot(false))
const failedImages = reactive(bySlot(false))
const imageErrors = reactive(bySlot(''))
const ready = ref(false)
const loading = ref(false)
const saving = ref(false)
const previewing = ref(false)
const conflict = ref(false)
const error = ref('')
const formRef = ref<FormInstance>()
const isDecoding = computed(() => Object.values(decoding).some(Boolean))
const mediaDisabled = computed(() => !ready.value || loading.value || saving.value || isDecoding.value)
const appearanceDirty = computed(() => JSON.stringify(draft.value) !== JSON.stringify(baseline.value))
const dirty = computed(() => ready.value && (appearanceDirty.value || outputDetails.value !== showAIOutputDetails.value))
const rules: FormRules = Object.fromEntries(opacityFields.flatMap((field) => [field, `mobile.${field}`]).map((field) => [field, [{
  type: 'integer', required: true, min: 0, max: 100, message: tr('appearance.personalAppearanceSettings.enter0100DeZhengShu'), trigger: 'blur',
}]]))
rules.primary_color = [{ validator: (_rule, value: string, done) => {
  done(value === '' || /^#[0-9a-f]{6}$/i.test(value) ? undefined : new Error(tr('appearance.personalAppearanceSettings.chooseLiuWeiShiLiuJinZhiYanSe')))
}, trigger: 'change' }]
let attempt = 0
let disposed = false

function clearFiles() {
  for (const slot of slots) {
    selectionRevision[slot]++
    decoding[slot] = false
    imageErrors[slot] = ''
    failedImages[slot] = false
    delete files[slot]
    const url = localURLs[slot]
    if (url) URL.revokeObjectURL(url)
    delete localURLs[slot]
  }
  for (const url of pendingURLs) URL.revokeObjectURL(url)
  pendingURLs.clear()
}

function clearPreview() {
  previewing.value = false
  previewPersonalAppearance(null)
}

function clear() {
  attempt++
  clearPreview()
  clearFiles()
  draft.value = defaultPersonalAppearance()
  baseline.value = defaultPersonalAppearance()
  editingMobile.value = mobileAppearanceViewport.value
  outputDetailsDraft.value = undefined
  for (const slot of slots) actions[slot] = 'keep'
  ready.value = false
  loading.value = false
  error.value = ''
  conflict.value = false
}

function syncPreview() {
  if (previewing.value) previewPersonalAppearance(copy(draft.value), outputDetails.value, editingMobile.value)
}

function opacityProp(field: keyof AppearanceOpacities) {
  return editingMobile.value && draft.value.mobile ? `mobile.${field}` : field
}

function adopt(value: PersonalAppearance) {
  clearPreview()
  clearFiles()
  draft.value = copy(value)
  baseline.value = copy(value)
  if (!value.mobile) editingMobile.value = false
  for (const slot of slots) actions[slot] = 'keep'
  conflict.value = false
  ready.value = true
}

async function reload() {
  if (loading.value || saving.value || isDecoding.value) return
  const current = ++attempt
  loading.value = true
  error.value = ''
  try {
    const value = await loadPersonalAppearance()
    if (disposed || current !== attempt) return
    adopt(value)
    outputDetailsDraft.value = undefined
  } catch (cause) {
    if (!disposed && current === attempt && !isCancel(cause)) error.value = formError(cause, tr('appearance.personalAppearanceSettings.geRenWaiGuanLoadFailedQingZhongShi'))
  } finally {
    if (!disposed && current === attempt) loading.value = false
  }
}

function choose(slot: MediaSlot) {
  if (mediaDisabled.value) return
  document.getElementById(`appearance-file-${slot}`)?.click()
}

function sniff(bytes: Uint8Array) {
  if ([137, 80, 78, 71, 13, 10, 26, 10].every((value, index) => bytes[index] === value)) return 'image/png'
  if (bytes[0] === 255 && bytes[1] === 216 && bytes[2] === 255) return 'image/jpeg'
  const marker = String.fromCharCode(...bytes)
  if (marker.startsWith('RIFF') && marker.slice(8, 12) === 'WEBP') return 'image/webp'
  return ''
}

async function selectFile(slot: MediaSlot, event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file || !ready.value || loading.value || saving.value || isDecoding.value) return
  const current = attempt
  const owner = user.value?.id
  const revision = ++selectionRevision[slot]
  decoding[slot] = true
  imageErrors[slot] = ''
  let url: string | undefined
  let adopted = false
  const active = () => !disposed && current === attempt && revision === selectionRevision[slot]
    && owner === user.value?.id
  try {
    if (!['image/png', 'image/jpeg', 'image/webp'].includes(file.type)) throw new Error(tr('appearance.personalAppearanceSettings.choosePngJpegHuoWebpImage'))
    if (file.size > 5 * 1024 * 1024) throw new Error(tr('appearance.personalAppearanceSettings.imageBuNengChaoGuo5Mib'))
    const mediaType = sniff(new Uint8Array(await file.slice(0, 16).arrayBuffer()))
    if (mediaType !== file.type) throw new Error(tr('appearance.personalAppearanceSettings.imageFormatYuFileContentBuYiZhi'))
    if (!active()) return
    url = URL.createObjectURL(file)
    pendingURLs.add(url)
    const image = new Image()
    image.src = url
    try {
      await image.decode()
    } catch {
      throw new Error(tr('appearance.personalAppearanceSettings.imageCannotReadChooseWanZhengDeImageFile'))
    }
    const width = image.naturalWidth
    const height = image.naturalHeight
    image.src = ''
    if (!width || !height) throw new Error(tr('appearance.personalAppearanceSettings.cannotReadImageChiCun'))
    if (width > 8192 || height > 8192) throw new Error(tr('appearance.personalAppearanceSettings.imageZhangBianBuNengChao8192XiangSu'))
    if (width * height > 12_000_000) {
      throw new Error(tr('appearance.personalAppearanceSettings.imageBuNengChaoGuo1200WanXiangSu'))
    }
    if (!active()) return
    const previous = localURLs[slot]
    if (previous) URL.revokeObjectURL(previous)
    localURLs[slot] = url
    pendingURLs.delete(url)
    files[slot] = file
    actions[slot] = 'replace'
    draft.value.media[slot] = { id: crypto.randomUUID(), url, media_type: mediaType, width, height, size_bytes: file.size }
    failedImages[slot] = false
    adopted = true
    syncPreview()
  } catch (cause) {
    if (active()) imageErrors[slot] = cause instanceof Error ? cause.message : tr('appearance.personalAppearanceSettings.imageCannotRead')
  } finally {
    if (url && !adopted) {
      URL.revokeObjectURL(url)
      pendingURLs.delete(url)
    }
    if (active()) decoding[slot] = false
  }
}

function remove(slot: MediaSlot) {
  if (!ready.value || loading.value || saving.value || isDecoding.value) return
  const url = localURLs[slot]
  delete files[slot]
  delete localURLs[slot]
  draft.value.media[slot] = null
  actions[slot] = baseline.value.media[slot] ? 'remove' : 'keep'
  failedImages[slot] = false
  imageErrors[slot] = ''
  syncPreview()
  if (url) URL.revokeObjectURL(url)
}

function imageFailed(slot: MediaSlot, event: Event) {
  const source = (event.target as HTMLImageElement).getAttribute('src')
  if (source === draft.value.media[slot]?.url) failedImages[slot] = true
}

function setPrimaryColor(value: string | null | undefined) {
  draft.value.primary_color = value ?? ''
}

function restoreDefaults() {
  if (!ready.value || loading.value || saving.value || isDecoding.value) return
  draft.value = defaultPersonalAppearance(draft.value.version, Boolean(draft.value.mobile))
  outputDetails.value = false
  syncPreview()
  clearFiles()
  for (const slot of slots) actions[slot] = baseline.value.media[slot] ? 'remove' : 'keep'
}

async function preview() {
  const current = attempt
  if (!ready.value || loading.value || saving.value || isDecoding.value || !await validateAndFocus(formRef.value)) return
  if (disposed || current !== attempt) return
  previewing.value = true
  syncPreview()
}

function validOpacities(values: AppearanceOpacities) {
  return opacityFields.every((field) => {
    const value = values[field]
    return Number.isInteger(value) && value >= 0 && value <= 100
  })
}

async function save() {
  const current = attempt
  if (!ready.value || loading.value || saving.value || isDecoding.value || !dirty.value || conflict.value) return
  if (!validOpacities(draft.value)) editingMobile.value = false
  else if (draft.value.mobile && !validOpacities(draft.value.mobile)) editingMobile.value = true
  await nextTick()
  if (!await validateAndFocus(formRef.value)) return
  if (disposed || current !== attempt) return
  saving.value = true
  error.value = ''
  try {
    if (appearanceDirty.value) {
      const { media: _media, ...settings } = draft.value
      const media = Object.fromEntries(availableSlots.value.map(slot => [slot, actions[slot]])) as AppearanceSettings['media']
      const saved = await savePersonalAppearance({ ...settings, media }, { ...files })
      if (disposed || current !== attempt) return
      adopt(saved)
    }
    if (outputDetails.value !== showAIOutputDetails.value) {
      try {
        saveAIOutputDetails(outputDetails.value)
      } catch {
        error.value = tr('appearance.personalAppearanceSettings.aiOutputXiangQingPianHaoCunChuPermission')
        return
      }
    }
    clearPreview()
    outputDetailsDraft.value = undefined
  } catch (cause) {
    if (disposed || current !== attempt || isCancel(cause)) return
    conflict.value = (cause as { response?: { status?: number } }).response?.status === 409
    error.value = conflict.value ? tr('appearance.personalAppearanceSettings.fuWuDuanSettingsYiUpdateHuanCurrentInput') : formError(cause)
  } finally {
    if (!disposed && current === attempt) saving.value = false
  }
}

async function discardChanges() {
  if (!await canDiscard(dirty.value, saving.value)) return
  adopt(baseline.value)
  outputDetailsDraft.value = undefined
  error.value = ''
  formRef.value?.clearValidate()
}

watch([draft, outputDetails, editingMobile], syncPreview, { deep: true })
useSettingsDraft(() => dirty.value, () => saving.value)
watch(() => user.value?.id, (owner) => {
  clear()
  saving.value = false
  if (owner && owner !== '0') void reload()
}, { immediate: true, flush: 'sync' })
onBeforeUnmount(() => {
  disposed = true
  clear()
})
</script>

<template>
  <section class="personal-appearance-settings" :aria-label="tr('appearance.personalAppearanceSettings.appearance')">
    <el-form
      ref="formRef"
      v-loading="loading"
      class="personal-appearance-form"
      :model="draft"
      :rules="rules"
      label-position="top"
      :disabled="!ready || loading || saving"
      @submit.prevent="save"
    >
      <section class="appearance-avatar-section" :aria-label="tr('appearance.personalAppearanceSettings.touXiang')">
        <AppearanceImagePicker
          slot-name="avatar"
          :label="tr('appearance.personalAppearanceSettings.touXiang')"
          :media="draft.media.avatar"
          :initial="user?.username.slice(0, 1).toUpperCase()"
          :failed="failedImages.avatar"
          :disabled="mediaDisabled"
          :decoding="decoding.avatar"
          @choose="choose('avatar')"
          @remove="remove('avatar')"
          @image-error="imageFailed('avatar', $event)"
        />
        <div class="appearance-avatar-controls">
          <h3>{{ tr('appearance.personalAppearanceSettings.touXiang') }}</h3>
          <p v-if="imageErrors.avatar" class="appearance-field-error" role="alert">{{ imageErrors.avatar }}</p>
        </div>
      </section>
      <el-form-item :label="tr('appearance.personalAppearanceSettings.zhuQiangDiaoSe')" prop="primary_color">
        <el-color-picker
          v-if="ready"
          :model-value="draft.primary_color || null"
          :show-alpha="false"
          color-format="hex"
          :aria-label="tr('appearance.personalAppearanceSettings.zhuQiangDiaoSe')"
          popper-class="personal-appearance-color-popper"
          @update:model-value="setPrimaryColor"
        />
      </el-form-item>
      <div class="appearance-output-details">
        <label for="ai-output-details">{{ tr('appearance.personalAppearanceSettings.showAiOutputDetails') }}</label>
        <el-switch id="ai-output-details" v-model="outputDetails" :aria-label="tr('appearance.personalAppearanceSettings.showAiOutputDetails')" aria-describedby="ai-output-details-description" />
        <small id="ai-output-details-description">{{ tr('appearance.personalAppearanceSettings.haoShiTokenYongLiangHeQiShengXiao') }}</small>
      </div>
      <SegmentedControl
        v-if="ready && draft.mobile"
        v-model="editingMobile"
        class="appearance-wallpaper-device"
        :aria-label="tr('appearance.personalAppearanceSettings.biZhiDevice')"
        :disabled="mediaDisabled"
        :options="[
          { value: false, label: tr('appearance.personalAppearanceSettings.desktop') },
          { value: true, label: tr('appearance.personalAppearanceSettings.mobile') },
        ]"
      />
      <section v-for="item in visibleBackgrounds" :key="item.slot" class="appearance-background-section" :aria-label="item.name">
        <h3>{{ item.name }}</h3>
        <div class="appearance-background-row">
          <AppearanceImagePicker
            :slot-name="item.slot"
            :label="item.name"
            :media="draft.media[item.slot]"
            :mask="backgroundOpacities[item.mask]"
            :failed="failedImages[item.slot]"
            :disabled="mediaDisabled"
            :decoding="decoding[item.slot]"
            @choose="choose(item.slot)"
            @remove="remove(item.slot)"
            @image-error="imageFailed(item.slot, $event)"
          />
          <div class="appearance-background-controls">
            <div class="appearance-opacity-fields">
              <el-form-item :label="tr('appearance.personalAppearanceSettings.backgroundMaskPercent')" :prop="opacityProp(item.mask)">
                <el-input-number v-if="ready" v-model="backgroundOpacities[item.mask]" :aria-label="tr('appearance.personalAppearanceSettings.backgroundZheZhao', { label: item.label })" :min="0" :max="item.mask === 'page_mask_opacity' ? 80 : 100" :precision="0" :controls="false" />
              </el-form-item>
              <el-form-item :label="tr('appearance.personalAppearanceSettings.textOpacityPercent')" :prop="opacityProp(item.text)">
                <el-input-number v-if="ready" v-model="backgroundOpacities[item.text]" :aria-label="tr('appearance.personalAppearanceSettings.wenZiOpacity', { label: item.label })" :min="0" :max="100" :precision="0" :controls="false" />
              </el-form-item>
            </div>
            <p v-if="imageErrors[item.slot]" class="appearance-field-error" role="alert">{{ imageErrors[item.slot] }}</p>
          </div>
        </div>
      </section>
      <input
        v-for="slot in slots"
        :id="`appearance-file-${slot}`"
        :key="slot"
        :data-slot="slot"
        :aria-label="slot === 'avatar' ? tr('appearance.personalAppearanceSettings.chooseTouXiang') : tr('appearance.personalAppearanceSettings.choose', { name: backgrounds.find((item) => item.slot === slot.replace(/^mobile_/, ''))?.name })"
        class="appearance-file-input"
        type="file"
        accept="image/png,image/jpeg,image/webp"
        :disabled="mediaDisabled"
        @change="selectFile(slot, $event)"
      />
    </el-form>
    <div v-if="error" class="appearance-error" role="alert">
      <span>{{ error }}</span>
      <el-button link type="primary" :disabled="loading || saving || isDecoding" @click="reload">{{ conflict ? tr('appearance.personalAppearanceSettings.jiaZaiSavedSettings') : tr('appearance.personalAppearanceSettings.reload') }}</el-button>
    </div>
    <footer class="settings-form-actions">
      <el-button :type="previewing ? 'primary' : 'default'" :plain="previewing" :disabled="!ready || loading || saving || isDecoding" @click="preview">{{ tr('appearance.personalAppearanceSettings.preview') }}</el-button>
      <el-button :disabled="!ready || loading || saving || isDecoding" @click="restoreDefaults">{{ tr('appearance.personalAppearanceSettings.restoreDefaults') }}</el-button>
      <el-button :disabled="(!dirty && !previewing) || saving" @click="discardChanges">{{ tr('appearance.personalAppearanceSettings.cancel') }}</el-button>
      <el-button class="oc-stable-loading" type="primary" :loading="saving" :aria-busy="saving" :disabled="!ready || loading || isDecoding || !dirty || conflict" @click="save">{{ tr('appearance.personalAppearanceSettings.save') }}</el-button>
    </footer>
  </section>
</template>

<style scoped>
.personal-appearance-settings {
  max-width: 660px;
}


.appearance-avatar-section {
  display: flex;
  align-items: center;
  gap: 20px;
  padding-bottom: 24px;
}

.appearance-avatar-controls {
  flex: 1;
  min-width: 0;
}

.appearance-avatar-controls h3 {
  margin: 0;
}

h3 {
  margin: 0 0 12px;
  color: var(--oc-text);
  font-size: 14px;
  font-weight: 600;
}

.appearance-background-section {
  padding: 20px 0;
  border-top: 1px solid var(--oc-border);
}

.appearance-wallpaper-device {
  margin-bottom: 16px;
}

.appearance-output-details {
  display: grid;
  grid-template-columns: 1fr auto;
  align-items: center;
  gap: 0 12px;
  padding-bottom: 18px;
  color: var(--oc-text);
}

.appearance-output-details small {
  grid-column: 1 / -1;
  color: var(--oc-muted);
  font-size: 12px;
}

.appearance-background-section:last-of-type {
  padding-bottom: 0;
}

.appearance-background-row {
  display: flex;
  align-items: center;
  gap: 20px;
}

.appearance-background-controls {
  flex: 1;
  min-width: 0;
}

.appearance-opacity-fields {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
}

.appearance-opacity-fields :deep(.el-input-number) {
  width: 100%;
}

.appearance-opacity-fields :deep(.el-form-item) {
  margin-bottom: 0;
}

.appearance-file-input {
  display: none;
}

.appearance-field-error,
.appearance-error {
  color: var(--el-color-danger);
  font-size: 13px;
  line-height: 1.5;
}

.appearance-field-error {
  margin: 8px 0 0;
}

.appearance-error {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  margin-top: 16px;
}

@media (max-width: 560px) {
  .appearance-background-row {
    flex-direction: column;
    gap: 12px;
  }

  .appearance-background-controls {
    width: 100%;
  }

  .appearance-opacity-fields {
    gap: 12px 16px;
  }

  .appearance-opacity-fields :deep(.el-form-item__label) {
    height: auto;
    min-height: 44px;
    align-content: end;
    line-height: 1.5;
  }
}
</style>
