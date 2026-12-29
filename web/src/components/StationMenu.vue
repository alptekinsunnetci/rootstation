<script setup lang="ts">
import { computed, useTemplateRef, watch } from 'vue'
import { useRoute } from 'vue-router'
import { get } from '../api'
import { num } from '../format'
import { t } from '../i18n'
import type { Station } from '../types'
import { usePoll } from '../ui'
import { stationPages } from '../nav'
import Avatar from './Avatar.vue'
import Icon from './Icon.vue'
import { known } from './stations'

// The pages of the station, and below them the other stations.
const route = useRoute()
usePoll(async (signal) => (known.value = (await get<{ stations: Station[] }>('/overview', signal)).stations), 10_000)
const id = computed(() => String(route.params.id))
const here = computed(() => known.value.find((s) => s.id === id.value))
const others = computed(() => known.value.filter((s) => s.id !== id.value))
const pages = computed(() => stationPages(id.value))
const on = computed(() => pages.value.find((p) => p.to === route.path) ?? pages.value[0])
// On phones the pages are a row wider than the screen: show the chosen one.
const box = useTemplateRef<HTMLElement>('box')
watch([on, box], () => box.value && (box.value.scrollLeft = (box.value.querySelector<HTMLElement>('.on')?.offsetLeft ?? 0) - 48), { flush: 'post' })
const tab = computed(() => (route.params.tab ? `/${route.params.tab}` : ''))
const count = (s: Station) => s.mounts.reduce((n, m) => n + (m.live?.listeners ?? 0), 0)
const live = (s: Station) => s.mounts.some((m) => m.live?.state === 'live')
const backup = (s: Station) => s.mounts.some((m) => m.live && m.live.state !== 'idle' && m.live.state !== 'live')
</script>

<template>
  <div ref="box" class="pane">
    <nav :aria-label="t('Station')">
      <div class="title">{{ here?.name ?? id }}</div>
      <RouterLink v-for="p in pages" :key="p.to" :to="p.to" :class="{ on: p === on }" :aria-current="p === on ? 'page' : undefined"><Icon :name="p.icon" />{{ p.text }}</RouterLink>
    </nav>
    <nav v-if="others.length" class="others" :aria-label="t('Other stations')">
      <div class="title">{{ t('Other stations') }}</div>
      <RouterLink v-for="s in others" :key="s.id" :to="`/stations/${s.id}${tab}`">
        <span class="face"><Avatar :name="s.name" /><i :class="{ live: live(s), backup: !live(s) && backup(s) }"></i></span>
        <span class="name">{{ s.name }}</span>
        <span class="count" :title="t('{0} listeners', num(count(s)))">{{ num(count(s)) }}</span>
      </RouterLink>
    </nav>
  </div>
</template>

<style scoped>
.title {
  overflow-wrap: anywhere;
}
.others {
  margin-top: 8px;
  padding-top: 4px;
  border-top: 1px solid var(--line);
}
.others .title {
  font-size: 0.86rem;
  color: var(--muted);
}
.face {
  position: relative;
  flex: none;
  display: flex;
}
i {
  position: absolute;
  right: -3px;
  bottom: -3px;
  width: 12px;
  height: 12px;
  border-radius: 50%;
  border: 2px solid var(--pane);
  background: var(--lamp-idle);
}
i.live {
  background: var(--lamp-live);
}
i.backup {
  background: var(--lamp-backup);
}
.name {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.count {
  color: var(--muted);
  font-size: 0.86rem;
  font-variant-numeric: tabular-nums;
}
@media (max-width: 64rem) {
  nav {
    display: flex;
    gap: 4px;
  }
  .others {
    display: none;
  }
}
</style>
