<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { get } from '../../api'
import { duration, num, when } from '../../format'
import { t } from '../../i18n'
import type { Station } from '../../types'
import { useAction } from '../../ui'

const props = defineProps<{ s: Station }>()
interface Song {
  mount: string
  title: string
  start: string
  end: string
  listeners_start: number
  listeners_end: number
  joined: number
  left: number
}
const list = ref<Song[]>()
const { error, run } = useAction()
onMounted(() => run(async () => (list.value = await get<Song[]>(`/stations/${props.s.id}/songs`))))
const seconds = (x: Song) => (Date.parse(x.end) - Date.parse(x.start)) / 1000
const change = (x: Song) => x.listeners_end - x.listeners_start
</script>

<template>
  <section class="card">
    <h2>{{ t('Played songs') }}</h2>
    <p class="muted">{{ t('How the number of listeners changed while each title was on air. The last 30 days, at most 500 titles.') }}</p>
    <p v-if="error" class="note bad" role="alert">{{ error }}</p>
    <p v-if="list && !list.length" class="empty">{{ t('No titles yet. They appear when your encoder sends song names.') }}</p>
    <div v-else-if="list" class="scroll">
      <table>
        <thead>
          <tr>
            <th>{{ t('Title') }}</th>
            <th>{{ t('Started') }}</th>
            <th class="n">{{ t('Length') }}</th>
            <th class="n">{{ t('Listeners') }}</th>
            <th class="n">{{ t('Change') }}</th>
            <th class="n">{{ t('Joined') }}</th>
            <th class="n">{{ t('Left') }}</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="x in list" :key="x.mount + x.start">
            <td>{{ x.title || '–' }}</td>
            <td>{{ when(x.start) }}</td>
            <td class="n">{{ duration(seconds(x)) }}</td>
            <td class="n">{{ num(x.listeners_end) }}</td>
            <td class="n">{{ change(x) > 0 ? '+' : '' }}{{ num(change(x)) }}</td>
            <td class="n">{{ num(x.joined) }}</td>
            <td class="n">{{ num(x.left) }}</td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>
