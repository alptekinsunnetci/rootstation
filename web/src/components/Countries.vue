<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { get, isAdmin } from '../api'
import { countryName, num } from '../format'
import { t } from '../i18n'
import { groupName } from '../names'
import type { Group, Report } from '../types'
import { usePoll } from '../ui'
import Breakdown from './Breakdown.vue'
import WorldMap from './WorldMap.vue'

// The map with the countries and cities beside it, for a period or for this moment.
const props = defineProps<{ base: string; r: Report }>()
type Measure = 'now' | 'sessions' | 'hours'
const measure = ref<Measure>('sessions')
const measures = computed<[Measure, string][]>(() => [
  ['sessions', t('Sessions')],
  ['hours', t('Hours listened')],
  ['now', t('Listening now')],
])

interface Now {
  listeners: number
  countries: { value: string; listeners: number }[]
  cities: { value: string; listeners: number }[]
}
const now = ref<Now>()
const { error, refresh } = usePoll(async (signal) => {
  if (measure.value === 'now') now.value = await get<Now>(`${props.base}/now`, signal)
}, 15_000)
watch(measure, refresh)

const live = computed(() => measure.value === 'now')
const groups = (l?: { value: string; listeners: number }[]): Group[] => (l ?? []).map((x) => ({ value: x.value, sessions: x.listeners, seconds: 0, bytes: 0 }))
const countries = computed(() => (live.value ? groups(now.value?.countries) : (props.r.by.country ?? [])))
const cities = computed(() => (live.value ? groups(now.value?.cities) : (props.r.by.city ?? [])))
const places = computed(() => countries.value.filter((g) => /^[A-Z]{2}$/.test(g.value)))
const elsewhere = computed(() => countries.value.filter((g) => !/^[A-Z]{2}$/.test(g.value)))
const total = computed(() => Math.max(1, countries.value.reduce((n, g) => n + g.sessions, 0)))
const values = computed(() => Object.fromEntries(places.value.map((g) => [g.value, measure.value === 'hours' ? g.seconds / 3600 : g.sessions])))
function describe(code: string) {
  const g = places.value.find((x) => x.value === code)!
  const share = `${num((100 * g.sessions) / total.value, 1)}%`
  if (live.value) return `${t('{0} listeners', num(g.sessions))} · ${share}`
  return `${t('{0} sessions', num(g.sessions))} · ${share} · ${t('{0} hours', num(g.seconds / 3600, 1))}`
}

const picked = ref('')
watch(places, (l) => l.some((g) => g.value === picked.value) || (picked.value = ''))
const pick = (code: string) => (picked.value = code === picked.value ? '' : code)
const cityRows = computed(() => (picked.value ? cities.value.filter((g) => g.value.endsWith(`, ${picked.value}`)) : cities.value))
</script>

<template>
  <div class="stack">
    <section class="card">
      <div class="row between head">
        <h2>{{ t('Listeners by country') }}</h2>
        <div class="row" role="group" :aria-label="t('Colour by')">
          <button v-for="[key, text] in measures" :key="key" type="button" :class="{ primary: measure === key }" :aria-pressed="measure === key" @click="measure = key">{{ text }}</button>
        </div>
      </div>
      <p v-if="live && error" class="note bad" role="alert">{{ error }}</p>
      <WorldMap :values="values" :describe="describe" :label="t('Map of the world, coloured by listeners. The numbers are in the table below.')" :whole="measure !== 'hours'" :selected="picked" @select="picked = $event" />
      <p v-if="elsewhere.length" class="muted off">
        {{ t('Not on the map:') }} {{ elsewhere.map((g) => `${g.value ? groupName(g.value) : t('unknown country')} ${num(g.sessions)}`).join(', ') }}.
        <template v-if="!live && elsewhere.some((g) => g.value)">{{ t('“Other” are countries with fewer than {0} sessions.', r.min_group) }}</template>
        <template v-if="!places.length && isAdmin()"> {{ t('Countries need the MaxMind account in the settings and are known only for listeners who came after that.') }} <RouterLink to="/settings">{{ t('Settings') }}</RouterLink></template>
      </p>
    </section>
    <div class="cols">
      <Breakdown :title="t('Countries')" :rows="countries" :name="countryName" :now="live" :can-pick="(v) => /^[A-Z]{2}$/.test(v)" :picked="picked" @pick="pick" />
      <Breakdown :key="picked" :title="picked ? t('Cities in {0}', countryName(picked)) : t('Cities')" :note="t('Approximate, derived from the IP address.')" :rows="cityRows" :now="live">
        <button v-if="picked" type="button" class="plain" @click="picked = ''">{{ t('All countries') }}</button>
      </Breakdown>
    </div>
  </div>
</template>

<style scoped>
.head {
  margin-bottom: 12px;
}
h2 {
  margin: 0;
}
.off {
  margin: 12px 0 0;
  max-width: none;
}
</style>
