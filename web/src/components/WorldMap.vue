<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, shallowRef, useTemplateRef } from 'vue'
import { countryName, num } from '../format'
import { t } from '../i18n'
import { bounds, shade, steps, type Box } from '../map'
import Icon from './Icon.vue'

// Countries coloured by a number. Whoever uses it shows the same numbers in a table, too.
const props = defineProps<{ values: Record<string, number>; describe: (code: string) => string; label: string; whole?: boolean; selected?: string }>()
const emit = defineEmits<{ select: [code: string] }>()

const world = shallowRef<Record<string, string>>()
const full = ref<Box>([0, 0, 2024, 883])
const failed = ref(false)
const box = useTemplateRef<HTMLElement>('box')
const shown = ref([900, 400])
let ro: ResizeObserver
onMounted(async () => {
  ro = new ResizeObserver(([e]) => (shown.value = [Math.max(1, e!.contentRect.width), Math.max(1, e!.contentRect.height)]))
  ro.observe(box.value!)
  try {
    const m = await import('../world')
    full.value = [0, 0, ...m.size]
    world.value = m.world
  } catch {
    failed.value = true
  }
})
onUnmounted(() => ro.disconnect())

const region = ref('world')
const regions = computed<Record<string, [string, Box]>>(() => ({
  world: [t('World'), full.value],
  europe: [t('Europe'), [830, 55, 480, 240]],
  asia: [t('Asia'), [1090, 120, 760, 430]],
  africa: [t('Africa'), [760, 250, 700, 505]],
  north: [t('North America'), [330, 40, 640, 440]],
  south: [t('South America'), [390, 425, 640, 450]],
  oceania: [t('Oceania'), [1560, 480, 464, 370]],
}))
const view = computed(() => regions.value[region.value]![1])
const unit = computed(() => Math.max(view.value[2] / shown.value[0]!, view.value[3] / shown.value[1]!)) // one pixel in the measure of the map

const limits = computed(() => steps(Object.values(props.values)))
const groupOf = (v: number) => limits.value.findLastIndex((l) => v >= l)
const colour = (code: string) => {
  const v = props.values[code]
  return v ? `s${shade(groupOf(v), limits.value.length)}` : ''
}
const legend = computed(() =>
  limits.value.map((from, i) => {
    const next = limits.value[i + 1]
    const last = next === undefined ? undefined : props.whole ? next - 1 : next
    return { colour: `s${shade(i, limits.value.length)}`, text: last === undefined ? t('{0} and more', num(from, 2)) : last === from ? num(from) : `${num(from, 2)}–${num(last, 2)}` }
  }),
)
const countries = computed(() => Object.entries(world.value ?? {}).map(([code, path]) => ({ code, path, colour: colour(code) })))
// Countries that would be smaller than a few pixels get a dot.
const dots = computed(() =>
  countries.value.flatMap((c) => {
    if (!c.colour) return []
    const [x, y, w, h] = bounds(c.path)
    return Math.max(w, h) / unit.value < 7 ? [{ ...c, x: x + w / 2, y: y + h / 2 }] : []
  }),
)
const chosen = computed(() => props.selected && world.value?.[props.selected])

const hover = ref<{ code: string; x: number; y: number }>()
const codeAt = (e: Event) => (e.target as Element).getAttribute?.('data-c') ?? ''
function move(e: PointerEvent) {
  const code = codeAt(e)
  const r = box.value!.getBoundingClientRect()
  hover.value = code ? { code, x: Math.min(Math.max(e.clientX - r.left, 80), r.width - 80), y: e.clientY - r.top } : undefined
}
function click(e: MouseEvent) {
  const code = codeAt(e)
  emit('select', props.values[code] && code !== props.selected ? code : '')
}
</script>

