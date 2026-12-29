<script setup lang="ts">
import Icon from '../components/Icon.vue'
import Avatar from '../components/Avatar.vue'
import PageHead from '../components/PageHead.vue'
import { computed, onMounted, reactive, ref } from 'vue'
import { api, get, mustEnroll, session, type User } from '../api'
import Modal from '../components/Modal.vue'
import { t } from '../i18n'
import type { Station } from '../types'
import { ask, useAction } from '../ui'

const users = ref<User[]>()
const stations = ref<Station[]>([])
const { busy, error, run } = useAction()
const load = async () => {
  ;[users.value, stations.value] = await Promise.all([get<User[]>('/users'), get<Station[]>('/stations')])
}
const rule = ref('')
onMounted(() =>
  run(async () => {
    await load()
    rule.value = (await get<{ accounts: { two_factor: string } }>('/settings')).accounts.two_factor
  }),
)
const { busy: ruleBusy, error: ruleError, run: runRule } = useAction()
const saveRule = () =>
  runRule(async () => {
    await api('PUT', '/settings/accounts', { value: { two_factor: rule.value } })
    session.user = await get<User>('/me') // it may be the turn of this user, too
    if (!mustEnroll()) await load()
  }, t('Saved'))
const missing = computed(() => users.value?.filter((u) => u.totp_required && !u.totp_enabled && !u.disabled).length ?? 0)

const editing = ref<User | 'new' | null>(null)
const f = reactive({ email: '', name: '', role: 'owner', password: '', disabled: false, stations: [] as string[], reset_totp: false })
function edit(u: User | 'new') {
  error.value = ''
  Object.assign(f, u === 'new' ? { email: '', name: '', role: 'owner', disabled: false, stations: [] } : { email: u.email, name: u.name, role: u.role, disabled: u.disabled, stations: [...u.stations] }, { password: '', reset_totp: false })
  editing.value = u
}
async function save() {
  const u = editing.value
  const ok = await run(async () => {
    await (u === 'new' ? api('POST', '/users', f) : api('PUT', `/users/${(u as User).id}`, f))
    await load()
  }, t('Saved'))
  if (ok) editing.value = null
}
async function remove(u: User) {
  if (!(await ask(t('Delete {0}?', u.email), t('The account is signed out everywhere and its API keys stop working. Its stations stay.'), t('Delete user')))) return
  await run(async () => {
    await api('DELETE', `/users/${u.id}`)
    await load()
  }, t('User deleted'))
}
const self = () => editing.value !== null && editing.value !== 'new' && editing.value.id === session.user?.id
const stationNames = (u: User) => u.stations.map((id) => stations.value.find((s) => s.id === id)?.name ?? id).join(', ')
</script>

