<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { download, get } from '../api'
import { bytes, countryName, day, duration, num, when } from '../format'
import { lang, t } from '../i18n'
import type { Report } from '../types'
import { useAction } from '../ui'
import Breakdown from './Breakdown.vue'
import Icon from './Icon.vue'

const props = defineProps<{ base: string }>()
const iso = (d: Date) => `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
const back = (n: number) => iso(new Date(Date.now() - n * 864e5))
const from = ref(back(29))
const to = ref(back(0))
const r = ref<Report>()
const { busy, error, run } = useAction()
const load = () => run(async () => (r.value = await get<Report>(`${props.base}?from=${from.value}&to=${to.value}`)))
const file = (f: string) => run(() => download('GET', `${props.base}?from=${from.value}&to=${to.value}&format=${f}&lang=${lang.value}`))
onMounted(load)
</script>

<template>
  <div class="stack">
    <form class="row card" @submit.prevent="load">
      <label class="field">{{ t('From') }}<input v-model="from" type="date" required :max="to" /></label>
      <label class="field">{{ t('To') }}<input v-model="to" type="date" required :min="from" /></label>
      <span class="row end">
        <button class="primary" :disabled="busy">{{ t('Show') }}</button>
        <button type="button" :disabled="busy" @click="file('pdf')"><Icon name="download" />PDF</button>
        <button type="button" :disabled="busy" @click="file('csv')"><Icon name="download" />CSV</button>
      </span>
    </form>
    <p v-if="error" class="note bad" role="alert">{{ error }}</p>
    <template v-if="r">
      <dl class="figures">
        <div><dt>{{ t('Sessions') }}</dt><dd>{{ num(r.total.sessions) }}</dd></div>
        <div><dt>{{ t('Hours listened') }}</dt><dd>{{ num(r.total.seconds / 3600, 1) }}</dd></div>
        <div><dt>{{ t('Average session') }}</dt><dd>{{ duration(r.total.seconds / Math.max(1, r.total.sessions)) }}</dd></div>
        <div><dt>{{ t('Most at once') }}</dt><dd>{{ num(r.peak_listeners) }}<small v-if="r.peak_at">{{ when(r.peak_at) }}</small></dd></div>
        <div><dt>{{ t('Traffic') }}</dt><dd>{{ bytes(r.total.bytes) }}</dd></div>
      </dl>
      <p class="muted">{{ t('A session is counted when it ends. Listeners who are still connected are not included.') }}</p>
      <div class="cols">
        <Breakdown v-if="(r.by.station?.length ?? 0) > 1" :title="t('Stations')" :rows="r.by.station!" />
        <Breakdown v-if="(r.by.mount?.length ?? 0) > 1" :title="t('Mounts')" :rows="r.by.mount!" />
        <Breakdown :title="t('Countries')" :rows="r.by.country ?? []" :name="countryName" />
        <Breakdown :title="t('Cities')" :note="t('Approximate, derived from the IP address.')" :rows="r.by.city ?? []" />
        <Breakdown :title="t('Networks')" :rows="r.by.asn ?? []" />
        <Breakdown :title="t('Players')" :rows="r.by.player ?? []" />
        <Breakdown :title="t('Devices')" :rows="r.by.device ?? []" />
        <section class="card">
          <h2>{{ t('Days') }}</h2>
          <p v-if="!r.days?.length" class="empty">{{ t('No sessions in this period.') }}</p>
          <div v-else class="days">
            <table>
              <thead><tr><th>{{ t('Day') }}</th><th class="n">{{ t('Sessions') }}</th><th class="n">{{ t('Hours') }}</th><th class="n">{{ t('Traffic') }}</th></tr></thead>
              <tbody>
                <tr v-for="d in r.days" :key="d.date"><td>{{ day(d.date) }}</td><td class="n">{{ num(d.sessions) }}</td><td class="n">{{ num(d.seconds / 3600, 1) }}</td><td class="n">{{ bytes(d.bytes) }}</td></tr>
              </tbody>
            </table>
          </div>
        </section>
      </div>
      <small>{{ t('After the retention time, days are kept as totals only and groups with fewer than {0} sessions appear under “Other”.', r.min_group) }} {{ t('This product includes GeoLite Data created by MaxMind, available from https://www.maxmind.com.') }}</small>
    </template>
  </div>
</template>

<style scoped>
.field input {
  width: 10rem;
}
.end {
  align-self: end;
}
.days {
  max-height: 24rem;
  overflow-y: auto;
}
</style>
