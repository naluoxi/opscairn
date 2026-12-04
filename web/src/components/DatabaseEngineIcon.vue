<script setup lang="ts">
import { computed } from 'vue'
import AppIcon from './AppIcon.vue'
import type { DatabaseEngine } from '@/apis/databases'
import postgres from '@/assets/icons/databases/postgres.svg'
import mysql from '@/assets/icons/databases/mysql.svg'
import mariadb from '@/assets/icons/databases/mariadb.svg'
import oracle from '@/assets/icons/databases/oracle.svg'

const props = defineProps<{ engine?: DatabaseEngine; compact?: boolean }>()
const icons = { postgres, mysql, mariadb, oracle }
const image = computed(() => props.engine && Object.prototype.hasOwnProperty.call(icons, props.engine) ? icons[props.engine] : undefined)
</script>

<template>
  <img
    v-if="image"
    class="database-engine-icon"
    :class="{ 'database-engine-icon--compact': compact }"
    :data-engine="engine"
    :src="image"
    alt=""
  />
  <AppIcon v-else :name="compact ? 'treeDatabase' : 'database'" :size="compact ? 16 : 24" />
</template>

<style scoped>
.database-engine-icon {
  display: block;
  width: 24px;
  height: 24px;
  flex: none;
  object-fit: contain;
}

.database-engine-icon--compact {
  width: 14px;
  height: 14px;
}

.database-engine-icon--compact[data-engine="mysql"] {
  filter: brightness(1.65);
}

.database-engine-icon--compact[data-engine="mariadb"] {
  filter: brightness(1.5);
}
</style>
