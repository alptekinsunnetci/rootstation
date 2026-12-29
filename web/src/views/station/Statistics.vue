<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { get } from '../../api'
import type { Point } from '../../chart'
import LineChart from '../../components/LineChart.vue'
import ReportView from '../../components/ReportView.vue'
import { t } from '../../i18n'
import { isVideo } from '../../station'
import type { Station } from '../../types'
import { usePoll } from '../../ui'

const props = defineProps<{ s: Station }>()
const title = computed(() => (isVideo(props.s) ? t('Viewers over time') : t('Listeners over time')))
const hours = ref(24)
const points = ref<Point[]>()
const step = ref(60)
const { error, refresh } = usePoll(async (signal) => {
  const r = await get<{ step_seconds: number; points: { at: string; listeners: number; peak: number }[] }>(`/stations/${props.s.id}/timeline?hours=${hours.value}`, signal)
  step.value = r.step_seconds
  points.value = r.points.map((p) => ({ time: Date.parse(p.at), value: p.listeners, peak: p.peak }))
}, 60_000)
watch(hours, refresh)
</script>

<template>
  <div class="stack">
    <section class="card">
      <div class="row between">
        <h2>{{ title }}</h2>
        <select v-model="hours" :aria-label="t('Period')">
          <option :value="6">{{ t('{0} hours', 6) }}</option>
          <option :value="24">{{ t('{0} hours', 24) }}</option>
          <option :value="168">{{ t('{0} days', 7) }}</option>
          <option :value="720">{{ t('{0} days', 30) }}</option>
        </select>
      </div>
      <p v-if="error" class="note bad" role="alert">{{ error }}</p>
      <LineChart v-if="points?.length" :points="points" :step="step" :label="title" />
      <p v-else-if="points" class="empty">{{ t('No data yet. Figures appear a few minutes after the station goes on air.') }}</p>
    </section>
    <ReportView :base="`/stations/${s.id}/report`" :video="isVideo(s)" />
  </div>
</template>

<style scoped>
select {
  width: auto;
}
h2 {
  margin: 0;
}
.between {
  margin-bottom: 12px;
}
</style>
