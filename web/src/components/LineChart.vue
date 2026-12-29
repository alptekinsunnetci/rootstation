<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, useTemplateRef } from 'vue'
import { num, when } from '../format'
import { lang, t } from '../i18n'
import { niceMax, segments, type Point } from '../chart'

const props = defineProps<{ points: Point[]; step: number; label: string }>()

const box = useTemplateRef<HTMLDivElement>('box')
const width = ref(600)
const height = 220
const pad = { l: 44, r: 12, t: 10, b: 26 }
let ro: ResizeObserver
onMounted(() => {
  ro = new ResizeObserver(([e]) => (width.value = Math.max(240, e!.contentRect.width)))
  ro.observe(box.value!)
})
onUnmounted(() => ro.disconnect())

const from = computed(() => props.points[0]?.time ?? 0)
const to = computed(() => Math.max(props.points.at(-1)?.time ?? 1, from.value + props.step * 1000))
const max = computed(() => niceMax(Math.max(1, ...props.points.map((p) => p.value))))
const x = (time: number) => pad.l + ((time - from.value) / (to.value - from.value)) * (width.value - pad.l - pad.r)
const y = (v: number) => pad.t + (1 - v / max.value) * (height - pad.t - pad.b)

const parts = computed(() => segments(props.points, props.step * 1000))
const line = (s: Point[]) => s.map((p, i) => `${i ? 'L' : 'M'}${x(p.time).toFixed(1)},${y(p.value).toFixed(1)}`).join('')
const area = (s: Point[]) => `${line(s)}L${x(s.at(-1)!.time).toFixed(1)},${y(0)}L${x(s[0]!.time).toFixed(1)},${y(0)}Z`

const yTicks = computed(() => (max.value % 2 === 0 || max.value < 1 ? [0, max.value / 2, max.value] : [0, max.value]))
const xTicks = computed(() => {
  const span = to.value - from.value
  const n = Math.max(2, Math.min(Math.floor(width.value / 130), Math.floor(span / 60_000)))
  const f = new Intl.DateTimeFormat(lang.value, span > 2 * 864e5 ? { day: 'numeric', month: 'short' } : { hour: '2-digit', minute: '2-digit' })
  return Array.from({ length: n }, (_, i) => {
    const time = from.value + (span * (i + 0.5)) / n
    return { time, text: f.format(time) }
  })
})

const at = ref(-1)
const hover = computed(() => props.points[at.value])
function move(e: PointerEvent) {
  const r = box.value!.getBoundingClientRect()
  const time = from.value + ((e.clientX - r.left - pad.l) / (width.value - pad.l - pad.r)) * (to.value - from.value)
  let best = -1
  props.points.forEach((p, i) => {
    if (best < 0 || Math.abs(p.time - time) < Math.abs(props.points[best]!.time - time)) best = i
  })
  at.value = best
}
function key(e: KeyboardEvent) {
  const d = { ArrowLeft: -1, ArrowRight: 1 }[e.key]
  if (!d) return
  e.preventDefault()
  at.value = Math.min(props.points.length - 1, Math.max(0, (at.value < 0 ? props.points.length : at.value) + d))
}
</script>

<template>
  <div ref="box" class="chart" tabindex="0" role="group" :aria-label="label" @pointermove="move" @pointerleave="at = -1" @blur="at = -1" @keydown="key">
    <svg :width="width" :height="height" aria-hidden="true">
      <g v-for="v in yTicks" :key="v">
        <line :x1="pad.l" :x2="width - pad.r" :y1="y(v)" :y2="y(v)" class="grid" />
        <text :x="pad.l - 8" :y="y(v) + 4" text-anchor="end">{{ num(v) }}</text>
      </g>
      <text v-for="k in xTicks" :key="k.time" :x="x(k.time)" :y="height - 6" text-anchor="middle">{{ k.text }}</text>
      <template v-for="(s, i) in parts" :key="i">
        <path :d="area(s)" class="area" />
        <path v-if="s.length > 1" :d="line(s)" class="line" />
        <circle v-else :cx="x(s[0]!.time)" :cy="y(s[0]!.value)" r="4" class="dot" />
      </template>
      <template v-if="hover">
        <line :x1="x(hover.time)" :x2="x(hover.time)" :y1="pad.t" :y2="y(0)" class="cross" />
        <circle :cx="x(hover.time)" :cy="y(hover.value)" r="5" class="dot" />
      </template>
    </svg>
    <div v-if="hover" class="tip" role="status" :style="{ left: Math.min(Math.max(x(hover.time), 90), width - 90) + 'px' }">
      <strong>{{ num(hover.value, 1) }}</strong>
      <span v-if="hover.peak !== undefined && hover.peak > hover.value"> · {{ t('peak {0}', num(hover.peak)) }}</span>
      <br /><small>{{ when(new Date(hover.time).toISOString()) }}</small>
    </div>
  </div>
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
.cross {
  stroke: var(--muted);
}
.line {
  fill: none;
  stroke: var(--series-1);
  stroke-width: 2;
  stroke-linejoin: round;
  stroke-linecap: round;
}
.area {
  fill: var(--series-1);
  opacity: 0.1;
}
.dot {
  fill: var(--series-1);
  stroke: var(--surface);
  stroke-width: 2;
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
