<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, useTemplateRef, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { api, errorText, mustEnroll, session } from './api'
import Avatar from './components/Avatar.vue'
import Finder from './components/Finder.vue'
import Icon from './components/Icon.vue'
import Modal from './components/Modal.vue'
import StationMenu from './components/StationMenu.vue'
import { t } from './i18n'
import { accountPages, chosen, holds, sections } from './nav'
import { setTheme, theme, themes } from './theme'
import { question, toast, toasts } from './ui'

const route = useRoute()
const router = useRouter()
const bare = computed(() => ['/login', '/two-factor'].includes(route.path)) // pages without the menu
const section = computed(() => sections.value.find((s) => holds(route.path, s)))
// The list between menu and page. The account belongs to no section of the menu.
const pane = computed(() => (route.path.startsWith('/account') ? { text: t('My account'), pages: accountPages.value } : section.value))
const here = computed(() => chosen(route.path, pane.value?.pages ?? []))
// On phones the list is a row that can be wider than the screen: show the chosen page.
const list = useTemplateRef<HTMLElement>('list')
watch([() => route.path, list], () => list.value && (list.value.scrollLeft = (list.value.querySelector<HTMLElement>('.on')?.offsetLeft ?? 0) - 48), { flush: 'post' })

const menu = ref(false)
const menuBox = useTemplateRef<HTMLElement>('menuBox')
const outside = (e: Event) => {
  if (menu.value && !menuBox.value?.contains(e.target as Node)) menu.value = false
}
onMounted(() => document.addEventListener('pointerdown', outside))
onUnmounted(() => document.removeEventListener('pointerdown', outside))
watch(() => route.fullPath, () => (menu.value = false))
watch(
  () => session.user,
  (u) => {
    if (!u && route.path !== '/login') router.push({ path: '/login', query: { to: route.fullPath } })
    else if (mustEnroll() && !bare.value) router.push({ path: '/two-factor', query: { to: route.fullPath } })
  },
)

async function logout() {
  menu.value = false
  try {
    await api('POST', '/logout')
    session.user = null
  } catch (e) {
    // An ended session has already led to the sign-in page. Otherwise the person is still signed in.
    if (session.user) toast(errorText(e), true)
  }
}
</script>

<template>
  <div v-if="session.user && !bare" class="shell">
    <header class="top">
      <RouterLink to="/" class="brand" aria-label="rootStation Broadcast Server"><img src="/logo.svg" alt="" width="46" height="20" /><span>rootStation</span></RouterLink>
      <Finder />
      <div ref="menuBox" class="account" @keydown.esc="menu = false">
        <button class="plain face" :aria-label="t('Account menu')" :aria-expanded="menu" aria-controls="account-menu" @click="menu = !menu"><Avatar :name="session.user.name || session.user.email" round /></button>
        <div v-if="menu" id="account-menu" class="menu">
          <div class="who">
            <Avatar :name="session.user.name || session.user.email" round :size="48" />
            <div><strong>{{ session.user.name || session.user.email }}</strong><small v-if="session.user.name">{{ session.user.email }}</small></div>
          </div>
          <RouterLink to="/account" class="item"><Icon name="person" />{{ t('My account') }}</RouterLink>
          <RouterLink to="/account/two-factor" class="item"><Icon name="shield" />{{ t('Two-factor sign-in') }}<span class="badge" :class="session.user.totp_enabled ? 'good' : 'warn'">{{ session.user.totp_enabled ? t('On') : t('Off') }}</span></RouterLink>
          <RouterLink to="/about" class="item"><Icon name="info" />{{ t('About') }}</RouterLink>
          <div class="item theme" role="group" :aria-label="t('Appearance')">
            <Icon name="theme" />
            <button v-for="[v, text] in themes" :key="v" type="button" class="plain" :aria-pressed="theme === v" @click="setTheme(v)">{{ text }}</button>
          </div>
          <hr />
          <button class="plain item" @click="logout"><Icon name="leave" />{{ t('Sign out') }}</button>
        </div>
      </div>
    </header>
    <nav class="rail" :class="{ single: sections.length < 2 }" :aria-label="t('Menu')">
      <RouterLink v-for="s in sections" :key="s.to" :to="s.to" :class="{ on: holds(route.path, s) }" :aria-current="holds(route.path, s) ? 'page' : undefined"
        ><Icon :name="s.icon" :filled="holds(route.path, s)" /><span>{{ s.text }}</span></RouterLink
      >
    </nav>
    <div class="body">
      <StationMenu v-if="route.path.startsWith('/stations/')" />
      <nav v-else-if="pane?.pages" ref="list" class="pane" :aria-label="pane.text">
        <div class="title">{{ pane.text }}</div>
        <RouterLink v-for="p in pane.pages" :key="p.to" :to="p.to" :class="{ on: p === here }" :aria-current="p === here ? 'page' : undefined"><Icon :name="p.icon" />{{ p.text }}</RouterLink>
      </nav>
      <main>
        <RouterView :key="route.path.split('/').slice(0, route.path.startsWith('/stations/') ? 3 : 2).join('/')" />
      </main>
    </div>
  </div>
  <RouterView v-else />

  <Modal v-if="question.open" :title="question.title" @close="question.answer(false)">
    <p>{{ question.text }}</p>
    <div class="row">
      <button class="primary" @click="question.answer(true)">{{ question.action }}</button>
      <button autofocus @click="question.answer(false)">{{ t('Cancel') }}</button>
    </div>
  </Modal>

  <div class="toasts" role="status">
    <div v-for="x in toasts" :key="x.id" class="toast" :class="{ bad: x.bad }"><Icon :name="x.bad ? 'error' : 'ok'" />{{ x.text }}</div>
  </div>
