<script setup lang="ts">
import { computed, ref, type Component } from 'vue'
import { useRoute } from 'vue-router'
import { get } from '../api'
import Avatar from '../components/Avatar.vue'
import Icon from '../components/Icon.vue'
import PageHead from '../components/PageHead.vue'
import State from '../components/State.vue'
import { num } from '../format'
import { t } from '../i18n'
import { audience, isVideo, main } from '../station'
import type { Station } from '../types'
import { usePoll } from '../ui'
import Connect from './station/Connect.vue'
import Listeners from './station/Listeners.vue'
import Mounts from './station/Mounts.vue'
import Page from './station/Page.vue'
import Settings from './station/Settings.vue'
import Platforms from './station/Platforms.vue'
import Recordings from './station/Recordings.vue'
import Songs from './station/Songs.vue'
import Statistics from './station/Statistics.vue'
import VideoConnect from './station/VideoConnect.vue'

const route = useRoute()
const id = String(route.params.id)
const s = ref<Station>()
const { error, refresh } = usePoll(async (signal) => (s.value = await get<Station>(`/stations/${id}`, signal)), 5000)

const both: Record<string, Component> = { listeners: Listeners, statistics: Statistics, page: Page, settings: Settings }
const radio: Record<string, Component> = { ...both, mounts: Mounts, songs: Songs }
const tv: Record<string, Component> = { ...both, recordings: Recordings, platforms: Platforms }
const video = computed(() => !!s.value && isVideo(s.value))
const view = computed(() => (video.value ? tv : radio)[String(route.params.tab)] ?? (video.value ? VideoConnect : Connect))
</script>

<template>
  <div class="stack">
    <p v-if="error && !s" class="note bad first" role="alert">{{ error }}</p>
    <template v-if="s">
      <PageHead :title="s.name" :text="main(s)?.title">
        <template #picture><Avatar :name="s.name" :size="44" /></template>
        <State :live="main(s)" :disabled="s.disabled" />
        <span v-if="s.live?.recording" class="badge">{{ t('Recording now') }}</span>
        <span class="badge"><Icon :name="video ? 'video' : 'listeners'" />{{ video ? t('{0} viewers', num(audience(s))) : t('{0} listeners', num(audience(s))) }}</span>
      </PageHead>
      <p v-if="error" class="note bad" role="alert">{{ error }}</p>
      <p v-if="s.over_quota" class="note warn">{{ t('The monthly traffic is used up. Current listeners stay, new ones are refused until next month.') }}</p>
      <component :is="view" :s="s" @changed="refresh" />
    </template>
  </div>
</template>

<style scoped>
.first {
  margin-top: 20px;
}
</style>
