<script setup lang="ts">
import { computed, ref } from 'vue'
import { duration, num } from '../format'
import { t } from '../i18n'
import { groupName } from '../names'
import type { Group } from '../types'

const props = defineProps<{ title: string; note?: string; rows: Group[]; name?: (v: string) => string }>()
const all = ref(false)
const max = computed(() => Math.max(1, ...props.rows.map((r) => r.sessions)))
const total = computed(() => Math.max(1, props.rows.reduce((n, r) => n + r.sessions, 0)))
const shown = computed(() => (all.value ? props.rows : props.rows.slice(0, 8)))
const text = (v: string) => (groupName(v) !== v || !props.name ? groupName(v) : props.name(v))
</script>

<template>
  <section class="card">
    <h2>{{ title }}</h2>
    <p v-if="note" class="muted">{{ note }}</p>
    <p v-if="!rows.length" class="empty">{{ t('No sessions in this period.') }}</p>
    <table v-else>
      <thead>
        <tr>
          <th>{{ t('Name') }}</th>
          <th class="n">{{ t('Sessions') }}</th>
          <th class="n">{{ t('Share') }}</th>
          <th class="n">{{ t('Average') }}</th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="r in shown" :key="r.value">
          <td class="name">
            {{ text(r.value) }}
            <span class="bar" :style="{ width: (100 * r.sessions) / max + '%' }"></span>
          </td>
          <td class="n">{{ num(r.sessions) }}</td>
          <td class="n">{{ num((100 * r.sessions) / total, 1) }}%</td>
          <td class="n">{{ duration(r.seconds / Math.max(1, r.sessions)) }}</td>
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
</style>
