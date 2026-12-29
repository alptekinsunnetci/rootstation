<script setup lang="ts">
import Icon from '../components/Icon.vue'
import PageHead from '../components/PageHead.vue'
import { computed, reactive, ref } from 'vue'
import { api, ApiError, get } from '../api'
import Modal from '../components/Modal.vue'
import { bytes, num, since } from '../format'
import { t } from '../i18n'
import { ask, useAction, usePoll } from '../ui'

interface Server {
  id: string
  name: string
  edge: boolean
  address: string
  public_url: string
  max_listeners: number
  paused: boolean
  main_serves: boolean
  online: boolean
  error?: string
  version?: string
  started?: string
  listeners: number
  viewers: number
  memory_bytes: number
  backlog_bytes: number
  origin_error?: string
}

const list = ref<Server[]>()
const { error: loadError, refresh } = usePoll(async (signal) => (list.value = await get<Server[]>('/servers', signal)), 5_000)
const { busy, error, run } = useAction()
const main = computed(() => list.value?.find((s) => !s.edge))

const editing = ref<Server | 'new' | null>(null)
const f = reactive({ code: '', name: '', address: '', public_url: '', max_listeners: 0, paused: false, main_serves: false })
function edit(s: Server | 'new') {
  error.value = ''
  Object.assign(f, { code: '', name: '', address: '', public_url: 'https://', max_listeners: 0, paused: false, main_serves: false }, s === 'new' ? {} : s)
  editing.value = s
}
async function save() {
  const s = editing.value
  if (!s) return
  const { code, name, address, public_url, main_serves, paused } = f
  const max_listeners = f.max_listeners || 0
  const ok = await run(async () => {
    if (s === 'new') await api('POST', '/servers', { code: code.trim(), name, public_url, max_listeners })
    else if (s.edge) await api('PUT', `/servers/${s.id}`, { name, public_url, max_listeners, paused })
    else await api('PUT', '/servers/main', { name, address, main_serves })
  }, t('Saved'))
  if (ok) editing.value = null
  refresh()
}
async function pause(s: Server) {
  await run(() => api('PUT', `/servers/${s.id}`, { name: s.name, public_url: s.public_url, max_listeners: s.max_listeners, paused: !s.paused }), t('Saved'))
  refresh()
}
async function remove(s: Server) {
  if (!(await ask(t('Remove {0}?', s.name || s.id), t('Listeners who are still on it move to another server. The software on that server keeps running until you stop it there.'), t('Remove server')))) return
  let left = ''
  await run(async () => {
    try {
      await api('DELETE', `/servers/${s.id}`)
    } catch (e) {
      if (!(e instanceof ApiError) || !['not_drained', 'not_collected'].includes(e.code)) throw e
      left = e.code
    }
  })
  const why =
    left === 'not_collected'
      ? t('Its last statistics or 5651 records could not be collected yet. If you remove it now, they are lost. Try again in a few minutes; under System you see whether everything works.')
      : t('It still has listeners or does not answer. The newest statistics and 5651 records on it may be lost. To avoid this, pause it and wait until its listeners have left.')
  if (left && (await ask(t('Remove {0} now?', s.name || s.id), why, t('Remove anyway'))))
    await run(() => api('DELETE', `/servers/${s.id}?force=1`))
  refresh()
}
function state(s: Server): [string, string] {
  if (!s.online) return ['bad', t('Not reachable')]
  if (s.origin_error) return ['bad', t('No connection to the main server')]
  if (s.paused) return ['', t('Paused')]
  return ['good', t('Working')]
}
</script>

