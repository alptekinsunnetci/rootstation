<script lang="ts">
export type Part = 'overview' | 'countries' | 'networks' | 'players' | 'days'
</script>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { download, get } from '../api'
import { bytes, day, duration, num, when } from '../format'
import { lang, t } from '../i18n'
import type { Report } from '../types'
import { useAction } from '../ui'
import Breakdown from './Breakdown.vue'
import Countries from './Countries.vue'
import DayBars from './DayBars.vue'
import Icon from './Icon.vue'

// Without a part the whole report is on one page.
const props = defineProps<{ base: string; part?: Part; video?: boolean }>()
const shows = (p: Part) => !props.part || props.part === p

const iso = (d: Date) => `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
const today = new Date()
const date = (months: number, dayOfMonth: number) => iso(new Date(today.getFullYear(), today.getMonth() + months, dayOfMonth))
const back = (n: number): [string, string] => [date(0, today.getDate() - n), iso(today)]
const periods = computed<Record<string, [string, [string, string]?]>>(() => ({
  '7': [t('Last {0} days', 7), back(6)],
  '30': [t('Last {0} days', 30), back(29)],
  '90': [t('Last {0} days', 90), back(89)],
  month: [t('This month'), [date(0, 1), iso(today)]],
  last: [t('Last month'), [date(-1, 1), date(0, 0)]],
  year: [t('This year'), [`${today.getFullYear()}-01-01`, iso(today)]],
  own: [t('Choose dates')],
}))
const period = ref('30')
const from = ref(back(29)[0])
const to = ref(back(29)[1])
const r = ref<Report>()
const { busy, error, run } = useAction()
const load = () => run(async () => (r.value = await get<Report>(`${props.base}?from=${from.value}&to=${to.value}`)))
const file = (f: string) => run(() => download('GET', `${props.base}?from=${from.value}&to=${to.value}&format=${f}&lang=${lang.value}`))
function choose() {
  const dates = periods.value[period.value]![1]
  if (!dates) return
  ;[from.value, to.value] = dates
  load()
}
onMounted(load)
</script>

<template>
  <div class="stack">
    <form class="row card" @submit.prevent="load">
      <label class="field"
        >{{ t('Period') }}
        <select v-model="period" :disabled="busy" @change="choose">
          <option v-for="([text], key) in periods" :key="key" :value="key">{{ text }}</option>
        </select></label
      >
      <template v-if="period === 'own'">
        <label class="field">{{ t('From') }}<input v-model="from" type="date" required :max="to" /></label>
        <label class="field">{{ t('To') }}<input v-model="to" type="date" required :min="from" /></label>
        <button class="primary" :disabled="busy">{{ t('Show') }}</button>
      </template>
      <span class="row end">
        <button type="button" :disabled="busy" @click="file('pdf')"><Icon name="download" />PDF</button>
        <button type="button" :disabled="busy" @click="file('csv')"><Icon name="download" />CSV</button>
      </span>
    </form>
    <p v-if="error" class="note bad" role="alert">{{ error }}</p>
    <template v-if="r">
      <template v-if="shows('overview')">
        <dl class="figures">
          <div><dt>{{ t('Sessions') }}</dt><dd>{{ num(r.total.sessions) }}</dd></div>
          <div><dt>{{ video ? t('Hours watched') : t('Hours listened') }}</dt><dd>{{ num(r.total.seconds / 3600, 1) }}</dd></div>
          <div><dt>{{ t('Average session') }}</dt><dd>{{ duration(r.total.seconds / Math.max(1, r.total.sessions)) }}</dd></div>
          <div><dt>{{ t('Most at once') }}</dt><dd>{{ num(r.peak_listeners) }}<small v-if="r.peak_at">{{ when(r.peak_at) }}</small></dd></div>
          <div><dt>{{ t('Traffic') }}</dt><dd>{{ bytes(r.total.bytes) }}</dd></div>
        </dl>
        <DayBars :r="r" />
        <div v-if="(r.by.station?.length ?? 0) > 1 || (r.by.mount?.length ?? 0) > 1" class="cols">
          <Breakdown v-if="(r.by.station?.length ?? 0) > 1" :title="t('Stations')" :rows="r.by.station!" />
          <Breakdown v-if="(r.by.mount?.length ?? 0) > 1" :title="t('Mounts')" :rows="r.by.mount!" />
        </div>
      </template>
      <Countries v-if="shows('countries')" :base="base" :r="r" />
      <div v-if="shows('networks') || shows('players')" class="cols">
        <Breakdown v-if="shows('networks')" :title="t('Networks')" :rows="r.by.asn ?? []" />
        <Breakdown v-if="shows('players')" :title="t('Players')" :rows="r.by.player ?? []" />
        <Breakdown v-if="shows('players')" :title="t('Devices')" :rows="r.by.device ?? []" />
      </div>
      <section v-if="shows('days')" class="card">
        <h2>{{ t('Days') }}</h2>
        <p v-if="!r.days?.length" class="empty">{{ t('No sessions in this period.') }}</p>
        <div v-else :class="{ days: !part }">
          <table>
            <thead><tr><th>{{ t('Day') }}</th><th class="n">{{ t('Sessions') }}</th><th class="n">{{ t('Hours') }}</th><th class="n">{{ t('Traffic') }}</th></tr></thead>
            <tbody>
              <tr v-for="d in r.days" :key="d.date"><td>{{ day(d.date) }}</td><td class="n">{{ num(d.sessions) }}</td><td class="n">{{ num(d.seconds / 3600, 1) }}</td><td class="n">{{ bytes(d.bytes) }}</td></tr>
            </tbody>
          </table>
        </div>
      </section>
      <small
        >{{ t('A session is counted when it ends. Listeners who are still connected are not included.') }} {{ t('After the retention time, days are kept as totals only and groups with fewer than {0} sessions appear under “Other”.', r.min_group) }}
        {{ t('This product includes GeoLite Data created by MaxMind, available from https://www.maxmind.com.') }}</small
      >
    </template>
  </div>
</template>

<style scoped>
.field input,
.field select {
  width: 11rem;
}
.end {
  margin-left: auto;
}
.days {
  max-height: 24rem;
  overflow-y: auto;
}
</style>
