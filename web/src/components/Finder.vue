<script setup lang="ts">
import { computed, ref, useId } from 'vue'
import { useRouter } from 'vue-router'
import { get } from '../api'
import { t } from '../i18n'
import { pages } from '../nav'
import type { Station } from '../types'
import Avatar from './Avatar.vue'
import Icon from './Icon.vue'

// The search in the title bar: finds stations and pages by name.
const router = useRouter()
const id = useId()
const text = ref('')
const open = ref(false)
const at = ref(0)
const stations = ref<Station[]>([])

async function start() {
  open.value = true
  stations.value = await get<{ stations: Station[] }>('/overview').then((o) => o.stations, () => stations.value)
}
const hits = computed(() => {
  const q = text.value.trim().toLocaleLowerCase()
  if (!q) return []
  const has = (s: string) => s.toLocaleLowerCase().includes(q)
  return [
    ...stations.value.filter((s) => has(s.name) || has(s.id)).map((s) => ({ to: `/stations/${s.id}`, text: s.name, icon: undefined })),
    ...pages.value.filter((p) => has(p.text)),
  ].slice(0, 8)
})
function go(to: string) {
  text.value = ''
  open.value = false
  router.push(to)
}
function key(e: KeyboardEvent) {
  const n = hits.value.length
  if (e.key === 'Escape') open.value = false
  else if (e.key === 'Enter' && n) go(hits.value[Math.min(at.value, n - 1)]!.to)
  else if (n && (e.key === 'ArrowDown' || e.key === 'ArrowUp')) {
    e.preventDefault()
    at.value = (at.value + (e.key === 'ArrowDown' ? 1 : n - 1)) % n
  }
}
</script>

<template>
  <div class="finder">
    <Icon name="search" />
    <input
      v-model="text"
      type="search"
      role="combobox"
      autocomplete="off"
      spellcheck="false"
      :aria-expanded="open && !!text"
      :aria-controls="id"
      :aria-activedescendant="open && hits.length ? `${id}-${at}` : undefined"
      :aria-label="t('Find a station or page')"
      :placeholder="t('Find a station or page')"
      @focus="start"
      @blur="open = false"
      @input="((at = 0), (open = true))"
      @keydown="key"
    />
    <ul v-show="open && text.trim()" :id="id" role="listbox" :aria-label="t('Results')">
      <!-- Pressing the mouse button must not take the focus away before the click. -->
      <li v-for="(h, i) in hits" :id="`${id}-${i}`" :key="h.to" role="option" :aria-selected="i === at" @mousedown.prevent @mousemove="at = i" @click="go(h.to)">
        <Icon v-if="h.icon" :name="h.icon" /><Avatar v-else :name="h.text" :size="20" />{{ h.text }}
      </li>
      <li v-if="!hits.length" class="none">{{ t('Nothing found.') }}</li>
    </ul>
  </div>
</template>

<style scoped>
.finder {
  position: relative;
  width: min(29rem, 100%);
}
.finder > .icon {
  position: absolute;
  left: 10px;
  top: 6px;
  color: var(--muted);
  pointer-events: none;
}
input {
  padding-left: 36px;
  border-color: transparent;
  border-bottom-color: transparent;
}
ul {
  position: absolute;
  z-index: 30;
  top: calc(100% + 4px);
  left: 0;
  right: 0;
  margin: 0;
  padding: 4px;
  list-style: none;
  background: var(--surface);
  border-radius: var(--radius);
  box-shadow: var(--shadow-16);
}
li {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 6px 8px;
  border-radius: 4px;
  cursor: pointer;
}
li[aria-selected='true'] {
  background: var(--hover);
}
.none {
  color: var(--muted);
  cursor: default;
}
</style>
