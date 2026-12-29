<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { api, get } from '../../api'
import Icon from '../../components/Icon.vue'
import Modal from '../../components/Modal.vue'
import { bytes, clock, num, when } from '../../format'
import { t } from '../../i18n'
import { recordProblem } from '../../names'
import type { Recording, Station } from '../../types'
import { ask, toast, useAction, usePoll } from '../../ui'

const props = defineProps<{ s: Station }>()
const emit = defineEmits<{ changed: [] }>()
const path = `/stations/${props.s.id}/recordings`
const list = ref<Recording[]>()
const used = ref(0)
const { error, refresh } = usePoll(async (signal) => {
  const r = await get<{ recordings: Recording[]; bytes: number }>(path, signal)
  list.value = r.recordings
  used.value = r.bytes
}, 10_000)

const space = computed(() => (props.s.video?.record_gb ?? 0) * 1e9)
const f = reactive({ record: !!props.s.video?.record, publish: !!props.s.video?.publish, keep_days: props.s.video?.keep_days ?? 0 })
const { busy, error: saveError, run } = useAction()
const save = async () => (await run(() => api('PUT', path, f), t('Saved'))) && emit('changed')

const { busy: acting, error: actError, run: act } = useAction()
const change = async (r: Recording, what: Partial<Recording>) => (await act(() => api('PATCH', `${path}/${r.id}`, what), t('Saved'))) && refresh()
async function remove(r: Recording) {
  if (!(await ask(t('Delete this recording?'), t('It cannot be brought back.'), t('Delete')))) return
  if (await act(() => api('DELETE', `${path}/${r.id}`), t('Recording deleted'))) refresh()
}

const base = computed(() => props.s.connection?.public_url || `http://${props.s.connection?.host || location.hostname}:${props.s.connection?.port}`)
const key = (r: Recording) => (r.public ? '' : `key=${r.link}`)
const address = (r: Recording) => `${base.value}/${props.s.id}/v/${r.id}${r.public ? '' : '?' + key(r)}`
async function copy(r: Recording) {
  try {
    await navigator.clipboard.writeText(address(r))
    toast(t('Address copied'))
  } catch {
    window.prompt(t('Address'), address(r))
  }
}
const open = ref<Recording>()
const title = ref('')
function show(r: Recording) {
  open.value = r
  title.value = r.title
}
async function rename() {
  if (open.value) await change(open.value, { title: title.value })
  open.value = undefined
}
const name = (r: Recording) => r.title || t('Recording')
</script>

