<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, useTemplateRef } from 'vue'
import { niceMax } from '../chart'
import { num } from '../format'
import { lang, t } from '../i18n'
import type { Report } from '../types'

// Sessions per day; long periods are shown per month.
const props = defineProps<{ r: Report }>()
const box = useTemplateRef<HTMLDivElement>('box')
const width = ref(600)
const height = 220
const pad = { l: 44, r: 8, t: 10, b: 26 }
let ro: ResizeObserver
onMounted(() => {
  ro = new ResizeObserver(([e]) => (width.value = Math.max(240, e!.contentRect.width)))
  ro.observe(box.value!)
})
onUnmounted(() => ro.disconnect())

interface Bar {
  key: string
  sessions: number
  seconds: number
}
const utc = (s: string) => new Date(s + 'T00:00:00Z')
const monthly = computed(() => (utc(props.r.to).getTime() - utc(props.r.from).getTime()) / 864e5 > 92)
const bars = computed(() => {
  const all = new Map<string, Bar>()
  const key = (d: string) => (monthly.value ? d.slice(0, 7) : d)
  for (let d = utc(props.r.from); d <= utc(props.r.to); d = new Date(d.getTime() + 864e5)) {
    const k = key(d.toISOString().slice(0, 10))
    if (!all.has(k)) all.set(k, { key: k, sessions: 0, seconds: 0 })
  }
  for (const d of props.r.days ?? []) {
    const b = all.get(key(d.date))
    if (b) [b.sessions, b.seconds] = [b.sessions + d.sessions, b.seconds + d.seconds]
  }
  return [...all.values()]
})
const max = computed(() => niceMax(Math.max(1, ...bars.value.map((b) => b.sessions))))
const step = computed(() => (width.value - pad.l - pad.r) / Math.max(1, bars.value.length))
const thick = computed(() => Math.max(1, Math.min(28, step.value - 2)))
const x = (i: number) => pad.l + step.value * (i + 0.5)
const y = (v: number) => pad.t + (1 - v / max.value) * (height - pad.t - pad.b)
const shape = (b: Bar, i: number) => {
  const [l, top, w, bottom] = [x(i) - thick.value / 2, y(b.sessions), thick.value, y(0)]
  const r = Math.min(4, w / 2, bottom - top)
  return `M${l},${bottom}V${top + r}q0,${-r} ${r},${-r}H${l + w - r}q${r},0 ${r},${r}V${bottom}Z`
}
const text = (key: string, long = false) =>
  new Intl.DateTimeFormat(lang.value, monthly.value ? { month: long ? 'long' : 'short', year: 'numeric', timeZone: 'UTC' } : long ? { dateStyle: 'full', timeZone: 'UTC' } : { day: 'numeric', month: 'short', timeZone: 'UTC' }).format(
    utc(monthly.value ? key + '-01' : key),
  )
const every = computed(() => Math.max(1, Math.ceil(bars.value.length / Math.max(1, Math.floor(width.value / 90)))))
const yTicks = computed(() => (max.value % 2 === 0 ? [0, max.value / 2, max.value] : [0, max.value]))

const at = ref(-1)
const hover = computed(() => bars.value[at.value])
function move(e: PointerEvent) {
  const i = Math.floor((e.clientX - box.value!.getBoundingClientRect().left - pad.l) / step.value)
  at.value = Math.min(bars.value.length - 1, Math.max(0, i))
}
function key(e: KeyboardEvent) {
  const d = { ArrowLeft: -1, ArrowRight: 1 }[e.key]
  if (!d) return
  e.preventDefault()
  at.value = Math.min(bars.value.length - 1, Math.max(0, (at.value < 0 ? bars.value.length : at.value) + d))
}
</script>

<template>
  <section class="card">
    <h2>{{ monthly ? t('Sessions per month') : t('Sessions per day') }}</h2>
    <div ref="box" class="chart" tabindex="0" role="group" :aria-label="monthly ? t('Sessions per month') : t('Sessions per day')" @pointermove="move" @pointerleave="at = -1" @blur="at = -1" @keydown="key">
      <svg :width="width" :height="height" aria-hidden="true">
        <g v-for="v in yTicks" :key="v">
          <line :x1="pad.l" :x2="width - pad.r" :y1="y(v)" :y2="y(v)" class="grid" />
          <text :x="pad.l - 8" :y="y(v) + 4" text-anchor="end">{{ num(v) }}</text>
        </g>
        <template v-for="(b, i) in bars" :key="b.key">
          <path v-if="b.sessions" :d="shape(b, i)" :class="{ off: at >= 0 && at !== i }" />
          <text v-if="i % every === Math.floor(every / 2)" :x="x(i)" :y="height - 6" text-anchor="middle">{{ text(b.key) }}</text>
        </template>
      </svg>
      <div v-if="hover" class="tip" role="status" :style="{ left: Math.min(Math.max(x(at), 100), width - 100) + 'px' }">
        <strong>{{ t('{0} sessions', num(hover.sessions)) }}</strong> · {{ t('{0} hours', num(hover.seconds / 3600, 1)) }}<br /><small>{{ text(hover.key, true) }}</small>
      </div>
    </div>
  </section>
</template>

<style scoped>
.chart {
  position: relative;
  min-width: 0;
}
svg {
  display: block;
}
text {
  font-size: 12px;
  fill: var(--muted);
  font-variant-numeric: tabular-nums;
}
.grid {
  stroke: var(--line);
}
path {
  fill: var(--series-1);
}
path.off {
  opacity: 0.55;
}
.tip {
  position: absolute;
  top: 0;
  transform: translateX(-50%);
  background: var(--surface);
  border-radius: 4px;
  box-shadow: var(--shadow-16);
  padding: 6px 10px;
  pointer-events: none;
  white-space: nowrap;
}
</style>
