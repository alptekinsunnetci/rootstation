<script setup lang="ts">
import { ref } from 'vue'
import { t } from '../i18n'
import Icon from './Icon.vue'

const props = defineProps<{ text: string }>()
const done = ref(false)
const code = ref<HTMLElement>()
async function copy() {
  try {
    await navigator.clipboard.writeText(props.text)
  } catch {
    // Without HTTPS browsers offer no clipboard; copy the visible text instead.
    // If that fails, too, it stays selected for the keyboard.
    const s = getSelection()
    s?.selectAllChildren(code.value!)
    if (s?.toString() !== props.text || !document.execCommand('copy')) return
    s.removeAllRanges()
  }
  done.value = true
  setTimeout(() => (done.value = false), 1500)
}
</script>

<template>
  <span class="copy">
    <code ref="code">{{ text }}</code>
    <button type="button" class="plain" :class="{ square: !done }" :aria-label="t('Copy') + ': ' + text" :title="t('Copy')" @click="copy"><Icon :name="done ? 'done' : 'copy'" /><span v-if="done">{{ t('Copied') }}</span></button>
  </span>
</template>

<style scoped>
.copy {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 4px;
  min-width: 0;
  padding: 1px 1px 1px 10px;
  border-radius: 4px;
  background: var(--sunken);
}
button {
  min-height: 30px;
  color: var(--accent-text);
}
button.plain:hover:not(:disabled) {
  background: var(--line);
}
</style>
