<script setup lang="ts">
import { computed, ref } from 'vue'
import { duration, num } from '../format'
import { t } from '../i18n'
import { groupName } from '../names'
import type { Group } from '../types'

// now: the rows count connected listeners instead of finished sessions.
const props = defineProps<{ title: string; note?: string; rows: Group[]; name?: (v: string) => string; now?: boolean; canPick?: (v: string) => boolean; picked?: string }>()
const emit = defineEmits<{ pick: [value: string] }>()
const all = ref(false)
const max = computed(() => Math.max(1, ...props.rows.map((r) => r.sessions)))
const total = computed(() => Math.max(1, props.rows.reduce((n, r) => n + r.sessions, 0)))
const shown = computed(() => (all.value ? props.rows : props.rows.slice(0, 8)))
const text = (v: string) => (groupName(v) !== v || !props.name ? groupName(v) : props.name(v))
</script>

<template>
  <section class="card">
    <div class="row between"><h2>{{ title }}</h2><slot /></div>
    <p v-if="note" class="muted">{{ note }}</p>
    <p v-if="!rows.length" class="empty">{{ now ? t('Nobody is listening right now.') : t('No sessions in this period.') }}</p>
    <table v-else>
      <thead>
        <tr>
          <th>{{ t('Name') }}</th>
          <th class="n">{{ now ? t('Listeners') : t('Sessions') }}</th>
          <th class="n">{{ t('Share') }}</th>
          <th v-if="!now" class="n">{{ t('Average') }}</th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="r in shown" :key="r.value" :class="{ picked: picked && r.value === picked }">
          <td class="name">
            <button v-if="canPick?.(r.value)" type="button" class="link" :aria-pressed="r.value === picked" @click="emit('pick', r.value)">{{ text(r.value) }}</button>
            <template v-else>{{ text(r.value) }}</template>
            <span class="bar" :style="{ width: (100 * r.sessions) / max + '%' }"></span>
          </td>
          <td class="n">{{ num(r.sessions) }}</td>
          <td class="n">{{ num((100 * r.sessions) / total, 1) }}%</td>
          <td v-if="!now" class="n">{{ duration(r.seconds / Math.max(1, r.sessions)) }}</td>
        </tr>
      </tbody>
    </table>
    <button v-if="rows.length > 8" class="plain" @click="all = !all">{{ all ? t('Show fewer') : t('Show all {0}', rows.length) }}</button>
  </section>
</template>

<style scoped>
.name {
  width: 60%;
  overflow-wrap: anywhere;
}
.bar {
  display: block;
  height: 4px;
  min-width: 4px;
  margin-top: 6px;
  background: var(--series-1);
  border-radius: 2px;
}
.link {
  display: inline;
  min-height: 0;
  padding: 0;
  border: 0;
  background: none;
  color: var(--accent-text);
  font-weight: 400;
  text-align: left;
  white-space: normal;
}
.link:hover:not(:disabled) {
  background: none;
  text-decoration: underline;
}
.picked {
  background: var(--accent-soft);
}
.picked .link {
  font-weight: 600;
}
</style>
