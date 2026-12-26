<script setup lang="ts">
import SegmentedControl from '@/components/SegmentedControl.vue'
import { tr } from '@/i18n'
import { useReveal } from '@/directives/reveal'
import { computed, nextTick, onMounted, onBeforeUnmount, ref } from 'vue'
import { onBeforeRouteLeave } from 'vue-router'
import { personalSpaceApi, type PersonalSpaceStatus } from '@/apis/personalSpace'
import { bytes } from '@/apis/monitoring'
import { formError } from '@/utils/forms'
import PersonalFilePane from '@/components/PersonalFilePane.vue'
import DualFileManager from '@/components/DualFileManager.vue'
import CollectionState from '@/components/CollectionState.vue'

const status = ref<PersonalSpaceStatus>()
const overCapacity = computed(() => status.value?.state === 'over_capacity')
const excess = computed(() => status.value ? Number(status.value.used_bytes) - Number(status.value.total_bytes) : 0)
const loading = ref(true)
const error = ref('')
const split = ref(false)
const { vReveal, fadeOut, cancelFade } = useReveal()
const switchingLayout = ref(false)
const viewport = window.matchMedia('(max-width: 1023px)')
const mobile = ref(viewport.matches)
const managerActive = computed(() => mobile.value || split.value)
function updateViewport() {
  cancelFade()
  if (mobile.value && !viewport.matches) split.value = true
  mobile.value = viewport.matches
}
const personal = ref<InstanceType<typeof PersonalFilePane>>()
const dual = ref<InstanceType<typeof DualFileManager>>()
const active = computed(() => managerActive.value ? dual.value : personal.value)
// Only an explicit layout choice animates this region, never a resize or directory change.
const layoutChange = ref(0)
async function changeLayout(value: boolean) {
  if (value === split.value || switchingLayout.value) return
  if (!await active.value?.requestClose() || mobile.value) return
  // Stage the destination directory without waiting for remote asset discovery.
  switchingLayout.value = true
  try {
    if (value) {
      await nextTick()
      await dual.value?.whenReady()
    } else {
      await personal.value?.refreshDirectory()
    }
    if (!active.value || mobile.value || !await fadeOut()) return
    layoutChange.value++
    split.value = value
  } finally {
    switchingLayout.value = false
  }
}
async function refresh() {
  loading.value = true
  error.value = ''
  try {
    status.value = await personalSpaceApi.status()
  } catch (failure) {
    error.value = formError(failure, tr('personal-space.personalSpaceView.geRenSpaceLoadFailed'))
  } finally {
    loading.value = false
  }
}
onBeforeRouteLeave(async () => {
  if (personal.value && !await personal.value.requestClose()) return false
  return await dual.value?.requestClose() ?? true
})
onMounted(() => {
  viewport.addEventListener('change', updateViewport)
  void refresh()
})
onBeforeUnmount(() => viewport.removeEventListener('change', updateViewport))
</script>

<template>
  <section class="oc-page personal-space" :class="{ 'split-space': split }">
    <header v-if="status?.enabled || (!mobile && !loading && !error)" class="oc-page-header space-header">
      <dl v-if="status?.enabled" class="space-capacity" :aria-label="tr('personal-space.personalSpaceView.spaceRongLiangEDu')">
        <div>
          <dt>{{ tr('personal-space.personalSpaceView.yiYongEDu') }}</dt>
          <dd>{{ bytes(status.used_bytes) }} / {{ bytes(status.total_bytes) }}</dd>
        </div>
        <div>
          <dt :title="tr('personal-space.personalSpaceView.tongShiShouShengYuESpaceXianZhi')">{{ tr('personal-space.personalSpaceView.keXieSpace') }}</dt>
          <dd>{{ bytes(status.available_bytes) }}</dd>
        </div>
      </dl>
      <el-tag v-if="overCapacity" type="danger" role="status">{{ tr('personal-space.personalSpaceView.yiChaoChuEDu', { bytes: bytes(excess) }) }}</el-tag>
      <SegmentedControl
        v-if="!mobile && !loading && !error"
        class="space-layout"
        :model-value="split"
        :aria-label="tr('personal-space.personalSpaceView.fileShiTu')"
        @change="changeLayout($event === true)"
        :options="[
          { value: false, label: tr('personal-space.personalSpaceView.danLan') },
          { value: true, label: tr('personal-space.personalSpaceView.shuangLan') },
        ]"
      />
    </header>
    <CollectionState
      v-reveal:content.change="{ key: layoutChange }"
      class="space-body"
      :loading="loading"
      :error="error"
      :unavailable="!managerActive && status && !status.enabled ? tr('personal-space.personalSpaceView.geRenSpaceWeiEnable') : ''"
      :count="1"
      @retry="refresh"
    >
      <div class="space-content" :inert="switchingLayout">
        <DualFileManager
          v-if="managerActive || switchingLayout"
          v-show="managerActive"
          ref="dual"
          :compact="mobile"
          :personal-directory="personal?.currentDirectory"
          @copied="refresh"
        />
        <PersonalFilePane v-if="status?.enabled" v-show="!managerActive" ref="personal" @status="status = $event" />
      </div>
    </CollectionState>
  </section>
