<script setup lang="ts">
import PageHead from '../components/PageHead.vue'
import { onMounted, reactive, ref } from 'vue'
import { api, download, get } from '../api'
import { bytes, num, when } from '../format'
import { t } from '../i18n'
import { ask, useAction } from '../ui'

interface Row {
  service: string
  src_ip: string
  src_port: number
  start: string
  end: string
  bytes_sent: number
  account: string
  method: string
  url: string
  status: number
  reason: string
}
interface Block {
  id: number
  prefix: string
  reason: string
  expires_at: string
}

const q = reactive({ ip: '', from: '', to: '' })
const rows = ref<Row[]>()
const truncated = ref(false)
// Saving and deleting apply to what was searched, whatever is in the form by now.
const found = reactive({ params: '', ip: '', from: '', to: '' })
const { busy, error, run } = useAction()
const params = () => {
  const p = new URLSearchParams({ ip: q.ip })
  if (q.from) p.set('from', new Date(q.from).toISOString())
  if (q.to) p.set('to', new Date(q.to).toISOString())
  return p
}
const search = () =>
  run(async () => {
    const p = params()
    if (!q.to) p.set('to', new Date().toISOString())
    Object.assign(found, { params: String(p), ip: q.ip, from: q.from, to: p.get('to') })
    rows.value = undefined
    const r = await get<{ records: Row[]; truncated: boolean }>(`/access-log?${p}`)
    truncated.value = r.truncated
    rows.value = r.records
  })
const save = () => run(() => download('GET', `/access-log?${found.params}&format=json`))
async function erase() {
  if (!(await ask(t('Delete these records?'), t('All records of {0} from {1} until {2} are deleted from the access log, also those not shown here. The 5651 archive is not changed; it must be kept until its legal period ends.', found.ip, found.from ? when(found.from) : t('the beginning'), when(found.to)), t('Delete records')))) return
  if (await run(() => api('DELETE', `/access-log?${found.params}`), t('Records deleted'))) rows.value = []
}

const blocks = ref<Block[]>([])
const b = reactive({ prefix: '', reason: '', hours: 24 })
const { busy: bBusy, error: bError, run: bRun } = useAction()
const load = async () => (blocks.value = await get<Block[]>('/blocks'))
onMounted(() => bRun(load))
const block = () =>
  bRun(async () => {
    await api('POST', '/blocks', b)
    Object.assign(b, { prefix: '', reason: '' })
    await load()
  }, t('Address blocked'))
const unblock = (x: Block) =>
  bRun(async () => {
    await api('DELETE', `/blocks/${x.id}`)
    await load()
  }, t('Block removed'))
</script>

<template>
  <div class="stack">
    <PageHead :title="t('Addresses and blocks')" />
    <section class="card stack">
      <div>
        <h2>{{ t('Blocked addresses') }}</h2>
        <p class="muted">{{ t('Blocked addresses can neither listen nor broadcast. Every block ends by itself.') }}</p>
      </div>
      <form class="row tools" @submit.prevent="block">
        <label class="field">{{ t('Address or range') }}<input v-model="b.prefix" required placeholder="203.0.113.7" spellcheck="false" /></label>
        <label class="field grow">{{ t('Reason') }}<input v-model="b.reason" required maxlength="300" /></label>
        <label class="field"
          >{{ t('Duration') }}
          <select v-model="b.hours">
            <option :value="1">{{ t('1 hour') }}</option>
            <option :value="24">{{ t('1 day') }}</option>
            <option :value="168">{{ t('{0} days', 7) }}</option>
            <option :value="720">{{ t('{0} days', 30) }}</option>
            <option :value="8760">{{ t('1 year') }}</option>
          </select></label
        >
        <button class="end" :disabled="bBusy">{{ t('Block') }}</button>
      </form>
      <p v-if="bError" class="note bad" role="alert">{{ bError }}</p>
      <table v-if="blocks.length">
        <thead><tr><th>{{ t('Address') }}</th><th>{{ t('Reason') }}</th><th>{{ t('Until') }}</th><th></th></tr></thead>
        <tbody>
          <tr v-for="x in blocks" :key="x.id">
            <td><code>{{ x.prefix }}</code></td><td>{{ x.reason }}</td><td>{{ when(x.expires_at) }}</td>
            <td class="actions"><button class="plain" :disabled="bBusy" @click="unblock(x)">{{ t('Unblock') }}</button></td>
          </tr>
        </tbody>
      </table>
    </section>

    <section class="card stack">
      <div>
        <h2>{{ t('Access log') }}</h2>
        <p class="muted">{{ t('For abuse reports and for requests by the person concerned. Every search is written to the activity log. Records are deleted automatically after the time set under Settings.') }}</p>
      </div>
      <form class="row tools" @submit.prevent="search">
        <label class="field">{{ t('Address or range') }}<input v-model="q.ip" required placeholder="203.0.113.0/24" spellcheck="false" /></label>
        <label class="field">{{ t('From') }}<input v-model="q.from" type="datetime-local" /></label>
        <label class="field">{{ t('To') }}<input v-model="q.to" type="datetime-local" /></label>
        <button class="end" :disabled="busy">{{ t('Search') }}</button>
      </form>
      <p v-if="error" class="note bad" role="alert">{{ error }}</p>
      <template v-if="rows">
        <p v-if="!rows.length" class="empty">{{ t('No records for this address and period.') }}</p>
        <template v-else>
          <div class="row">
            <span>{{ t('{0} records', num(rows.length)) }}: <code>{{ found.ip }}</code></span>
            <button :disabled="busy" @click="save">{{ t('Save as file') }}</button>
            <button class="danger" :disabled="busy" @click="erase">{{ t('Delete records') }}</button>
          </div>
          <p v-if="truncated" class="note warn">{{ t('There are more. Only the {0} newest are listed and saved; choose a shorter period to get all of them.', num(rows.length)) }}</p>
          <div class="scroll">
            <table>
              <thead><tr><th>{{ t('Address') }}</th><th>{{ t('Service') }}</th><th>{{ t('Start') }}</th><th>{{ t('End') }}</th><th>{{ t('Request') }}</th><th class="n">{{ t('Result') }}</th><th class="n">{{ t('Data') }}</th></tr></thead>
              <tbody>
                <tr v-for="(r, i) in rows.slice(0, 500)" :key="i">
                  <td><code>{{ r.src_ip }}:{{ r.src_port }}</code></td><td>{{ r.service }}<br v-if="r.account" /><small>{{ r.account }}</small></td>
                  <td>{{ when(r.start, 'medium') }}</td><td>{{ when(r.end, 'medium') }}</td><td><code>{{ r.method }} {{ r.url }}</code></td><td class="n">{{ r.status }}</td><td class="n">{{ bytes(r.bytes_sent) }}</td>
                </tr>
              </tbody>
            </table>
          </div>
          <p v-if="rows.length > 500" class="muted">{{ t('The {0} newest are shown.', 500) }}</p>
        </template>
      </template>
    </section>
  </div>
</template>

<style scoped>
.field input,
.field select {
  width: 13rem;
}
.grow {
  flex: 1 1 13rem;
}
.grow input {
  width: 100%;
}
.tools {
  gap: 12px;
}
.end {
  align-self: end;
}
</style>
