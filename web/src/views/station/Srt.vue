<script setup lang="ts">
import { computed, ref } from 'vue'
import { api } from '../../api'
import Copy from '../../components/Copy.vue'
import { t } from '../../i18n'
import type { Station } from '../../types'
import { ask, useAction } from '../../ui'

const props = defineProps<{ s: Station; host: string }>()
const emit = defineEmits<{ changed: [] }>()
const path = `/stations/${props.s.id}/srt`
const pass = ref('')
const address = computed(() => `srt://${props.host}:${props.s.connection!.srt_port}?streamid=${props.s.id}&passphrase=${pass.value}`)
const { busy, error, run } = useAction()
async function create() {
  if (props.s.srt && !(await ask(t('Make a new SRT address?'), t('The old one stops working at once, and a stream that comes by SRT ends.'), t('Make new address')))) return
  if (await run(async () => (pass.value = (await api<{ passphrase: string }>('POST', path)).passphrase))) emit('changed')
}
async function off() {
  if (!(await ask(t('Switch off SRT?'), t('Encoders can then only use the server and stream key above. A stream that comes by SRT ends.'), t('Switch off')))) return
  if (await run(() => api('DELETE', path))) {
    pass.value = ''
    emit('changed')
  }
}
</script>

<template>
  <section class="card">
    <h2>{{ t('Sending by SRT') }}</h2>
    <p class="muted">{{ t('Better than RTMP on mobile and long-distance lines: what gets lost on the way is sent again. The stream is encrypted.') }}</p>
    <template v-if="pass">
      <Copy :text="address" />
      <p class="muted hint">{{ t('Shown only now. In OBS Studio enter it as the server and leave the stream key empty. Devices with separate fields: stream ID {0}, passphrase {1}.', s.id, pass) }}</p>
    </template>
    <p v-if="error" class="note bad" role="alert">{{ error }}</p>
    <div class="row hint">
      <button :disabled="busy" @click="create">{{ s.srt ? t('Make new address') : t('Make SRT address') }}</button>
      <button v-if="s.srt" class="danger" :disabled="busy" @click="off">{{ t('Switch off SRT') }}</button>
    </div>
  </section>
</template>

<style scoped>
.hint {
  margin-top: 12px;
}
</style>