<template>
  <div class="stack">
    <PageHead :title="t('Servers')">
      <button class="primary" :disabled="!list" @click="edit('new')"><Icon name="add" />{{ t('Add server') }}</button>
    </PageHead>
    <p v-if="loadError || (error && !editing)" class="note bad" role="alert">{{ loadError || error }}</p>
    <p class="muted">{{ t('Encoders connect to the main server. Listeners are spread over the servers added here; when one fails they move to another.') }}</p>
    <section v-if="list" class="card scroll">
      <table class="fold">
        <thead>
          <tr><th>{{ t('Server') }}</th><th>{{ t('Status') }}</th><th class="n">{{ t('Listeners') }}</th><th class="n">{{ t('Memory') }}</th><th class="n">{{ t('Running for') }}</th><th></th></tr>
        </thead>
        <tbody>
          <tr v-for="s in list" :key="s.id">
            <td>
              {{ s.name || s.id }}<br /><small>{{ s.edge ? s.public_url : t('Main server') }}</small>
            </td>
            <td :data-l="t('Status')">
              <span class="badge" :class="state(s)[0]">{{ state(s)[1] }}</span>
              <template v-if="s.error || s.origin_error"><br /><small class="why">{{ s.error || s.origin_error }}</small></template>
              <template v-if="main && s.version && main.version && s.version !== main.version"><br /><small>{{ t('Different version: {0}', s.version) }}</small></template>
            </td>
            <td class="n" :data-l="t('Listeners')">{{ s.online ? num(s.listeners) : '–' }}<small v-if="s.max_listeners"> / {{ num(s.max_listeners) }}</small><template v-if="s.online && s.viewers"><br /><small>{{ t('+ {0} viewers', num(s.viewers)) }}</small></template></td>
            <td class="n" :data-l="t('Memory')">{{ s.online ? bytes(s.memory_bytes) : '–' }}</td>
            <td class="n" :data-l="t('Running for')">{{ s.online && s.started ? since(s.started) : '–' }}</td>
            <td class="actions">
              <button class="plain" @click="edit(s)">{{ t('Edit') }}</button>
              <template v-if="s.edge">
                <button class="plain" :disabled="busy" @click="pause(s)">{{ s.paused ? t('Resume') : t('Pause') }}</button>
                <button class="plain danger" :disabled="busy" @click="remove(s)">{{ t('Remove') }}</button>
              </template>
            </td>
          </tr>
        </tbody>
      </table>
    </section>

    <Modal v-if="editing" :title="editing === 'new' ? t('Add server') : t('Edit server')" @close="editing = null">
      <form class="stack" @submit.prevent="save">
        <template v-if="editing === 'new'">
          <p>{{ t('On the new server, unpack the same version and run:') }} <code>./install.sh edge</code></p>
          <label class="field">{{ t('Join code') }}<textarea v-model="f.code" rows="4" required autocomplete="off" spellcheck="false" placeholder="rsbs1.…"></textarea><small>{{ t('The installer shows it at the end. It contains a password: do not send it to anyone.') }}</small></label>
        </template>
        <label class="field">{{ t('Name') }}<input v-model="f.name" maxlength="100" autocomplete="off" /></label>
        <template v-if="editing === 'new' || editing.edge">
          <label class="field">{{ t('Public address') }}<input v-model="f.public_url" type="url" required placeholder="https://edge1.example.com" /><small>{{ t('Listeners are sent here. The domain must already point to that server; it gets its own certificate.') }}</small></label>
          <label class="field">{{ t('Most listeners and viewers') }}<input v-model.number="f.max_listeners" type="number" min="0" max="1000000" /><small>{{ t('0 means no limit.') }}</small></label>
          <label v-if="editing !== 'new'" class="check"><input v-model="f.paused" type="checkbox" />{{ t('Paused: gets no new listeners') }}</label>
        </template>
        <template v-else>
          <label class="field">{{ t('Address for the other servers') }}<input v-model="f.address" placeholder="yayin.example.com:8444" /><small>{{ t('Host and port. The firewall must let the other servers in on this port.') }}</small></label>
          <label class="check"><input v-model="f.main_serves" type="checkbox" />{{ t('The main server also takes listeners') }}</label>
          <small>{{ t('When switched off, it serves listeners only if no other server works.') }}</small>
        </template>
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
.why {
  overflow-wrap: anywhere;
}
textarea {
  font-family: ui-monospace, Consolas, monospace;
}
</style>
