<script setup lang="ts">
import { computed } from 'vue'
import { icons, type IconName } from '../icons'

const props = defineProps<{ name: IconName; filled?: boolean }>()
const icon = computed(() => icons[props.name] as readonly [number, string, string?])
</script>

<template>
  <svg class="icon" :width="icon[0]" :height="icon[0]" :viewBox="`0 0 ${icon[0]} ${icon[0]}`" fill="currentColor" aria-hidden="true">
    <path :d="(filled && icon[2]) || icon[1]" />
  </svg>
</template>

<style scoped>
.icon {
  flex: none;
  display: block;
}
</style>
