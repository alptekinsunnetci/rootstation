<script setup lang="ts">
import PageHead from '../components/PageHead.vue'
import { onMounted, reactive, ref } from 'vue'
import { api, get, session, type User } from '../api'
import Copy from '../components/Copy.vue'
import { when } from '../format'
import { lang, languages, setLang, t } from '../i18n'
import { ask, useAction } from '../ui'

const p = reactive({ current: '', new: '' })
const { busy: pBusy, error: pError, run: pRun } = useAction()
async function changePassword() {
  if (!(await pRun(() => api('PUT', '/me/password', p), t('Password changed. Other devices were signed out and your API keys were deleted.')))) return
  Object.assign(p, { current: '', new: '' })
  keys.value = []
  made.value = ''
}

const start = ref<{ secret: string; qr: string }>()
const code = ref('')
const recovery = ref<string[]>()
const offPassword = ref('')
const { busy, error, run } = useAction()
const reload = async () => (session.user = await get<User>('/me'))
const begin = () => run(async () => (start.value = await api('POST', '/me/totp')))
const enable = () =>
  run(async () => {
    recovery.value = (await api<{ recovery_codes: string[] }>('PUT', '/me/totp', { code: code.value })).recovery_codes
    start.value = undefined
    await reload()
  })
const disable = () =>
  run(async () => {
    await api('DELETE', '/me/totp', { password: offPassword.value })
    offPassword.value = ''
    recovery.value = undefined
    await reload()
  }, t('Two-factor sign-in turned off'))

interface Key {
  id: number
  name: string
  last_used: string | null
  expires_at: string | null
}
const keys = ref<Key[]>([])
const k = reactive({ name: '', days: 365 })
const made = ref('')
const { busy: kBusy, error: kError, run: kRun } = useAction()
const loadKeys = async () => (keys.value = await get<Key[]>('/api-keys'))
onMounted(() => kRun(loadKeys))
const makeKey = () =>
  kRun(async () => {
    made.value = (await api<{ key: string }>('POST', '/api-keys', k)).key
    k.name = ''
    await loadKeys()
  })
async function removeKey(x: Key) {
  if (!(await ask(t('Delete {0}?', x.name), t('Programs that use this key lose access at once.'), t('Delete key')))) return
  await kRun(async () => {
    await api('DELETE', `/api-keys/${x.id}`)
    await loadKeys()
  })
}
</script>

<template>
  <div class="stack">
    <PageHead :title="t('My account')" />
    <div class="cols">
      <section class="card stack">
        <h2>{{ t('Two-factor sign-in') }}</h2>
        <p v-if="error" class="note bad" role="alert">{{ error }}</p>
        <template v-if="recovery">
          <p>{{ t('It is on. Keep these recovery codes in a safe place; each works once if you lose your phone. They are shown only now.') }}</p>
          <pre class="code">{{ recovery.join('\n') }}</pre>
        </template>
        <form v-if="session.user?.totp_enabled" class="stack" @submit.prevent="disable">
          <p v-if="!recovery">{{ t('On. You need a code from your phone to sign in.') }}</p>
          <label class="field">{{ t('Your password') }}<input v-model="offPassword" type="password" required autocomplete="current-password" /></label>
          <div><button class="danger" :disabled="busy">{{ t('Turn off') }}</button></div>
        </form>
        <form v-else-if="start" class="stack" @submit.prevent="enable">
          <p>{{ t('Scan this with an authenticator app, then enter the code it shows.') }}</p>
          <img :src="start.qr" :alt="t('QR code')" width="200" height="200" />
          <Copy :text="start.secret" />
          <label class="field">{{ t('Code') }}<input v-model="code" required autocomplete="one-time-code" inputmode="numeric" /></label>
          <div><button class="primary" :disabled="busy">{{ t('Turn on') }}</button></div>
        </form>
        <div v-else>
          <p>{{ t('Off. Protects your account even if somebody learns your password.') }}</p>
          <button class="primary" :disabled="busy" @click="begin">{{ t('Turn on') }}</button>
        </div>
      </section>

      <form class="card stack" @submit.prevent="changePassword">
        <h2>{{ t('Password') }}</h2>
        <input type="email" :value="session.user?.email" autocomplete="username" hidden />
        <label class="field">{{ t('Current password') }}<input v-model="p.current" type="password" required autocomplete="current-password" /></label>
        <label class="field">{{ t('New password') }}<input v-model="p.new" type="password" required minlength="10" autocomplete="new-password" /><small>{{ t('At least 10 characters.') }}</small></label>
        <p v-if="pError" class="note bad" role="alert">{{ pError }}</p>
        <div><button class="primary" :disabled="pBusy">{{ t('Change password') }}</button></div>
      </form>

      <section class="card stack">
        <h2>{{ t('API keys') }}</h2>
        <p class="muted">{{ t('For your own programs. A key has the same rights as your account, except for the 5651 archive.') }}</p>
        <div v-if="made" class="note"><p>{{ t('Copy the key now; it is not shown again.') }}</p><Copy :text="made" /></div>
        <table v-if="keys.length">
          <tbody>
            <tr v-for="x in keys" :key="x.id">
              <td>{{ x.name }}<br /><small>{{ x.last_used ? t('Last used {0}', when(x.last_used)) : t('Never used') }}{{ x.expires_at ? ' · ' + t('until {0}', when(x.expires_at)) : '' }}</small></td>
              <td class="actions"><button class="plain danger" :disabled="kBusy" @click="removeKey(x)">{{ t('Delete') }}</button></td>
            </tr>
          </tbody>
        </table>
        <form class="stack" @submit.prevent="makeKey">
          <label class="field">{{ t('Name') }}<input v-model="k.name" required maxlength="100" /></label>
          <label class="field"
            >{{ t('Valid for') }}
            <select v-model="k.days">
              <option :value="30">{{ t('{0} days', 30) }}</option>
              <option :value="365">{{ t('1 year') }}</option>
              <option :value="0">{{ t('No end') }}</option>
            </select></label
          >
          <p v-if="kError" class="note bad" role="alert">{{ kError }}</p>
          <div><button :disabled="kBusy">{{ t('Make API key') }}</button></div>
        </form>
      </section>

      <section class="card">
        <h2>{{ t('Language') }}</h2>
        <select :value="lang" :aria-label="t('Language')" @change="setLang(($event.target as HTMLSelectElement).value)">
          <option v-for="(n, l) in languages" :key="l" :value="l">{{ n }}</option>
        </select>
      </section>
    </div>
  </div>
</template>