<template>
  <div class="stack">
    <PageHead :title="t('Users')">
      <button class="primary" @click="edit('new')"><Icon name="add" />{{ t('Add user') }}</button>
    </PageHead>
    <p v-if="error && !editing" class="note bad" role="alert">{{ error }}</p>
    <section v-if="users" class="card scroll">
      <table class="fold">
        <thead>
          <tr><th>{{ t('User') }}</th><th>{{ t('Role') }}</th><th>{{ t('Stations') }}</th><th>{{ t('Two-factor sign-in') }}</th><th></th></tr>
        </thead>
        <tbody>
          <tr v-for="u in users" :key="u.id">
            <td><div class="who"><Avatar :name="u.name || u.email" round /><div>{{ u.name || u.email }}<br v-if="u.name" /><small v-if="u.name">{{ u.email }}</small></div></div></td>
            <td :data-l="t('Role')"><div class="row">{{ u.role === 'admin' ? t('Administrator') : t('Station owner') }}<span v-if="u.disabled" class="badge bad">{{ t('Blocked') }}</span></div></td>
            <td :data-l="t('Stations')">{{ u.role === 'admin' ? t('All') : stationNames(u) || '–' }}</td>
            <td :data-l="t('Two-factor sign-in')"><span class="badge" :class="{ good: u.totp_enabled, warn: !u.totp_enabled && u.totp_required }">{{ u.totp_enabled ? t('On') : u.totp_required ? t('Not set up yet') : t('Off') }}</span></td>
            <td class="actions">
              <button class="plain" @click="edit(u)">{{ t('Edit') }}</button>
              <button v-if="u.id !== session.user?.id" class="plain danger" :disabled="busy" @click="remove(u)">{{ t('Delete') }}</button>
            </td>
          </tr>
        </tbody>
      </table>
    </section>

    <form v-if="users" class="card split" @submit.prevent="saveRule">
      <div class="about">
        <h2>{{ t('Two-factor sign-in') }}</h2>
        <p>{{ t('Besides the password, a code from the phone is needed. All users can turn it on under My account; here you can require it.') }}</p>
      </div>
      <div class="stack fields">
        <label class="field"
          >{{ t('Who must use it') }}
          <select v-model="rule">
            <option value="">{{ t('Nobody, everyone decides alone') }}</option>
            <option value="admins">{{ t('Administrators') }}</option>
            <option value="all">{{ t('All users') }}</option></select
          ><small>{{ t('Those who have not set it up yet can do nothing else in the panel until they have. Streams and API keys keep working.') }}</small></label
        >
        <p v-if="missing" class="note warn">{{ t('Still missing: {0}', missing) }}</p>
        <p v-if="ruleError" class="note bad" role="alert">{{ ruleError }}</p>
        <div><button class="primary" :disabled="ruleBusy">{{ t('Save') }}</button></div>
      </div>
    </form>

    <Modal v-if="editing" :title="editing === 'new' ? t('Add user') : t('Edit user')" @close="editing = null">
      <form class="stack" @submit.prevent="save">
        <label class="field">{{ t('Name') }}<input v-model="f.name" autocomplete="off" /></label>
        <label class="field">{{ t('E-mail address') }}<input v-model="f.email" type="email" required autocomplete="off" /></label>
        <p v-if="self()" class="muted">{{ t('You change your own password and two-factor sign-in on your account page.') }} <RouterLink to="/account">{{ t('My account') }}</RouterLink></p>
        <label v-else class="field"
          >{{ t('Password') }}<input v-model="f.password" type="password" minlength="10" :required="editing === 'new'" autocomplete="new-password" /><small>{{
            editing === 'new' ? t('At least 10 characters.') : t('Leave empty to keep the current one. A new password signs the user out and deletes the user’s API keys.')
          }}</small></label
        >
        <label class="field"
          >{{ t('Role') }}
          <select v-model="f.role">
            <option value="owner">{{ t('Station owner') }}</option>
            <option value="admin">{{ t('Administrator') }}</option>
          </select></label
        >
        <fieldset v-if="f.role === 'owner' && stations.length">
          <legend>{{ t('May manage') }}</legend>
          <label v-for="s in stations" :key="s.id" class="check"><input v-model="f.stations" type="checkbox" :value="s.id" />{{ s.name }}</label>
        </fieldset>
        <template v-if="editing !== 'new' && !self()">
          <label class="check switch"><input v-model="f.disabled" type="checkbox" />{{ t('Account is blocked') }}</label>
          <label v-if="editing.totp_enabled" class="check"><input v-model="f.reset_totp" type="checkbox" />{{ t('Turn off two-factor sign-in (lost phone)') }}</label>
        </template>
        <p v-if="error" class="note bad" role="alert">{{ error }}</p>
        <div class="row">
          <button class="primary" :disabled="busy">{{ t('Save') }}</button>
          <button type="button" @click="editing = null">{{ t('Cancel') }}</button>
        </div>
      </form>
    </Modal>
  </div>
</template>

<style scoped>
.who {
  display: flex;
  align-items: center;
  gap: 12px;
}
fieldset {
  display: grid;
  gap: 8px;
  max-height: 14rem;
  overflow-y: auto;
}
</style>
