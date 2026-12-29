<script setup lang="ts">
import PageHead from '../components/PageHead.vue'
import { onMounted, reactive, ref } from 'vue'
import { api, download, get, session } from '../api'
import { bytes, num, when } from '../format'
import { t } from '../i18n'
import { explain } from '../messages'
import { ask, useAction, usePoll } from '../ui'
import { archiveWarning } from '../names'

interface Law {
  enabled: boolean
  retention_days: number
  per_request_hls: boolean
  tsa_url: string
  tsa_user: string
  tsa_password: string
}
interface Status {
  enabled: boolean
  last_read?: string
  engine_error?: string
  write_error?: string
  stamp_error?: string
  stamp_retry?: string
  clock_offset_seconds: number
  clock_checked?: string
  open_day?: string
  open_records: number
  files: { file: string; closed: string; records: number; sha256: string; size: number; stamped: boolean }[]
  warnings: string[]
}
interface Result {
  file: string
  records: number
  open?: boolean
  unstamped?: boolean
  late?: boolean
  stamp?: { time: string; signer: string; trusted: boolean }
  problems?: string[]
}

const law = reactive<Law>({ enabled: false, retention_days: 365, per_request_hls: false, tsa_url: '', tsa_user: '', tsa_password: '' })
const loaded = ref(false)
const reason = ref('')
const { busy, error, run } = useAction()
onMounted(() =>
  run(async () => {
    Object.assign(law, (await get<{ law5651: Law }>('/settings')).law5651)
    loaded.value = true
  }),
)
const st = ref<Status>()
const { error: stError, refresh } = usePoll(async (signal) => (st.value = await get<Status>('/archive', signal)), 15_000)
async function save() {
  if (await run(() => api('PUT', '/settings/law5651', { value: law, reason: reason.value }), t('Saved'))) {
    reason.value = ''
    setTimeout(refresh, 1500)
  }
}

const results = ref<Result[]>()
const { busy: vBusy, error: vError, run: vRun } = useAction()
const verify = () => vRun(async () => (results.value = await api<Result[]>('POST', '/archive/verify')))

const count = (f: (r: Result) => unknown) => (results.value ?? []).filter(f).length
const proof = () => ({
  none: count((r) => r.unstamped),
  late: count((r) => r.late && r.stamp?.trusted),
  unknown: count((r) => r.stamp && !r.stamp.trusted),
})

const x = reactive({ from: '', to: '', ip: '', reason: '', code: '' })
const exported = ref<number>()
const { busy: xBusy, error: xError, run: xRun } = useAction()
async function exportRecords() {
  const declined = !x.ip && !(await ask(t('Export the records of all visitors?'), t('No address is given. Hand out only what the request asks for.'), t('Export all')))
  if (declined) return
  exported.value = undefined
  await xRun(async () => {
    const r = await download('POST', '/archive/export', { ...x, from: new Date(x.from).toISOString(), to: new Date(x.to).toISOString() })
    exported.value = Number(r.headers.get('X-Records') ?? 0)
    refresh()
  })
  x.code = ''
}
</script>

