<script setup lang="ts">
import { ref } from 'vue'
import { api, get, session, type User } from '../api'
import { t } from '../i18n'
import { useAction } from '../ui'
import Copy from './Copy.vue'
import Icon from './Icon.vue'

const start = ref<{ secret: string; uri: string; qr: string }>()
const code = ref('')
const codes = ref<string[]>()
const password = ref('')
const { busy, error, run } = useAction()
const reload = async () => (session.user = await get<User>('/me'))
type Codes = { recovery_codes: string[] }

const begin = () => run(async () => (start.value = await api('POST', '/me/totp')))
const enable = () =>
  run(async () => {
    codes.value = (await api<Codes>('PUT', '/me/totp', { code: code.value.replace(/\s/g, '') })).recovery_codes
    start.value = undefined
    code.value = ''
    await reload()
  })
const renew = () =>
  run(async () => {
    codes.value = (await api<Codes>('POST', '/me/recovery-codes', { password: password.value })).recovery_codes
    password.value = ''
    await reload()
  })
const disable = () =>
  run(async () => {
    await api('DELETE', '/me/totp', { password: password.value })
    password.value = ''
    codes.value = undefined
    await reload()
  }, t('Two-factor sign-in turned off'))
const act = (e: Event) => ((e as SubmitEvent).submitter?.dataset.act === 'off' ? disable() : renew())

function save() {
  const a = document.createElement('a')
  a.href = URL.createObjectURL(new Blob([`rootStation Broadcast Server\n${location.host}\n${session.user?.email}\n\n${codes.value!.join('\n')}\n`], { type: 'text/plain' }))
  a.download = 'recovery-codes.txt'
  a.click()
  setTimeout(() => URL.revokeObjectURL(a.href), 60_000)
}
</script>

<template>
  <div class="stack">
    <p v-if="error" class="note bad" role="alert">{{ error }}</p>
    <template v-if="codes">
      <p>{{ t('It is on. Keep these recovery codes in a safe place; each works once if you lose your phone. They are shown only now.') }}</p>
      <pre class="code">{{ codes.join('\n') }}</pre>
      <div><button type="button" @click="save"><Icon name="download" />{{ t('Save as a file') }}</button></div>
    </template>
    <template v-if="session.user?.totp_enabled">
      <template v-if="!codes">
        <p class="state"><span class="badge good">{{ t('On') }}</span>{{ t('You need a code from your phone to sign in.') }}</p>
        <p v-if="session.user.recovery_codes_left < 3" class="note warn">{{ t('Recovery codes left: {0}. Make new ones before you run out.', session.user.recovery_codes_left) }}</p>
        <form class="stack" @submit.prevent="act">
          <label class="field">{{ t('Your password') }}<input v-model="password" type="password" required autocomplete="current-password" /></label>
          <div class="row">
            <button :disabled="busy">{{ t('New recovery codes') }}</button>
            <button v-if="!session.user.totp_required" class="danger" data-act="off" :disabled="busy">{{ t('Turn off') }}</button>
          </div>
          <small v-if="session.user.totp_required">{{ t('The administrator requires it, so you cannot turn it off.') }}</small>
        </form>
      </template>
    </template>
    <form v-else-if="start" class="stack" @submit.prevent="enable">
      <ol>
        <li>{{ t('Install an authenticator app on your phone, for example Google Authenticator, Microsoft Authenticator or Aegis.') }}</li>
        <li>
          {{ t('Scan this picture with the app.') }}
          <img :src="start.qr" :alt="t('QR code')" width="200" height="200" />
          <p>
            <a :href="start.uri">{{ t('The app is on this device: open it') }}</a>
          </p>
          <small>{{ t('Or type this key into the app:') }}</small>
          <Copy :text="start.secret" />
        </li>
        <li>
          <label class="field">{{ t('Enter the code that the app shows') }}<input v-model="code" required autocomplete="one-time-code" inputmode="numeric" maxlength="7" /></label>
        </li>
      </ol>
      <div><button class="primary" :disabled="busy">{{ t('Turn on') }}</button></div>
    </form>
    <div v-else class="stack">
      <p>{{ t('Off. Protects your account even if somebody learns your password.') }}</p>
      <div><button type="button" class="primary" :disabled="busy" @click="begin">{{ t('Turn on') }}</button></div>
    </div>
  </div>
</template>

<style scoped>
.state {
  display: flex;
  align-items: center;
  gap: 10px;
}
ol {
  display: grid;
  gap: 16px;
  margin: 0;
  padding-left: 1.3em;
}
img {
  display: block;
  margin: 10px 0;
  border-radius: 6px;
  image-rendering: pixelated;
}
.code {
  columns: 2;
  max-width: 20rem;
}
</style>
