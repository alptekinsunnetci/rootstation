<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { api } from '../../api'
import Icon from '../../components/Icon.vue'
import Modal from '../../components/Modal.vue'
import { since } from '../../format'
import { t } from '../../i18n'
import { targetProblem } from '../../names'
import type { Station, VideoTarget } from '../../types'
import { ask, useAction } from '../../ui'

const props = defineProps<{ s: Station }>()
const emit = defineEmits<{ changed: [] }>()
const path = `/stations/${props.s.id}/targets`
const presets = [
  { name: 'YouTube', url: 'rtmps://a.rtmps.youtube.com/live2' },
  { name: 'Twitch', url: 'rtmps://live.twitch.tv/app' },
  { name: 'Facebook', url: 'rtmps://live-api-s.facebook.com/rtmp' },
]
const list = computed(() => props.s.targets ?? [])
const onAir = computed(() => ['live', 'backup_file'].includes(props.s.live?.state ?? ''))
const live = (x: VideoTarget) => props.s.live?.targets?.find((l) => l.id === x.id)
function state(x: VideoTarget): { cls: string; text: string } {
  const l = live(x)
  if (!x.enabled) return { cls: '', text: t('Switched off') }
  if (!l) return { cls: '', text: onAir.value ? t('Connecting…') : t('Starts with the broadcast') }
  if (l.state === 'connected') return { cls: 'live', text: t('Being sent for {0}', since(l.since)) }
  return l.problem ? { cls: 'hold', text: t('Not connected') } : { cls: 'hold', text: t('Connecting…') }
}

const open = ref<VideoTarget | 'new'>()
const f = reactive({ name: '', url: '', key: '' })
const preset = ref('YouTube')
function choose() {
  const p = presets.find((x) => x.name === preset.value)
  f.name = p?.name ?? ''
  f.url = p?.url ?? ''
}
function show(x: VideoTarget | 'new') {
  open.value = x
  f.key = ''
  if (x === 'new') {
    preset.value = 'YouTube'
    choose()
  } else {
    f.name = x.name
    f.url = x.url
  }
}
const { busy, error, run } = useAction()
async function save() {
  const x = open.value
  if (!x) return
  const ok = await run(() => (x === 'new' ? api('POST', path, f) : api('PUT', `${path}/${x.id}`, f)), t('Saved'))
  if (ok) {
    open.value = undefined
    emit('changed')
  }
}
const { busy: acting, error: actError, run: act } = useAction()
const toggle = async (x: VideoTarget) => (await act(() => api('PUT', `${path}/${x.id}`, { name: x.name, url: x.url, key: '', enabled: !x.enabled }), t('Saved'))) && emit('changed')
async function remove(x: VideoTarget) {
  if (!(await ask(t('Remove {0}?', x.name), t('The stream there ends at once. Viewers here notice nothing.'), t('Remove')))) return
  if (await act(() => api('DELETE', `${path}/${x.id}`), t('Platform removed'))) emit('changed')
}
</script>

<template>
  <section class="card">
    <div class="row between head">
      <div>
        <h2>{{ t('Other platforms') }}</h2>
        <p class="muted">{{ t('Your broadcast also goes to these platforms. You send it only once, to this server.') }}</p>
      </div>
      <button v-if="list.length < 5" class="primary" @click="show('new')"><Icon name="add" />{{ t('Add platform') }}</button>
    </div>
    <p v-if="actError" class="note bad" role="alert">{{ actError }}</p>
    <p v-if="!list.length" class="empty">{{ t('No platform yet.') }}</p>
    <ul v-else>
      <li v-for="x in list" :key="x.id">
        <label class="check switch"><input type="checkbox" :checked="x.enabled" :disabled="acting" :aria-label="t('Send to {0}', x.name)" @change="toggle(x)" /></label>
        <div class="what">
          <b>{{ x.name }}</b>
          <small>{{ x.url }}</small>
          <small v-if="x.enabled && live(x)?.problem && live(x)?.state !== 'connected'" class="bad">{{ targetProblem(live(x)!.problem!) }}<template v-if="live(x)?.detail"> ({{ live(x)!.detail }})</template></small>
        </div>
        <span class="lamp" :class="state(x).cls">{{ state(x).text }}</span>
        <div class="row tools">
          <button type="button" class="plain square" :aria-label="t('Edit')" :title="t('Edit')" @click="show(x)"><Icon name="settings" /></button>
          <button type="button" class="plain square" :disabled="acting" :aria-label="t('Remove')" :title="t('Remove')" @click="remove(x)"><Icon name="delete" /></button>
        </div>
      </li>
    </ul>

    <Modal v-if="open" :title="open === 'new' ? t('Add platform') : open.name" @close="open = undefined">
      <form class="stack" @submit.prevent="save">
        <label v-if="open === 'new'" class="field"
          >{{ t('Platform')
          }}<select v-model="preset" @change="choose">
            <option v-for="p in presets" :key="p.name">{{ p.name }}</option>
            <option value="">{{ t('Another one') }}</option>
          </select></label
        >
        <label v-if="open !== 'new' || !preset" class="field">{{ t('Name') }}<input v-model="f.name" maxlength="100" /></label>
        <label class="field"
          >{{ t('Server address') }}<input v-model="f.url" required maxlength="500" placeholder="rtmps://…" spellcheck="false" /><small>{{ t('Begins with rtmps:// or rtmp://. The platform shows it next to the stream key.') }}</small></label
        >
        <label class="field"
          >{{ t('Stream key of the platform') }}<input v-model="f.key" type="password" autocomplete="off" :required="open === 'new'" maxlength="500" /><small>{{
            open === 'new' ? t('It is stored encrypted and not shown again.') : t('Empty: it stays as it is. Enter it again when the address changes.')
          }}</small></label
        >
        <p v-if="error" class="note bad" role="alert">{{ error }}</p>
        <div><button class="primary" :disabled="busy">{{ t('Save') }}</button></div>
      </form>
    </Modal>
  </section>
</template>

<style scoped>
.head {
  align-items: flex-start;
}
ul {
  list-style: none;
  margin: 8px 0 0;
  padding: 0;
}
li {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 16px;
  padding: 14px 0;
  border-top: 1px solid var(--line);
}
.what {
  flex: 1 1 16rem;
  min-width: 0;
}
.what small {
  display: block;
  overflow-wrap: anywhere;
}
.what .bad {
  color: var(--bad);
}
.tools {
  gap: 2px;
}
</style>