<template>
  <div class="split">
    <section class="card">
      <div class="row between head">
        <h2>{{ t('Recordings') }}</h2>
        <span v-if="space" class="muted">{{ t('{0} of {1} used', bytes(used), bytes(space)) }}</span>
      </div>
      <p v-if="error || actError" class="note bad" role="alert">{{ error || actError }}</p>
      <p v-if="s.live?.record_problem" class="note warn">{{ t('Last problem, {0}:', when(s.live.record_problem.at)) }} {{ recordProblem(s.live.record_problem.code) }}</p>
      <p v-if="list && !list.length" class="empty">{{ s.video?.record ? t('The next broadcast appears here.') : t('Nothing has been recorded yet.') }}</p>
      <ul v-else>
        <li v-for="r in list" :key="r.id">
          <button type="button" class="play" :disabled="!r.done" :aria-label="t('Watch')" :title="t('Watch')" @click="show(r)"><Icon name="video" /></button>
          <div class="what">
            <b>{{ name(r) }}</b>
            <small>{{ when(r.began) }} · {{ clock(r.seconds) }} · {{ bytes(r.bytes) }} · {{ r.height }}p</small>
            <span class="row marks">
              <span v-if="!r.done" class="badge live">{{ t('Recording now') }}</span>
              <label class="check"><input type="checkbox" :checked="r.public" :disabled="acting" @change="change(r, { public: !r.public })" />{{ t('On the public page') }}</label>
              <label class="check"><input type="checkbox" :checked="r.keep" :disabled="acting" @change="change(r, { keep: !r.keep })" />{{ t('Keep') }}</label>
            </span>
          </div>
          <div v-if="r.done" class="row tools">
            <button type="button" class="plain square" :aria-label="t('Copy address')" :title="t('Copy address')" @click="copy(r)"><Icon name="copy" /></button>
            <a class="button plain square" :href="`/api/v1${path}/${r.id}/file`" :aria-label="t('Download')" :title="t('Download')"><Icon name="download" /></a>
            <button type="button" class="plain square" :disabled="acting" :aria-label="t('Delete')" :title="t('Delete')" @click="remove(r)"><Icon name="delete" /></button>
          </div>
        </li>
      </ul>
    </section>

    <form class="card stack" @submit.prevent="save">
      <h2>{{ t('Record broadcasts') }}</h2>
      <p v-if="!space" class="note">{{ t('Your administrator has not given this station any space for recordings.') }}</p>
      <label class="check switch"
        ><input v-model="f.record" type="checkbox" :disabled="!space && !f.record" /><span>{{ t('Record') }}<br /><small>{{ t('Every broadcast is kept until you switch this off, also one that is running now.') }}</small></span></label
      >
      <label class="check switch"
        ><input v-model="f.publish" type="checkbox" /><span>{{ t('Show new recordings to everyone') }}<br /><small>{{ t('They appear on the public page. Without this, only those with the address can watch.') }}</small></span></label
      >
      <label class="field"
        >{{ t('Delete after days (0 = when the space is needed)') }}<input v-model.number="f.keep_days" type="number" min="0" max="3650" required />
        <small>{{ t('When the space of {0} GB is used up, the oldest recordings are deleted first. Those marked “Keep” stay.', num(s.video?.record_gb ?? 0)) }}</small></label
      >
      <p v-if="saveError" class="note bad" role="alert">{{ saveError }}</p>
      <div><button class="primary" :disabled="busy">{{ t('Save') }}</button></div>
    </form>

    <Modal v-if="open" :title="name(open)" @close="open = undefined">
      <iframe :src="`${base}/${s.id}/player?v=${open.id}&${key(open)}`" :title="t('Player')" allow="autoplay; fullscreen; picture-in-picture"></iframe>
      <form class="row rename" @submit.prevent="rename">
        <label class="field">{{ t('Title') }}<input v-model="title" maxlength="200" /></label>
        <button class="primary" :disabled="acting">{{ t('Save') }}</button>
      </form>
    </Modal>
  </div>
</template>

<style scoped>
.split {
  display: grid;
  grid-template-columns: minmax(0, 5fr) minmax(0, 3fr);
  gap: 16px;
  align-items: start;
}
.head {
  align-items: baseline;
}
ul {
  list-style: none;
  margin: 0;
  padding: 0;
}
li {
  display: flex;
  align-items: center;
  gap: 14px;
  padding: 12px 0;
  border-top: 1px solid var(--line);
}
li:first-child {
  border: 0;
}
.play {
  flex: none;
  width: 44px;
  height: 44px;
  padding: 0;
  justify-content: center;
}
.what {
  flex: 1;
  min-width: 0;
  display: grid;
  gap: 2px;
}
.what b {
  overflow-wrap: anywhere;
}
.marks {
  gap: 4px 18px;
  font-size: 0.9rem;
}
.tools {
  flex: none;
  flex-wrap: nowrap;
  gap: 2px;
}
.tools a {
  border-color: transparent;
  background: none;
  padding: 0;
  width: 32px;
  justify-content: center;
}
.tools a:hover {
  background: var(--hover);
}
iframe {
  border: 0;
  width: min(72vw, 860px);
  max-width: 100%;
  aspect-ratio: 16 / 9;
  display: block;
  border-radius: 6px;
  background: #000;
}
.rename {
  margin-top: 16px;
  align-items: end;
}
.rename .field {
  flex: 1;
}
@media (max-width: 64rem) {
  .split {
    grid-template-columns: minmax(0, 1fr);
  }
  li {
    flex-wrap: wrap;
  }
  iframe {
    width: 100%;
  }
}
</style>