<template>
  <div>
    <p v-if="failed" class="note bad" role="alert">{{ t('The map could not be loaded.') }}</p>
    <div class="chips" role="group" :aria-label="t('Part of the map')">
      <button v-for="([text], key) in regions" :key="key" type="button" class="plain" :aria-pressed="region === key" @click="region = String(key)">{{ text }}</button>
    </div>
    <div ref="box" class="map" :class="{ part: region !== 'world' }" :style="{ aspectRatio: `${full[2]} / ${full[3]}` }" @pointermove="move" @pointerdown="move" @pointerleave="hover = undefined">
      <svg :viewBox="view.join(' ')" role="img" :aria-label="label" @click="click">
        <g>
          <path v-for="c in countries" :key="c.code" :d="c.path" :data-c="c.code" :class="c.colour" />
        </g>
        <path v-if="chosen" :d="chosen" class="chosen" />
        <circle v-for="c in dots" :key="c.code" :cx="c.x" :cy="c.y" :r="5 * unit" :data-c="c.code" :class="[c.colour, { on: c.code === selected }]" />
      </svg>
      <div v-if="hover" class="tip" :class="{ below: hover.y < 70 }" :style="{ left: hover.x + 'px', top: hover.y + 'px' }">
        <strong>{{ countryName(hover.code) }}</strong><br />{{ values[hover.code] ? describe(hover.code) : t('No listeners') }}
      </div>
    </div>
    <ul v-if="legend.length" class="legend">
      <li v-for="l in legend" :key="l.colour"><i :class="l.colour"></i>{{ l.text }}</li>
      <li><i></i>{{ t('No listeners') }}</li>
    </ul>
    <p v-else-if="world" class="empty"><Icon name="info" />{{ t('No country to show here yet.') }}</p>
  </div>
</template>

<style scoped>
.chips {
  display: flex;
  gap: 4px;
  margin-bottom: 8px;
  overflow-x: auto;
  scrollbar-width: none;
}
.chips button {
  font-weight: 400;
  padding: 4px 10px;
}
.chips button[aria-pressed='true'] {
  color: var(--accent-text);
  background: var(--accent-soft);
  font-weight: 600;
}
.map {
  position: relative;
  width: 100%;
  max-height: 36rem;
}
.part {
  min-height: 15rem;
}
svg {
  display: block;
  width: 100%;
  height: 100%;
}
path,
circle {
  fill: var(--map-land);
  stroke: var(--surface);
  stroke-width: 0.6px;
  vector-effect: non-scaling-stroke;
}
[data-c]:hover {
  stroke: var(--text);
  stroke-width: 1px;
}
path[class^='s'],
circle {
  cursor: pointer;
}
circle {
  stroke-width: 1.5px;
}
.chosen,
circle.on {
  stroke: var(--text);
  stroke-width: 2px;
}
.chosen {
  fill: none;
  pointer-events: none;
}
.s0 {
  fill: var(--map-1);
  background: var(--map-1);
}
.s1 {
  fill: var(--map-2);
  background: var(--map-2);
}
.s2 {
  fill: var(--map-3);
  background: var(--map-3);
}
.s3 {
  fill: var(--map-4);
  background: var(--map-4);
}
.s4 {
  fill: var(--map-5);
  background: var(--map-5);
}
.tip {
  position: absolute;
  transform: translate(-50%, calc(-100% - 14px));
  background: var(--surface);
  border-radius: 4px;
  box-shadow: var(--shadow-16);
  padding: 6px 10px;
  pointer-events: none;
  white-space: nowrap;
  z-index: 1;
}
.tip.below {
  transform: translate(-50%, 18px);
}
.legend {
  display: flex;
  flex-wrap: wrap;
  gap: 6px 18px;
  margin: 12px 0 0;
  padding: 0;
  list-style: none;
  color: var(--text-2);
  font-size: 0.86rem;
  font-variant-numeric: tabular-nums;
}
.legend li {
  display: flex;
  align-items: center;
  gap: 6px;
}
i {
  width: 14px;
  height: 14px;
  border-radius: 3px;
}
i:not([class]) {
  background: var(--map-land);
}
.empty {
  display: flex;
  justify-content: center;
  gap: 8px;
  padding: 12px;
}
</style>