</template>

<style scoped>
.shell {
  min-height: 100dvh;
  display: grid;
  grid-template-columns: 88px minmax(0, 1fr);
  grid-template-rows: 48px 1fr;
}
.top {
  grid-column: 1 / -1;
  position: sticky;
  top: 0;
  z-index: 20;
  display: grid;
  grid-template-columns: 1fr minmax(0, 29rem) 1fr;
  align-items: center;
  gap: 16px;
  padding: 0 16px;
  background: var(--chrome);
}
.brand {
  display: flex;
  align-items: center;
  gap: 12px;
  padding-left: 16px;
  width: fit-content;
  color: var(--text);
  font-weight: 600;
  text-decoration: none;
}
.account {
  position: relative;
  justify-self: end;
}
.face {
  padding: 0;
  min-height: 0;
  border: 0;
  border-radius: 50%;
}
.menu {
  position: absolute;
  right: 0;
  top: calc(100% + 8px);
  width: min(20rem, calc(100vw - 24px));
  padding: 8px;
  background: var(--surface);
  border-radius: 8px;
  box-shadow: var(--shadow-16);
}
.who {
  display: flex;
  gap: 12px;
  align-items: center;
  padding: 8px 8px 14px;
  overflow-wrap: anywhere;
}
.who small {
  display: block;
}
.item {
  display: flex;
  align-items: center;
  justify-content: flex-start;
  gap: 12px;
  width: 100%;
  min-height: 36px;
  padding: 6px 8px;
  border-radius: 4px;
  font-weight: 400;
  color: var(--text);
  text-decoration: none;
}
a.item:hover {
  background: var(--sunken);
}
.item > .icon {
  width: 20px;
  height: 20px;
}
.item .badge {
  margin-left: auto;
}
.theme button {
  flex: 1;
  padding: 4px 6px;
  font-weight: 400;
}
.theme button[aria-pressed='true'] {
  color: var(--accent-text);
  background: var(--accent-soft);
  font-weight: 600;
}
.rail {
  position: sticky;
  top: 48px;
  height: calc(100dvh - 48px);
  overflow-y: auto;
  scrollbar-width: none;
  background: var(--chrome);
  padding: 4px;
  display: flex;
  flex-direction: column;
  gap: 4px;
  z-index: 10;
}
.rail a {
  position: relative;
  display: grid;
  justify-items: center;
  align-content: center;
  gap: 3px;
  min-height: 58px;
  padding: 6px 0;
  border-radius: 6px;
  color: var(--muted);
  font-size: 11px;
  line-height: 14px;
  text-align: center;
  text-decoration: none;
}
.rail a:hover {
  color: var(--accent-text);
}
.rail a.on {
  color: var(--accent-text);
  font-weight: 600;
  background: var(--bg);
}
.rail a.on::before {
  content: '';
  position: absolute;
  left: 0;
  top: 8px;
  height: 24px;
  width: 3px;
  border-radius: 2px;
  background: var(--accent-line);
}
.body {
  display: flex;
  min-width: 0;
  background: var(--bg);
  border-top-left-radius: 8px;
}
main {
  flex: 1;
  min-width: 0;
  padding: var(--page-y) var(--page-x) 48px;
}
main > :deep(.stack > :not(.head)) {
  max-width: 100rem;
}
.toasts {
  position: fixed;
  right: 20px;
  bottom: 20px;
  z-index: 40;
  display: grid;
  gap: 8px;
  max-width: min(26rem, calc(100vw - 32px));
}
.toast {
  display: flex;
  gap: 10px;
  align-items: flex-start;
  background: var(--surface);
  box-shadow: var(--shadow-16);
  padding: 12px 16px;
  border-radius: 4px;
  font-weight: 600;
}
.toast .icon {
  color: var(--good);
}
.toast.bad .icon {
  color: var(--bad);
}
@media (max-width: 64rem) {
  .body {
    display: block;
  }
}
/* On phones the menu is at the bottom, within reach of the thumb. */
@media (max-width: 52rem) {
  .shell {
    grid-template-columns: minmax(0, 1fr);
  }
  .top {
    grid-template-columns: auto minmax(0, 1fr) auto;
    gap: 10px;
    padding: 0 12px;
  }
  .brand {
    padding: 0;
  }
  .brand span {
    display: none;
  }
  .top :deep(input) {
    min-height: 36px;
  }
  .top :deep(.finder > .icon) {
    top: 8px;
  }
  .body {
    border-radius: 0;
  }
  .rail {
    position: fixed;
    inset: auto 0 0;
    top: auto;
    height: auto;
    flex-direction: row;
    justify-content: space-around;
    padding: 4px 4px max(4px, env(safe-area-inset-bottom));
    background: var(--surface);
    border-top: 1px solid var(--line);
  }
  .rail a {
    flex: 1;
    min-width: 0;
    min-height: 50px;
  }
  .rail a.on {
    background: none;
  }
  .rail a.on::before {
    display: none;
  }
  .rail.single {
    display: none;
  }
  main {
    padding-bottom: 88px;
  }
  .toasts {
    left: 16px;
    right: 16px;
    bottom: calc(72px + env(safe-area-inset-bottom));
    max-width: none;
  }
}
</style>
