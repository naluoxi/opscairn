<script lang="ts">
import type { Host } from '@/apis/types'

export interface WorkspaceGroup {
  id: string
  name: string
  count: number
  hosts: Host[]
  children: WorkspaceGroup[]
}
</script>

<script setup lang="ts">
import { computed, useId } from 'vue'

const props = defineProps<{
  group: WorkspaceGroup
  closedGroups: readonly string[]
  searching: boolean
}>()
defineSlots<{
  heading(props: { group: WorkspaceGroup; open: boolean; contentId: string }): unknown
  hosts(props: { hosts: Host[] }): unknown
}>()

const contentId = useId()
const open = computed(() => props.searching || !props.closedGroups.includes(props.group.id))
</script>

<template>
  <section>
    <slot name="heading" :group="group" :open="open" :content-id="contentId" />
    <div v-show="open" :id="contentId" class="resource-group-children">
      <WorkspaceResourceGroup
        v-for="child in group.children"
        :key="child.id"
        :group="child"
        :closed-groups="closedGroups"
        :searching="searching"
      >
        <template #heading="heading"><slot name="heading" v-bind="heading" /></template>
        <template #hosts="rows"><slot name="hosts" v-bind="rows" /></template>
      </WorkspaceResourceGroup>
      <slot name="hosts" :hosts="group.hosts" />
    </div>
  </section>
</template>

<style scoped>
.resource-group-children {
  padding-inline-start: var(--tree-indent-step);
}
</style>
