<script setup lang="ts">
import { onMounted, useId, useTemplateRef } from 'vue'
import { t } from '../i18n'
import Icon from './Icon.vue'

defineProps<{ title: string }>()
const emit = defineEmits<{ close: [] }>()
const el = useTemplateRef<HTMLDialogElement>('el')
const id = useId()
onMounted(() => el.value?.showModal())
</script>

<template>
  <dialog ref="el" :aria-labelledby="id" @close="emit('close')" @cancel.prevent="emit('close')">
    <h2 :id="id">{{ title }}</h2>
    <slot />
    <button type="button" class="plain square x" :aria-label="t('Close')" @click="emit('close')"><Icon name="close" /></button>
  </dialog>
</template>

<style scoped>
h2 {
  font-size: 1.43rem;
  line-height: 1.4;
  margin: 0 2.5rem 1rem 0;
}
/* Last in the document, so that the first field gets the focus. */
.x {
  position: absolute;
  top: 20px;
  right: 16px;
}
</style>
