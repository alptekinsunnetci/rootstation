<script setup lang="ts">
import Icon from '../../components/Icon.vue'
import { computed, ref } from 'vue'
import { api, errorText, get, isAdmin } from '../../api'
import { bytes, countryName, num, since } from '../../format'
import { t } from '../../i18n'
import { groupName } from '../../names'
import { isVideo } from '../../station'
import type { Station } from '../../types'
import { ask, toast, usePoll } from '../../ui'

interface Listener {
  id: string
  server: string
  mount: string
  kind: string
  ip?: string
  agent?: string
  player: string
  device: string
  country?: string
  city?: string
  as_org?: string
  since: string
  bytes: number
}
const props = defineProps<{ s: Station }>()
const list = ref<Listener[]>()
const ips = ref<Record<string, { ip: string; agent: string }>>({})
const { error, refresh } = usePoll(async (signal) => (list.value = await get<Listener[]>(`/stations/${props.s.id}/listeners`, signal)), 10_000)
const several = computed(() => new Set(list.value?.map((l) => l.server)).size > 1)
const max = 500
const shown = computed(() => list.value?.slice(0, max) ?? [])

async function showIPs() {
  if (!(await ask(t('Show full IP addresses?'), t('Your access is written to the activity log.'), t('Show addresses')))) return
  try {
    const l = await get<Listener[]>(`/stations/${props.s.id}/listeners?ip=1`)
    ips.value = Object.fromEntries(l.map((x) => [x.id, { ip: x.ip ?? '', agent: x.agent ?? '' }]))
  } catch (e) {
    toast(errorText(e), true)
  }
}
async function kick(l: Listener) {
  try {
    await api('DELETE', `/stations/${props.s.id}/listeners/${l.id}`)
  } catch (e) {
    toast(errorText(e), true)
  }
  refresh()
}
const place = (l: Listener) => [l.city, l.country && countryName(l.country)].filter(Boolean).join(', ')
</script>

<template>
  <section class="card">
    <div class="row between top">
      <h2>{{ t('Connected now') }}<template v-if="list">: {{ num(list.length) }}</template></h2>
      <button v-if="isAdmin()" @click="showIPs"><Icon name="search" />{{ t('Show IP addresses') }}</button>
    </div>
    <p v-if="error" class="note bad" role="alert">{{ error }}</p>
    <p v-if="list && !list.length" class="empty">{{ isVideo(s) ? t('Nobody is watching right now.') : t('Nobody is listening right now.') }}</p>
    <div v-else-if="list" class="scroll">
      <table class="fold">
        <thead>
          <tr>
            <th>{{ t('Player') }}</th>
            <th>{{ t('Place (approximate)') }}</th>
            <th>{{ t('Network') }}</th>
            <th>{{ isVideo(s) ? t('Watches') : t('Mount') }}</th>
            <th v-if="several">{{ t('Server') }}</th>
            <th v-if="Object.keys(ips).length">{{ t('IP address') }}</th>
            <th class="n">{{ isVideo(s) ? t('Watching for') : t('Listening for') }}</th>
            <th class="n">{{ t('Data') }}</th>
            <th></th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="l in shown" :key="l.id">
            <td>{{ groupName(l.player) }}<br /><small>{{ groupName(l.device) }}</small></td>
            <td :data-l="t('Place (approximate)')">{{ place(l) || '–' }}</td>
            <td :data-l="t('Network')">{{ l.as_org || '–' }}</td>
            <td v-if="!isVideo(s)" :data-l="t('Mount')">{{ l.mount }}{{ l.kind === 'hls' ? ' (HLS)' : '' }}</td>
            <td v-else :data-l="t('Watches')">{{ l.kind === 'recording' ? t('Recording') : t('Live') }}</td>
            <td v-if="several" :data-l="t('Server')">{{ l.server }}</td>
            <td v-if="Object.keys(ips).length" :data-l="t('IP address')"><code :title="ips[l.id]?.agent">{{ ips[l.id]?.ip ?? '–' }}</code></td>
            <td class="n" :data-l="isVideo(s) ? t('Watching for') : t('Listening for')">{{ since(l.since) }}</td>
            <td class="n" :data-l="t('Data')">{{ bytes(l.bytes) }}</td>
            <td class="actions"><button class="plain" @click="kick(l)">{{ t('Disconnect') }}</button></td>
          </tr>
        </tbody>
      </table>
    </div>
    <p v-if="list && list.length > max" class="muted">{{ t('The {0} newest are shown.', max) }}</p>
  </section>
</template>

<style scoped>
.top {
  margin-bottom: 8px;
}
h2 {
  margin: 0;
}
</style>