<template>
  <div class="stack">
    <PageHead :title="t('5651 records')" />
    <p class="note">{{ t('For hosting providers in Turkey. Choose the retention time and the timestamp provider before you go live.') }}</p>
    <template v-if="st && law.enabled">
      <p v-for="w in st.warnings" :key="w" class="note warn">{{ archiveWarning(w) }}<template v-if="w === 'timestamp_failed'"> ({{ st.stamp_error }})</template></p>
    </template>
    <p v-if="stError && law.enabled" class="note bad" role="alert">{{ stError }}</p>

    <div class="cols">
      <form v-if="loaded" class="card stack" @submit.prevent="save">
        <h2>{{ t('Settings') }}</h2>
        <label class="check switch"><input v-model="law.enabled" type="checkbox" />{{ t('I provide hosting services in Turkey') }}</label>
        <label class="field">{{ t('Keep records for (days)') }}<input v-model.number="law.retention_days" type="number" min="365" max="730" required /><small>{{ t('At least 1 year, at most 2 years.') }}</small></label>
        <label class="check switch"
          ><input v-model="law.per_request_hls" type="checkbox" /><span
            >{{ t('Record every HLS request') }}<br /><small>{{ t('Otherwise one record per listening session. 10,000 HLS listeners make about 288 million requests a day.') }}</small></span
          ></label
        >
        <label class="field">{{ t('Timestamp service (RFC 3161)') }}<input v-model="law.tsa_url" type="url" placeholder="https://" /></label>
        <label class="field">{{ t('User name') }}<input v-model="law.tsa_user" autocomplete="off" /></label>
        <label class="field">{{ t('Password') }}<input v-model="law.tsa_password" type="password" autocomplete="new-password" /></label>
        <label class="field">{{ t('Reason for the change') }}<input v-model="reason" minlength="5" maxlength="500" /><small>{{ t('Needed when you switch the archive on or off or change the duration.') }}</small></label>
        <p v-if="error" class="note bad" role="alert">{{ error }}</p>
        <div><button class="primary" :disabled="busy">{{ t('Save') }}</button></div>
      </form>

      <form v-if="st" class="card stack" @submit.prevent="exportRecords">
        <h2>{{ t('Answer an official request') }}</h2>
        <p class="muted">{{ t('Creates a package with the matching records, their checksums and timestamps. Records of other visitors are not included.') }}</p>
        <p v-if="!session.user?.totp_enabled" class="note warn">
          {{ t('This needs two-factor sign-in.') }} <RouterLink to="/account/two-factor">{{ t('Turn it on') }}</RouterLink>
        </p>
        <template v-else>
          <label class="field">{{ t('From') }}<input v-model="x.from" type="datetime-local" required /></label>
          <label class="field">{{ t('To') }}<input v-model="x.to" type="datetime-local" required /></label>
          <label class="field">{{ t('Address or range') }}<input v-model="x.ip" placeholder="203.0.113.7" spellcheck="false" /></label>
          <label class="field">{{ t('Reason') }}<input v-model="x.reason" required minlength="5" maxlength="500" :placeholder="t('Authority and reference number')" /></label>
          <label class="field">{{ t('Code from your authenticator app') }}<input v-model="x.code" required autocomplete="one-time-code" inputmode="numeric" /></label>
          <p v-if="xError" class="note bad" role="alert">{{ xError }}</p>
          <p v-if="exported" class="note" role="status">{{ t('Package saved with {0} records.', num(exported)) }}</p>
          <p v-else-if="exported === 0" class="note warn" role="status">{{ t('The package contains no records. Check the address and the period.') }}</p>
          <div><button class="primary" :disabled="xBusy">{{ xBusy ? t('Working…') : t('Create package') }}</button></div>
        </template>
      </form>
    </div>

    <section v-if="st" class="card">
      <div class="row between">
        <h2>{{ t('Files') }}</h2>
        <button :disabled="vBusy" @click="verify">{{ vBusy ? t('Working…') : t('Check all files') }}</button>
      </div>
      <p v-if="vError" class="note bad" role="alert">{{ vError }}</p>
      <template v-if="results">
        <div v-if="results.every((r) => !r.problems?.length)" class="note" :class="{ warn: proof().none || proof().late || proof().unknown }">
          {{ t('{0} files checked, no change was found.', num(results.length)) }}
          <div v-if="proof().none">{{ t('{0} without a timestamp: nothing outside this server proves their date.', num(proof().none)) }}</div>
          <div v-if="proof().late">{{ t('{0} stamped long after they were closed: the timestamp proves only that they existed by then.', num(proof().late)) }}</div>
          <div v-if="proof().unknown">{{ t('{0} with a timestamp whose provider is not known here. Add its root certificate to deploy/tsa-ca.pem.', num(proof().unknown)) }}</div>
        </div>
        <div v-else class="note bad">
          <div v-for="r in results.filter((r) => r.problems?.length)" :key="r.file">
            <strong>{{ r.file }}</strong>: {{ r.problems!.map(explain).join('; ') }}
          </div>
        </div>
      </template>
      <p v-if="st.open_day">{{ t('Today’s file has {0} records and is closed at midnight.', num(st.open_records)) }}</p>
      <div class="scroll">
        <table v-if="st.files.length">
          <thead><tr><th>{{ t('File') }}</th><th>{{ t('Closed') }}</th><th class="n">{{ t('Records') }}</th><th class="n">{{ t('Size') }}</th><th>{{ t('Timestamp') }}</th><th>SHA-256</th></tr></thead>
          <tbody>
            <tr v-for="f in st.files.slice(0, 60)" :key="f.file">
              <td>{{ f.file }}</td><td>{{ when(f.closed) }}</td><td class="n">{{ num(f.records) }}</td><td class="n">{{ bytes(f.size) }}</td><td>{{ f.stamped ? t('Yes') : t('Waiting') }}</td><td><code :title="f.sha256">{{ f.sha256.slice(0, 16) }}…</code></td>
            </tr>
          </tbody>
        </table>
        <p v-else class="empty">{{ t('No closed file yet.') }}</p>
      </div>
    </section>
  </div>
</template>
