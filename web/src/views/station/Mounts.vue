<script setup lang="ts">
import Icon from '../../components/Icon.vue'
import { computed, reactive, ref } from 'vue'
import { api, isAdmin } from '../../api'
import Modal from '../../components/Modal.vue'
import State from '../../components/State.vue'
import { bytes, duration, format, num, since, when } from '../../format'
import { t } from '../../i18n'
import { explain } from '../../messages'
import type { Mount, Station } from '../../types'
import { ask, useAction } from '../../ui'

const props = defineProps<{ s: Station }>()
const emit = defineEmits<{ changed: [] }>()
const base = computed(() => `/stations/${props.s.id}`)
const { busy, error, run } = useAction()
const { busy: uploading, error: fileError, run: runFile } = useAction()

const blank = { name: '', alias: '', max_listeners: 0, fallback_mount: '', use_backup_file: true, fallback_title: '', hold_seconds: 5, give_up_seconds: 30 }
const form = reactive({ ...blank })
const editing = ref<string | null>(null) // mount name, "" for a new one
function edit(m?: Mount) {
  const { ...v } = m ?? blank
  for (const k of Object.keys(blank) as (keyof typeof blank)[]) (form as Record<string, unknown>)[k] = v[k]
  error.value = ''
  editing.value = m?.name ?? ''
}
async function save() {
  const isNew = editing.value === ''
  if (await run(() => api(isNew ? 'POST' : 'PUT', `${base.value}/mounts${isNew ? '' : '/' + editing.value}`, form), t('Saved'))) {
    editing.value = null
    emit('changed')
  }
}
async function remove(m: Mount) {
  if (!(await ask(t('Delete /{0}/{1}?', props.s.id, m.name), t('Its listeners are disconnected and the address stops working.'), t('Delete mount')))) return
  if (await run(() => api('DELETE', `${base.value}/mounts/${m.name}`), t('Mount deleted'))) emit('changed')
}
async function kick(m: Mount) {
  if (!(await ask(t('Disconnect the encoder?'), t('Listeners hear the backup, if there is one. Most encoders connect again by themselves.'), t('Disconnect')))) return
  if (await run(() => api('DELETE', `${base.value}/mounts/${m.name}/source`), t('Encoder disconnected'))) emit('changed')
}

const qualityState = (s: string) =>
  ({ running: t('on air'), not_needed: t('not needed, the stream itself is no better'), failed: t('stopped, listeners get the main quality') })[s] ?? t('waiting')

const backup = computed(() => props.s.backup_file)
async function upload(e: Event) {
  const input = e.target as HTMLInputElement
  const f = input.files?.[0]
  if (f && (await runFile(() => api('PUT', `${base.value}/backup-file?name=${encodeURIComponent(f.name)}`, f), t('File uploaded. It is converted now.')))) emit('changed')
  input.value = ''
}
async function removeFile() {
  if (!(await ask(t('Delete the backup file?'), t('Without it, listeners hear silence and are then disconnected when the encoder drops out.'), t('Delete file')))) return
  if (await runFile(() => api('DELETE', `${base.value}/backup-file`), t('File deleted'))) emit('changed')
}
</script>

