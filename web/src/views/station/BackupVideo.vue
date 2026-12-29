<script setup lang="ts">
import { computed } from 'vue'
import { api } from '../../api'
import { bytes, duration, num, when } from '../../format'
import { t } from '../../i18n'
import { explain } from '../../messages'
import type { Station } from '../../types'
import { ask, useAction } from '../../ui'

const props = defineProps<{ s: Station }>()
const emit = defineEmits<{ changed: [] }>()
const path = `/stations/${props.s.id}/backup-file`
const { busy, error, run } = useAction()
const file = computed(() => props.s.backup_file)
const made = computed(() => file.value?.variants?.[0])
async function upload(e: Event) {
  const input = e.target as HTMLInputElement
  const f = input.files?.[0]
  if (f && (await run(() => api('PUT', `${path}?name=${encodeURIComponent(f.name)}`, f), t('File uploaded. It is converted now.')))) emit('changed')
  input.value = ''
}
async function remove() {
  if (!(await ask(t('Delete the backup file?'), t('Without it, viewers see a still picture when the encoder drops out.'), t('Delete file')))) return
  if (await run(() => api('DELETE', path), t('File deleted'))) emit('changed')
}
</script>

<template>
  <section class="card">
    <h2>{{ t('Backup video') }}</h2>
    <p class="muted">{{ t('Viewers see it in a loop when the line of the encoder breaks, for up to {0} minutes. A video or a picture, up to 500 MB and 10 minutes.', num(s.video?.backup_minutes || 10)) }}</p>
    <template v-if="file">
      <p>
        <strong>{{ file.name }}</strong> <span class="muted">{{ bytes(file.size) }}, {{ when(file.uploaded_at) }}</span
        ><br />
        <span v-if="!made" class="muted">{{ t('Is being converted…') }}</span>
        <span v-else-if="made.status === 'ready'">{{ t('Ready, {0}', duration(made.seconds)) }}</span>
        <span v-else class="error">{{ t('Not usable: {0}', explain(made.error ?? '')) }}</span>
      </p>
    </template>
    <p v-if="error" class="note bad" role="alert">{{ error }}</p>
    <div class="row">
      <label class="button"><input type="file" accept="video/*,image/*" hidden :disabled="busy" @change="upload" />{{ busy ? t('Uploading…') : file ? t('Replace file') : t('Upload file') }}</label>
      <button v-if="file" class="danger" :disabled="busy" @click="remove">{{ t('Delete file') }}</button>
    </div>
  </section>
</template>

<style scoped>
.error {
  color: var(--bad);
}
</style>
