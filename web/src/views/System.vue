<script setup lang="ts">
import PageHead from '../components/PageHead.vue'
import { computed, ref } from 'vue'
import { api, get } from '../api'
import { bytes, num, when } from '../format'
import { t } from '../i18n'
import { ask, useAction, usePoll } from '../ui'
import { archiveWarning } from '../names'

interface System {
  version: string
  engine_version?: string
  server_id: string
  engine_error: string | null
  video_installed: boolean
  video_version?: string
  video_error?: string | null
  video_port_error?: string | null
  sync_error: string | null
  stats_enabled: boolean
  stats_error: string | null
  geo_error: string | null
  geo_built?: Record<string, string> | null
  access_backlog_bytes?: number
  stats_backlog_bytes?: number
  events_dropped?: number
  event_write_failures?: number
  archive_warnings: string[]
  engine_update?: { version: string; at: string | null; waiting: boolean } | null
  retention?: { at: string; ok: boolean; detail: string }
  certificates: { domain: string; server: string; not_after?: string; renew_at?: string; last_error?: string }[]
}
const s = ref<System>()
const { error, refresh } = usePoll(async (signal) => (s.value = await get<System>('/system', signal)), 10_000)
const several = computed(() => new Set(s.value?.certificates.map((c) => c.server)).size > 1)
const { busy, error: failed, run } = useAction()
const at = ref('')
async function schedule(v: { at: string | null } | { now: true }) {
  await run(() => api('PUT', '/system/engine-update', v), t('Saved'))
  await refresh()
}
async function now() {
  if (await ask(t('Update the engine now?'), t('All listeners and encoders are disconnected for a few seconds. Most reconnect by themselves.'), t('Update now'))) await schedule({ now: true })
}
// The server sends three numbers after a success and the error text after a failure.
const deletion = computed(() => {
  const r = s.value?.retention
  if (!r?.ok) return r?.detail
  const [days, rows, sessions] = r.detail.split(' ').map((n) => num(Number(n)))
  return t('IP records deleted: {0} days and {1} rows. Sessions turned into totals: {2} days.', days!, rows!, sessions!)
})
const geo = computed(() => Object.entries(s.value?.geo_built ?? {}))
</script>