</template>

<style scoped>
.personal-space > .space-header {
  align-items: center;
  justify-content: flex-start;
  flex-wrap: wrap;
  gap: 6px 12px;
  margin-bottom: 12px;
}
.space-layout {
  margin-inline-start: auto;
}
.space-capacity {
  display: flex;
  flex-wrap: wrap;
  gap: 4px 18px;
  margin: 0;
  font-size: 12px;
  line-height: 20px;
}
.space-capacity > div {
  display: flex;
  align-items: baseline;
  gap: 6px;
}
.space-capacity dt {
  color: var(--oc-secondary);
}
.space-capacity dd {
  margin: 0;
  color: var(--oc-text);
  font-weight: 500;
  font-variant-numeric: tabular-nums;
}
.space-content :deep(:is(.asset-files-toolbar, .file-navigation, .file-toolbar)) {
  flex-shrink: 0;
}
.space-content :deep(.file-manager-table) {
  border-radius: var(--oc-radius-control);
}
.space-content :deep(.space-file-count:not(:empty)) {
  margin-block-start: 6px;
}

html.personal-page-wallpaper .personal-space {
  --space-reading-surface: color-mix(in srgb, var(--wallpaper-paper) 92%, transparent);
}
html.personal-page-wallpaper .space-header,
html.personal-page-wallpaper .space-content :deep(:is(.asset-files-toolbar, .workspace-files .file-navigation, .file-toolbar)) {
  background-color: var(--space-reading-surface);
}
html.personal-page-wallpaper .space-header,
html.personal-page-wallpaper .space-content :deep(.asset-files-toolbar) {
  padding: 8px;
}
html.personal-page-wallpaper .space-header,
html.personal-page-wallpaper .space-content :deep(.endpoint-pane:not(:has(.file-navigation)) .asset-files-toolbar) {
  border-radius: var(--oc-radius-control);
}
html.personal-page-wallpaper .space-content :deep(.asset-files-toolbar) {
  border-start-start-radius: var(--oc-radius-control);
  border-start-end-radius: var(--oc-radius-control);
  margin-bottom: 0;
}
html.personal-page-wallpaper .space-content :deep(.workspace-files .file-navigation) {
  border-radius: 0;
  padding: 0 8px 6px;
}
html.personal-page-wallpaper .space-content :deep(.file-toolbar) {
  border-end-start-radius: var(--oc-radius-control);
  border-end-end-radius: var(--oc-radius-control);
  margin-bottom: 8px;
  padding: 0 8px 8px;
}
html.personal-page-wallpaper .space-content :deep(.personal-file-pane:not(.split-pane) .space-toolbar) {
  padding-top: 8px;
  border-radius: var(--oc-radius-control);
}
html.personal-page-wallpaper .space-content :deep(.workspace-files.embedded) {
  gap: 0;
}
html.personal-page-wallpaper .space-content :deep(.workspace-files.embedded .file-notice) {
  margin-bottom: 8px;
}
html.personal-page-wallpaper .personal-space :deep(:is(.oc-collection-state > p, .space-file-count:not(:empty), .asset-files-notice, .file-notice)) {
  width: fit-content;
  max-width: 100%;
  padding-inline: 8px;
  border-radius: 5px;
  background-color: var(--space-reading-surface);
}
html.personal-page-wallpaper .personal-space :deep(.oc-collection-state > p) {
  padding-block: 4px;
}
html.personal-page-wallpaper .space-content :deep(.space-file-count) {
  align-self: flex-start;
  color: var(--oc-secondary);
}

@media (min-width: 1024px) {
  .split-space {
    display: flex;
    flex-direction: column;
    height: 100%;
    min-height: 440px;
  }
  .split-space .space-body, .split-space .space-content {
    display: flex;
    flex: 1;
    flex-direction: column;
    min-height: 0;
  }
}
@media (max-width: 1023px) {
  .personal-space,
  .space-body,
  .space-content {
    display: flex;
    flex-direction: column;
    min-height: 0;
  }
  .personal-space {
    max-height: 100%;
  }
  .space-header {
    flex-shrink: 0;
  }
  .space-content :deep(.endpoint-pane .file-manager-table[data-responsive-table] .el-table__body tr) {
    grid-template-columns: 44px minmax(0, 1fr) auto;
  }
  .space-content :deep(.endpoint-pane .el-table__body td.el-table-column--selection::before) {
    display: none;
  }
  .space-content :deep(.endpoint-pane .el-table__body td.el-table-column--selection .cell) {
    display: block;
  }
  .space-content :deep(.endpoint-pane .el-table__body td.el-table-column--selection .el-checkbox) {
    display: flex;
    justify-content: center;
    width: 44px;
    height: 44px;
    margin: 0;
  }
  .space-content :deep(.endpoint-pane .el-table__body td.el-table-column--selection .el-checkbox__inner) {
    transform: scale(1.14);
  }
}
</style>