<template>
  <div class="stack">
    <p v-if="error && editing === null" class="note bad" role="alert">{{ error }}</p>
    <section v-for="m in s.mounts" :key="m.name" class="card">
      <div class="row between">
        <h2><code>/{{ s.id }}/{{ m.name }}</code></h2>
        <State :live="m.live" :disabled="s.disabled" />
      </div>
      <dl class="facts">
        <div><dt>{{ t('Listeners') }}</dt><dd>{{ num(m.live?.listeners ?? 0) }}<small v-if="m.max_listeners"> / {{ num(m.max_listeners) }}</small></dd></div>
        <div><dt>{{ t('Peak') }}</dt><dd>{{ num(m.live?.listener_peak ?? 0) }}</dd></div>
        <template v-if="m.live?.source_connected">
          <div><dt>{{ t('Format') }}</dt><dd>{{ format(m.live.codec, m.live.bitrate_kbps, m.live.sample_rate) }}</dd></div>
          <div><dt>{{ t('Connected for') }}</dt><dd>{{ since(m.live.source_since!) }}</dd></div>
          <div><dt>{{ t('Encoder') }}</dt><dd>{{ m.live.encoder || '–' }}</dd></div>
        </template>
        <div v-if="m.live?.hls_copy">
          <dt>HLS</dt>
          <dd>{{ t('AAC copy, {0} kbps', m.live.hls_copy.bitrate_kbps) }}, <span :class="{ error: m.live.hls_copy.state === 'failed' }" :title="m.live.hls_copy.error">{{ m.live.hls_copy.state === 'failed' ? t('stopped, no HLS') : qualityState(m.live.hls_copy.state) }}</span></dd>
        </div>
        <div v-if="m.live?.renditions?.length">
          <dt>{{ t('Extra HLS qualities') }}</dt>
          <dd v-for="r in m.live.renditions" :key="r.bitrate_kbps">
            {{ r.bitrate_kbps }} kbps, <span :class="{ error: r.state === 'failed' }" :title="r.error">{{ qualityState(r.state) }}</span>
          </dd>
        </div>
        <div><dt>{{ t('When the encoder drops out') }}</dt><dd>{{ m.fallback_mount ? '/' + s.id + '/' + m.fallback_mount : m.use_backup_file && backup ? t('Backup file') : t('Disconnect after {0} s', num(m.give_up_seconds)) }}</dd></div>
      </dl>
      <div class="row">
        <button @click="edit(m)">{{ t('Edit') }}</button>
        <button v-if="m.live?.source_connected" :disabled="busy" @click="kick(m)">{{ t('Disconnect encoder') }}</button>
        <button v-if="s.mounts.length > 1" class="danger" :disabled="busy" @click="remove(m)">{{ t('Delete') }}</button>
      </div>
    </section>
    <div v-if="s.mounts.length < s.quotas.max_mounts || isAdmin()"><button @click="edit()"><Icon name="add" />{{ t('Add mount') }}</button></div>

    <section class="card">
      <h2>{{ t('Backup file') }}</h2>
      <p class="muted">{{ t('Plays in a loop when the encoder drops out. Any audio format; it is converted to the format of the stream.') }}</p>
      <template v-if="backup">
        <p>
          <strong>{{ backup.name }}</strong> <span class="muted">{{ bytes(backup.size) }}, {{ when(backup.uploaded_at) }}</span>
        </p>
        <ul v-if="backup.variants?.length">
          <li v-for="v in backup.variants" :key="v.codec + v.sample_rate + v.channels">
            <template v-if="v.status === 'ready'">{{ t('Ready as {0}', format(v.codec, v.bitrate_kbps, v.sample_rate)) }}, {{ duration(v.seconds) }}</template>
            <span v-else class="error">{{ t('Not usable: {0}', explain(v.error ?? '')) }}</span>
          </li>
        </ul>
        <p v-else class="muted">{{ t('Is being converted…') }}</p>
      </template>
      <p v-if="fileError" class="note bad" role="alert">{{ fileError }}</p>
      <div class="row">
        <label class="button"><input type="file" accept="audio/*" hidden :disabled="uploading" @change="upload" />{{ uploading ? t('Uploading…') : backup ? t('Replace file') : t('Upload file') }}</label>
        <button v-if="backup" class="danger" :disabled="uploading" @click="removeFile">{{ t('Delete file') }}</button>
      </div>
    </section>

    <Modal v-if="editing !== null" :title="editing ? t('Edit /{0}/{1}', s.id, editing) : t('Add mount')" @close="editing = null">
      <form class="stack" @submit.prevent="save">
        <label v-if="!editing" class="field"
          >{{ t('Name') }}<input v-model="form.name" required pattern="[a-z0-9][a-z0-9\-]*" maxlength="40" spellcheck="false" autocapitalize="none" /><small>{{ t('Small letters, digits and hyphens. It cannot be changed later.') }}</small></label
        >
        <label class="field"
          >{{ t('Short mount') }}<input v-model="form.alias" maxlength="80" spellcheck="false" :placeholder="s.id + '_' + (form.name || 'canli')" /><small>{{ t('Extra address with a single part, for encoders and old links. Optional.') }}</small></label
        >
        <label class="field"
          >{{ t('Backup mount') }}
          <select v-model="form.fallback_mount">
            <option value="">{{ t('None') }}</option>
            <option v-for="m in s.mounts.filter((m) => m.name !== editing)" :key="m.name" :value="m.name">/{{ s.id }}/{{ m.name }}</option>
          </select>
        </label>
        <label class="check"><input v-model="form.use_backup_file" type="checkbox" />{{ t('Play the backup file when no other source is on air') }}</label>
        <label class="field">{{ t('Title during the backup file') }}<input v-model="form.fallback_title" maxlength="200" /></label>
        <div class="cols narrow">
          <label class="field">{{ t('Seconds until the backup starts') }}<input v-model.number="form.hold_seconds" type="number" min="1" max="60" step="0.5" required /></label>
          <label class="field">{{ t('Without backup, disconnect after') }}<input v-model.number="form.give_up_seconds" type="number" min="1" max="600" step="0.5" required /></label>
          <label class="field">{{ t('Most listeners (0 = no limit)') }}<input v-model.number="form.max_listeners" type="number" min="0" required /></label>
        </div>
        <p v-if="error" class="note bad" role="alert">{{ error }}</p>
        <div class="row">
          <button class="primary" :disabled="busy">{{ t('Save') }}</button>
          <button type="button" @click="editing = null">{{ t('Cancel') }}</button>
        </div>
      </form>
    </Modal>
  </div>
</template>

<style scoped>
.facts {
  display: flex;
  flex-wrap: wrap;
  gap: 12px 40px;
  margin: 4px 0 20px;
}
dt {
  color: var(--muted);
  font-size: 0.86rem;
}
dd {
  margin: 0;
}
.error {
  color: var(--bad);
}
.narrow {
  grid-template-columns: repeat(auto-fit, minmax(13rem, 1fr));
  align-items: end;
}
</style>