<template>
  <div class="stack">
    <PageHead :title="t('System')" />
    <p v-if="error" class="note bad" role="alert">{{ error }}</p>
    <template v-if="s">
      <p v-if="s.engine_error" class="note bad">{{ t('Streaming engine not reachable: {0}', s.engine_error) }}</p>
      <p v-if="s.sync_error" class="note bad">{{ t('Settings could not be sent to the engine: {0}', s.sync_error) }}</p>
      <p v-if="s.video_error" class="note bad">{{ t('The video service does not work: {0}', s.video_error) }}</p>
      <p v-if="s.video_port_error" class="note bad">{{ t('Encoders of video cannot connect, because the port could not be opened: {0}', s.video_port_error) }}</p>
      <p v-if="s.stats_error" class="note warn">{{ t('Statistics are waiting on the engine’s disk: {0}', s.stats_error) }}</p>
      <p v-if="s.events_dropped || s.event_write_failures" class="note bad">{{ t('Records were lost because the engine’s disk is full or too slow: {0} not accepted, {1} failed attempts to write.', num(s.events_dropped ?? 0), num(s.event_write_failures ?? 0)) }}</p>
      <p v-for="w in s.archive_warnings" :key="w" class="note warn">{{ archiveWarning(w) }}</p>

      <section v-if="s.engine_update" class="card">
        <h2>{{ t('Engine update') }}</h2>
        <p v-if="!s.engine_update.waiting" class="note warn">{{ t('Version {0} was prepared, but update.sh is no longer running on the server. Start it again.', s.engine_update.version) }}</p>
        <template v-else-if="s.engine_update.at">
          <p>{{ t('Version {0} of the streaming engine starts at this time: {1}', s.engine_update.version, when(s.engine_update.at)) }}</p>
          <button :disabled="busy" @click="schedule({ at: null })">{{ t('Choose another time') }}</button>
        </template>
        <form v-else class="stack" @submit.prevent="schedule({ at: new Date(at).toISOString() })">
          <p>{{ t('Version {0} of the streaming engine is ready. When it starts, all listeners and encoders are disconnected for a few seconds. Choose a quiet time.', s.engine_update.version) }}</p>
          <label class="field">{{ t('Time of the update') }}<input v-model="at" type="datetime-local" required /></label>
          <div class="row">
            <button class="primary" :disabled="busy">{{ t('Save') }}</button>
            <button type="button" :disabled="busy" @click="now">{{ t('Update now') }}</button>
          </div>
        </form>
        <p v-if="failed" class="note bad" role="alert">{{ failed }}</p>
      </section>
      <section class="card">
        <h2>{{ t('Certificates') }}</h2>
        <p v-if="!s.certificates.length" class="empty">{{ t('HTTPS is not in use. Enter your domains under Settings.') }}</p>
        <div v-else class="scroll">
          <table>
            <thead><tr><th>{{ t('Domain') }}</th><th>{{ t('Valid until') }}</th><th>{{ t('Next renewal') }}</th><th>{{ t('Last error') }}</th></tr></thead>
            <tbody>
              <tr v-for="c in s.certificates" :key="c.server + c.domain"><td>{{ c.domain }}<small v-if="several"> · {{ c.server }}</small></td><td>{{ when(c.not_after) }}</td><td>{{ when(c.renew_at) }}</td><td>{{ c.last_error || '–' }}</td></tr>
            </tbody>
          </table>
        </div>
      </section>
      <section class="card scroll">
        <h2>{{ t('Services') }}</h2>
        <table>
          <tbody>
            <tr><th>{{ t('Version') }}</th><td>{{ s.version || '–' }} ({{ s.server_id }})<small v-if="s.engine_version && s.engine_version !== s.version"> · {{ t('streaming engine: {0}', s.engine_version) }}</small></td></tr>
            <tr v-if="s.video_installed"><th>{{ t('Video') }}</th><td><span class="badge" :class="s.video_error ? 'bad' : 'good'">{{ s.video_error ? t('Not reachable') : t('Working') }}</span><small v-if="s.video_version && s.video_version !== s.version"> · {{ s.video_version }}</small></td></tr>
            <tr><th>{{ t('Statistics') }}</th><td><span class="badge" :class="{ good: s.stats_enabled && !s.stats_error, warn: s.stats_error }">{{ !s.stats_enabled ? t('Off') : s.stats_error ? t('Waiting') : t('Working') }}</span><small v-if="s.stats_backlog_bytes !== undefined"> · {{ t('{0} on the engine’s disk', bytes(s.stats_backlog_bytes + (s.access_backlog_bytes ?? 0))) }}</small></td></tr>
            <tr>
              <th>{{ t('Last automatic deletion') }}</th>
              <td><template v-if="s.retention">{{ when(s.retention.at) }}: {{ s.retention.ok ? t('successful') : t('failed') }}<br /><small>{{ deletion }}</small></template><template v-else>{{ t('Not run yet') }}</template></td>
            </tr>
            <tr>
              <th>{{ t('Country and city') }}</th>
              <td>
                <div v-for="[k, v] in geo" :key="k">{{ k }}: {{ when(v) }}</div>
                <div v-if="!geo.length">{{ t('No database. Enter your MaxMind key under Settings.') }}</div>
                <div v-if="s.geo_error" class="error">{{ s.geo_error }}</div>
                <small>{{ t('This product includes GeoLite Data created by MaxMind, available from https://www.maxmind.com.') }}</small>
              </td>
            </tr>
          </tbody>
        </table>
      </section>
    </template>
  </div>
</template>

<style scoped>
input {
  max-width: 20rem;
}
.card th {
  padding-right: 1.5rem;
}
.error {
  color: var(--bad);
}
</style>
