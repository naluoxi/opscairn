<script setup lang="ts">
import SegmentedControl from '@/components/SegmentedControl.vue'
import { tr } from '@/i18n'
import { computed, watch } from 'vue'
import { keepsPassword, type ProxyDraft, type ProxyView } from '@/utils/outboundProxy'

const draft = defineModel<ProxyDraft>({ required: true })
const props = defineProps<{ saved?: ProxyView }>()
const savedPassword = computed(() => keepsPassword(draft.value, props.saved))
watch(savedPassword, (available) => {
  if (!available) draft.value.clearPassword = false
})
</script>

<template>
  <div class="proxy-fields">
    <el-form-item :label="tr('settings.outboundProxyFields.daiLi')">
      <SegmentedControl
        v-model="draft.type"
        :aria-label="tr('settings.outboundProxyFields.daiLiType')"
        :options="[
          { value: 'none', label: tr('settings.outboundProxyFields.buConfig') },
          { value: 'http', label: 'HTTP' },
          { value: 'socks5', label: 'SOCKS5' },
        ]"
      />
    </el-form-item>
    <template v-if="draft.type !== 'none'">
      <el-form-item :label="tr('settings.outboundProxyFields.daiLiAddress')">
        <el-input v-model="draft.address" :placeholder="tr('settings.outboundProxyFields.hostDuanKou')" maxlength="2048" autocomplete="off" />
      </el-form-item>
      <div class="oc-form-grid">
        <el-form-item :label="tr('settings.outboundProxyFields.daiLiZhangHao')">
          <el-input v-model="draft.username" :placeholder="tr('settings.outboundProxyFields.keXuan')" autocomplete="off" maxlength="255" />
        </el-form-item>
        <el-form-item :label="tr('settings.outboundProxyFields.daiLiMiMa')">
          <el-input v-model="draft.password" type="password" autocomplete="new-password" maxlength="255"
            :disabled="draft.clearPassword && savedPassword" :placeholder="savedPassword ? tr('settings.outboundProxyFields.savedLiuKongBaoLiu') : tr('settings.outboundProxyFields.keXuan')" />
          <el-checkbox v-if="savedPassword" v-model="draft.clearPassword" :disabled="Boolean(draft.password)">{{ tr('settings.outboundProxyFields.qingChuYiCunMiMa') }}</el-checkbox>
        </el-form-item>
      </div>
    </template>
  </div>
</template>
