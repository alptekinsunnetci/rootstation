<script setup lang="ts">
import { computed, reactive } from 'vue'
import { api } from '../../api'
import Copy from '../../components/Copy.vue'
import Icon from '../../components/Icon.vue'
import { t } from '../../i18n'
import { isVideo } from '../../station'
import type { Station } from '../../types'
import { useAction } from '../../ui'

const props = defineProps<{ s: Station }>()
const emit = defineEmits<{ changed: [] }>()
const f = reactive({ enabled: props.s.page.enabled, covers: !props.s.page.no_covers, about: props.s.page.about, links: (props.s.page.links ?? []).map((l) => ({ ...l })) })
const base = computed(() => props.s.connection?.public_url || `http://${props.s.connection?.host || location.hostname}:${props.s.connection?.port}`)
const address = computed(() => `${base.value}/${props.s.id}`)
const { busy, error, run } = useAction()
const save = async () => (await run(() => api('PUT', `/stations/${props.s.id}/page`, { enabled: f.enabled, about: f.about, links: f.links, no_covers: !f.covers }), t('Saved'))) && emit('changed')
</script>

<template>
  <div class="cols">
    <form class="card stack" @submit.prevent="save">
      <h2>{{ t('Public page') }}</h2>
      <label class="check switch"
        ><input v-model="f.enabled" type="checkbox" /><span>{{ t('Everyone can open the page') }}<br /><small>{{ isVideo(s) ? t('With a large player, your text and your links.') : t('With a large player, the current song, the last songs and your links.') }}</small></span></label
      >
      <label v-if="!isVideo(s)" class="check switch"
        ><input v-model="f.covers" type="checkbox" /><span>{{ t('Show covers of the songs') }}<br /><small>{{ t('The logo and the cover take turns. Your server sends the song titles to Deezer and Apple to find the covers; nothing about your listeners is sent.') }}</small></span></label
      >
      <label class="field">{{ t('About the station') }}<textarea v-model="f.about" rows="7" maxlength="4000"></textarea><small>{{ t('Plain text. An empty line begins a new paragraph.') }}</small></label>
      <fieldset class="stack">
        <legend>{{ t('Links') }}</legend>
        <div v-for="(l, i) in f.links" :key="i" class="link">
          <input v-model="l.label" required maxlength="60" :aria-label="t('Name of link {0}', i + 1)" :placeholder="t('Name, e.g. Instagram')" />
          <input v-model="l.url" type="url" required maxlength="500" :aria-label="t('Address of link {0}', i + 1)" placeholder="https://" spellcheck="false" />
          <button type="button" class="plain square" :aria-label="t('Remove link {0}', i + 1)" :title="t('Remove')" @click="f.links.splice(i, 1)"><Icon name="close" /></button>
        </div>
        <div v-if="f.links.length < 12"><button type="button" @click="f.links.push({ label: '', url: '' })"><Icon name="add" />{{ t('Add link') }}</button></div>
      </fieldset>
      <p v-if="error" class="note bad" role="alert">{{ error }}</p>
      <div><button class="primary" :disabled="busy">{{ t('Save') }}</button></div>
    </form>
    <section class="card">
      <h2>{{ t('Address') }}</h2>
      <Copy :text="address" />
      <p v-if="s.page.enabled && !s.disabled" class="open"><a class="button" :href="address" target="_blank" rel="noreferrer"><Icon name="open" />{{ t('Open the page') }}</a></p>
      <p v-else class="muted open">{{ t('The page is not public now.') }}</p>
      <p class="muted">{{ t('Name, description, genre, web site, logo and colours come from the settings of the station.') }} <RouterLink :to="`/stations/${s.id}/settings`">{{ t('Settings') }}</RouterLink></p>
    </section>
  </div>
</template>

<style scoped>
.link {
  display: grid;
  grid-template-columns: minmax(0, 2fr) minmax(0, 3fr) auto;
  gap: 8px;
}
.open {
  margin-top: 12px;
}
fieldset {
  gap: 10px;
}
</style>
