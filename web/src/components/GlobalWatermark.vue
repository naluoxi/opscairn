<script setup lang="ts">
import { computed } from 'vue'
import { useZIndex } from 'element-plus'
import { useAuth } from '@/stores/auth'
import { useAppearance } from '@/stores/appearance'

const props = defineProps<{ dark: boolean }>()
const { user } = useAuth()
const { watermark } = useAppearance()
const { currentZIndex } = useZIndex()
const content = computed(() => {
  const account = user.value
  if (!account) return []
  const identity = account.nickname ? `${account.username}  ${account.nickname}` : account.username
  return [identity, watermark.value.value.text].filter(Boolean)
})
const font = computed(() => ({ fontSize: 13, color: props.dark ? 'rgba(215,220,228,0.14)' : 'rgba(37,50,71,0.12)' }))
</script>

<template>
  <Teleport to="body">
    <div
      v-if="user && watermark.value.enabled"
      class="global-watermark"
      data-testid="global-watermark"
      aria-hidden="true"
      :style="{ zIndex: currentZIndex + 1 }"
    >
      <el-watermark
        class="global-watermark-content"
        :content="content"
        :font="font"
        :gap="[watermark.value.gap_x, watermark.value.gap_y]"
        :rotate="watermark.value.angle"
        :z-index="1"
      />
    </div>
  </Teleport>
</template>

<style scoped>
.global-watermark {
  position: fixed;
  inset: 0;
  pointer-events: none;
  user-select: none;
}

.global-watermark-content {
  width: 100%;
  height: 100%;
}
</style>
