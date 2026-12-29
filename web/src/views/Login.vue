<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { api, ApiError, get, session, type User } from '../api'
import { lang, languages, setLang, t } from '../i18n'
import { useAction } from '../ui'

const route = useRoute()
const router = useRouter()
const needed = ref(false)
const codeAsked = ref(false)
const state = ref<{ needed: boolean; source_code_url: string; version: string }>()
const f = reactive({ email: '', password: '', code: '' })
const s = reactive({ code: '', name: '', email: '', password: '', stream_domain: '', panel_domain: '', turkish_host: false })
const { busy, error, run } = useAction()

onMounted(() =>
  run(async () => {
    state.value = await get('/setup')
    needed.value = state.value!.needed
  }),
)

const target = computed(() => {
  const to = String(route.query.to ?? '/')
  return to.startsWith('/') && !to.startsWith('//') ? to : '/'
})

const signIn = () =>
  run(async () => {
    try {
      session.user = await api<User>('POST', '/login', f)
    } catch (e) {
      if (e instanceof ApiError && e.code === 'totp_required') {
        codeAsked.value = true
        return
      }
      f.code = ''
      throw e
    }
    router.replace(target.value)
  })

const setUp = () =>
  run(async () => {
    session.user = await api<User>('POST', '/setup', s)
    router.replace('/')
  })
</script>

<template>
  <div class="page">
    <main class="card">
      <div class="brand"><img src="/logo.svg" alt="" width="74" height="32" /> <strong>rootStation Broadcast Server</strong></div>

      <form v-if="needed" class="stack" @submit.prevent="setUp">
        <h1>{{ t('Set up your server') }}</h1>
        <label class="field">{{ t('Setup code') }}<input v-model="s.code" required autocomplete="off" spellcheck="false" /><small>{{ t('Shown by the installer, also in the .env file.') }}</small></label>
        <label class="field">{{ t('Your name') }}<input v-model="s.name" autocomplete="name" /></label>
        <label class="field">{{ t('E-mail address') }}<input v-model="s.email" type="email" required autocomplete="username" /></label>
        <label class="field">{{ t('Password') }}<input v-model="s.password" type="password" required minlength="10" autocomplete="new-password" /><small>{{ t('At least 10 characters.') }}</small></label>
        <label class="field">{{ t('Stream domain') }}<input v-model="s.stream_domain" placeholder="yayin.example.com" spellcheck="false" /><small>{{ t('Must already point to this server. Leave empty to test without HTTPS.') }}</small></label>
        <label class="field">{{ t('Panel domain') }}<input v-model="s.panel_domain" placeholder="panel.example.com" spellcheck="false" /></label>
        <label class="check switch"
          ><input v-model="s.turkish_host" type="checkbox" /><span
            >{{ t('I provide hosting services in Turkey') }}<br /><small>{{ t('Turns on the traffic record archive for law no. 5651.') }}</small></span
          ></label
        >
        <p v-if="error" class="note bad" role="alert">{{ error }}</p>
        <button class="primary" :disabled="busy">{{ t('Create administrator') }}</button>
      </form>

      <form v-else class="stack" @submit.prevent="signIn">
        <h1>{{ t('Sign in') }}</h1>
        <template v-if="!codeAsked">
          <label class="field">{{ t('E-mail address') }}<input v-model="f.email" type="email" required autofocus autocomplete="username" /></label>
          <label class="field">{{ t('Password') }}<input v-model="f.password" type="password" required autocomplete="current-password" /></label>
        </template>
        <label v-else class="field"
          >{{ t('Code from your authenticator app') }}<input v-model="f.code" required autocomplete="one-time-code" inputmode="text" autofocus /><small>{{ t('Without your phone, enter one of your recovery codes.') }}</small></label
        >
        <p v-if="error" class="note bad" role="alert">{{ error }}</p>
        <button class="primary" :disabled="busy">{{ t('Sign in') }}</button>
      </form>
      <footer>
        <select :value="lang" :aria-label="t('Language')" @change="setLang(($event.target as HTMLSelectElement).value)">
          <option v-for="(n, l) in languages" :key="l" :value="l">{{ n }}</option>
        </select>
        <a v-if="state?.source_code_url" :href="state.source_code_url">{{ t('Source code') }}</a>
      </footer>
    </main>
  </div>
</template>

<style scoped>
.page {
  min-height: 100dvh;
  display: grid;
  place-items: center;
  padding: 16px;
  background: var(--chrome);
}
.card {
  width: min(31rem, 100%);
  padding: 32px 36px 24px;
  border-radius: 8px;
  box-shadow: var(--shadow-16);
}
.brand {
  display: flex;
  align-items: center;
  gap: 12px;
  margin-bottom: 24px;
}
h1 {
  font-size: 1.71rem;
}
form .primary {
  min-height: 40px;
}
footer {
  display: flex;
  justify-content: space-between;
  align-items: center;
  margin-top: 24px;
  padding-top: 16px;
  border-top: 1px solid var(--line);
  font-size: 0.86rem;
}
select {
  width: auto;
}
</style>
