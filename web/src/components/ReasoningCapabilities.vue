<script setup lang="ts">
import SegmentedControl from '@/components/SegmentedControl.vue'
import { tr } from '@/i18n'
import { computed } from 'vue'
import type { ReasoningCapabilities } from '@/apis/ai'
import { anthropicEfforts, emptyCapabilities, namedEfforts } from '@/ai/reasoning'

const props = defineProps<{
  modelValue?: ReasoningCapabilities | null
  protocol: string
  effortFormat: string
  maxOutput: number
}>()
const emit = defineEmits<{ 'update:modelValue': [value: ReasoningCapabilities | null] }>()
const mode = computed({
  get: () => props.modelValue == null ? 'compatibility' : 'declared',
  set: (value: string) => emit('update:modelValue', value === 'compatibility' ? null : emptyCapabilities()),
})
const efforts = computed(() => [...new Set([
  ...(props.protocol === 'anthropic' ? anthropicEfforts : namedEfforts),
  ...(props.modelValue?.named_efforts ?? []),
])])

function update(value: Partial<ReasoningCapabilities>) {
  emit('update:modelValue', { ...emptyCapabilities(), ...props.modelValue, ...value })
}

function toggleRange(kind: 'numeric_range' | 'budget_range', enabled: boolean) {
  update({
    [kind]: !enabled ? null : kind === 'numeric_range'
      ? { min: 1, max: 100 }
      : { min: 1024, max: Math.max(1024, props.maxOutput - 1) },
  })
}

function rangeValue(kind: 'numeric_range' | 'budget_range', key: 'min' | 'max', value: number | null | undefined) {
  const range = props.modelValue?.[kind]
  if (range) update({ [kind]: { ...range, [key]: value ?? Number.NaN } })
}
</script>

<template>
  <div class="capabilities-editor">
    <SegmentedControl
      v-model="mode"
      :aria-label="tr('ai.reasoningCapabilities.nengLiConfigFangShi')"
      :options="[
        { value: 'declared', label: tr('ai.reasoningCapabilities.shengMingDuanDianNengLi') },
        { value: 'compatibility', label: tr('ai.reasoningCapabilities.liShiJianRongMoShi') },
      ]"
    />
    <p class="oc-help">
      {{ mode === 'declared' ? tr('ai.reasoningCapabilities.jinGouXuanDuanDianZhiDeXuanXiang') : tr('ai.reasoningCapabilities.weiHeShiDeTongYongDianJuJue') }}
    </p>
    <template v-if="modelValue">
      <div class="capability-label">{{ tr('ai.reasoningCapabilities.mingMingDangWei') }}</div>
      <el-checkbox-group
        :model-value="modelValue.named_efforts ?? []"
        @update:model-value="update({ named_efforts: $event.map(String) })"
      >
        <el-checkbox v-for="effort in efforts" :key="effort" :value="effort">{{ effort }}</el-checkbox>
      </el-checkbox-group>
      <div class="capability-options">
        <el-checkbox :model-value="modelValue.supports_none" @change="update({ supports_none: Boolean($event) })">
          {{ tr('ai.reasoningCapabilities.yunXuGuanBiSiKao') }}
        </el-checkbox>
        <el-checkbox
          v-if="protocol === 'anthropic' || modelValue.supports_adaptive"
          :model-value="modelValue.supports_adaptive"
          @change="update({ supports_adaptive: Boolean($event) })"
        >
          {{ tr('ai.reasoningCapabilities.ziShiYingBuZhiDingDangWei') }}
        </el-checkbox>
      </div>
      <div v-if="(protocol !== 'anthropic' && effortFormat === 'numeric') || modelValue.numeric_range">
        <el-checkbox :model-value="!!modelValue.numeric_range" @change="toggleRange('numeric_range', Boolean($event))">
          {{ tr('ai.reasoningCapabilities.shuZhiQiangDuFanWei') }}
        </el-checkbox>
        <div v-if="modelValue.numeric_range" class="capability-range">
          <el-input-number
            :model-value="modelValue.numeric_range.min"
            :controls="false"
            :aria-label="tr('ai.reasoningCapabilities.shuZhiQiangDuZuiXiaoZhi')"
            @change="rangeValue('numeric_range', 'min', $event)"
          />
          <span>{{ tr('ai.reasoningCapabilities.zhi') }}</span>
          <el-input-number
            :model-value="modelValue.numeric_range.max"
            :controls="false"
            :aria-label="tr('ai.reasoningCapabilities.shuZhiQiangDuZuiDaZhi')"
            @change="rangeValue('numeric_range', 'max', $event)"
          />
        </div>
      </div>
      <div v-if="protocol === 'anthropic' || modelValue.budget_range">
        <el-checkbox :model-value="!!modelValue.budget_range" @change="toggleRange('budget_range', Boolean($event))">
          {{ tr('ai.reasoningCapabilities.shouDongYuSuanFanWeiTokens') }}
        </el-checkbox>
        <div v-if="modelValue.budget_range" class="capability-range">
          <el-input-number
            :model-value="modelValue.budget_range.min"
            :controls="false"
            :aria-label="tr('ai.reasoningCapabilities.shouDongYuSuanZuiXiaoZhi')"
            @change="rangeValue('budget_range', 'min', $event)"
          />
          <span>{{ tr('ai.reasoningCapabilities.zhi') }}</span>
          <el-input-number
            :model-value="modelValue.budget_range.max"
            :controls="false"
            :aria-label="tr('ai.reasoningCapabilities.shouDongYuSuanZuiDaZhi')"
            @change="rangeValue('budget_range', 'max', $event)"
          />
        </div>
      </div>
    </template>
  </div>
</template>

<style scoped>
.capabilities-editor {
  width: 100%;
}

.capability-label {
  margin-top: 12px;
  color: var(--oc-secondary);
  font-size: 12px;
}

.capability-range {
  display: flex;
  align-items: center;
  gap: 10px;
  margin: 4px 0 12px;
}

.capability-range .el-input-number {
  width: 140px;
}

.el-checkbox {
  margin-right: 18px;
}

@media (max-width: 640px) {
  .capability-options {
    display: flex;
    flex-wrap: wrap;
    gap: 0 16px;
  }

  .capabilities-editor :deep(.el-checkbox-group) {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 0 12px;
  }

  .capabilities-editor :deep(.el-checkbox) {
    margin-right: 0;
    max-width: 100%;
  }

  .capabilities-editor :deep(.el-checkbox__label) {
    white-space: normal;
    overflow-wrap: anywhere;
  }

  .capability-range {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto minmax(0, 1fr);
  }

  .capability-range .el-input-number {
    width: 100%;
    min-width: 0;
  }
}
</style>
