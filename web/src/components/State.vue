<script setup lang="ts">
import { computed } from 'vue'
import { t } from '../i18n'
import type { Live } from '../types'

const props = defineProps<{ live: Live | null | undefined; disabled?: boolean }>()
const s = computed(() => {
  if (props.disabled) return { cls: '', text: t('Switched off') }
  switch (props.live?.state) {
    case 'live':
      return { cls: 'live', text: t('On air') }
    case 'hold':
      return { cls: 'hold', text: t('Waiting for the encoder') }
    case 'backup_mount':
      return { cls: 'backup', text: t('Backup stream') }
    case 'backup_file':
      return { cls: 'backup', text: t('Backup file') }
    default:
      return { cls: '', text: t('Off air') }
  }
})
</script>

<template>
  <span class="lamp" :class="s.cls">{{ s.text }}</span>
</template>
