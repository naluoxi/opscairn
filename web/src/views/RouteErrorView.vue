<script setup lang="ts">
import { tr } from '@/i18n'
import { RouterLink } from 'vue-router'

defineProps<{ forbidden?: boolean }>()
</script>

<template>
  <el-result
    :icon="forbidden ? 'warning' : 'info'"
    :title="forbidden ? tr('common.routeErrorView.value403WuQuanFangWen') : tr('common.routeErrorView.value404YeMianBuCunZai')"
    :sub-title="forbidden ? tr('common.routeErrorView.ciYeMianJinManageYuanHuanZhangHao') : ''"
  >
    <template #extra>
      <RouterLink to="/assets">
        <el-button type="primary">{{ tr('common.routeErrorView.returnAssetManage') }}</el-button>
      </RouterLink>
    </template>
  </el-result>
</template>
