<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { useRouter } from 'vue-router'
import { api, get, isAdmin } from '../api'
import Avatar from '../components/Avatar.vue'
import Copy from '../components/Copy.vue'
import Icon from '../components/Icon.vue'
import Modal from '../components/Modal.vue'
import PageHead from '../components/PageHead.vue'
import State from '../components/State.vue'
import { bytes, num, since } from '../format'
import { t } from '../i18n'
import type { Station } from '../types'
import { useAction, usePoll } from '../ui'

interface Overview {
  stations: Station[]
  engine_online: boolean
  engine?: { version: string; started: string; listeners: number; memory_bytes: number; events_dropped: number }
}

const router = useRouter()
const data = ref<Overview>()
const { error, refresh } = usePoll(async (signal) => (data.value = await get<Overview>('/overview', signal)), 5000)
const filter = ref('')

const main = (s: Station) => s.mounts.find((m) => m.name === s.player_mount) ?? s.mounts[0]
const count = (s: Station) => s.mounts.reduce((n, m) => n + (m.live?.listeners ?? 0), 0)
const list = computed(() => {
  const q = filter.value.toLocaleLowerCase()
  return (data.value?.stations ?? []).filter((s) => (s.name + ' ' + s.id).toLocaleLowerCase().includes(q))
})
const listeners = computed(() => (data.value?.stations ?? []).reduce((n, s) => n + count(s), 0))
const onAir = computed(() => (data.value?.stations ?? []).filter((s) => s.mounts.some((m) => m.live?.state === 'live')).length)

const adding = ref(false)
const form = reactive({ id: '', name: '' })
const created = ref<{ id: string; source_password: string }>()
const { busy, error: formError, run } = useAction()
const add = () =>
  run(async () => {
    const r = await api<{ source_password: string }>('POST', '/stations', { id: form.id, name: form.name || form.id })
    created.value = { id: form.id, source_password: r.source_password }
    refresh()
  })
function close() {
  adding.value = false
  if (created.value) router.push(`/stations/${created.value.id}`)
}
</script>

<template>
  <div class="stack">
    <PageHead :title="t('Stations')">
      <input v-if="data && data.stations.length > 8" v-model="filter" type="search" :placeholder="t('Search stations')" :aria-label="t('Search stations')" class="search" />
      <button v-if="isAdmin()" class="primary" @click="adding = true"><Icon name="add" />{{ t('Add station') }}</button>
    </PageHead>
    <p v-if="error" class="note bad" role="alert">{{ error }}</p>
    <p v-else-if="data && !data.engine_online" class="note warn">{{ t('The panel cannot reach the streaming engine. Running streams may continue; live figures are missing.') }}</p>

    <template v-if="data">
      <dl class="figures">
        <div><dt><Icon name="listeners" />{{ t('Listeners now') }}</dt><dd>{{ num(listeners) }}</dd></div>
        <div><dt><Icon name="onair" />{{ t('Stations on air') }}</dt><dd>{{ num(onAir) }}<span> / {{ num(data.stations.length) }}</span></dd></div>
        <div v-if="data.engine"><dt><Icon name="clock" />{{ t('Engine running for') }}</dt><dd>{{ since(data.engine.started) }}</dd></div>
        <div v-if="data.engine"><dt><Icon name="memory" />{{ t('Engine memory') }}</dt><dd>{{ bytes(data.engine.memory_bytes) }}</dd></div>
      </dl>

      <div v-if="data.stations.length" class="strips card">
        <RouterLink v-for="s in list" :key="s.id" :to="`/stations/${s.id}`" class="strip">
          <Avatar :name="s.name" :size="40" />
          <div class="what">
            <h2>{{ s.name }}</h2>
            <div class="muted title">{{ main(s)?.live?.title || '/' + s.id }}</div>
          </div>
          <State :live="main(s)?.live" :disabled="s.disabled" />
          <div class="n"><strong>{{ num(count(s)) }}</strong><small>{{ t('listeners') }}</small></div>
          <div class="n">
            <strong :class="{ over: s.over_quota }">{{ bytes(s.traffic_bytes_month) }}</strong>
            <small>{{ s.quotas.monthly_traffic_gb ? t('of {0} GB this month', num(s.quotas.monthly_traffic_gb)) : t('this month') }}</small>
          </div>
          <Icon name="next" class="go" />
        </RouterLink>
      </div>
      <div v-else class="card empty">
        {{ isAdmin() ? t('No stations yet. Add one to get its connection settings.') : t('No station is assigned to you yet. Ask your administrator.') }}
      </div>
    </template>

    <Modal v-if="adding" :title="created ? t('Station added') : t('Add station')" @close="close">
      <div v-if="created" class="stack">
        <p>{{ t('This is the password for the encoder. It is shown only now; a new one can be made at any time.') }}</p>
        <Copy :text="created.source_password" />
        <div><button class="primary" @click="close">{{ t('Open station') }}</button></div>
      </div>
      <form v-else class="stack" @submit.prevent="add">
        <label class="field">{{ t('Name') }}<input v-model="form.name" required maxlength="100" autofocus /></label>
        <label class="field"
          >{{ t('Short name') }}<input v-model="form.id" required pattern="[a-z0-9][a-z0-9\-]*" maxlength="40" spellcheck="false" autocapitalize="none" /><small>{{
            t('Part of the address, for example /radyo1/canli. Small letters, digits and hyphens. It cannot be changed later.')
          }}</small></label
        >
        <p v-if="formError" class="note bad" role="alert">{{ formError }}</p>
        <div class="row">
          <button class="primary" :disabled="busy">{{ t('Add station') }}</button>
          <button type="button" @click="close">{{ t('Cancel') }}</button>
        </div>
      </form>
    </Modal>
  </div>
</template>

<style scoped>
.search {
  width: 16rem;
}
.strips {
  padding: 6px;
}
.strip {
  display: grid;
  grid-template-columns: auto minmax(0, 1fr) 12rem 5.5rem 10rem auto;
  gap: 16px;
  align-items: center;
  color: inherit;
  text-decoration: none;
  padding: 12px 14px;
  border-radius: 4px;
}
.strip + .strip {
  box-shadow: 0 -1px 0 var(--line);
}
.strip:hover {
  background: var(--hover);
}
.strip h2 {
  margin: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.title {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.n {
  text-align: right;
  font-variant-numeric: tabular-nums;
}
.n small {
  display: block;
}
.over {
  color: var(--bad);
}
.go {
  color: var(--muted);
}
@media (max-width: 68rem) {
  .strip {
    grid-template-columns: auto minmax(0, 1fr) auto auto;
  }
  .strip .n:nth-last-child(2),
  .go {
    display: none;
  }
}
@media (max-width: 36rem) {
  .strip {
    grid-template-columns: auto minmax(0, 1fr) auto;
    gap: 6px 12px;
  }
  .strip .lamp {
    grid-row: 2;
    grid-column: 2 / -1;
  }
}
</style>
